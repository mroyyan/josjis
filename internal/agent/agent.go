// Package agent is the small privileged process. It listens on a unix
// socket, accepts connections only from the panel's user id, and performs
// only the actions in the registry.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/user"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"josjis/internal/actions"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

// AuditSink records what the agent does. If it fails the agent refuses to act.
type AuditSink interface {
	Append(actor, action, target, ip, result, detail string) (int64, error)
}

type Server struct {
	Registry    *actions.Registry
	Env         *actions.Env
	Audit       AuditSink
	AllowedUIDs []uint32
	Log         *slog.Logger
	Now         func() time.Time

	MaxConns       int           // concurrent connections, default 8
	MaxRequests    int           // requests per connection, default 32
	IdleTimeout    time.Duration // wait for a request, default 20s
	FrameTimeout   time.Duration // read of a full frame, default 5s
	MaxConcurrency int           // actions running at once, default 4
	// AbandonAfter is how long past its time limit an action that ignores its
	// deadline (stuck in a system call, say) may keep its slot; then the
	// caller gets a timeout and the slot is freed, default 60s.
	AbandonAfter time.Duration
	// MaxAbandoned is how many such actions may run on without a slot at
	// once; beyond it they keep theirs, default 8.
	MaxAbandoned int

	sem       chan struct{}
	conn      chan struct{}
	wg        sync.WaitGroup
	abandoned atomic.Int64
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (s *Server) init() {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Log == nil {
		s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if s.MaxConns == 0 {
		s.MaxConns = 8
	}
	if s.MaxRequests == 0 {
		s.MaxRequests = 32
	}
	if s.IdleTimeout == 0 {
		s.IdleTimeout = 20 * time.Second
	}
	if s.FrameTimeout == 0 {
		s.FrameTimeout = 5 * time.Second
	}
	if s.MaxConcurrency == 0 {
		s.MaxConcurrency = 4
	}
	if s.AbandonAfter == 0 {
		s.AbandonAfter = 60 * time.Second
	}
	if s.MaxAbandoned == 0 {
		s.MaxAbandoned = 8
	}
	s.sem = make(chan struct{}, s.MaxConcurrency)
	s.conn = make(chan struct{}, s.MaxConns)
}

// Serve accepts connections until the listener is closed.
func (s *Server) Serve(ln net.Listener) error {
	s.init()
	if s.Audit == nil || s.Registry == nil || s.Env == nil {
		return errors.New("agent: Registry, Env and Audit are required")
	}
	if len(s.AllowedUIDs) == 0 {
		return errors.New("agent: at least one allowed uid is required")
	}
	for {
		// Take a slot before accepting. When all slots are busy, new clients
		// wait in the kernel backlog instead of being refused.
		s.conn <- struct{}{}
		c, err := ln.Accept()
		if err != nil {
			<-s.conn
			s.wg.Wait()
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.conn }()
			s.handle(c)
		}()
	}
}

func (s *Server) allowed(uid uint32) bool {
	for _, a := range s.AllowedUIDs {
		if a == uid {
			return true
		}
	}
	return false
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	uid, err := peerUID(c)
	if err != nil || !s.allowed(uid) {
		s.Log.Warn("rejected connection", "uid", uid, "err", err)
		_, _ = s.Audit.Append("unknown", "connect", "", "", "denied", fmt.Sprintf("uid %d is not allowed", uid))
		return
	}
	for i := 0; i < s.MaxRequests; i++ {
		_ = c.SetReadDeadline(time.Now().Add(s.IdleTimeout))
		var req wire.Request
		// The first byte may take a while; once it arrives the full frame must follow quickly.
		if err := s.readRequest(c, &req); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrDeadlineExceeded) {
				s.Log.Warn("bad frame", "err", err)
				_ = s.write(c, wire.Response{OK: false, Error: &wire.ErrorBody{Code: actions.CodeBadRequest, Message: "malformed request"}})
			}
			return
		}
		resp := s.process(&req)
		if err := s.write(c, resp); err != nil {
			return
		}
	}
}

func (s *Server) readRequest(c net.Conn, req *wire.Request) error {
	return wire.ReadFrame(&deadlineReader{c: c, d: s.FrameTimeout}, req)
}

// deadlineReader tightens the read deadline after the first byte arrives so a
// peer cannot hold a connection open by sending a frame one byte at a time.
type deadlineReader struct {
	c    net.Conn
	d    time.Duration
	seen bool
}

func (r *deadlineReader) Read(p []byte) (int, error) {
	n, err := r.c.Read(p)
	if n > 0 && !r.seen {
		r.seen = true
		_ = r.c.SetReadDeadline(time.Now().Add(r.d))
	}
	return n, err
}

func (s *Server) write(c net.Conn, resp wire.Response) error {
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return wire.WriteFrame(c, resp)
}

func fail(id, code, msg string) wire.Response {
	return wire.Response{ID: id, OK: false, Error: &wire.ErrorBody{Code: code, Message: msg}}
}

func (s *Server) audit(req *wire.Request, target, result, detail string) error {
	_, err := s.Audit.Append(req.Actor.User, req.Action, target, req.Actor.IP, result, detail)
	return err
}

