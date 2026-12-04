package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"josjis/internal/panelclient"
)

// fakePanel answers like the real API for the calls the commands make.
type fakePanel struct {
	mu       sync.Mutex
	seen     []string
	auths    []string
	cookies  []string
	reauthed bool
	jobPolls int
	lastBody map[string]any
	srv      *httptest.Server
}

func newPanel(t *testing.T) *fakePanel {
	p := &fakePanel{}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.URL.Path)
		p.auths = append(p.auths, r.Header.Get("Authorization"))
		p.cookies = append(p.cookies, r.Header.Get("Cookie"))
		p.mu.Unlock()
		authed := r.Header.Get("Authorization") == "Bearer jj_testtoken" || strings.Contains(r.Header.Get("Cookie"), "sess=ok")
		switch r.URL.Path {
		case "/api/v1/auth/login":
			reply(w, 200, map[string]any{"mfa_required": true})
		case "/api/v1/auth/totp":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["code"] != "123456" {
				reply(w, 401, map[string]string{"error": "invalid username, password or code"})
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sess", Value: "ok", Path: "/"})
			reply(w, 200, map[string]any{"csrf": "csrf-token", "user": map[string]string{"username": "owner"}})
		case "/api/v1/auth/reauth":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["code"] != "654321" {
				reply(w, 401, map[string]string{"error": "invalid code"})
				return
			}
			p.reauthed = true
			reply(w, 200, map[string]any{"valid_for": 300})
		case "/api/v1/system":
			if !authed {
				reply(w, 401, map[string]string{"error": "not signed in"})
				return
			}
			reply(w, 200, map[string]any{"hostname": "srv1", "uptime_seconds": 7200, "load": []string{"0.1", "0.2", "0.3"}, "mem_total_kb": 2048000, "mem_available_kb": 1024000})
		case "/api/v1/settings":
			reply(w, 200, map[string]any{"version": "9.9.9"})
		case "/api/v1/sites":
			reply(w, 200, map[string]any{"sites": []any{map[string]any{"domain": "a.example.com", "kind": "static", "port": 0}, map[string]any{"domain": "b.example.com", "kind": "php"}}})
		case "/api/v1/components/nginx/install":
			if r.Header.Get("X-CSRF-Token") != "csrf-token" && r.Header.Get("Authorization") == "" {
				reply(w, 403, map[string]string{"error": "missing or wrong CSRF token"})
				return
			}
			if !p.reauthed {
				reply(w, 403, map[string]string{"error": "confirm with your second factor first", "code": "reauth_required"})
				return
			}
			reply(w, 202, map[string]string{"job": "j1"})
		case "/api/v1/jobs/j1":
			p.jobPolls++
			if p.jobPolls < 2 {
				reply(w, 200, map[string]any{"state": "running"})
				return
			}
			reply(w, 200, map[string]any{"state": "ok", "result": map[string]string{"id": "nginx", "result": "installed"}})
		case "/api/v1/replication":
			if !authed {
				reply(w, 401, map[string]string{"error": "not signed in"})
				return
			}
			if r.Method == "GET" {
				reply(w, 200, map[string]any{"role": "primary", "version": "17", "running": true, "replicas": []any{map[string]any{"address": "10.0.0.3", "state": "streaming", "lag_bytes": 0}}})
				return
			}
			reply(w, 202, map[string]string{"job": "j1"})
		case "/api/v1/replication/promote", "/api/v1/replication/disable":
			reply(w, 200, map[string]string{"result": "ok"})
		case "/api/v1/replication/failover":
			if r.Method == "GET" {
				reply(w, 200, map[string]any{"configured": true, "plan": map[string]any{"enabled": true, "primary": "local", "replica": "db2", "primary_addr": "10.0.0.2"},
					"evidence":   map[string]any{"replica_probe": map[string]any{"from": "the replica's server", "answered": false, "reason": "timeout"}},
					"assessment": map[string]any{"verdict": "down", "summary": "The primary does not answer.", "can_promote": true, "blockers": []any{}, "notes": []any{"Make sure it is off."}}})
				return
			}
			reply(w, 200, map[string]any{"plan": map[string]any{"primary": "local"}})
		case "/api/v1/replication/failover/promote":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["confirm_primary_off"] != true {
				reply(w, 400, map[string]string{"error": "confirm"})
				return
			}
			reply(w, 200, map[string]string{"result": "promoted"})
		case "/api/v1/replication/mariadb":
			if r.Method == "GET" {
				reply(w, 200, map[string]any{"engine": "mariadb", "role": "replica", "version": "10.11.6-MariaDB", "running": true, "read_only": true, "primary": "10.0.0.2", "io_running": "Yes", "sql_running": "Yes", "seconds_behind": 0, "gtid_io_pos": "0-1-9", "gtid_slave_pos": "0-1-9", "all_applied": true})
				return
			}
			reply(w, 202, map[string]string{"job": "j1"})
		case "/api/v1/replication/mariadb/abandon":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			p.lastBody = b
			reply(w, 200, map[string]string{"result": "abandoned"})
		case "/api/v1/replication/mariadb/disable":
			reply(w, 200, map[string]string{"result": "disabled"})
		case "/api/v1/replication/mariadb/failover":
			reply(w, 200, map[string]any{"configured": true, "pair": map[string]any{"primary": "local", "replica": "db2", "primary_addr": "10.0.0.2"},
				"assessment": map[string]any{"verdict": "down", "plan": "down", "lag_known": false, "summary": "The primary does not answer.", "can_promote": true, "blockers": []any{}, "notes": []any{}}})
		case "/api/v1/replication/mariadb/promote":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			p.lastBody = b
			reply(w, 200, map[string]string{"result": "promoted"})
		case "/api/v1/sites/blog.example.com/sync":
			if r.Method == "GET" {
				reply(w, 200, map[string]any{"plan": map[string]any{"enabled": true, "target": "db2", "every_hours": 6, "uploads": false},
					"last": map[string]any{"at": 1780000000, "ok": true, "release": "20260101-000000", "files": 3, "verified": true},
					"copy": map[string]any{"current": "20260101-000000", "releases": []any{map[string]any{"id": "20260101-000000", "count": 3, "bytes": 42, "live": "releases/initial"}}}})
				return
			}
			reply(w, 200, map[string]any{"plan": map[string]any{"target": "db2"}})
		case "/api/v1/sites/blog.example.com/sync/run":
			reply(w, 202, map[string]string{"job": "j1"})
		case "/api/v1/sites/blog.example.com/sync/copy":
			reply(w, 200, map[string]string{"result": "deleted"})
		case "/api/v1/redirect":
			http.Redirect(w, r, "http://evil.example/steal", http.StatusFound)
		case "/api/v1/boom":
			reply(w, 500, map[string]string{"error": "internal error"})
		default:
			reply(w, 404, map[string]string{"error": "not found"})
		}
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

type run struct {
	out, err bytes.Buffer
	env      Env
}

func newRun(t *testing.T, panel *fakePanel, env map[string]string, stdin string, interactive bool) *run {
	t.Helper()
	if os.Getenv("JOSJIS_CONFIG_DIR") == "" {
		t.Setenv("JOSJIS_CONFIG_DIR", t.TempDir())
	}
	r := &run{}
	if env == nil {
		env = map[string]string{}
	}
	if panel != nil {
		env["JOSJIS_URL"] = panel.srv.URL
	}
	r.env = Env{
		Stdin: strings.NewReader(stdin), Stdout: &r.out, Stderr: &r.err, Interactive: interactive,
		Getenv:     func(k string) string { return env[k] },
		ReadSecret: func(string) (string, error) { return "correct horse battery 42", nil },
	}
	return r
}

func (r *run) do(args ...string) error { return Run(context.Background(), r.env, args) }

func TestTokenModeReadsStatusAndListsWithoutACookie(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("status"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"srv1", "2h0m0s", "1000 MB used of 2000 MB", "v9.9.9"} {
		if !strings.Contains(r.out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, r.out.String())
		}
	}
	r.out.Reset()
	if err := r.do("sites"); err != nil || !strings.Contains(r.out.String(), "a.example.com") || !strings.Contains(r.out.String(), "DOMAIN") {
		t.Fatalf("%v\n%s", err, r.out.String())
	}
	for i, a := range p.auths {
		if a != "Bearer jj_testtoken" || p.cookies[i] != "" {
			t.Errorf("request %d: auth %q cookie %q", i, a, p.cookies[i])
		}
	}
	r.out.Reset()
	if err := r.do("sites", "--json"); err != nil || !strings.Contains(r.out.String(), `"domain": "a.example.com"`) {
		t.Fatalf("json output: %v %s", err, r.out.String())
	}
}

