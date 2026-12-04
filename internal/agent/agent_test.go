package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/audit"
	"josjis/internal/wire"
)

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
}

func (f *fakeRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{bin}, args...))
	f.mu.Unlock()
	return []byte("active\n"), nil
}

func (f *fakeRunner) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

type fakeProc struct{}

func (fakeProc) ReadFile(string) ([]byte, error) { return nil, errors.New("x") }
func (fakeProc) Hostname() (string, error)       { return "h", nil }

type failingSink struct{}

func (failingSink) Append(a, b, c, d, e, f string) (int64, error) { return 0, errors.New("disk full") }

type harness struct {
	path   string
	runner *fakeRunner
	log    *audit.FileLog
	logp   string
	srv    *Server
	now    *atomic.Int64
}

func start(t *testing.T, mutate func(*Server), extra ...*actions.Def) *harness {
	t.Helper()
	dir, err := os.MkdirTemp("", "jj")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &harness{path: filepath.Join(dir, "a.sock"), runner: &fakeRunner{}, now: &atomic.Int64{}}
	h.now.Store(1_800_000_000)
	nowf := func() time.Time { return time.Unix(h.now.Load(), 0) }
	h.logp = filepath.Join(dir, "audit.log")
	h.log, err = audit.OpenFile(h.logp, nowf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.log.Close() })

	defs := append([]*actions.Def{actions.SystemInfo, actions.ServiceStatus, actions.ServiceRestart}, extra...)
	h.srv = &Server{
		Registry:    actions.NewRegistry(defs...),
		Env:         &actions.Env{Run: h.runner, Proc: fakeProc{}, Now: nowf},
		Audit:       h.log,
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Now:         nowf,
	}
	if mutate != nil {
		mutate(h.srv)
	}
	ln, err := Listen(h.path, "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = h.srv.Serve(ln); close(done) }()
	t.Cleanup(func() { _ = ln.Close(); <-done })
	return h
}

var op = wire.Actor{User: "owner", Role: "operator", IP: "127.0.0.1"}

func (h *harness) do(action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	c := agentclient.New(h.path)
	c.Timeout = 5 * time.Second
	return c.Do(context.Background(), action, params, actor, reauth)
}

func code(err error) string {
	var re *agentclient.RemoteError
	if errors.As(err, &re) {
		return re.Code
	}
	return "other:" + errorString(err)
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestHappyPathAndSocketMode(t *testing.T) {
	h := start(t, nil)
	fi, _ := os.Stat(h.path)
	if fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode %v", fi.Mode().Perm())
	}
	res, err := h.do("service.status", map[string]string{"service": "nginx"}, op, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res), `"state":"active"`) {
		t.Fatalf("result %s", res)
	}
	if _, err := h.do("service.restart", map[string]string{"service": "nginx"}, op, 0); err != nil {
		t.Fatal(err)
	}
	last := h.runner.calls[len(h.runner.calls)-1]
	if strings.Join(last, " ") != "/usr/bin/systemctl restart -- nginx.service" {
		t.Fatalf("argv %v", last)
	}
	// Every action leaves a started and a final entry in the audit log.
	n, err := audit.VerifyFile(h.logp)
	if err != nil || n != 4 {
		t.Fatalf("audit entries n=%d err=%v", n, err)
	}
}

func TestConnectionsFromOtherUsersAreDropped(t *testing.T) {
	h := start(t, func(s *Server) { s.AllowedUIDs = []uint32{uint32(os.Getuid()) + 1} })
	_, err := h.do("service.status", map[string]string{"service": "nginx"}, op, 0)
	if err == nil {
		t.Fatal("a peer with the wrong uid must get no answer")
	}
	if h.runner.count() != 0 {
		t.Fatal("nothing may run for a rejected peer")
	}
	// The rejection itself is audited.
	time.Sleep(50 * time.Millisecond)
	if n, _ := audit.VerifyFile(h.logp); n < 1 {
		t.Fatal("rejection not audited")
	}
}

func TestUnknownActionIsDeniedAndAudited(t *testing.T) {
	h := start(t, nil)
	for _, a := range []string{"exec", "shell", "system.exec", "file.read", "../service.restart", "service.restart ", ""} {
		if _, err := h.do(a, nil, op, 0); code(err) != actions.CodeUnknown {
			t.Errorf("%q: got %v", a, err)
		}
	}
	if h.runner.count() != 0 {
		t.Fatal("nothing may run")
	}
}

