package web

import (
	"strings"
	"testing"
	"time"
)

// Phase 2 of PHP release mode: prepare, run, switch and discard.

func waitJob(t *testing.T, f *fixture, id string) job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if jb, ok := f.s.jobs.get(id); ok && jb.State != "running" {
			return jb
		}
		if time.Now().After(deadline) {
			t.Fatal("the task did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAReleaseCommandIsOneIdForAnAdminWithAFreshCode(t *testing.T) {
	f, admin := artFixture(t)
	path := "/api/v1/sites/shop.example.com/releases/20261201-110000/run"
	op := f.browser()
	op.signIn("ops")
	if w := op.do("POST", path, map[string]any{"command": "migrate"}); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("POST", path, map[string]any{"command": "config-cache"}); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("stale code: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	// Nothing but an id of the list's shape; no arguments, no other field.
	for _, bad := range []map[string]any{
		{"command": "migrate; rm -rf /"}, {"command": "artisan migrate"}, {"command": "--force"}, {"command": ""},
		{"command": "migrate", "args": []string{"--seed"}}, {"command": "migrate", "script": "x.php"},
		{"command": "migrate", "backup_database": map[string]string{"engine": "mariadb", "name": "shop; drop"}},
		{"command": "migrate", "backup_database": map[string]string{"engine": "mongodb", "name": "shop"}},
	} {
		if w := admin.do("POST", path, bad); w.Code != 400 {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	for _, p := range []string{"/api/v1/sites/shop.example.com/releases/../../x/run", "/api/v1/sites/shop.example.com/releases/initial/run", "/api/v1/sites/shop.example.com/releases/2026/run"} {
		if w := admin.do("POST", p, map[string]any{"command": "migrate"}); w.Code == 202 {
			t.Errorf("%s accepted", p)
		}
	}
	f.agent.mu.Lock()
	for _, c := range f.agent.calls {
		if strings.HasPrefix(c, "release.") {
			t.Fatalf("a refused request reached the agent: %s", c)
		}
	}
	f.agent.replies["release.run"] = `{"ok":false,"exit_code":1,"output":"SQLSTATE secret-ish output","backup":"db-mariadb-shop-20261201-110000.sql.gz.jjbk"}`
	f.agent.mu.Unlock()
	w := admin.do("POST", path, map[string]any{"command": "migrate", "backup_database": map[string]string{"engine": "mariadb", "name": "shop"}})
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	jb := waitJob(t, f, jobID(t, body(w)))
	if jb.State != "failed" || !strings.Contains(jb.Error, "exited with code 1") || !strings.Contains(string(jb.Result), "SQLSTATE") {
		t.Fatalf("%+v %s", jb, jb.Result)
	}
	f.agent.mu.Lock()
	last := f.agent.calls[len(f.agent.calls)-1]
	f.agent.mu.Unlock()
	if last != `release.run {"backup_database":{"engine":"mariadb","name":"shop"},"command":"migrate","domain":"shop.example.com","release":"20261201-110000"} by owner/admin` {
		t.Fatalf("%s", last)
	}
	// The audit names the site, release, command, database and exit code; never the output.
	a := auditText(t, f)
	if !strings.Contains(a, "release=20261201-110000 command=migrate database=mariadb:shop exit=1 backup=db-mariadb-shop-20261201-110000.sql.gz.jjbk") || strings.Contains(a, "SQLSTATE") {
		t.Fatalf("%s", a)
	}
}

func TestAWebhookNeverPreparesOrRunsACommand(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	before := len(strings.Split(f.agentCalls(), "\n"))
	// Even a push whose body asks for a command or a prepare.
	push := []byte(`{"ref":"refs/heads/main","command":"migrate","prepare":true,"release":"20261201-110000"}`)
	h := map[string]string{"X-Hub-Signature-256": sign(secret, push), "X-GitHub-Event": "push", "X-GitHub-Delivery": "r1"}
	if w := f.hookPost("example.com", push, h); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	waitFor(t, f, `deploy.auto {"domain":"example.com"} by webhook/operator`)
	calls := strings.Split(f.agentCalls(), "\n")[before:]
	for _, c := range calls {
		if !strings.HasPrefix(c, "deploy.autostatus ") && c != `deploy.auto {"domain":"example.com"} by webhook/operator` {
			t.Fatalf("a webhook reached %s", c)
		}
	}
}

func TestPrepareSwitchAndDiscardRoutes(t *testing.T) {
	f, admin := artFixture(t)
	admin.reauth("owner")
	w := admin.do("POST", "/api/v1/sites/shop.example.com/deploy", map[string]any{"repo": "https://github.com/acme/shop.git", "ref": "deploy/main", "prepare": true})
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	waitJob(t, f, jobID(t, body(w)))
	w = admin.do("POST", "/api/v1/sites/shop.example.com/releases/20261201-110000/switch", nil)
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	waitJob(t, f, jobID(t, body(w)))
	if w := admin.do("DELETE", "/api/v1/sites/shop.example.com/releases/20261201-110000", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	want := []string{
		`deploy.run {"dir":"","domain":"shop.example.com","prepare":true,"ref":"deploy/main","repo":"https://github.com/acme/shop.git"}`,
		`release.switch {"domain":"shop.example.com","release":"20261201-110000"}`,
		`release.discard {"domain":"shop.example.com","release":"20261201-110000"}`,
	}
	joined := strings.Join(f.agent.calls, "\n")
	for _, x := range want {
		if !strings.Contains(joined, x) {
			t.Errorf("missing %s in\n%s", x, joined)
		}
	}
}
