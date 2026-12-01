// Package agentclient is the panel's side of the agent socket.
package agentclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"josjis/internal/wire"
)

// RemoteError is a failure reported by the agent.
type RemoteError struct {
	Code    string
	Message string
}

func (e *RemoteError) Error() string { return e.Code + ": " + e.Message }

// ErrUnavailable means the agent could not be reached.
var ErrUnavailable = errors.New("agentclient: the agent is not reachable")

type Client struct {
	Path    string
	Timeout time.Duration
	// Dial opens the connection instead of the unix socket at Path; it is how
	// the panel reaches the relay of another server.
	Dial func(ctx context.Context) (net.Conn, error)
}

func New(path string) *Client { return &Client{Path: path, Timeout: 20 * time.Minute} }

// Do sends one request on a fresh connection and returns the result bytes.
func (c *Client) Do(ctx context.Context, action string, params any, actor wire.Actor, reauthAt int64) (json.RawMessage, error) {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var idb [12]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return nil, err
	}
	req := wire.Request{ID: hex.EncodeToString(idb[:]), Action: action, Params: raw, Actor: actor, ReauthAt: reauthAt}

	var conn net.Conn
	var err error
	if c.Dial != nil {
		conn, err = c.Dial(ctx)
	} else {
		d := net.Dialer{Timeout: 3 * time.Second}
		conn, err = d.DialContext(ctx, "unix", c.Path)
	}
	if err != nil {
		return nil, fmt.Errorf("%w", ErrUnavailable)
	}
	defer conn.Close()
	deadline := time.Now().Add(c.Timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	if err := wire.WriteFrame(conn, req); err != nil {
		return nil, fmt.Errorf("%w", ErrUnavailable)
	}
	var resp wire.Response
	if err := wire.ReadFrame(conn, &resp); err != nil {
		return nil, fmt.Errorf("%w", ErrUnavailable)
	}
	if resp.ID != req.ID {
		return nil, errors.New("agentclient: response does not match the request")
	}
	if !resp.OK {
		if resp.Error == nil {
			return nil, &RemoteError{Code: "failed", Message: "the action failed"}
		}
		return nil, &RemoteError{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return resp.Result, nil
}