func TestRoleIsEnforcedByTheAgentToo(t *testing.T) {
	h := start(t, nil)
	viewer := wire.Actor{User: "reader", Role: "viewer", IP: "10.0.0.2"}
	if _, err := h.do("service.restart", map[string]string{"service": "nginx"}, viewer, 0); code(err) != actions.CodeForbidden {
		t.Fatalf("viewer restart: %v", err)
	}
	if _, err := h.do("service.status", map[string]string{"service": "nginx"}, viewer, 0); err != nil {
		t.Fatalf("viewer status: %v", err)
	}
	if h.runner.count() != 1 {
		t.Fatalf("only the status call may run, got %d", h.runner.count())
	}
}

func TestSensitiveActionsNeedARecentSecondFactor(t *testing.T) {
	var ran atomic.Int32
	sensitive := &actions.Def{
		Name: "test.sensitive", MinRole: actions.RoleAdmin, Sensitive: true,
		Run: func(ctx context.Context, e *actions.Env, p json.RawMessage) (any, error) {
			ran.Add(1)
			return "ok", nil
		},
	}
	h := start(t, nil, sensitive)
	admin := wire.Actor{User: "owner", Role: "admin", IP: "127.0.0.1"}
	now := h.now.Load()
	cases := []struct {
		name   string
		reauth int64
		want   string
	}{
		{"none", 0, actions.CodeReauth},
		{"too old", now - 301, actions.CodeReauth},
		{"in the future", now + 60, actions.CodeReauth},
		{"fresh", now - 10, ""},
		{"edge of window", now - 300, ""},
		{"slight clock skew", now + 3, ""},
	}
	for _, c := range cases {
		_, err := h.do("test.sensitive", nil, admin, c.reauth)
		got := ""
		if err != nil {
			got = code(err)
		}
		if got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	if ran.Load() != 3 {
		t.Fatalf("ran %d times, want 3", ran.Load())
	}
	// Even an admin without the reauth proof is refused; operators cannot at all.
	if _, err := h.do("test.sensitive", nil, op, now); code(err) != actions.CodeForbidden {
		t.Fatal("operator must be forbidden")
	}
}

func TestInvalidParamsAreRejectedBeforeAnythingRuns(t *testing.T) {
	h := start(t, nil)
	bad := []any{
		map[string]string{"service": "nginx; reboot"},
		map[string]string{"service": "sshd"},
		map[string]any{"service": "nginx", "extra": true},
		map[string]int{"service": 1},
		[]string{"nginx"},
	}
	for _, p := range bad {
		if _, err := h.do("service.restart", p, op, 0); code(err) != actions.CodeInvalidParams {
			t.Errorf("%v: got %v", p, err)
		}
	}
	if h.runner.count() != 0 {
		t.Fatal("nothing may run")
	}
}

// An automatic activation from a CI upload asks as "artifact key NAME": the agent must take it
// (found on a real server: it was refused as an invalid actor, so no build ever went live by itself).
func TestArtifactKeyActorIsAccepted(t *testing.T) {
	h := start(t, nil)
	a := wire.Actor{User: "artifact key CI main", Role: "operator", IP: "127.0.0.1"}
	if _, err := h.do("system.info", nil, a, 0); code(err) == actions.CodeBadRequest {
		t.Fatalf("refused: %v", err)
	}
}

func TestInvalidActorsAndIDs(t *testing.T) {
	h := start(t, nil)
	badActors := []wire.Actor{
		{User: "", Role: "admin", IP: "1.2.3.4"},
		{User: "owner", Role: "root", IP: "1.2.3.4"},
		{User: "owner", Role: "", IP: "1.2.3.4"},
		{User: "Own er", Role: "admin", IP: "1.2.3.4"},
		{User: "owner", Role: "admin", IP: "not-an-ip"},
		{User: "owner\nadmin", Role: "admin", IP: "1.2.3.4"},
	}
	for _, a := range badActors {
		if _, err := h.do("system.info", nil, a, 0); code(err) != actions.CodeBadRequest {
			t.Errorf("%+v: got %v", a, err)
		}
	}
}

func rawConn(t *testing.T, h *harness) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", h.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	return c
}

