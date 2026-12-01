// Package backupcrypt encrypts and decrypts backup streams.
//
// The format is a short header followed by independently sealed chunks:
//
//	"JJBK1\n" | 16-byte random nonce prefix | chunk*
//	chunk = 4-byte big-endian length | XChaCha20-Poly1305 ciphertext
//
// Each chunk's nonce is the prefix plus its index, and its authenticated data
// says whether it is the last one. A stream that is cut short, reordered,
// extended or decrypted with the wrong key fails to read to the end.
package backupcrypt

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	magic     = "JJBK1\n"
	chunkSize = 64 * 1024
	prefixLen = 16
	// KeySize is the length of a backup key in bytes.
	KeySize = chacha20poly1305.KeySize
)

var (
	// ErrFormat means the stream is not a JosJis backup.
	ErrFormat = errors.New("backupcrypt: not a JosJis backup")
	// ErrCorrupt means the data was changed, cut short, or the key is wrong.
	ErrCorrupt = errors.New("backupcrypt: the backup is damaged or the key is wrong")
)

func nonce(prefix []byte, idx uint64) []byte {
	n := make([]byte, chacha20poly1305.NonceSizeX)
	copy(n, prefix)
	binary.BigEndian.PutUint64(n[prefixLen:], idx)
	return n
}

type writer struct {
	w    io.Writer
	aead interface {
		Seal(dst, nonce, plaintext, additionalData []byte) []byte
	}
	prefix []byte
	buf    []byte
	idx    uint64
	closed bool
	err    error
}

// NewWriter returns a writer that encrypts into w. Close must be called to
// write the final chunk; without it the stream will not read back.
func NewWriter(w io.Writer, key []byte) (io.WriteCloser, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	prefix := make([]byte, prefixLen)
	if _, err := rand.Read(prefix); err != nil {
		return nil, err
	}
	if _, err := w.Write(append([]byte(magic), prefix...)); err != nil {
		return nil, err
	}
	return &writer{w: w, aead: aead, prefix: prefix, buf: make([]byte, 0, chunkSize)}, nil
}

func (e *writer) seal(final bool) error {
	ad := []byte{0}
	if final {
		ad[0] = 1
	}
	ct := e.aead.Seal(nil, nonce(e.prefix, e.idx), e.buf, ad)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	if _, err := e.w.Write(ct); err != nil {
		return err
	}
	e.idx++
	e.buf = e.buf[:0]
	return nil
}

func (e *writer) Write(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("backupcrypt: write after close")
	}
	if e.err != nil {
		return 0, e.err
	}
	n := len(p)
	for len(p) > 0 {
		room := chunkSize - len(e.buf)
		take := min(room, len(p))
		e.buf = append(e.buf, p[:take]...)
		p = p[take:]
		if len(e.buf) == chunkSize {
			if err := e.seal(false); err != nil {
				e.err = err
				return 0, err
			}
		}
	}
	return n, nil
}

func (e *writer) Close() error {
	if e.closed {
		return e.err
	}
	e.closed = true
	if e.err != nil {
		return e.err
	}
	e.err = e.seal(true)
	return e.err
}

type reader struct {
	r    io.Reader
	aead interface {
		Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
	}
	prefix []byte
	idx    uint64
	plain  []byte
	done   bool
	err    error
}

// NewReader returns a reader that decrypts r. Reading to io.EOF proves the
// whole backup was intact; any other end is an error.
func NewReader(r io.Reader, key []byte) (io.Reader, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	head := make([]byte, len(magic)+prefixLen)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:len(magic)]) != magic {
		return nil, ErrFormat
	}
	return &reader{r: r, aead: aead, prefix: head[len(magic):]}, nil
}

func (d *reader) next() error {
	var l [4]byte
	if _, err := io.ReadFull(d.r, l[:]); err != nil {
		return ErrCorrupt // cut short: the final chunk never came
	}
	n := binary.BigEndian.Uint32(l[:])
	if n < chacha20poly1305.Overhead || n > chunkSize+chacha20poly1305.Overhead {
		return ErrCorrupt
	}
	ct := make([]byte, n)
	if _, err := io.ReadFull(d.r, ct); err != nil {
		return ErrCorrupt
	}
	for _, final := range []byte{0, 1} {
		pt, err := d.aead.Open(nil, nonce(d.prefix, d.idx), ct, []byte{final})
		if err != nil {
			continue
		}
		d.idx++
		d.plain = pt
		if final == 1 {
			// Nothing may follow the final chunk.
			var one [1]byte
			if k, _ := d.r.Read(one[:]); k != 0 {
				return ErrCorrupt
			}
			d.done = true
		}
		return nil
	}
	return ErrCorrupt
}

func (d *reader) Read(p []byte) (int, error) {
	for len(d.plain) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
			d.err = io.EOF
			return 0, io.EOF
		}
		if err := d.next(); err != nil {
			d.err = err
			return 0, err
		}
	}
	n := copy(p, d.plain)
	d.plain = d.plain[n:]
	return n, nil
}

// NewKey returns a fresh random key.
func NewKey() ([]byte, error) {
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("backupcrypt: %w", err)
	}
	return k, nil
}
