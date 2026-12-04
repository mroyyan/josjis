package web

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func jobID(t *testing.T, raw string) string {
	t.Helper()
	var out struct{ Job string }
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Job == "" {
		t.Fatalf("no job in %q", raw)
	}
	return out.Job
}

func (f *fixture) agentCalls() string {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	return strings.Join(f.agent.calls, "\n")
}

func TestInstallNeedsAdminAndFreshSecondFactor(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")

	if w := op.do("POST", "/api/v1/components/nginx/install", ""); w.Code != 403 {
		t.Fatalf("operator install: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/components/nginx/install", "")
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("install without reauth: %d %s", w.Code, body(w))
	}
	if strings.Contains(f.agentCalls(), "component.install") {
		t.Fatal("the agent was called without a second factor")
	}

	// A wrong code does not unlock anything and is audited.
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": "000000"}); w.Code != 401 {
		t.Fatalf("wrong reauth code: %d", w.Code)
	}
	f.now2()
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 200 {
		t.Fatalf("reauth: %d %s", w.Code, body(w))
	}
	// The same code cannot be replayed to reauthenticate again.
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 401 {
		t.Fatalf("replayed reauth code: %d", w.Code)
	}

	w = admin.do("POST", "/api/v1/components/nginx/install", "")
	if w.Code != 202 {
		t.Fatalf("install: %d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	deadline := time.Now().Add(3 * time.Second)
	for {
		jw := admin.do("GET", "/api/v1/jobs/"+id, nil)
		if strings.Contains(body(jw), `"state":"ok"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not finish: %s", body(jw))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(f.agentCalls(), `component.install {"id":"nginx"} by owner/admin`) {
		t.Fatalf("agent calls: %s", f.agentCalls())
	}
}

func TestReauthExpires(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	f.now2()
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 200 {
		t.Fatalf("reauth: %d", w.Code)
	}
	*f.now = f.now.Add(6 * time.Minute)
	w := admin.do("POST", "/api/v1/components/caddy/install", "")
	if w.Code != 403 {
		t.Fatalf("expired reauth should be refused: %d %s", w.Code, body(w))
	}
}

func TestUnknownComponentsAreRefused(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	f.now2()
	admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)})
	for _, id := range []string{"bash", "nginx%3Breboot", "..%2f..%2fetc", "%24%28id%29", "openssh-server"} {
		if w := admin.do("POST", "/api/v1/components/"+id+"/install", ""); w.Code != 404 {
			t.Errorf("%s: %d", id, w.Code)
		}
	}
	if strings.Contains(f.agentCalls(), "component.") {
		t.Fatalf("unknown ids reached the agent: %s", f.agentCalls())
	}
}

func TestOnlyOnePackageTaskAtATime(t *testing.T) {
	f := setup(t, false)
	j := newJobs()
	first, ok := j.begin("component.install", "nginx", time.Now())
	if !ok {
		t.Fatal("first job refused")
	}
	if _, ok := j.begin("component.install", "caddy", time.Now()); ok {
		t.Fatal("second job accepted while one is running")
	}
	j.finish(first.ID, time.Now(), "")
	if _, ok := j.begin("component.remove", "caddy", time.Now()); !ok {
		t.Fatal("job refused after the first finished")
	}
	_ = f
}

func TestJobsAreBounded(t *testing.T) {
	j := newJobs()
	for i := 0; i < 500; i++ {
		jb, ok := j.begin("component.install", "nginx", time.Unix(int64(i), 0))
		if !ok {
			t.Fatal("refused")
		}
		j.finish(jb.ID, time.Unix(int64(i), 0), "")
	}
	if len(j.byID) > maxJobs+1 {
		t.Fatalf("%d jobs kept", len(j.byID))
	}
}

func TestComponentListIsForAnySignedInUser(t *testing.T) {
	f := setup(t, false)
	v := f.browser()
	v.signIn("reader")
	if w := v.do("GET", "/api/v1/components", nil); w.Code != 200 {
		t.Fatalf("viewer list: %d %s", w.Code, body(w))
	}
	if w := f.browser().do("GET", "/api/v1/components", nil); w.Code != 401 {
		t.Fatalf("anonymous list: %d", w.Code)
	}
	if w := v.do("GET", "/api/v1/jobs/abc", nil); w.Code != 403 {
		t.Fatalf("viewer jobs: %d", w.Code)
	}
}

func TestSitesNeedAdminAndForwardOnlyTypedFields(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")

	if w := op.do("GET", "/api/v1/sites", nil); w.Code != 200 {
		t.Fatalf("operator list: %d", w.Code)
	}
	if w := op.do("POST", "/api/v1/sites", map[string]any{"domain": "example.com", "kind": "static"}); w.Code != 403 {
		t.Fatalf("operator add: %d", w.Code)
	}
	if w := op.do("DELETE", "/api/v1/sites/example.com", nil); w.Code != 403 {
		t.Fatalf("operator remove: %d", w.Code)
	}
	// Unknown fields never reach the agent.
	if w := admin.do("POST", "/api/v1/sites", `{"domain":"example.com","kind":"static","root":"/etc"}`); w.Code != 400 {
		t.Fatalf("extra field: %d", w.Code)
	}
	if strings.Contains(f.agentCalls(), "site.add") {
		t.Fatal("a malformed request reached the agent")
	}
	if w := admin.do("POST", "/api/v1/sites", map[string]any{"domain": "example.com", "kind": "static"}); w.Code != 200 {
		t.Fatalf("admin add: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `site.add {"domain":"example.com","kind":"static","port":0,"runtime":"","entry":""} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

// A site's removal passes delete_files to the agent only when it is a true
// boolean; without a body the call is the one it always was.
func TestSiteRemoveForwardsDeleteFilesOnlyAsABoolean(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	if w := op.do("DELETE", "/api/v1/sites/example.com", `{"delete_files":true}`); w.Code != 403 {
		t.Fatalf("operator remove: %d", w.Code)
	}
	for _, bad := range []string{`{"delete_files":"true"}`, `{"delete_files":1}`, `{"delete_files":true,"path":"/etc"}`, `{"delete_files":true}{}`, `[true]`, `not json`} {
		if w := admin.do("DELETE", "/api/v1/sites/example.com", bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if strings.Contains(f.agentCalls(), "site.remove") {
		t.Fatalf("a malformed request reached the agent: %s", f.agentCalls())
	}
	for _, c := range []struct {
		body any
		want string
	}{
		{nil, `site.remove {"domain":"example.com"} by owner/admin`},
		{`{}`, `site.remove {"domain":"example.com"} by owner/admin`},
		{`{"delete_files":false}`, `site.remove {"domain":"example.com"} by owner/admin`},
		{`{"delete_files":true}`, `site.remove {"delete_files":true,"domain":"example.com"} by owner/admin`},
	} {
		f.agent.mu.Lock()
		f.agent.calls = nil
		f.agent.mu.Unlock()
		if w := admin.do("DELETE", "/api/v1/sites/example.com", c.body); w.Code != 200 {
			t.Fatalf("%v: %d %s", c.body, w.Code, body(w))
		}
		if got := f.agentCalls(); !strings.Contains(got, c.want) {
			t.Errorf("%v: calls %s", c.body, got)
		}
	}
}

// A removal that deletes files may wait six minutes for the agent: the
// server's 60 s write timeout must not cut the answer (found on a real
// server with a planned promote, which waits up to 60 s too).
func TestSiteRemoveWithFilesKeepsTheConnectionOpenForTheWholeWait(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	f.longestDeadline()
	if w := admin.do("DELETE", "/api/v1/sites/example.com", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if d := f.longestDeadline(); d > 40*time.Second {
		t.Fatalf("a quick removal asked for a deadline of %s", d)
	}
	if w := admin.do("DELETE", "/api/v1/sites/example.com", `{"delete_files":true}`); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if d := f.longestDeadline(); d < 6*time.Minute {
		t.Fatalf("the write deadline is %s: the connection would be cut at the server's 60 s", d)
	}
}

func TestDatabasesNeedRolesAndNoSecretIsCached(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	if w := viewer.do("GET", "/api/v1/databases", nil); w.Code != 403 {
		t.Fatalf("viewer list: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/databases", nil); w.Code != 200 {
		t.Fatalf("operator list: %d", w.Code)
	}
	if w := op.do("POST", "/api/v1/databases", map[string]string{"engine": "postgresql", "name": "shop"}); w.Code != 403 {
		t.Fatalf("operator create: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/databases", map[string]string{"engine": "postgresql", "name": "shop"})
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("admin create: %d %v", w.Code, w.Header())
	}
	if w := admin.do("POST", "/api/v1/databases", `{"engine":"postgresql","name":"shop","x":1}`); w.Code != 400 {
		t.Fatalf("extra field: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/databases/postgresql/shop/drop", map[string]string{"confirm": "shop"}); w.Code != 200 {
		t.Fatalf("drop: %d", w.Code)
	}
	if !strings.Contains(f.agentCalls(), `db.drop {"confirm":"shop","engine":"postgresql","name":"shop"}`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

func TestEnvValuesAreSealedNeverListedAndRevealIsGated(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	put := func(b *browser, site, name, val string) *httptest.ResponseRecorder {
		return b.do("PUT", "/api/v1/sites/"+site+"/env/"+name, map[string]string{"value": val})
	}
	if w := put(op, "example.com", "API_KEY", "x"); w.Code != 403 {
		t.Fatalf("operator set: %d", w.Code)
	}
	w := put(admin, "example.com", "API_KEY", "sk_live_topsecret")
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("set without reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	if w := put(admin, "example.com", "API_KEY", "sk_live_topsecret"); w.Code != 200 {
		t.Fatalf("set: %d %s", w.Code, body(w))
	}
	// The agent received the plain value to write the file; nothing else logs it.
	if !strings.Contains(f.agentCalls(), `env.apply {"domain":"example.com","vars":{"API_KEY":"sk_live_topsecret"}}`) {
		t.Fatalf("agent calls: %s", f.agentCalls())
	}
	rows, _ := f.db.EnvVars(t.Context(), "example.com")
	if len(rows) != 1 || strings.Contains(string(rows[0].Sealed), "topsecret") {
		t.Fatal("the value is stored in the clear")
	}
	// The sealed value is bound to its site and name.
	if _, err := f.box.Open(rows[0].Sealed, envContext("other.example.com", "API_KEY")); err == nil {
		t.Fatal("a sealed value opened under another site")
	}
	if _, err := f.box.Open(rows[0].Sealed, envContext("example.com", "OTHER")); err == nil {
		t.Fatal("a sealed value opened under another name")
	}
	list := admin.do("GET", "/api/v1/sites/example.com/env", nil)
	if list.Code != 200 || strings.Contains(body(list), "topsecret") || !strings.Contains(body(list), "API_KEY") {
		t.Fatalf("list: %d %s", list.Code, body(list))
	}
	// Reveal needs a fresh second factor and leaves a record.
	*f.now = f.now.Add(6 * time.Minute)
	if w := admin.do("POST", "/api/v1/sites/example.com/env/API_KEY/reveal", ""); w.Code != 403 {
		t.Fatalf("reveal with stale reauth: %d", w.Code)
	}
	admin.reauth("owner")
	w = admin.do("POST", "/api/v1/sites/example.com/env/API_KEY/reveal", "")
	if w.Code != 200 || !strings.Contains(body(w), "sk_live_topsecret") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("reveal: %d %v", w.Code, w.Header())
	}
	entries, _ := f.db.AuditList(t.Context(), 100)
	var revealed, leaked bool
	for _, e := range entries {
		if e.Action == "env.reveal" && e.Target == "example.com/API_KEY" {
			revealed = true
		}
		if strings.Contains(e.Target+e.Detail, "topsecret") {
			leaked = true
		}
	}
	if !revealed || leaked {
		t.Fatalf("revealed=%v leaked=%v", revealed, leaked)
	}
	if w := admin.do("DELETE", "/api/v1/sites/example.com/env/API_KEY", nil); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, body(w))
	}
	if w := admin.do("DELETE", "/api/v1/sites/example.com/env/API_KEY", nil); w.Code != 404 {
		t.Fatalf("delete twice: %d", w.Code)
	}
}

func TestEnvInputIsValidated(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	for _, c := range [][3]string{
		{"example.com", "lower", "x"}, {"example.com", "A-B", "x"}, {"../etc", "A", "x"}, {"bad%20domain", "A", "x"},
		{"example.com", "A", "line1\nline2"}, {"example.com", "A", strings.Repeat("x", 9000)},
	} {
		w := admin.do("PUT", "/api/v1/sites/"+c[0]+"/env/"+c[1], map[string]string{"value": c[2]})
		if w.Code < 300 {
			t.Errorf("%v accepted: %d", c[:2], w.Code)
		}
	}
	if strings.Contains(f.agentCalls(), "env.apply") {
		t.Fatal("invalid input reached the agent")
	}
}

func TestDeployRoutesNeedRolesReauthAndValidInput(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	good := map[string]string{"repo": "https://github.com/acme/site.git", "ref": "main"}
	if w := op.do("GET", "/api/v1/sites/example.com/deployments", nil); w.Code != 200 {
		t.Fatalf("operator list: %d", w.Code)
	}
	for _, p := range [][2]string{{"POST", "/api/v1/sites/example.com/deploy"}, {"POST", "/api/v1/sites/example.com/deploy-key"}, {"POST", "/api/v1/sites/example.com/rollback"}} {
		if w := op.do(p[0], p[1], good); w.Code != 403 {
			t.Errorf("operator %s: %d", p[1], w.Code)
		}
	}
	w := admin.do("POST", "/api/v1/sites/example.com/deploy", good)
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("deploy without reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	for _, bad := range []map[string]string{
		{"repo": "file:///etc", "ref": "main"}, {"repo": "ext::sh -c id", "ref": "main"},
		{"repo": "https://github.com/a/b", "ref": "--upload-pack=id"}, {"repo": "https://github.com/a/b", "ref": "main", "dir": "../x"},
	} {
		if w := admin.do("POST", "/api/v1/sites/example.com/deploy", bad); w.Code != 400 {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	if strings.Contains(f.agentCalls(), "deploy.run") {
		t.Fatal("invalid input reached the agent")
	}
	w = admin.do("POST", "/api/v1/sites/example.com/deploy", good)
	if w.Code != 202 {
		t.Fatalf("deploy: %d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
		if time.Now().After(deadline) {
			t.Fatal("deploy job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(f.agentCalls(), `deploy.run {"dir":"","domain":"example.com","ref":"main","repo":"https://github.com/acme/site.git"} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
	if w := admin.do("POST", "/api/v1/sites/example.com/rollback", map[string]string{"release": "initial"}); w.Code != 200 {
		t.Fatalf("rollback: %d %s", w.Code, body(w))
	}
}

func TestSettingsReportTheVersionToSignedInUsersOnly(t *testing.T) {
	f := setup(t, false)
	f.s.cfg.Version = "9.8.7"
	if w := f.browser().do("GET", "/api/v1/settings", nil); w.Code != 401 || strings.Contains(body(w), "9.8.7") {
		t.Fatalf("anonymous settings: %d %s", w.Code, body(w))
	}
	b := f.browser()
	b.signIn("reader")
	w := b.do("GET", "/api/v1/settings", nil)
	if w.Code != 200 || !strings.Contains(body(w), `"version":"9.8.7"`) {
		t.Fatalf("settings: %d %s", w.Code, body(w))
	}
	// The sign-in page does not announce the version to strangers.
	if p := f.browser().do("GET", "/login", nil); strings.Contains(body(p), "9.8.7") || strings.Contains(body(p), `id="ver"`) {
		t.Fatal("the login page shows the version")
	}
}

func TestTuningRoutes(t *testing.T) {
	f := setup(t, false)
	viewer, admin := f.browser(), f.browser()
	viewer.signIn("reader")
	admin.signIn("owner")
	if w := viewer.do("GET", "/api/v1/tuning", nil); w.Code != 200 {
		t.Fatalf("viewer plan: %d", w.Code)
	}
	if w := viewer.do("POST", "/api/v1/tuning/mariadb/apply", ""); w.Code != 403 {
		t.Fatalf("viewer apply: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/tuning/mariadb/apply", ""); w.Code != 200 {
		t.Fatalf("admin apply: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `tune.apply {"component":"mariadb"} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
	if w := f.browser().do("GET", "/api/v1/tuning", nil); w.Code != 401 {
		t.Fatalf("anonymous: %d", w.Code)
	}
}

const wpBody = `{"title":"My Blog","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`

func TestWordPressRouteIsAdminOnlyAndGated(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	if w := op.do("POST", "/api/v1/sites/blog.example.com/wordpress", wpBody); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/sites/blog.example.com/wordpress", wpBody)
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/sites/bad%20domain/wordpress", wpBody); w.Code != 404 {
		t.Fatalf("bad domain: %d", w.Code)
	}
	w = admin.do("POST", "/api/v1/sites/blog.example.com/wordpress", wpBody)
	if w.Code != 202 {
		t.Fatalf("start: %d %s", w.Code, body(w))
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+jobID(t, body(w)), nil)), `"state":"ok"`) {
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(f.agentCalls(), `"domain":"blog.example.com"`) || !strings.Contains(f.agentCalls(), `"admin_user":"webmaster"`) || !strings.Contains(f.agentCalls(), "wordpress.install") {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

func TestAppRoutesAndRoles(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	if w := viewer.do("GET", "/api/v1/sites/api.example.com/app", nil); w.Code != 403 {
		t.Fatalf("viewer status: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/sites/api.example.com/app", nil); w.Code != 200 {
		t.Fatalf("operator status: %d", w.Code)
	}
	if w := op.do("POST", "/api/v1/sites/api.example.com/app/restart", ""); w.Code != 200 {
		t.Fatalf("operator restart: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/sites/api.example.com/app/logs", nil); w.Code != 403 {
		t.Fatalf("operator logs: %d", w.Code)
	}
	w := admin.do("GET", "/api/v1/sites/api.example.com/app/logs", nil)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("admin logs: %d %v", w.Code, w.Header())
	}
	if w := admin.do("GET", "/api/v1/sites/bad%20domain/app", nil); w.Code != 404 {
		t.Fatalf("bad domain: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites", map[string]any{"domain": "api.example.com", "kind": "app", "port": 3000, "runtime": "go", "entry": ""}); w.Code != 200 {
		t.Fatalf("add app: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `"kind":"app"`) || !strings.Contains(f.agentCalls(), `"runtime":"go"`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

func TestBackupRoutesRolesAndSecrets(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	if w := viewer.do("GET", "/api/v1/backups", nil); w.Code != 403 {
		t.Fatalf("viewer list: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/backups", nil); w.Code != 200 {
		t.Fatalf("operator list: %d", w.Code)
	}
	// An operator may start a backup without a second factor.
	w := op.do("POST", "/api/v1/backups", map[string]string{"scope": "sites"})
	if w.Code != 202 {
		t.Fatalf("operator backup: %d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if w := op.do("DELETE", "/api/v1/backups/sites-20261201-030000.tar.gz.jjbk", nil); w.Code != 403 {
		t.Fatalf("operator delete: %d", w.Code)
	}
	if w := op.do("POST", "/api/v1/backups/key", ""); w.Code != 403 {
		t.Fatalf("operator key: %d", w.Code)
	}
	kw := admin.do("POST", "/api/v1/backups/key", "")
	if kw.Code != 200 || kw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("admin key: %d %v", kw.Code, kw.Header())
	}
	entries, _ := f.db.AuditList(t.Context(), 100)
	revealed := false
	for _, e := range entries {
		if e.Action == "backup.key.reveal" {
			revealed = true
		}
	}
	if !revealed {
		t.Fatal("showing the key was not audited")
	}
}

func TestFirewallRoutesAreAdminOnlyForChanges(t *testing.T) {
	f := setup(t, false)
	viewer, admin := f.browser(), f.browser()
	viewer.signIn("reader")
	admin.signIn("owner")
	if w := viewer.do("GET", "/api/v1/firewall", nil); w.Code != 200 {
		t.Fatalf("viewer status: %d", w.Code)
	}
	for _, p := range [][2]string{{"POST", "/api/v1/firewall/rules"}, {"POST", "/api/v1/firewall/enable"}, {"POST", "/api/v1/firewall/disable"},
		{"POST", "/api/v1/firewall/confirm"}, {"POST", "/api/v1/firewall/cancel"}, {"DELETE", "/api/v1/firewall/rules/abcd1234"}} {
		if w := viewer.do(p[0], p[1], map[string]any{"proto": "tcp", "port": 80, "label": "x"}); w.Code != 403 {
			t.Errorf("viewer %s %s: %d", p[0], p[1], w.Code)
		}
	}
	if w := admin.do("POST", "/api/v1/firewall/rules", `{"proto":"tcp","port":80,"label":"HTTP","extra":1}`); w.Code != 400 {
		t.Fatalf("extra field: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/firewall/rules", map[string]any{"proto": "tcp", "port": 443, "source": "", "label": "HTTPS"}); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, body(w))
	}
	if w := admin.do("DELETE", "/api/v1/firewall/rules/abcd1234", nil); w.Code != 200 {
		t.Fatalf("remove: %d", w.Code)
	}
	if !strings.Contains(f.agentCalls(), `firewall.add {"proto":"tcp","port":443,"source":"","label":"HTTPS"} by owner/admin`) ||
		!strings.Contains(f.agentCalls(), `firewall.remove {"id":"abcd1234"} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

func TestWebServerAndTLSRoutes(t *testing.T) {
	f := setup(t, false)
	viewer, admin := f.browser(), f.browser()
	viewer.signIn("reader")
	admin.signIn("owner")
	if w := viewer.do("GET", "/api/v1/webserver", nil); w.Code != 200 {
		t.Fatalf("status: %d", w.Code)
	}
	if w := viewer.do("POST", "/api/v1/webserver", map[string]string{"id": "nginx"}); w.Code != 403 {
		t.Fatalf("viewer set: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/webserver", map[string]string{"id": "nginx"}); w.Code != 200 {
		t.Fatalf("set: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/sites/blog.example.com/tls", map[string]any{"email": "me@example.com", "agree": true})
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("tls without reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	w = admin.do("POST", "/api/v1/sites/blog.example.com/tls", map[string]any{"email": "me@example.com", "agree": true})
	if w.Code != 202 {
		t.Fatalf("tls: %d %s", w.Code, body(w))
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+jobID(t, body(w)), nil)), `"state":"ok"`) {
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(f.agentCalls(), `tls.issue {"agree":true,"domain":"blog.example.com","email":"me@example.com"} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

func TestSiteOptionsRouteIsAdminOnlyAndForwardsTypedValues(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	payload := map[string]any{"isolation": "service", "allow_exec": false, "egress": "smtp"}
	if w := op.do("POST", "/api/v1/sites/blog.example.com/options", payload); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/options", `{"isolation":"service","extra":1}`); w.Code != 400 {
		t.Fatalf("extra field: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites/bad%20domain/options", payload); w.Code != 404 {
		t.Fatalf("bad domain: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/options", payload); w.Code != 200 {
		t.Fatalf("admin: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `site.options {"allow_exec":false,"domain":"blog.example.com","egress":"smtp","isolation":"service","php_memory":null,"php_time":null,"php_upload":null,"php_version":""} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}

func TestProtectionRoutesRolesAndReports(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	// Reports are for operators and change nothing, so they need no second factor.
	for _, p := range []string{"/api/v1/sites/blog.example.com/wordpress/verify", "/api/v1/sites/blog.example.com/wordpress/plugins"} {
		if w := viewer.do("POST", p, ""); w.Code != 403 {
			t.Errorf("viewer %s: %d", p, w.Code)
		}
		w := op.do("POST", p, "")
		if w.Code != 202 {
			t.Errorf("operator %s: %d", p, w.Code)
			continue
		}
		// One task runs at a time, so wait for it.
		until := time.Now().Add(3 * time.Second)
		for !strings.Contains(body(op.do("GET", "/api/v1/jobs/"+jobID(t, body(w)), nil)), `"state":"ok"`) && time.Now().Before(until) {
			time.Sleep(10 * time.Millisecond)
		}
	}
	// ...but each runs one at a time.
	deadline := time.Now().Add(3 * time.Second)
	var id string
	for time.Now().Before(deadline) {
		w := op.do("POST", "/api/v1/sites/blog.example.com/scan", map[string]string{"engine": "builtin"})
		if w.Code == 202 {
			id = jobID(t, body(w))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("scan never started")
	}
	for !strings.Contains(body(op.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
		if time.Now().After(deadline) {
			t.Fatal("scan did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(body(op.do("GET", "/api/v1/jobs/"+id, nil)), `"result":{"ok":true}`) {
		t.Fatalf("the job did not carry the agent's answer: %s", body(op.do("GET", "/api/v1/jobs/"+id, nil)))
	}
	if w := op.do("POST", "/api/v1/sites/blog.example.com/scan", map[string]string{"engine": "x", "extra": "y"}); w.Code != 400 {
		t.Errorf("extra field: %d", w.Code)
	}
	// Everything that changes the site is for administrators with a fresh second factor.
	for _, p := range []string{"/api/v1/sites/blog.example.com/codemode", "/api/v1/sites/blog.example.com/wpcron", "/api/v1/sites/blog.example.com/isolate", "/api/v1/sites/blog.example.com/unisolate", "/api/v1/sites/blog.example.com/rotate"} {
		if w := op.do("POST", p, map[string]string{"mode": "readonly"}); w.Code != 403 {
			t.Errorf("operator %s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/api/v1/sites/blog.example.com/wordpress/update", "/api/v1/backups/site-blog.example.com-20261201-030000.tar.gz.jjbk/restore"} {
		if w := op.do("POST", p, ""); w.Code != 403 {
			t.Errorf("operator %s: %d", p, w.Code)
		}
		w := admin.do("POST", p, "")
		if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
			t.Errorf("admin %s without reauth: %d %s", p, w.Code, body(w))
		}
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/codemode", map[string]string{"mode": "readonly"}); w.Code != 200 {
		t.Errorf("codemode: %d %s", w.Code, body(w))
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/wpcron", map[string]any{"enabled": true}); w.Code != 200 {
		t.Errorf("wpcron: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `site.wpcron {"domain":"blog.example.com","enabled":true}`) {
		t.Errorf("wpcron call: %s", f.agentCalls())
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/wpcron", map[string]any{"enabled": true, "x": 1}); w.Code != 400 {
		t.Errorf("extra field: %d", w.Code)
	}
}

func TestFileManagerRoutesForwardToTheAgentForAdministratorsOnly(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	for _, p := range []string{"/files", "/files/read", "/files/write", "/files/upload", "/files/mkdir", "/files/delete", "/files/rename"} {
		m := "POST"
		if p == "/files" {
			m = "GET"
		}
		if w := op.do(m, "/api/v1/sites/blog.example.com"+p, map[string]string{"path": "a"}); w.Code != 403 {
			t.Errorf("operator %s: %d", p, w.Code)
		}
	}
	if w := admin.do("GET", "/api/v1/sites/blog.example.com/files?path=wp-content", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/files/write", map[string]any{"path": "a.txt", "content": "hi", "overwrite": true}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	calls := f.agentCalls()
	if !strings.Contains(calls, `fm.list {"domain":"blog.example.com","path":"wp-content"}`) || !strings.Contains(calls, `fm.write {"content":"hi","domain":"blog.example.com","overwrite":true,"path":"a.txt"}`) {
		t.Fatalf("calls: %s", calls)
	}
	n := len(calls)
	for _, b := range []map[string]any{{"path": "../../etc/passwd"}, {"path": "/etc/passwd"}, {"path": "a", "to": "../b"}, {"path": "a", "extra": 1}} {
		if w := admin.do("POST", "/api/v1/sites/blog.example.com/files/delete", b); w.Code != 400 {
			t.Errorf("%v: %d", b, w.Code)
		}
	}
	if w := admin.do("GET", "/api/v1/sites/blog.example.com/files?path=../x", nil); w.Code != 400 {
		t.Errorf("list traversal: %d", w.Code)
	}
	if len(f.agentCalls()) != n {
		t.Fatal("the agent saw invalid paths")
	}
	big := strings.Repeat("a", 450*1024)
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/files/write", map[string]any{"path": "b.txt", "content": big}); w.Code != 400 {
		t.Errorf("oversized body: %d", w.Code)
	}
}

func TestDockerRoutesAreAdminOnlyAndForwardStrictly(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	for _, c := range []struct{ m, p string }{{"GET", "/api/v1/docker"}, {"POST", "/api/v1/docker/containers"}, {"POST", "/api/v1/docker/containers/web/stop"}, {"GET", "/api/v1/docker/containers/web/logs"}} {
		if w := op.do(c.m, c.p, map[string]string{"name": "web", "image": "nginx"}); w.Code != 403 {
			t.Errorf("operator %s %s: %d", c.m, c.p, w.Code)
		}
	}
	if w := admin.do("GET", "/api/v1/docker", nil); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	for _, b := range []map[string]any{{"name": "Bad Name", "image": "nginx"}, {"name": "web"}, {"name": "web", "image": "nginx", "privileged": true}} {
		if w := admin.do("POST", "/api/v1/docker/containers", b); w.Code != 400 && w.Code != 403 {
			t.Errorf("%v: %d", b, w.Code)
		}
	}
	if w := admin.do("POST", "/api/v1/docker/containers/..%2Fx/stop", nil); w.Code == 200 {
		t.Errorf("odd name accepted")
	}
	before := f.agentCalls()
	if w := admin.do("POST", "/api/v1/docker/containers/WEB/stop", nil); w.Code != 404 || f.agentCalls() != before {
		t.Errorf("invalid container name reached the agent: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/docker/containers/web/exec", nil); w.Code != 400 || f.agentCalls() != before {
		t.Errorf("unknown operation: %d", w.Code)
	}
}

func TestInstallForwardsForceOnlyForInstallAndRefusesOtherFields(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	f.now2()
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 200 {
		t.Fatalf("reauth: %d %s", w.Code, body(w))
	}
	if w := admin.do("POST", "/api/v1/components/nginx/install", map[string]any{"force": true, "root": true}); w.Code != 400 {
		t.Fatalf("unknown field: %d %s", w.Code, body(w))
	}
	wait := func(w *httptest.ResponseRecorder) {
		id := jobID(t, body(w))
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
				return
			}
		}
		t.Fatal("job did not finish")
	}
	w := admin.do("POST", "/api/v1/components/nginx/install", map[string]any{"force": true})
	if w.Code != 202 {
		t.Fatalf("install: %d %s", w.Code, body(w))
	}
	wait(w)
	w = admin.do("POST", "/api/v1/components/nginx/remove", map[string]any{"force": true})
	if w.Code != 202 {
		t.Fatalf("remove: %d %s", w.Code, body(w))
	}
	wait(w)
	calls := f.agentCalls()
	if !strings.Contains(calls, `component.install {"force":true,"id":"nginx"}`) {
		t.Fatalf("force not forwarded: %s", calls)
	}
	if !strings.Contains(calls, `component.remove {"id":"nginx"}`) {
		t.Fatalf("remove must not carry force: %s", calls)
	}
}

func TestJobEventsStreamUntilTheTaskEnds(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	f.now2()
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 200 {
		t.Fatalf("reauth: %d", w.Code)
	}
	if w := admin.do("GET", "/api/v1/jobs/nope/events", nil); w.Code != 404 {
		t.Fatalf("unknown job: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/components/nginx/install", nil)
	if w.Code != 202 {
		t.Fatalf("install: %d %s", w.Code, body(w))
	}
	ev := admin.do("GET", "/api/v1/jobs/"+jobID(t, body(w))+"/events", nil)
	if ev.Code != 200 || !strings.HasPrefix(ev.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events: %d %s", ev.Code, ev.Header().Get("Content-Type"))
	}
	text := body(ev)
	if !strings.Contains(text, "event: state") || !strings.Contains(text, `"state":"ok"`) {
		t.Fatalf("the stream did not reach the end state:\n%s", text)
	}
}

func TestAuditPagesBackThroughTheLog(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	for _, bad := range []string{"limit=0", "limit=501", "limit=x", "before=0", "before=-3", "before=x"} {
		if w := admin.do("GET", "/api/v1/audit?"+bad, nil); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	w := admin.do("GET", "/api/v1/audit?limit=1", nil)
	var first struct {
		Entries []struct{ Seq int64 }
		Next    int64
	}
	if err := json.Unmarshal([]byte(body(w)), &first); err != nil || len(first.Entries) != 1 || first.Next != first.Entries[0].Seq {
		t.Fatalf("first page: %s", body(w))
	}
	w = admin.do("GET", "/api/v1/audit?limit=100&before="+strconv.FormatInt(first.Next, 10), nil)
	var rest struct{ Entries []struct{ Seq int64 } }
	if err := json.Unmarshal([]byte(body(w)), &rest); err != nil {
		t.Fatal(err)
	}
	for _, e := range rest.Entries {
		if e.Seq >= first.Next {
			t.Fatalf("page overlaps: %d >= %d", e.Seq, first.Next)
		}
	}
}

func TestWordPressManagementRoutes(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	if w := op.do("GET", "/api/v1/sites/blog.example.com/wp/plugins", nil); w.Code != 200 {
		t.Fatalf("operator read: %d %s", w.Code, body(w))
	}
	if w := op.do("POST", "/api/v1/sites/blog.example.com/wp/change", `{"op":"plugin-activate","slug":"akismet"}`); w.Code != 403 {
		t.Fatalf("operator change: %d", w.Code)
	}
	if w := op.do("POST", "/api/v1/sites/blog.example.com/wp/login", `{"user_id":1}`); w.Code != 403 {
		t.Fatalf("operator login: %d", w.Code)
	}
	if w := admin.do("GET", "/api/v1/sites/bad%20domain/wp/info", nil); w.Code != 404 {
		t.Fatalf("bad domain: %d", w.Code)
	}
	// Downloads run as a task and need a fresh second factor.
	w := admin.do("POST", "/api/v1/sites/blog.example.com/wp/change", `{"op":"plugin-install","slug":"akismet"}`)
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	w = admin.do("POST", "/api/v1/sites/blog.example.com/wp/change", `{"op":"plugin-install","slug":"akismet"}`)
	if w.Code != 202 {
		t.Fatalf("task: %d %s", w.Code, body(w))
	}
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/wp/change", `{"op":"x","extra":1}`); w.Code != 400 {
		t.Fatalf("unknown field: %d", w.Code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(f.agentCalls(), "wp.change") {
		if time.Now().After(deadline) {
			t.Fatalf("calls: %s", f.agentCalls())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWordPressCloneAndSnapshotRoutes(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	for _, path := range []string{"/api/v1/sites/blog.example.com/wp/clone", "/api/v1/sites/blog.example.com/wp/snapshot"} {
		if w := op.do("POST", path, `{"target":"copy.example.com"}`); w.Code != 403 {
			t.Fatalf("operator %s: %d", path, w.Code)
		}
	}
	// A copy is a task and needs a fresh second factor.
	w := admin.do("POST", "/api/v1/sites/blog.example.com/wp/clone", `{"target":"staging.example.com","staging":true}`)
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	w = admin.do("POST", "/api/v1/sites/blog.example.com/wp/clone", `{"target":"staging.example.com","staging":true}`)
	if w.Code != 202 {
		t.Fatalf("clone: %d %s", w.Code, body(w))
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(f.agentCalls(), "wp.clone") {
		if time.Now().After(deadline) {
			t.Fatalf("calls: %s", f.agentCalls())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(f.agentCalls(), `"target":"staging.example.com"`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}