func TestHostileFramesCloseTheConnectionWithoutHarm(t *testing.T) {
	h := start(t, nil)
	huge := make([]byte, 4)
	binary.BigEndian.PutUint32(huge, 1<<30)
	zero := make([]byte, 4)
	frames := map[string][]byte{
		"claims 1 GiB":  huge,
		"zero length":   zero,
		"not json":      append([]byte{0, 0, 0, 5}, []byte("hello")...),
		"unknown field": frame(`{"id":"a","action":"system.info","actor":{"user":"owner","role":"admin","ip":""},"evil":1}`),
		"trailing data": frame(`{"id":"a","action":"system.info","actor":{"user":"owner","role":"admin","ip":""}} {}`),
		"wrong types":   frame(`{"id":5,"action":[],"actor":"x"}`),
		"truncated":     append([]byte{0, 0, 1, 0}, []byte(`{"id":"a"`)...),
		"null":          frame(`null`),
		"array":         frame(`[]`),
		"deeply nested": frame(strings.Repeat(`{"a":`, 5000) + `1` + strings.Repeat(`}`, 5000)),
		"nul bytes":     frame("{\"id\":\"a\x00\"}"),
	}
	for name, f := range frames {
		c := rawConn(t, h)
		_, _ = c.Write(f)
		buf := make([]byte, 4096)
		_, _ = c.Read(buf) // either an error response or a close; must not hang or crash
		_ = name
	}
	// The server must still work afterwards.
	if _, err := h.do("system.info", nil, op, 0); err != nil {
		t.Fatalf("server damaged by hostile frames: %v", err)
	}
	if h.runner.count() != 0 {
		t.Fatal("no hostile frame may run a command")
	}
}

func frame(s string) []byte {
	b := make([]byte, 4+len(s))
	binary.BigEndian.PutUint32(b, uint32(len(s)))
	copy(b[4:], s)
	return b
}

func TestSlowSenderIsCutOff(t *testing.T) {
	h := start(t, func(s *Server) {
		s.FrameTimeout = 200 * time.Millisecond
		s.IdleTimeout = 2 * time.Second
	})
	c := rawConn(t, h)
	_, _ = c.Write([]byte{0, 0, 1}) // three of four header bytes, then silence
	start := time.Now()
	buf := make([]byte, 16)
	_, err := c.Read(buf)
	if err == nil {
		t.Fatal("connection should be closed")
	}
	if time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("slow sender held the connection for %v", time.Since(start))
	}
}

func TestAuditFailureFailsClosed(t *testing.T) {
	h := start(t, func(s *Server) { s.Audit = failingSink{} })
	_, err := h.do("service.restart", map[string]string{"service": "nginx"}, op, 0)
	if code(err) != actions.CodeFailed {
		t.Fatalf("got %v", err)
	}
	if h.runner.count() != 0 {
		t.Fatal("the action must not run when it cannot be audited")
	}
}

func TestTimeoutAndInternalErrorsDoNotLeak(t *testing.T) {
	slow := &actions.Def{Name: "test.slow", MinRole: actions.RoleViewer, Timeout: 100 * time.Millisecond,
		Run: func(ctx context.Context, e *actions.Env, p json.RawMessage) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	boom := &actions.Def{Name: "test.boom", MinRole: actions.RoleViewer,
		Run: func(ctx context.Context, e *actions.Env, p json.RawMessage) (any, error) {
			return nil, errors.New("open /etc/shadow: permission denied (internal secret)")
		}}
	h := start(t, nil, slow, boom)
	if _, err := h.do("test.slow", nil, op, 0); code(err) != actions.CodeTimeout {
		t.Fatalf("timeout: %v", err)
	}
	_, err := h.do("test.boom", nil, op, 0)
	if code(err) != actions.CodeFailed || strings.Contains(err.Error(), "shadow") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("internal error leaked: %v", err)
	}
}

// An action stuck in a call that ignores its deadline (a read of a pipe, say)
// must not keep its concurrency slot for ever: after its time limit and a grace
// period the caller gets a timeout and the next action runs.
func TestAStuckActionDoesNotHoldItsSlotForEver(t *testing.T) {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	hang := &actions.Def{Name: "test.hang", MinRole: actions.RoleViewer, Timeout: 50 * time.Millisecond,
		Run: func(ctx context.Context, e *actions.Env, p json.RawMessage) (any, error) {
			<-stuck // ignores ctx
			return nil, nil
		}}
	h := start(t, func(s *Server) { s.MaxConcurrency = 1; s.AbandonAfter = 50 * time.Millisecond }, hang)
	if _, err := h.do("test.hang", nil, op, 0); code(err) != actions.CodeTimeout {
		t.Fatalf("stuck action: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.do("service.status", map[string]string{"service": "nginx"}, op, 0)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the only slot is still held by the stuck action")
	}
}