func (s *Server) process(req *wire.Request) wire.Response {
	if !idRe.MatchString(req.ID) {
		return fail("", actions.CodeBadRequest, "invalid request id")
	}
	id := req.ID
	if err := validate.PanelUsername(req.Actor.User); err != nil {
		return fail(id, actions.CodeBadRequest, "invalid actor")
	}
	role := actions.Role(req.Actor.Role)
	if role.Rank() == 0 {
		return fail(id, actions.CodeBadRequest, "invalid actor")
	}
	if req.Actor.IP != "" {
		if _, err := netip.ParseAddr(req.Actor.IP); err != nil {
			return fail(id, actions.CodeBadRequest, "invalid actor")
		}
	}

	def, ok := s.Registry.Get(req.Action)
	if !ok {
		_ = s.audit(req, "", "denied", "unknown action")
		return fail(id, actions.CodeUnknown, "unknown action")
	}
	target := ""
	if def.Target != nil {
		target = safeTarget(def, req.Params)
	}
	if role.Rank() < def.MinRole.Rank() {
		_ = s.audit(req, target, "denied", "role too low")
		return fail(id, actions.CodeForbidden, "not allowed for this role")
	}
	if def.Sensitive {
		now := s.Now().Unix()
		if req.ReauthAt == 0 || req.ReauthAt > now+5 || now-req.ReauthAt > int64(actions.ReauthWindow.Seconds()) {
			_ = s.audit(req, target, "denied", "second factor confirmation missing or too old")
			return fail(id, actions.CodeReauth, "confirm with your second factor first")
		}
	}

	// The attempt is recorded before anything happens. If that fails, nothing runs.
	if err := s.audit(req, target, "started", ""); err != nil {
		s.Log.Error("audit write failed", "err", err)
		return fail(id, actions.CodeFailed, "the action was not performed")
	}

	result, abandoned, err := s.runInSlot(def, req.Params)
	if abandoned {
		s.Log.Error("an action ignored its time limit and was left running", "action", req.Action)
		_ = s.audit(req, target, "error", "timeout")
		return fail(id, actions.CodeTimeout, "the action took too long")
	}
	if err != nil {
		var ae *actions.Error
		switch {
		case errors.As(err, &ae):
			_ = s.audit(req, target, "error", ae.Code)
			return fail(id, ae.Code, ae.Message)
		case errors.Is(err, context.DeadlineExceeded):
			_ = s.audit(req, target, "error", "timeout")
			return fail(id, actions.CodeTimeout, "the action took too long")
		default:
			s.Log.Error("action failed", "action", req.Action, "err", err)
			_ = s.audit(req, target, "error", "failed")
			return fail(id, actions.CodeFailed, "the action failed")
		}
	}
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > wire.MaxFrame-1024 {
		_ = s.audit(req, target, "error", "bad result")
		return fail(id, actions.CodeFailed, "the action failed")
	}
	detail := ""
	if d, ok := result.(actions.AuditDetailer); ok {
		detail = safeDetail(d)
	}
	_ = s.audit(req, target, "ok", detail)
	return wire.Response{ID: id, OK: true, Result: raw}
}

// runInSlot runs an action in one of the MaxConcurrency slots with its time
// limit. An action that does not return within AbandonAfter after its limit is
// abandoned: the caller is told it timed out and, unless MaxAbandoned such
// actions already run, its slot is freed so that one stuck action (a read
// that never returns) cannot block the agent. It keeps running and frees
// nothing else when it ends.
func (s *Server) runInSlot(def *actions.Def, params json.RawMessage) (any, bool, error) {
	s.sem <- struct{}{}
	var once sync.Once
	release := func() { once.Do(func() { <-s.sem }) }
	ctx, cancel := context.WithTimeout(context.Background(), def.Timeout)
	type outcome struct {
		res any
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		defer release()
		defer cancel()
		res, err := s.safeRun(ctx, def, params)
		if err != nil && ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded) {
			var ae *actions.Error
			if !errors.As(err, &ae) {
				err = fmt.Errorf("%w: %v", context.DeadlineExceeded, err)
			}
		}
		ch <- outcome{res, err}
	}()
	select {
	case o := <-ch:
		return o.res, false, o.err
	case <-ctx.Done():
	}
	t := time.NewTimer(s.AbandonAfter)
	defer t.Stop()
	select {
	case o := <-ch:
		return o.res, false, o.err
	case <-t.C:
	}
	if s.abandoned.Add(1) <= int64(s.MaxAbandoned) {
		release()
	}
	go func() {
		<-ch
		s.abandoned.Add(-1)
	}()
	return nil, true, context.DeadlineExceeded
}

// safeTarget describes the target for the audit log. A bug in an action must
// never take the root agent down, so a panic becomes a harmless label.
func safeTarget(def *actions.Def, params json.RawMessage) (t string) {
	defer func() {
		if recover() != nil {
			t = "invalid"
		}
	}()
	return def.Target(params)
}

// safeDetail is a result's audit detail, bounded; a panic becomes nothing.
func safeDetail(d actions.AuditDetailer) (out string) {
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	out = d.AuditDetail()
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// safeRun runs an action and turns a panic into an ordinary failure.
func (s *Server) safeRun(ctx context.Context, def *actions.Def, params json.RawMessage) (res any, err error) {
	defer func() {
		if v := recover(); v != nil {
			s.Log.Error("action panicked", "action", def.Name, "panic", fmt.Sprint(v))
			res, err = nil, errors.New("action panicked")
		}
	}()
	return def.Run(ctx, s.Env, params)
}

// Listen creates the unix socket. Any stale socket file is removed, but only
// if it really is a socket; anything else at that path is an error.
func Listen(path, group string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("agent: %s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	old := setUmask(0o117)
	ln, err := net.Listen("unix", path)
	setUmask(old)
	if err != nil {
		return nil, err
	}
	if group != "" {
		g, err := user.LookupGroup(group)
		if err != nil {
			_ = ln.Close()
			return nil, err
		}
		gid, err := strconv.Atoi(g.Gid)
		if err != nil {
			_ = ln.Close()
			return nil, err
		}
		if err := os.Chown(path, -1, gid); err != nil {
			_ = ln.Close()
			return nil, err
		}
	}
	if err := os.Chmod(path, 0o660); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}