func TestLoginKeepsAPrivateSessionAndLaterCommandsUseIt(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, nil, "123456\n", true)
	if err := r.do("login"); err != nil {
		t.Fatal(err)
	}
	path, _ := panelclient.SessionPath()
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("session file: %v %v", err, fi)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "correct horse") || strings.Contains(string(b), "123456") {
		t.Fatal("a password or code was stored")
	}
	r.out.Reset()
	if err := r.do("sites"); err != nil {
		t.Fatal(err)
	}
	last := len(p.cookies) - 1
	if !strings.Contains(p.cookies[last], "sess=ok") {
		t.Fatalf("the saved session was not used: %q", p.cookies[last])
	}
	// A session file others can read is not trusted.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := r.do("sites"); err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("a group-readable session was used: %v", err)
	}
	// Logging out removes it.
	_ = os.Chmod(path, 0o600)
	if err := r.do("logout"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("logout left the file")
	}
	// A wrong code fails and saves nothing.
	r2 := newRun(t, p, nil, "000000\n", true)
	if err := r2.do("login"); err == nil {
		t.Fatal("a wrong code signed in")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("a failed login saved a session")
	}
}

func TestLoginNeedsATerminal(t *testing.T) {
	r := newRun(t, newPanel(t), nil, "123456\n", false)
	if err := r.do("login"); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("%v", err)
	}
}

