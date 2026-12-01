// Package wire defines the messages exchanged between the panel and the
// agent over a local unix socket, and the length prefixed framing.
package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MaxFrame is the largest message either side will read.
const MaxFrame = 512 * 1024

var (
	ErrFrameTooLarge = errors.New("wire: frame too large")
	ErrBadFrame      = errors.New("wire: malformed frame")
)

// Actor is who the panel says is asking. It is only ever used for the audit
// log and the role check, never for authentication: the agent trusts the
// panel process only because of the socket's peer credentials.
type Actor struct {
	User string `json:"user"`
	Role string `json:"role"`
	IP   string `json:"ip"`
}

type Request struct {
	ID       string          `json:"id"`
	Action   string          `json:"action"`
	Params   json.RawMessage `json:"params,omitempty"`
	Actor    Actor           `json:"actor"`
	ReauthAt int64           `json:"reauth_at,omitempty"`
}

type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Response struct {
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ErrorBody      `json:"error,omitempty"`
}

// WriteFrame writes one length prefixed JSON message.
func WriteFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxFrame {
		return ErrFrameTooLarge
	}
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err = w.Write(buf)
	return err
}

// ReadFrame reads one message and decodes it strictly into v. The length is
// checked before any allocation, so a hostile peer cannot make the reader
// reserve memory by claiming a huge frame.
func ReadFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 {
		return ErrBadFrame
	}
	if n > MaxFrame {
		return ErrFrameTooLarge
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrBadFrame, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ErrBadFrame
	}
	return nil
}