func TestConcurrentRequests(t *testing.T) {
	h := start(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.do("service.status", map[string]string{"service": "nginx"}, op, 0); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n, err := audit.VerifyFile(h.logp); err != nil || n != 80 {
		t.Fatalf("audit chain n=%d err=%v", n, err)
	}
}

func TestRequestsPerConnectionAreCapped(t *testing.T) {
	h := start(t, func(s *Server) { s.MaxRequests = 2 })
	c := rawConn(t, h)
	req := frame(`{"id":"a","action":"system.info","actor":{"user":"owner","role":"viewer","ip":""}}`)
	ok := 0
	for i := 0; i < 5; i++ {
		if _, err := c.Write(req); err != nil {
			break
		}
		var hdr [4]byte
		if _, err := readFull(c, hdr[:]); err != nil {
			break
		}
		n := binary.BigEndian.Uint32(hdr[:])
		body := make([]byte, n)
		if _, err := readFull(c, body); err != nil {
			break
		}
		ok++
	}
	if ok != 2 {
		t.Fatalf("served %d requests on one connection, cap is 2", ok)
	}
}

func readFull(c net.Conn, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := c.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func TestListenRefusesToReplaceNonSockets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.sock")
	if err := os.WriteFile(path, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path, ""); err == nil {
		t.Fatal("must not delete a regular file")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "precious" {
		t.Fatal("file was modified")
	}
	// A real stale socket is replaced.
	sp := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sp)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	ln2, err := Listen(sp, "")
	if err != nil {
		t.Fatalf("stale socket must be replaced: %v", err)
	}
	_ = ln2.Close()
}

func TestServeRequiresAllowedUIDs(t *testing.T) {
	s := &Server{Registry: actions.Default(), Env: &actions.Env{}, Audit: failingSink{}}
	ln, _ := net.Listen("unix", filepath.Join(t.TempDir(), "x.sock"))
	defer ln.Close()
	if err := s.Serve(ln); err == nil {
		t.Fatal("an agent without an allowed uid must not start")
	}
}

type detailed struct{ Output string }

func (detailed) AuditDetail() string { return "exit=3" }

func TestAResultAddsOnlyItsAuditDetailToTheLog(t *testing.T) {
	d := &actions.Def{
		Name: "test.detailed", MinRole: actions.RoleViewer,
		Target: func(json.RawMessage) string { return "shop.example.com release 20261201-110000 command migrate" },
		Run: func(context.Context, *actions.Env, json.RawMessage) (any, error) {
			return detailed{Output: "SECRET-OUTPUT-LINE"}, nil
		},
	}
	h := start(t, nil, d)
	if _, err := h.do("test.detailed", nil, op, 0); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(h.logp)
	if !strings.Contains(string(b), `"detail":"exit=3"`) || !strings.Contains(string(b), "command migrate") || strings.Contains(string(b), "SECRET-OUTPUT-LINE") {
		t.Fatalf("%s", b)
	}
}

func TestReleaseCommandsNeedAnAdministratorWithAFreshCode(t *testing.T) {
	h := start(t, nil, actions.ReleaseRun, actions.ReleaseSwitch, actions.ReleaseDiscard)
	admin := wire.Actor{User: "owner", Role: "admin", IP: "127.0.0.1"}
	body := map[string]any{"domain": "shop.example.com", "release": "20261201-110000", "command": "migrate"}
	for _, a := range []string{"release.run", "release.switch", "release.discard"} {
		p := body
		if a != "release.run" {
			p = map[string]any{"domain": "shop.example.com", "release": "20261201-110000"}
		}
		if _, err := h.do(a, p, op, h.now.Load()); code(err) != actions.CodeForbidden {
			t.Errorf("%s by an operator: %v", a, err)
		}
		if _, err := h.do(a, p, admin, 0); code(err) != actions.CodeReauth {
			t.Errorf("%s without a code: %v", a, err)
		}
		if _, err := h.do(a, p, admin, h.now.Load()-int64(actions.ReauthWindow.Seconds())-10); code(err) != actions.CodeReauth {
			t.Errorf("%s with a stale code: %v", a, err)
		}
	}
	if h.runner.count() != 0 {
		t.Fatal("something ran")
	}
}

func TestAPanickingActionDoesNotTakeTheAgentDown(t *testing.T) {
	boom := &actions.Def{
		Name: "test.boom", MinRole: actions.RoleViewer,
		Target: func(json.RawMessage) string { panic("target") },
		Run:    func(context.Context, *actions.Env, json.RawMessage) (any, error) { panic("run") },
	}
	boom2 := &actions.Def{
		Name: "test.boom2", MinRole: actions.RoleViewer,
		Run: func(context.Context, *actions.Env, json.RawMessage) (any, error) { panic("run") },
	}
	h := start(t, nil, boom, boom2)
	for _, a := range []string{"test.boom", "test.boom2"} {
		if _, err := h.do(a, nil, op, 0); code(err) != actions.CodeFailed {
			t.Fatalf("%s: %v", a, err)
		}
	}
	if _, err := h.do("service.status", map[string]string{"service": "nginx"}, op, 0); err != nil {
		t.Fatalf("the agent stopped answering: %v", err)
	}
}
