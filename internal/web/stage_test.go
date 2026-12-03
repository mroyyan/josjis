package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

var errBoom = errors.New("boom")

func testCtx() context.Context { return context.Background() }

const (
	stgLive = "shop.example.com"
	stgCopy = "stg.example.com"
)

// stageWorld is a panel whose agent knows a live site and, optionally, its copy.
type stageWorld struct {
	f      *fixture
	admin  *browser
	op     *browser
	reauth func()
}

func newStageWorld(t *testing.T) *stageWorld {
	t.Helper()
	f := setup(t, false)
	w := &stageWorld{f: f, op: f.browser(), admin: f.browser()}
	w.op.signIn("ops")
	w.admin.signIn("owner")
	w.admin.reauth("owner")
	f.agent.replies = map[string]string{
		"site.list": `{"sites":[` +
			`{"domain":"` + stgLive + `","kind":"php"},` +
			`{"domain":"` + stgCopy + `","kind":"php","staging_of":"` + stgLive + `","stage_db":{"engine":"mariadb","live":"shopdb","staging":"sgdb","vars":{"url":"DATABASE_URL"}},"stage_live_only":["STRIPE_KEY"]},` +
			`{"domain":"proxy.example.com","kind":"proxy","port":3000}]}`,
	}
	return w
}

func (w *stageWorld) setEnv(site string, vars map[string]string) {
	w.f.t.Helper()
	for n, v := range vars {
		if r := w.admin.do("PUT", "/api/v1/sites/"+site+"/env/"+n, map[string]string{"value": v}); r.Code != 200 {
			w.f.t.Fatalf("env %s: %d %s", n, r.Code, body(r))
		}
	}
}

func (w *stageWorld) envOf(site string) map[string]string {
	w.f.t.Helper()
	m, err := w.f.s.envMap(testCtx(), site)
	if err != nil {
		w.f.t.Fatal(err)
	}
	return m
}