func TestACodeIsAskedForAndTheCallRepeatedWhenThePanelWantsOne(t *testing.T) {
	p := newPanel(t)
	login := newRun(t, p, nil, "123456\n", true)
	if err := login.do("login"); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, p, nil, "654321\n", true)
	if err := r.do("components", "install", "nginx"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.out.String(), "Done.") || !p.reauthed {
		t.Fatalf("%s reauthed=%v", r.out.String(), p.reauthed)
	}
	if !strings.Contains(r.err.String(), "Authenticator code") {
		t.Fatal("the person was not asked for the code")
	}
	// Without a terminal the command fails clearly instead of hanging.
	p2 := newPanel(t)
	l2 := newRun(t, p2, nil, "123456\n", true)
	_ = l2.do("login")
	r2 := newRun(t, p2, nil, "", false)
	if err := r2.do("components", "install", "nginx"); err == nil || !strings.Contains(err.Error(), "no terminal") {
		t.Fatalf("%v", err)
	}
}

func TestATokenNeverTriesToConfirmACode(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "654321\n", true)
	err := r.do("components", "install", "nginx")
	if err == nil {
		t.Fatal("a token ran an action that needs a code")
	}
	if strings.Contains(r.err.String(), "Authenticator code") || p.reauthed {
		t.Fatal("a token session asked for a code")
	}
}

func TestApiCommandChecksItsArguments(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, `{"a":1}`, false)
	for _, bad := range [][]string{
		{"api"}, {"api", "GET"}, {"api", "PATCH", "/api/v1/sites"}, {"api", "GET", "/etc/passwd"}, {"api", "GET", "/api/v1/../x"}, {"api", "GET", "/api/v1/sites x"},
		{"api", "POST", "/api/v1/sites", "{not json"}, {"api", "GET", "http://evil.example/api/v1/x"},
	} {
		if err := r.do(bad...); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	before := len(p.seen)
	if err := r.do("api", "GET", "/api/v1/sites"); err != nil || len(p.seen) != before+1 {
		t.Fatalf("%v", err)
	}
}

func TestErrorsFromThePanelAreReadable(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("api", "GET", "/api/v1/boom"); err == nil || err.Error() != "internal error" {
		t.Fatalf("%v", err)
	}
	if err := r.do("api", "GET", "/api/v1/missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("%v", err)
	}
	// A redirect is reported, never followed (it could carry the token elsewhere).
	err := r.do("api", "GET", "/api/v1/redirect")
	if err == nil {
		t.Fatal("a redirect was treated as success")
	}
	// No credentials at all.
	none := newRun(t, p, nil, "", false)
	if err := none.do("sites"); err == nil || !strings.Contains(err.Error(), "login") {
		t.Fatalf("%v", err)
	}
}

