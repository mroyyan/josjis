// Package e2e runs the real panel HTTP server against the real agent over a
// real unix socket, with only the system commands faked.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/accounts"
	"josjis/internal/actions"
	"josjis/internal/agent"
	"josjis/internal/agentclient"
	"josjis/internal/audit"
	"josjis/internal/auth"
	"josjis/internal/secretbox"
	"josjis/internal/session"
	"josjis/internal/store"
	"josjis/internal/web"
)

type runner struct {
	mu    sync.Mutex
	calls []string
}

func (r *runner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
	r.mu.Unlock()
	return []byte("active\n"), nil
}

type proc struct{}

func (proc) ReadFile(p string) ([]byte, error) {
	if p == "/proc/meminfo" {
		return []byte("MemTotal: 524288 kB\nMemAvailable: 400000 kB\nSwapTotal: 0 kB\n"), nil
	}
	return nil, errors.New("no")
}
func (proc) Hostname() (string, error) { return "e2e-host", nil }

type env struct {
	srv     *httptest.Server
	runner  *runner
	db      *store.DB
	box     *secretbox.Box
	auditP  string
	baseURL string
}

func start(t *testing.T) *env {
	t.Helper()
	dir, err := os.MkdirTemp("", "e2e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// agent
	e := &env{runner: &runner{}, auditP: filepath.Join(dir, "agent-audit.log")}
	alog, err := audit.OpenFile(e.auditP, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = alog.Close() })
	sock := filepath.Join(dir, "agent.sock")
	ln, err := agent.Listen(sock, "")
	if err != nil {
		t.Fatal(err)
	}
	ag := &agent.Server{
		Registry:    actions.Default(),
		Env:         &actions.Env{Run: e.runner, Proc: proc{}},
		Audit:       alog,
		AllowedUIDs: []uint32{uint32(os.Getuid())},
	}
	done := make(chan struct{})
	go func() { _ = ag.Serve(ln); close(done) }()
	t.Cleanup(func() { _ = ln.Close(); <-done })

	// panel
	e.db, err = store.Open(filepath.Join(dir, "data", "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.db.Close() })
	e.box, _ = secretbox.New(bytes.Repeat([]byte{9}, 32))

	e.srv = httptest.NewUnstartedServer(nil)
	e.srv.Listener.Close()
	l2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Listener = l2
	addr := l2.Addr().String()
	w := web.New(web.Config{
		DB: e.db, Box: e.box, Sessions: session.NewManager(e.db), Agent: agentclient.New(sock),
		AllowedHosts: []string{addr},
	})
	e.srv.Config.Handler = w.Handler()
	e.srv.Start()
	t.Cleanup(e.srv.Close)
	e.baseURL = "http://" + addr
	return e
}

type client struct {
	t    *testing.T
	c    *http.Client
	base string
	csrf string
}

func newClient(t *testing.T, base string) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, c: &http.Client{Jar: jar, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base: base}
}

func (c *client) do(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rdr)
	req.Header.Set("User-Agent", "e2e/1")
	req.Header.Set("X-Requested-With", "josjis")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" && method != "GET" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (e *env) addUser(t *testing.T, name string, role store.Role) []byte {
	t.Helper()
	if _, err := accounts.Create(context.Background(), e.db, e.box, "JosJis", name, "correct horse battery 42", role); err != nil {
		t.Fatal(err)
	}
	u, _ := e.db.UserByName(context.Background(), name)
	secret, err := e.box.Open(u.TOTPSecret, accounts.TOTPContext(u.ID))
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func (c *client) signIn(name string, secret []byte) {
	c.t.Helper()
	if code, b := c.do("POST", "/api/v1/auth/login", map[string]string{"username": name, "password": "correct horse battery 42"}); code != 200 {
		c.t.Fatalf("login: %d %s", code, b)
	}
	code, b := c.do("POST", "/api/v1/auth/totp", map[string]string{"code": auth.TOTPCode(secret, time.Now())})
	if code != 200 {
		c.t.Fatalf("totp: %d %s", code, b)
	}
	var out struct{ CSRF string }
	_ = json.Unmarshal(b, &out)
	c.csrf = out.CSRF
}

func TestFullFlowThroughTheRealAgent(t *testing.T) {
	e := start(t)
	opSecret := e.addUser(t, "ops", store.RoleOperator)
	rdSecret := e.addUser(t, "reader", store.RoleViewer)

	op := newClient(t, e.baseURL)
	op.signIn("ops", opSecret)

	code, b := op.do("GET", "/api/v1/system", nil)
	if code != 200 || !strings.Contains(string(b), `"hostname":"e2e-host"`) || !strings.Contains(string(b), `"mem_total_kb":524288`) {
		t.Fatalf("system: %d %s", code, b)
	}
	if code, b := op.do("POST", "/api/v1/services/nginx/restart", map[string]string{}); code != 200 {
		t.Fatalf("restart: %d %s", code, b)
	}
	if len(e.runner.calls) != 1 || e.runner.calls[0] != "/usr/bin/systemctl restart -- nginx.service" {
		t.Fatalf("what actually ran: %v", e.runner.calls)
	}

	// The viewer is stopped by the panel, and nothing reaches the system.
	rd := newClient(t, e.baseURL)
	rd.signIn("reader", rdSecret)
	if code, _ := rd.do("POST", "/api/v1/services/nginx/restart", map[string]string{}); code != 403 {
		t.Fatalf("viewer restart: %d", code)
	}
	if len(e.runner.calls) != 1 {
		t.Fatalf("the viewer's request reached the system: %v", e.runner.calls)
	}

	// Hostile service names are stopped by the agent, never executed.
	before := len(e.runner.calls)
	for _, s := range []string{"sshd", "nginx;reboot", "..%2f..%2fetc", "-H"} {
		code, _ := op.do("POST", "/api/v1/services/"+s+"/restart", map[string]string{})
		if code != 400 && code != 404 {
			t.Errorf("%q: got %d", s, code)
		}
	}
	if len(e.runner.calls) != before {
		t.Fatalf("a hostile service name ran something: %v", e.runner.calls[before:])
	}

	// Both audit trails are intact and record who did what.
	n, err := audit.VerifyFile(e.auditP)
	if err != nil || n < 4 {
		t.Fatalf("agent audit: n=%d err=%v", n, err)
	}
	raw, _ := os.ReadFile(e.auditP)
	if !strings.Contains(string(raw), `"actor":"ops"`) || !strings.Contains(string(raw), `"target":"nginx"`) {
		t.Fatalf("agent audit lacks the actor or target:\n%s", raw)
	}
	if n, err := e.db.AuditVerify(context.Background()); err != nil || n < 4 {
		t.Fatalf("panel audit: n=%d err=%v", n, err)
	}
}

func TestPanelKeepsWorkingWhenTheAgentIsDown(t *testing.T) {
	e := start(t)
	secret := e.addUser(t, "ops", store.RoleOperator)
	c := newClient(t, e.baseURL)
	c.signIn("ops", secret)
	// Point the panel at a socket that does not exist.
	w := web.New(web.Config{
		DB: e.db, Box: e.box, Sessions: session.NewManager(e.db),
		Agent:        agentclient.New(filepath.Join(os.TempDir(), "no-such-agent.sock")),
		AllowedHosts: []string{strings.TrimPrefix(e.baseURL, "http://")},
	})
	e.srv.Config.Handler = w.Handler()
	code, b := c.do("GET", "/api/v1/system", nil)
	if code != 503 || strings.Contains(string(b), "no-such-agent") {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ := c.do("GET", "/api/v1/me", nil); code != 200 {
		t.Fatal("the panel itself must stay usable")
	}
}