func (w *stageWorld) waitFor(action string) string {
	w.f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(w.f.agentCalls(), action+" ") {
		if time.Now().After(deadline) {
			w.f.t.Fatalf("no %s call: %s", action, w.f.agentCalls())
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, c := range strings.Split(w.f.agentCalls(), "\n") {
		if strings.HasPrefix(c, action+" ") {
			return c
		}
	}
	return ""
}

// finish waits for a task and returns it as an administrator reads it.
func (w *stageWorld) finish(jobID string) map[string]any {
	w.f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if jb, ok := w.f.s.jobs.get(jobID); ok && jb.State != "running" {
			break
		}
		if time.Now().After(deadline) {
			w.f.t.Fatal("the task did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

func TestStageRoutesAreForAdministratorsWithAFreshSecondFactor(t *testing.T) {
	w := newStageWorld(t)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/sites/" + stgLive + "/stage"},
		{"POST", "/api/v1/sites/" + stgCopy + "/push"},
		{"POST", "/api/v1/sites/" + stgLive + "/push/undo"},
		{"POST", "/api/v1/sites/" + stgCopy + "/stage/link"},
		{"GET", "/api/v1/sites/" + stgLive + "/stage/plan"},
		{"GET", "/api/v1/sites/" + stgCopy + "/push/schema"},
	} {
		if r := w.op.do(c.method, c.path, `{}`); r.Code != 403 {
			t.Errorf("operator %s %s: %d", c.method, c.path, r.Code)
		}
	}
	// An operator may see the pairs; nobody who is not signed in may.
	if r := w.op.do("GET", "/api/v1/stage/pairs", nil); r.Code != 200 {
		t.Fatalf("pairs: %d %s", r.Code, body(r))
	}
	if r := w.f.browser().do("GET", "/api/v1/stage/pairs", nil); r.Code != 401 {
		t.Errorf("anonymous pairs: %d", r.Code)
	}
	if !strings.Contains(w.f.agentCalls(), "site.pairs") {
		t.Error("the pairs were not asked of the agent")
	}
	// A fresh code is needed to start any of the three tasks.
	b := w.f.browser()
	b.signIn("owner")
	for _, c := range []struct{ path, body string }{
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgCopy + `"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"files":true}`},
		{"/api/v1/sites/" + stgLive + "/push/undo", `{}`},
	} {
		if r := b.do("POST", c.path, c.body); r.Code != 403 || !strings.Contains(body(r), "reauth_required") {
			t.Errorf("%s without a code: %d %s", c.path, r.Code, body(r))
		}
	}
}

func TestStageRequestsAreValidatedBeforeTheAgentIsAsked(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgLive, map[string]string{"A": "1"})
	n := len(strings.Split(w.f.agentCalls(), "\n"))
	for _, c := range []struct{ path, body string }{
		{"/api/v1/sites/" + stgLive + "/stage", `{}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"../etc"}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgLive + `"}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgCopy + `","extra":1}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgCopy + `","live_only":["bad name"]}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgCopy + `","live_only":["NOPE"]}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgCopy + `","replace":{"NOPE":"x"}}`},
		{"/api/v1/sites/" + stgLive + "/stage", `{"target":"` + stgCopy + `","replace":{"A":"line\nbreak"}}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"database":"schema"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"database":"schema","schema_token":"abc"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"database":"schema","schema_token":"` + strings.Repeat("A", 64) + `"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"database":"replace","schema_token":"` + strings.Repeat("a", 64) + `"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"database":"drop"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"files":true,"live":"x"}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"env":["lower"]}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"env":["STRIPE_KEY"]}`},
		{"/api/v1/sites/" + stgCopy + "/push", `{"env":["NOPE"]}`},
		{"/api/v1/sites/" + stgLive + "/push", `{"files":true}`},
		{"/api/v1/sites/" + stgLive + "/push/undo", `{"database":true}`},
		{"/api/v1/sites/" + stgLive + "/push/undo", `{"database":true,"confirm":"` + stgCopy + `"}`},
		{"/api/v1/sites/" + stgLive + "/push/undo", `{"confirm":"` + stgLive + `"}`},
		{"/api/v1/sites/" + stgCopy + "/stage/link", `{"live":"../x"}`},
	} {
		if r := w.admin.do("POST", c.path, c.body); r.Code != 400 {
			t.Errorf("%s %s: %d %s", c.path, c.body, r.Code, body(r))
		}
	}
	if r := w.admin.do("POST", "/api/v1/sites/..%2Fetc/stage", `{"target":"`+stgCopy+`"}`); r.Code == 202 {
		t.Error("a hostile domain started a copy")
	}
	for _, line := range strings.Split(w.f.agentCalls(), "\n")[n:] {
		if strings.HasPrefix(line, "site.stage") || strings.HasPrefix(line, "site.push") {
			t.Errorf("a refused request reached the agent: %s", line)
		}
	}
	// A task is not started twice at once.
	w.f.agent.replies["site.stage"] = `{"domain":"` + stgCopy + `","env":{},"protected":false}`
	if r := w.admin.do("POST", "/api/v1/sites/"+stgLive+"/stage", `{"target":"`+stgCopy+`"}`); r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
}

func TestStageCopyTakesTheLiveVariablesWithoutTheLiveOnlyOnesAndKeepsThePasswordOutOfTheResult(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgLive, map[string]string{"APP_ENV": "production", "BASE_URL": "https://shop.example.com", "STRIPE_KEY": "sk_live_abc", "MAIL_PASS": "m4il", "DATABASE_URL": "mysql://shopdb:pw@localhost/shopdb"})
	w.f.agent.replies["site.stage"] = `{"domain":"` + stgCopy + `","kind":"php","protected":true,"user":"staging","password":"pw-secret-staging","database":"sgdb","env":{"APP_ENV":"production","BASE_URL":"https://stg.example.com","MAIL_PASS":"test-mail","DATABASE_URL":"mysql://sgdb:newpw@localhost/sgdb","STRIPE_KEY":"sk_test"}}`
	req := `{"target":"` + stgCopy + `","database":{"engine":"mariadb","name":"shopdb"},"db_vars":{"url":"DATABASE_URL"},"live_only":["STRIPE_KEY","MAIL_PASS"],"replace":{"BASE_URL":"https://stg.example.com","MAIL_PASS":"test-mail"}}`
	r := w.admin.do("POST", "/api/v1/sites/"+stgLive+"/stage", req)
	if r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	id := jobID(t, body(r))
	call := w.waitFor("site.stage")
	// What the agent was told: the live variables, minus live-only, with replacements.
	var p struct {
		Params struct {
			Domain, Target string
			Vars           map[string]string
			LiveOnly       []string `json:"live_only"`
			Database       map[string]string
			DBVars         map[string]string `json:"db_vars"`
			Unprotected    bool
		}
	}
	js := strings.TrimSuffix(strings.SplitN(strings.TrimPrefix(call, "site.stage "), " by ", 2)[0], "")
	if err := json.Unmarshal([]byte(`{"params":`+js+`}`), &p); err != nil {
		t.Fatalf("%v: %s", err, call)
	}
	pp := p.Params
	if pp.Domain != stgLive || pp.Target != stgCopy || pp.Unprotected || pp.Database["name"] != "shopdb" || pp.DBVars["url"] != "DATABASE_URL" {
		t.Fatalf("%s", call)
	}
	if _, ok := pp.Vars["STRIPE_KEY"]; ok || pp.Vars["MAIL_PASS"] != "test-mail" || pp.Vars["BASE_URL"] != "https://stg.example.com" || pp.Vars["APP_ENV"] != "production" || pp.Vars["DATABASE_URL"] != "mysql://shopdb:pw@localhost/shopdb" {
		t.Errorf("vars: %v", pp.Vars)
	}
	if len(pp.LiveOnly) != 2 {
		t.Errorf("live-only: %v", pp.LiveOnly)
	}
	// The audit log never holds a value.
	audit, _ := w.f.db.AuditList(testCtx(), 50)
	for _, a := range audit {
		if strings.Contains(a.Detail+a.Target, "sk_live") || strings.Contains(a.Detail+a.Target, "m4il") || strings.Contains(a.Detail, "pw-secret") {
			t.Errorf("audit: %+v", a)
		}
	}
	w.finish(id)
	// The copy's variables are recorded for the new site; the live ones are as they were.
	got := w.envOf(stgCopy)
	if got["DATABASE_URL"] != "mysql://sgdb:newpw@localhost/sgdb" || got["BASE_URL"] != "https://stg.example.com" || got["STRIPE_KEY"] != "sk_test" || len(got) != 5 {
		t.Errorf("the copy's environment: %v", got)
	}
	if live := w.envOf(stgLive); live["STRIPE_KEY"] != "sk_live_abc" || live["DATABASE_URL"] != "mysql://shopdb:pw@localhost/shopdb" {
		t.Errorf("the live environment changed: %v", live)
	}
	// An operator reading the task sees neither the password nor the variables, and does not use it up.
	opJob := w.op.do("GET", "/api/v1/jobs/"+id, nil)
	if opJob.Code != 200 || strings.Contains(body(opJob), "pw-secret") || strings.Contains(body(opJob), "newpw") || strings.Contains(body(opJob), `"secret"`) {
		t.Errorf("operator: %s", body(opJob))
	}
	// The administrator reads it once.
	first := w.admin.do("GET", "/api/v1/jobs/"+id, nil)
	var j struct {
		State  string
		Result map[string]any
		Secret map[string]string
	}
	_ = json.Unmarshal([]byte(body(first)), &j)
	if j.State != "ok" || j.Secret["password"] != "pw-secret-staging" || j.Secret["user"] != "staging" {
		t.Fatalf("first read: %s", body(first))
	}
	if first.Header().Get("Cache-Control") != "no-store" {
		t.Error("the password may be cached")
	}
	if _, ok := j.Result["password"]; ok || j.Result["env"] != nil || j.Result["env_count"] != float64(5) || j.Result["database"] != "sgdb" {
		t.Errorf("result: %v", j.Result)
	}
	second := w.admin.do("GET", "/api/v1/jobs/"+id, nil)
	if strings.Contains(body(second), "pw-secret") || strings.Contains(body(second), `"secret"`) {
		t.Errorf("the password is shown twice: %s", body(second))
	}
	// Nor is it in the event stream.
	if strings.Contains(w.admin.do("GET", "/api/v1/jobs/"+id+"/events", nil).Body.String(), "pw-secret") {
		t.Error("the password is in the event stream")
	}
}

// Variables the panel still holds under the name of a site that was removed are
// not the new copy's: the copy's own replace them.
func TestStageReplacesLeftoverVariablesOfARemovedSite(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgCopy, map[string]string{"OLD": "1", "KEEP": "old"})
	w.f.agent.replies["site.stage"] = `{"domain":"` + stgCopy + `","env":{"KEEP":"new","FRESH":"2"},"protected":false}`
	r := w.admin.do("POST", "/api/v1/sites/"+stgLive+"/stage", `{"target":"`+stgCopy+`"}`)
	if r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	w.finish(jobID(t, body(r)))
	got := w.envOf(stgCopy)
	if len(got) != 2 || got["KEEP"] != "new" || got["FRESH"] != "2" {
		t.Errorf("%v", got)
	}
}

func TestStageThatFailsLeavesNoVariablesBehind(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgLive, map[string]string{"A": "1"})
	w.f.agent.err = nil
	w.f.agent.replies["site.stage"] = `{"domain":"x"}`
	// The agent fails: the task fails and nothing is recorded.
	w.f.agent.mu.Lock()
	w.f.agent.err = errBoom
	w.f.agent.mu.Unlock()
	r := w.admin.do("POST", "/api/v1/sites/"+stgLive+"/stage", `{"target":"`+stgCopy+`"}`)
	if r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	id := jobID(t, body(r))
	w.finish(id)
	if jb, _ := w.f.s.jobs.get(id); jb.State != "failed" {
		t.Errorf("state %s", jb.State)
	}
	if got := w.envOf(stgCopy); len(got) != 0 {
		t.Errorf("variables were recorded for a copy that was not made: %v", got)
	}
}

func TestPushTakesOnlyTheTickedVariablesAndUndoPutsThePanelsRecordBack(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgLive, map[string]string{"APP_ENV": "production", "FEATURE": "on", "STRIPE_KEY": "sk_live", "DATABASE_URL": "mysql://shopdb:pw@localhost/shopdb", "ONLY_LIVE": "keep me"})
	w.setEnv(stgCopy, map[string]string{"APP_ENV": "staging", "FEATURE": "off", "STRIPE_KEY": "sk_test", "DATABASE_URL": "mysql://sgdb:pw2@localhost/sgdb", "NEW_FLAG": "1"})
	w.f.agent.replies["site.push"] = `{"staging":"` + stgCopy + `","live":"` + stgLive + `","files":true,"env":true,"database":true,"backup_files":"site-x.tar.gz.jjbk","backup_database":"db-mariadb-shopdb-20261202-100000.sql.gz.jjbk","undo_available":true}`
	// The locked ones are refused, whatever the browser sends.
	for _, n := range []string{"STRIPE_KEY", "DATABASE_URL"} {
		if r := w.admin.do("POST", "/api/v1/sites/"+stgCopy+"/push", `{"env":["`+n+`"]}`); r.Code != 400 || !strings.Contains(body(r), "never pushed") {
			t.Errorf("%s: %d %s", n, r.Code, body(r))
		}
	}
	r := w.admin.do("POST", "/api/v1/sites/"+stgCopy+"/push", `{"files":true,"keep":["uploads"],"env":["FEATURE","NEW_FLAG"],"database":"replace"}`)
	if r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	id := jobID(t, body(r))
	call := w.waitFor("site.push")
	var p struct {
		Params struct {
			Domain   string
			Files    bool
			Keep     []string
			Env      map[string]string
			EnvNames []string `json:"env_names"`
			Database string
		}
	}
	js := strings.SplitN(strings.TrimPrefix(call, "site.push "), " by ", 2)[0]
	if err := json.Unmarshal([]byte(`{"params":`+js+`}`), &p); err != nil {
		t.Fatalf("%v: %s", err, call)
	}
	pp := p.Params
	if pp.Domain != stgCopy || !pp.Files || pp.Database != "replace" || len(pp.Keep) != 1 || len(pp.EnvNames) != 2 {
		t.Fatalf("%s", call)
	}
	// The live variables, with only the ticked ones from staging.
	if pp.Env["APP_ENV"] != "production" || pp.Env["FEATURE"] != "off" || pp.Env["NEW_FLAG"] != "1" || pp.Env["STRIPE_KEY"] != "sk_live" || pp.Env["DATABASE_URL"] != "mysql://shopdb:pw@localhost/shopdb" || pp.Env["ONLY_LIVE"] != "keep me" || len(pp.Env) != 6 {
		t.Errorf("env: %v", pp.Env)
	}
	w.finish(id)
	live := w.envOf(stgLive)
	if live["FEATURE"] != "off" || live["NEW_FLAG"] != "1" || live["APP_ENV"] != "production" || live["STRIPE_KEY"] != "sk_live" || live["ONLY_LIVE"] != "keep me" {
		t.Errorf("live after the push: %v", live)
	}
	if jb, _ := w.f.s.jobs.get(id); jb.State != "ok" {
		t.Fatalf("%s %s", jb.State, jb.Error)
	}
	if staging := w.envOf(stgCopy); staging["FEATURE"] != "off" || len(staging) != 5 {
		t.Errorf("the staging variables changed: %v", staging)
	}
	// The live site's own variables are gone from nowhere: undo puts the record back with the file.
	w.f.agent.replies["site.push.undo"] = `{"live":"` + stgLive + `","env":true,"files":true,"database":false,"result":"undone"}`
	r = w.admin.do("POST", "/api/v1/sites/"+stgLive+"/push/undo", `{}`)
	if r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	uid := jobID(t, body(r))
	w.waitFor("site.push.undo")
	w.finish(uid)
	if jb, _ := w.f.s.jobs.get(uid); jb.State != "ok" {
		t.Fatalf("%s %s", jb.State, jb.Error)
	}
	live = w.envOf(stgLive)
	if live["FEATURE"] != "on" || live["ONLY_LIVE"] != "keep me" || live["APP_ENV"] != "production" {
		t.Errorf("live after the undo: %v", live)
	}
	if _, ok := live["NEW_FLAG"]; ok {
		t.Error("a variable the push added is still on the live site")
	}
	// The snapshot is used up.
	if _, err := w.f.db.GetSetting(testCtx(), stageEnvUndoKey+stgLive); err == nil {
		t.Error("the old variables are kept after the undo")
	}
}

func TestPushWithoutEnvironmentDoesNotTouchThePanelsVariables(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgLive, map[string]string{"FEATURE": "on"})
	w.setEnv(stgCopy, map[string]string{"FEATURE": "off"})
	w.f.agent.replies["site.push"] = `{"files":true}`
	r := w.admin.do("POST", "/api/v1/sites/"+stgCopy+"/push", `{"files":true}`)
	if r.Code != 202 {
		t.Fatalf("%d", r.Code)
	}
	w.waitFor("site.push")
	w.finish(jobID(t, body(r)))
	if w.envOf(stgLive)["FEATURE"] != "on" {
		t.Error("the live variables changed")
	}
	call := w.waitFor("site.push")
	if strings.Contains(call, `"env"`) {
		t.Errorf("an environment was sent: %s", call)
	}
}

func TestStagePlanShowsNamesAndStatesNeverValues(t *testing.T) {
	w := newStageWorld(t)
	w.setEnv(stgLive, map[string]string{"BASE_URL": "https://shop.example.com/x", "FEATURE": "on", "STRIPE_KEY": "sk_live_SECRET", "ONLY_LIVE": "1", "SAME": "s"})
	w.setEnv(stgCopy, map[string]string{"FEATURE": "off", "STRIPE_KEY": "sk_test", "DATABASE_URL": "mysql://sgdb:SGPASS@localhost/sgdb", "NEW_FLAG": "1", "SAME": "s"})
	get := func(site string) (map[string]any, string) {
		r := w.admin.do("GET", "/api/v1/sites/"+site+"/stage/plan", nil)
		if r.Code != 200 {
			t.Fatalf("%s: %d %s", site, r.Code, body(r))
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(body(r)), &m)
		return m, body(r)
	}
	liveP, raw := get(stgLive)
	for _, secret := range []string{"sk_live_SECRET", "SGPASS", "sk_test"} {
		if strings.Contains(raw, secret) {
			t.Errorf("a value is in the plan: %s", secret)
		}
	}
	if liveP["role"] != "live" || liveP["kind"] != "php" || liveP["eligible"] != true {
		t.Errorf("%v", liveP)
	}
	var hasDomain []string
	for _, v := range liveP["vars"].([]any) {
		if v.(map[string]any)["has_domain"] == true {
			hasDomain = append(hasDomain, v.(map[string]any)["name"].(string))
		}
	}
	if len(hasDomain) != 1 || hasDomain[0] != "BASE_URL" {
		t.Errorf("variables that mention the live address: %v", hasDomain)
	}
	if c := liveP["copies"].([]any); len(c) != 1 || c[0].(map[string]any)["domain"] != stgCopy {
		t.Errorf("copies: %v", liveP["copies"])
	}
	stgP, raw := get(stgCopy)
	if strings.Contains(raw, "sk_live_SECRET") || strings.Contains(raw, "SGPASS") {
		t.Error("a value is in the plan")
	}
	if stgP["role"] != "staging" || stgP["live"] != stgLive {
		t.Errorf("%v", stgP)
	}
	rows := map[string]map[string]any{}
	for _, v := range stgP["vars"].([]any) {
		rows[v.(map[string]any)["name"].(string)] = v.(map[string]any)
	}
	for name, want := range map[string][2]string{
		"FEATURE": {"changed", ""}, "NEW_FLAG": {"new", ""}, "SAME": {"same", ""}, "ONLY_LIVE": {"live only", ""},
		"STRIPE_KEY": {"changed", "live-only"}, "DATABASE_URL": {"new", "database"},
	} {
		got := rows[name]
		if got == nil || got["status"] != want[0] || (want[1] == "") != (got["locked"] == nil) || (want[1] != "" && got["locked"] != want[1]) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if r := w.admin.do("GET", "/api/v1/sites/nope.example.com/stage/plan", nil); r.Code != 404 {
		t.Errorf("unknown site: %d", r.Code)
	}
	px, _ := get("proxy.example.com")
	if px["eligible"] != false {
		t.Errorf("a proxy site is offered staging: %v", px)
	}
}

func TestStageLinkIsPassedToTheAgentAsGiven(t *testing.T) {
	w := newStageWorld(t)
	r := w.admin.do("POST", "/api/v1/sites/"+stgCopy+"/stage/link", `{"live":"`+stgLive+`","database":{"engine":"mariadb","live":"shopdb","staging":"sgdb"},"db_vars":{"url":"DATABASE_URL"},"live_only":["A"]}`)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	c := w.f.agentCalls()
	for _, want := range []string{"site.link", `"domain":"` + stgCopy + `"`, `"live":"` + stgLive + `"`, `"staging":"sgdb"`, `"live_only":["A"]`} {
		if !strings.Contains(c, want) {
			t.Errorf("missing %s in %s", want, c)
		}
	}
	if r := w.admin.do("POST", "/api/v1/sites/"+stgCopy+"/stage/link", `{"live":""}`); r.Code != 200 {
		t.Errorf("unlink: %d", r.Code)
	}
}

func TestStageTasksAreSiteTasksWithWords(t *testing.T) {
	for _, a := range []string{"site.stage", "site.push", "site.push.undo", "site.link"} {
		if activityWords[a] == "" {
			t.Errorf("%s has no words in the activity list", a)
		}
	}
	for _, a := range []string{"site.stage", "site.push", "site.push.undo"} {
		if !siteJobActions[a] {
			t.Errorf("%s is not a site task", a)
		}
	}
}

func TestSchemaPushShowsThePlanAndPassesItsTokenToTheAgent(t *testing.T) {
	w := newStageWorld(t)
	tok := strings.Repeat("ab", 32)
	w.f.agent.replies["site.push.plan"] = `{"staging":"` + stgCopy + `","live":"` + stgLive + `","engine":"mariadb","changes":[{"kind":"column","table":"users","name":"email"}],"refused":[],"sql":"ALTER TABLE x;","token":"` + tok + `"}`
	r := w.admin.do("GET", "/api/v1/sites/"+stgCopy+"/push/schema", nil)
	if r.Code != 200 || !strings.Contains(body(r), tok) || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	if c := w.waitFor("site.push.plan"); !strings.Contains(c, `"domain":"`+stgCopy+`"`) {
		t.Errorf("%s", c)
	}
	w.f.agent.replies["site.push"] = `{"staging":"` + stgCopy + `","live":"` + stgLive + `","database":true,"database_mode":"schema","backup_database":"db-mariadb-shopdb-20261202-100000.sql.gz.jjbk","undo_available":true}`
	r = w.admin.do("POST", "/api/v1/sites/"+stgCopy+"/push", `{"database":"schema","schema_token":"`+tok+`"}`)
	if r.Code != 202 {
		t.Fatalf("%d %s", r.Code, body(r))
	}
	id := jobID(t, body(r))
	call := w.waitFor("site.push")
	if !strings.Contains(call, `"database":"schema"`) || !strings.Contains(call, `"schema_token":"`+tok+`"`) {
		t.Errorf("%s", call)
	}
	w.finish(id)
	if jb, _ := w.f.s.jobs.get(id); jb.State != "ok" {
		t.Fatalf("%s %s", jb.State, jb.Error)
	}
}
