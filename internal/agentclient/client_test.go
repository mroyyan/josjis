package agentclient

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"josjis/internal/wire"
)

func sockPath(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "jc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return filepath.Join(d, "s")
}

// serve answers every request with whatever respond returns.
func serve(t *testing.T, respond func(req wire.Request) *wire.Response) string {
	t.Helper()
	p := sockPath(t)
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var req wire.Request
				if err := wire.ReadFrame(c, &req); err != nil {
					return
				}
				if r := respond(req); r != nil {
					_ = wire.WriteFrame(c, *r)
				}
			}()
		}
	}()
	return p
}

var actor = wire.Actor{User: "owner", Role: "admin", IP: "127.0.0.1"}

func TestSuccessAndRemoteError(t *testing.T) {
	p := serve(t, func(req wire.Request) *wire.Response {
		if req.Action == "bad" {
			return &wire.Response{ID: req.ID, Error: &wire.ErrorBody{Code: "invalid_params", Message: "no"}}
		}
		return &wire.Response{ID: req.ID, OK: true, Result: []byte(`{"x":1}`)}
	})
	c := New(p)
	res, err := c.Do(context.Background(), "good", nil, actor, 0)
	if err != nil || string(res) != `{"x":1}` {
		t.Fatalf("%s %v", res, err)
	}
	_, err = c.Do(context.Background(), "bad", map[string]int{"a": 1}, actor, 0)
	var re *RemoteError
	if !errors.As(err, &re) || re.Code != "invalid_params" {
		t.Fatalf("%v", err)
	}
}

func TestMismatchedResponseIDIsRejected(t *testing.T) {
	p := serve(t, func(req wire.Request) *wire.Response {
		return &wire.Response{ID: "someone-elses-id", OK: true, Result: []byte(`{}`)}
	})
	if _, err := New(p).Do(context.Background(), "x", nil, actor, 0); err == nil {
		t.Fatal("a response for another request must be refused")
	}
}

func TestUnavailableAgent(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "missing.sock"))
	if _, err := c.Do(context.Background(), "x", nil, actor, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

func TestSilentAgentTimesOut(t *testing.T) {
	p := serve(t, func(req wire.Request) *wire.Response { time.Sleep(3 * time.Second); return nil })
	c := New(p)
	c.Timeout = 200 * time.Millisecond
	start := time.Now()
	_, err := c.Do(context.Background(), "x", nil, actor, 0)
	if !errors.Is(err, ErrUnavailable) || time.Since(start) > 2*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestContextCancellationShortensTheWait(t *testing.T) {
	p := serve(t, func(req wire.Request) *wire.Response { time.Sleep(3 * time.Second); return nil })
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := New(p).Do(ctx, "x", nil, actor, 0); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestErrorWithoutBodyIsStillAnError(t *testing.T) {
	p := serve(t, func(req wire.Request) *wire.Response { return &wire.Response{ID: req.ID, OK: false} })
	var re *RemoteError
	if _, err := New(p).Do(context.Background(), "x", nil, actor, 0); !errors.As(err, &re) {
		t.Fatalf("%v", err)
	}
}
