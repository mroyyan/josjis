package web

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

// autoAgent plays the agent's part of auto-activation: it keeps the setting,
// refuses what the real agent refuses and counts failures with the brake.
type autoAgent struct {
	mu    sync.Mutex
	calls []string
	st    autoState
	fail  bool
	other *fakeAgent
}

func (a *autoAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	b, _ := json.Marshal(params)
	var p struct {
		Enabled bool   `json:"enabled"`
		Branch  string `json:"branch"`
	}
	_ = json.Unmarshal(b, &p)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, action+" "+string(b)+" by "+actor.User+"/"+actor.Role)
	switch action {
	case "artifact.auto.status":
		out, _ := json.Marshal(a.st)
		return out, nil
	case "artifact.auto.set":
		a.st = autoState{Enabled: p.Enabled, Branch: p.Branch}
		return json.RawMessage(`{"enabled":` + strconv.FormatBool(p.Enabled) + `}`), nil
	case "artifact.activate.auto":
		if !a.st.Enabled || a.st.Branch != p.Branch {
			return nil, &agentclient.RemoteError{Code: "forbidden", Message: "auto-activation is not turned on for this branch"}
		}
		if a.fail {
			if a.st.Failures++; a.st.Failures >= 3 {
				a.st.Enabled, a.st.Reason = false, "switched off after 3 failed activations in a row"
			}
			return nil, &agentclient.RemoteError{Code: "failed", Message: "the app did not start; the previous release is back"}
		}
		a.st.Failures = 0
		return json.RawMessage(`{"result":"live"}`), nil
	}
	return a.other.Do(ctx, action, params, actor, reauth)
}