func TestPanelAddressRules(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8888", "http://localhost:8888", "http://10.0.0.5:8888", "http://192.168.1.2", "https://panel.example.com", "http://[::1]:8888"} {
		if _, err := panelclient.ValidateBase(ok, false); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://panel.example.com", "http://8.8.8.8:8888", "ftp://x", "http://user:pw@127.0.0.1", "http://127.0.0.1:8888/path", "127.0.0.1:8888", "", "http://127.0.0.1:8888?x=1", "https://"} {
		if _, err := panelclient.ValidateBase(bad, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := panelclient.ValidateBase("http://panel.example.com", true); err != nil {
		t.Errorf("--insecure should allow it: %v", err)
	}
}

func TestUsageAndUnknownCommands(t *testing.T) {
	r := newRun(t, nil, nil, "", false)
	if err := r.do(); err == nil || !strings.Contains(r.err.String(), "josjis login") {
		t.Fatalf("%v", err)
	}
	for name := range Names {
		if !strings.Contains(Usage, "josjis "+name) {
			t.Errorf("%s is not in the help text", name)
		}
	}
	if err := r.do("services"); err == nil {
		t.Error("services without a name")
	}
}

func TestReplicationCommandsGuardWhatCannotBeUndone(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("replication"); err != nil || !strings.Contains(r.out.String(), "primary") || !strings.Contains(r.out.String(), "10.0.0.3  streaming") {
		t.Fatalf("status: %v\n%s", err, r.out.String())
	}
	before := len(p.seen)
	for _, args := range [][]string{{"replication", "promote"}, {"replication", "disable"}, {"replication", "setup"}, {"replication", "setup", "--replica", "db2"}, {"replication", "bogus"}} {
		if err := r.do(args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if len(p.seen) != before {
		t.Fatalf("a refused command still reached the panel: %v", p.seen[before:])
	}
	if err := r.do("replication", "promote", "--yes"); err != nil {
		t.Fatal(err)
	}
	if err := r.do("replication", "setup", "--replica", "db2", "--primary-addr", "10.0.0.2", "--replica-addr", "10.0.0.3"); err != nil {
		t.Fatal(err)
	}
}

func TestFailoverCommandNeverPromotesWithoutTheExplicitConfirmation(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("replication", "failover"); err != nil || !strings.Contains(r.out.String(), "Verdict   down") || !strings.Contains(r.out.String(), "Can promote now: true") || !strings.Contains(r.out.String(), "Note      Make sure it is off.") {
		t.Fatalf("%v\n%s", err, r.out.String())
	}
	before := len(p.seen)
	for _, args := range [][]string{{"replication", "failover", "promote"}, {"replication", "failover", "promote", "--yes"}, {"replication", "failover", "set"}, {"replication", "failover", "set", "--replica", "db2"}, {"replication", "failover", "bogus"}} {
		if err := r.do(args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if len(p.seen) != before {
		t.Fatalf("a refused command reached the panel: %v", p.seen[before:])
	}
	if err := r.do("replication", "failover", "promote", "--confirm-primary-off"); err != nil {
		t.Fatal(err)
	}
	if err := r.do("replication", "failover", "set", "--replica", "db2", "--primary-addr", "10.0.0.2", "--off"); err != nil {
		t.Fatal(err)
	}
}

func TestMariaDBReplicationCommands(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("replication", "mariadb"); err != nil || !strings.Contains(r.out.String(), "Threads   I/O Yes, SQL Yes") || !strings.Contains(r.out.String(), "received 0-1-9, applied 0-1-9") {
		t.Fatalf("%v\n%s", err, r.out.String())
	}
	if err := r.do("replication", "mariadb", "failover"); err != nil || !strings.Contains(r.out.String(), "Plan      down (lag known: false)") {
		t.Fatalf("%v\n%s", err, r.out.String())
	}
	before := len(p.seen)
	for _, args := range [][]string{{"replication", "mariadb", "disable"}, {"replication", "mariadb", "setup"}, {"replication", "mariadb", "setup", "--replica", "db2"}, {"replication", "mariadb", "bogus"}, {"replication", "mariadb", "promote", "--accept-lag", "db2"}} {
		if err := r.do(args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if len(p.seen) != before {
		t.Fatalf("a refused command reached the panel: %v", p.seen[before:])
	}
	if err := r.do("replication", "mariadb", "promote", "--confirm-primary-off", "--accept-lag", "db2"); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	b := p.lastBody
	p.mu.Unlock()
	if b["confirm_primary_off"] != true || b["confirm_unknown_lag"] != "db2" {
		t.Fatalf("%v", b)
	}
	if err := r.do("replication", "mariadb", "setup", "--replica", "db2", "--primary-addr", "10.0.0.2", "--replica-addr", "10.0.0.3"); err != nil {
		t.Fatal(err)
	}
	if err := r.do("replication", "mariadb", "disable", "--yes"); err != nil {
		t.Fatal(err)
	}
	// abandon needs --yes and the typed host name, and says what it does when it does not get them.
	before = len(p.seen)
	for _, args := range [][]string{{"replication", "mariadb", "abandon"}, {"replication", "mariadb", "abandon", "--yes"}, {"replication", "mariadb", "abandon", "--confirm", "sg-vps-01"}} {
		if err := r.do(args...); err == nil || !strings.Contains(err.Error(), "standalone") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if len(p.seen) != before {
		t.Fatalf("a refused abandon reached the panel: %v", p.seen[before:])
	}
	if err := r.do("replication", "mariadb", "abandon", "--yes", "--confirm", "sg-vps-01"); err != nil || !strings.Contains(r.out.String(), "abandoned") {
		t.Fatalf("%v\n%s", err, r.out.String())
	}
	p.mu.Lock()
	b = p.lastBody
	p.mu.Unlock()
	if len(b) != 1 || b["confirm"] != "sg-vps-01" {
		t.Fatalf("%v", b)
	}
}

func TestSyncCommands(t *testing.T) {
	p := newPanel(t)
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("sync", "blog.example.com"); err != nil || !strings.Contains(r.out.String(), "Target    db2  every 6 h") || !strings.Contains(r.out.String(), "20260101-000000  3 files  42 bytes  served releases/initial") {
		t.Fatalf("%v\n%s", err, r.out.String())
	}
	before := len(p.seen)
	for _, args := range [][]string{{"sync"}, {"sync", "set", "blog.example.com"}, {"sync", "drop", "blog.example.com"}, {"sync", "bogus", "blog.example.com"}, {"sync", "run"}, {"sync", "a", "b", "c"}} {
		if err := r.do(args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	if len(p.seen) != before {
		t.Fatalf("a refused command reached the panel: %v", p.seen[before:])
	}
	for _, args := range [][]string{{"sync", "set", "blog.example.com", "--to", "db2", "--every", "6", "--uploads"}, {"sync", "run", "blog.example.com"}, {"sync", "drop", "blog.example.com", "--yes"}} {
		if err := r.do(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestDefaultPanelURLReadsThePortOfThisMachine(t *testing.T) {
	old := panelEnvFile
	defer func() { panelEnvFile = old }()
	dir := t.TempDir()
	panelEnvFile = filepath.Join(dir, "none")
	if got := DefaultPanelURL(); got != DefaultURL {
		t.Fatalf("no file: %s", got)
	}
	for text, want := range map[string]string{
		"JOSJIS_LISTEN=127.0.0.1:23456\n": "http://127.0.0.1:23456",
		"JOSJIS_LISTEN=0.0.0.0:23456\n":   DefaultURL, // only loopback is ever written
		"JOSJIS_LISTEN=127.0.0.1:80\n":    DefaultURL,
		"garbage":                         DefaultURL,
		"JOSJIS_LISTEN=0.0.0.0:23456\nJOSJIS_EXTRA=--allow-public --tls-cert /a --tls-key /b --public-origin https://p.example.com:23456 --allow-host p.example.com:23456\n": "https://p.example.com:23456",
		"JOSJIS_LISTEN=127.0.0.1:23456\nJOSJIS_EXTRA=\n": "http://127.0.0.1:23456",
	} {
		panelEnvFile = filepath.Join(dir, "panel.env")
		if err := os.WriteFile(panelEnvFile, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := DefaultPanelURL(); got != want {
			t.Errorf("%q: got %s want %s", text, got, want)
		}
	}
}

// Every client command that Run dispatches must be in Names, or the main program prints the usage and exits
// before Run is reached (`josjis releases` was missing once).
func TestEveryClientCommandIsKnownToTheMainProgram(t *testing.T) {
	for _, c := range []string{"login", "logout", "status", "sites", "services", "components", "servers", "replication", "sync",
		"databases", "backups", "firewall", "hardening", "update", "audit", "users", "api", "mcp", "export", "apply",
		"artifacts", "previews", "releases"} {
		if !Names[c] {
			t.Errorf("%q is a client command but not in Names", c)
		}
	}
}