func (a *autoAgent) count(prefix string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, c := range a.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (a *autoAgent) has(sub string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

func waitCond(cond func() bool) bool {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return cond()
}

// settle waits until the background activation of an upload has finished.
func settle(f *fixture) { f.s.artifacts.auto.Wait() }

func autoFixture(t *testing.T) (*fixture, *browser, *autoAgent, string) {
	t.Helper()
	f, admin := artFixture(t)
	ag := &autoAgent{other: f.agent}
	f.s.cfg.Agent = ag
	key := admin.makeArtifactKey("example.com", "gh actions", 30)
	return f, admin, ag, key
}

func build(t *testing.T, n int) ([]byte, string) {
	t.Helper()
	b := buildArtifact(t, artEnt{name: "index.html", body: "build " + strconv.Itoa(n)})
	return b, sum256(b)
}

func TestAnUploadWithTheConfiguredBranchGoesLiveAndIsAudited(t *testing.T) {
	f, _, ag, key := autoFixture(t)
	h := f.hook()
	ag.st = autoState{Enabled: true, Branch: "main"}
	b, sha := build(t, 1)
	if w := f.upload("example.com", sha, key, b, "?branch=main"); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !waitCond(func() bool { return len(stagedFiles(t, f, "example.com")) == 0 }) {
		t.Fatalf("the build still waits: %v", stagedFiles(t, f, "example.com"))
	}
	if !ag.has(`artifact.activate.auto {"branch":"main","domain":"example.com","sha256":"` + sha + `"} by artifact key gh actions/operator`) {
		t.Fatalf("the agent was not asked as the key: %v", ag.calls)
	}
	settle(f)
	a := auditText(t, f)
	for _, want := range []string{"artifact key gh actions", "artifact.activate.auto", sha, "branch main", `"ok"`} {
		if !strings.Contains(a, want) {
			t.Errorf("the audit lacks %q: %s", want, a)
		}
	}
	text := h.text(t, f)
	if !strings.Contains(text, "went live automatically") || !strings.Contains(text, "example.com") || strings.Contains(text, key) {
		t.Fatalf("notification: %q", text)
	}
}

func TestAnUploadOnASiteThatDidNotOptInStaysWaiting(t *testing.T) {
	f, _, ag, key := autoFixture(t)
	b, sha := build(t, 1)
	if w := f.upload("example.com", sha, key, b, "?branch=main"); w.Code != 201 {
		t.Fatal(w.Code)
	}
	waitCond(func() bool { return ag.count("artifact.auto.status") > 0 })
	settle(f)
	if ag.count("artifact.activate.auto") != 0 {
		t.Fatalf("a site that did not opt in was asked to activate: %v", ag.calls)
	}
	if len(stagedFiles(t, f, "example.com")) != 2 {
		t.Fatal("the build did not stay waiting")
	}
	// Opted in once and switched off by the brake: still nothing.
	ag.st = autoState{Enabled: false, Branch: "main", Failures: 3, Reason: "switched off after 3 failed activations in a row"}
	b2, sha2 := build(t, 2)
	if w := f.upload("example.com", sha2, key, b2, "?branch=main"); w.Code != 201 {
		t.Fatal(w.Code)
	}
	settle(f)
	if ag.count("artifact.activate.auto") != 0 || len(stagedFiles(t, f, "example.com")) != 4 {
		t.Fatalf("%v", ag.calls)
	}
}

func TestAnotherBranchOrNoBranchStaysWaiting(t *testing.T) {
	f, _, ag, key := autoFixture(t)
	ag.st = autoState{Enabled: true, Branch: "main"}
	b, sha := build(t, 1)
	if w := f.upload("example.com", sha, key, b, "?branch=dev"); w.Code != 201 {
		t.Fatal(w.Code)
	}
	waitCond(func() bool { return ag.count("artifact.auto.status") > 0 })
	settle(f)
	b2, sha2 := build(t, 2)
	before := len(ag.calls)
	if w := f.upload("example.com", sha2, key, b2, ""); w.Code != 201 {
		t.Fatal(w.Code)
	}
	settle(f)
	if ag.count("artifact.activate.auto") != 0 {
		t.Fatalf("a build with another or no branch was activated: %v", ag.calls)
	}
	if len(ag.calls) != before {
		t.Fatalf("an upload with no branch reached the agent: %v", ag.calls[before:])
	}
	if len(stagedFiles(t, f, "example.com")) != 4 {
		t.Fatal("the builds did not stay waiting")
	}
	if a := auditText(t, f); !strings.Contains(a, "refused") || !strings.Contains(a, "set for branch main") {
		t.Fatalf("the refusal is not on record: %s", a)
	}
}

func TestABusyServerLeavesTheBuildWaitingWithANotice(t *testing.T) {
	f, _, ag, key := autoFixture(t)
	h := f.hook()
	ag.st = autoState{Enabled: true, Branch: "main"}
	held, ok := f.s.jobs.begin("deploy.auto", "other.example.com", f.s.cfg.DB.Now())
	if !ok {
		t.Fatal("no slot")
	}
	b, sha := build(t, 1)
	if w := f.upload("example.com", sha, key, b, "?branch=main"); w.Code != 201 {
		t.Fatal(w.Code)
	}
	if !waitCond(func() bool { return strings.Contains(auditText(t, f), "another task is running") }) {
		t.Fatalf("no notice on record: %s", auditText(t, f))
	}
	if ag.count("artifact.activate.auto") != 0 || len(stagedFiles(t, f, "example.com")) != 2 {
		t.Fatalf("a busy server activated or lost the build: %v %v", ag.calls, stagedFiles(t, f, "example.com"))
	}
	if !strings.Contains(h.text(t, f), "waiting for an administrator") {
		t.Fatalf("no notification: %q", h.text(t, f))
	}
	f.s.jobs.finish(held.ID, f.s.cfg.DB.Now(), "")
}

func TestThreeFailedActivationsInARowSwitchItOffAndSayWhy(t *testing.T) {
	f, admin, ag, key := autoFixture(t)
	h := f.hook()
	ag.st = autoState{Enabled: true, Branch: "main"}
	ag.fail = true
	for i := 1; i <= 3; i++ {
		b, sha := build(t, i)
		if w := f.upload("example.com", sha, key, b, "?branch=main"); w.Code != 201 {
			t.Fatalf("%d: %d", i, w.Code)
		}
		if !waitCond(func() bool { return ag.count("artifact.activate.auto") == i }) {
			t.Fatalf("attempt %d was not made: %v", i, ag.calls)
		}
		settle(f)
	}
	if len(stagedFiles(t, f, "example.com")) != 6 {
		t.Fatalf("failed builds must stay waiting: %v", stagedFiles(t, f, "example.com"))
	}
	a := auditText(t, f)
	for _, want := range []string{"artifact.auto.brake", "switched itself off", `"failed"`, "previous release is back"} {
		if !strings.Contains(a, want) {
			t.Errorf("the audit lacks %q: %s", want, a)
		}
	}
	if text := h.text(t, f); !strings.Contains(text, "switched itself off after 3 failed activations") || !strings.Contains(text, "failed") {
		t.Fatalf("notifications: %q", text)
	}
	// The next push is not tried at all.
	b, sha := build(t, 4)
	if w := f.upload("example.com", sha, key, b, "?branch=main"); w.Code != 201 {
		t.Fatal(w.Code)
	}
	settle(f)
	if ag.count("artifact.activate.auto") != 3 {
		t.Fatalf("activation went on after the brake: %v", ag.calls)
	}
	w := admin.do("GET", "/api/v1/sites/example.com/artifacts", nil)
	var out struct {
		Auto autoState `json:"auto"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if out.Auto.Enabled || out.Auto.Failures != 3 || out.Auto.Branch != "main" || !strings.Contains(out.Auto.Reason, "3 failed") {
		t.Fatalf("%s", body(w))
	}
}

func TestOnlyAnAdminWithAFreshSecondFactorAndTheTypedDomainSetsIt(t *testing.T) {
	f, admin, ag, key := autoFixture(t)
	path := "/api/v1/sites/example.com/artifacts/auto"
	good := map[string]any{"enabled": true, "branch": "main", "confirm": "example.com"}
	op := f.browser()
	op.signIn("ops")
	*f.now = f.now.Add(10 * time.Minute) // the key's second factor is stale now
	if w := op.do("PUT", path, good); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("PUT", path, good); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no second factor: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	for name, req := range map[string]map[string]any{
		"no confirmation":    {"enabled": true, "branch": "main"},
		"wrong confirmation": {"enabled": true, "branch": "main", "confirm": "other.com"},
		"no branch":          {"enabled": true, "confirm": "example.com"},
		"bad branch":         {"enabled": true, "branch": "a..b", "confirm": "example.com"},
		"long branch":        {"enabled": true, "branch": strings.Repeat("a", 101), "confirm": "example.com"},
		"unknown field":      {"enabled": true, "branch": "main", "confirm": "example.com", "failures": 0},
	} {
		if w := admin.do("PUT", path, req); w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, body(w))
		}
	}
	if ag.count("artifact.auto.set") != 0 {
		t.Fatalf("a refused request reached the agent: %v", ag.calls)
	}
	if w := admin.do("PUT", "/api/v1/sites/shop.example.com/artifacts/auto", map[string]any{"enabled": true, "branch": "main", "confirm": "shop.example.com"}); w.Code == 200 && ag.count("artifact.auto.set") == 0 {
		t.Log("the agent refuses a site that takes no builds")
	}
	ag.mu.Lock()
	ag.calls = nil
	ag.mu.Unlock()
	if w := admin.do("PUT", path, good); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !ag.has(`artifact.auto.set {"branch":"main","confirm":"example.com","domain":"example.com","enabled":true} by owner/admin`) {
		t.Fatalf("%v", ag.calls)
	}
	if a := auditText(t, f); !strings.Contains(a, "artifact.auto.set") || !strings.Contains(a, "on, branch main") {
		t.Fatalf("not audited: %s", a)
	}
	// Off: the same second factor rule; the branch is not sent on.
	f.now2()
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("PUT", path, map[string]any{"enabled": false}); w.Code != 403 {
		t.Fatalf("turning it off with a stale second factor: %d", w.Code)
	}
	admin.reauth("owner")
	if w := admin.do("PUT", path, map[string]any{"enabled": false, "branch": "main"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !ag.has(`"branch":"","confirm":"","domain":"example.com","enabled":false`) {
		t.Fatalf("%v", ag.calls)
	}
	// An artifact key is no way to it.
	for _, m := range []string{"PUT", "POST", "DELETE"} {
		if w := f.bearer(m, path, key, `{"enabled":true,"branch":"main","confirm":"example.com"}`); w.Code != 401 && w.Code != 404 && w.Code != 405 {
			t.Errorf("an artifact key got %d from %s", w.Code, m)
		}
	}
}

func TestAnAPITokenCanReadButNeverChangeOrTriggerAutoActivation(t *testing.T) {
	f, admin, ag, _ := autoFixture(t)
	ag.st = autoState{Enabled: true, Branch: "main", Failures: 1}
	admin.reauth("owner")
	tok := admin.makeToken("all", []string{"deployments:read", "services:write", "sites:read"}, 30)
	path := "/api/v1/sites/example.com/artifacts/auto"
	for _, m := range []string{"PUT", "POST", "DELETE", "PATCH"} {
		if w := f.bearer(m, path, tok, `{"enabled":true,"branch":"main","confirm":"example.com"}`); w.Code != 401 && w.Code != 404 && w.Code != 405 {
			t.Errorf("a token got %d from %s %s", w.Code, m, path)
		}
	}
	// No route takes the agent's action name or anything like it.
	for _, p := range []string{"/api/v1/sites/example.com/artifacts/" + strings.Repeat("a", 64) + "/auto", "/api/v1/sites/example.com/artifacts/auto/activate"} {
		if w := f.bearer("POST", p, tok, `{"branch":"main"}`); w.Code == 200 || w.Code == 202 {
			t.Errorf("a token got %d from %s", w.Code, p)
		}
	}
	if ag.count("artifact.auto.set") != 0 || ag.count("artifact.activate.auto") != 0 {
		t.Fatalf("a token reached the agent's auto actions: %v", ag.calls)
	}
	w := f.bearer("GET", "/api/v1/sites/example.com/artifacts", tok, "")
	var out struct {
		Auto autoState `json:"auto"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.Auto.Enabled || out.Auto.Branch != "main" || out.Auto.Failures != 1 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
}

// artifact.activate.auto is reachable from one place: the upload's own
// completion path. A new route or helper that names it would show up here.
func TestAutoActivationIsCalledFromTheUploadPathOnly(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range files {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(n)
		src := string(b)
		if strings.Contains(src, `"artifact.activate.auto"`) && n != "artifacts_auto.go" {
			t.Errorf("%s names artifact.activate.auto", n)
		}
		if strings.Contains(src, `"artifact.auto.set"`) && n != "artifacts_auto.go" {
			t.Errorf("%s names artifact.auto.set", n)
		}
		if strings.Contains(src, "autoActivate(") && n != "artifacts_auto.go" && n != "artifacts.go" {
			t.Errorf("%s calls autoActivate", n)
		}
	}
	b, _ := os.ReadFile("artifacts.go")
	if n := strings.Count(string(b), "s.autoActivate("); n != 1 {
		t.Fatalf("autoActivate is called %d times from artifacts.go; it must be once, from the upload", n)
	}
}
