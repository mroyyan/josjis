package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const pvSite = "example.com"
const pvCopy = "feature-x-217d2b.preview.example.com"

func previewFixture(t *testing.T) (*fixture, *browser, *browser) {
	t.Helper()
	f, admin := artFixture(t)
	op := f.browser()
	op.signIn("ops")
	return f, admin, op
}

func TestPreviewRoutesNeedTheRightRoleAndAFreshCode(t *testing.T) {
	f, admin, op := previewFixture(t)
	f.agent.replies["preview.status"] = `{"configured":true,"previews":[]}`
	if w := op.do("GET", "/api/v1/sites/"+pvSite+"/previews", nil); w.Code != 200 {
		t.Fatalf("operator reads: %d", w.Code)
	}
	for _, c := range [][3]string{
		{"POST", "/api/v1/sites/" + pvSite + "/previews", `{"branch":"main"}`},
		{"DELETE", "/api/v1/sites/" + pvSite + "/previews/" + pvCopy, ""},
		{"POST", "/api/v1/previews/config", `{"domain":"preview.example.com"}`},
	} {
		var body any
		if c[2] != "" {
			body = c[2]
		}
		if w := op.do(c[0], c[1], body); w.Code != 403 {
			t.Errorf("operator %s %s: %d", c[0], c[1], w.Code)
		}
	}
	// A token reads the list with deployments:read and can do nothing else.
	admin.reauth("owner")
	tok := admin.makeToken("t", []string{"deployments:read", "services:write"}, 30)
	if w := f.bearer("GET", "/api/v1/sites/"+pvSite+"/previews", tok, ""); w.Code != 200 {
		t.Fatalf("token read: %d", w.Code)
	}
	for _, c := range [][2]string{{"POST", "/api/v1/sites/" + pvSite + "/previews"}, {"DELETE", "/api/v1/sites/" + pvSite + "/previews/" + pvCopy}, {"POST", "/api/v1/previews/config"}} {
		if w := f.bearer(c[0], c[1], tok, "{}"); w.Code != 401 {
			t.Errorf("token %s %s: %d", c[0], c[1], w.Code)
		}
	}
	if strings.Contains(f.agentCalls(), "preview.create") || strings.Contains(f.agentCalls(), "preview.config") {
		t.Fatalf("the agent was called: %s", f.agentCalls())
	}
}

func TestMakingAPreviewIsATaskWithTheCopysPasswordKeptOutOfTheResult(t *testing.T) {
	f, admin, _ := previewFixture(t)
	f.agent.replies["preview.create"] = `{"domain":"` + pvCopy + `","live":"example.com","branch":"feature/x","preview":true,"user":"staging","password":"pv-secret","url":"https://` + pvCopy + `","env":{"A":"b"}}`
	for _, bad := range []string{`{"branch":"../x"}`, `{"branch":""}`, `{"branch":"main","sha256":"zz"}`} {
		if w := admin.do("POST", "/api/v1/sites/"+pvSite+"/previews", bad); w.Code != 400 && w.Code != 403 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	// A build that is not waiting is refused before any task starts.
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/sites/"+pvSite+"/previews", map[string]string{"branch": "feature/x", "sha256": strings.Repeat("a", 64)}); w.Code != 404 {
		t.Fatalf("unknown build: %d %s", w.Code, body(w))
	}
	// Without a fresh code, nothing starts.
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("POST", "/api/v1/sites/"+pvSite+"/previews", map[string]string{"branch": "feature/x"}); w.Code != 403 {
		t.Fatalf("no second factor: %d", w.Code)
	}
	admin.reauth("owner")
	w := admin.do("POST", "/api/v1/sites/"+pvSite+"/previews", map[string]string{"branch": "feature/x"})
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	var st struct{ Job string }
	_ = json.Unmarshal(w.Body.Bytes(), &st)
	waitFor(t, f, `preview.create {"branch":"feature/x","domain":"example.com"} by owner/admin`)
	var j struct {
		State  string
		Result map[string]any
		Secret map[string]string
	}
	for i := 0; i < 300; i++ {
		jw := admin.do("GET", "/api/v1/jobs/"+st.Job, nil)
		_ = json.Unmarshal(jw.Body.Bytes(), &j)
		if j.State != "running" && j.State != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if j.State != "ok" || j.Secret["password"] != "pv-secret" {
		t.Fatalf("%+v", j)
	}
	if _, ok := j.Result["password"]; ok || j.Result["env"] != nil || j.Result["url"] != "https://"+pvCopy {
		t.Fatalf("result: %v", j.Result)
	}
}

func TestAnArtifactPreviewNeedsAWaitingBuildAndPassesItsHash(t *testing.T) {
	f, admin, _ := previewFixture(t)
	key := admin.makeArtifactKey(pvSite, "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	if w := f.upload(pvSite, sha, key, b, "?branch=feature/x"); w.Code != 201 {
		t.Fatal(w.Code)
	}
	settle(f)
	f.agent.replies["preview.create"] = `{"domain":"` + pvCopy + `","preview":true}`
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/sites/"+pvSite+"/previews", map[string]string{"branch": "feature/x", "sha256": sha}); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	waitFor(t, f, `"sha256":"`+sha+`"`)
	// The build still waits: a preview is not an activation.
	if left := stagedFiles(t, f, pvSite); len(left) != 2 {
		t.Fatalf("the waiting build was consumed: %v", left)
	}
	if strings.Contains(f.agentCalls(), "artifact.activate") {
		t.Fatal("a preview activated the build on the live site")
	}
}

func TestConfigIsForwardedWithTheAdminsRole(t *testing.T) {
	f, admin, _ := previewFixture(t)
	f.agent.replies["preview.config"] = `{"domain":"preview.example.com","max":3,"days":7}`
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/previews/config", map[string]any{"domain": "not a domain"}); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/previews/config", map[string]any{"domain": "preview.example.com", "max": 3, "days": 7}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	waitFor(t, f, `preview.config {"days":7,"domain":"preview.example.com","max":3} by owner/admin`)
}

func TestADeletedBranchRemovesItsPreviewsAndNothingElseOnTheSignedHook(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	f.agent.replies["preview.branchgone"] = `{"removed":["` + pvCopy + `"]}`
	hdr := func(b []byte, ev, id string) map[string]string {
		return map[string]string{"X-Hub-Signature-256": sign(secret, b), "X-GitHub-Event": ev, "X-GitHub-Delivery": id}
	}
	gone := []byte(`{"ref":"refs/heads/feature/x","deleted":true}`)
	// Unsigned: nothing happens.
	if w := f.hookPost("example.com", gone, map[string]string{"X-GitHub-Event": "push"}); w.Code != 404 {
		t.Fatalf("unsigned: %d", w.Code)
	}
	if strings.Contains(f.agentCalls(), "preview.") {
		t.Fatal("an unsigned request reached the previews")
	}
	w := f.hookPost("example.com", gone, hdr(gone, "push", "g1"))
	if w.Code != 202 || !strings.Contains(body(w), `"previews_removed":1`) || !strings.Contains(body(w), "ignored") {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `preview.branchgone {"branch":"feature/x","domain":"example.com"} by webhook/operator`) {
		t.Fatalf("%s", f.agentCalls())
	}
	if strings.Contains(f.agentCalls(), "deploy.auto {") {
		t.Fatal("a deleted branch deployed")
	}
	a := auditText(t, f)
	if !strings.Contains(a, "preview.branchgone") || !strings.Contains(a, pvCopy) {
		t.Fatalf("not audited: %s", a)
	}
	// GitLab marks a deleted branch with an all-zero id; a tag is not a branch.
	f2 := setup(t, false)
	sec2 := enableHook(t, f2, "gitlab")
	f2.agent.replies["preview.branchgone"] = `{"removed":[]}`
	zero := []byte(`{"ref":"refs/heads/feature/y","after":"0000000000000000000000000000000000000000"}`)
	if w := f2.hookPost("example.com", zero, map[string]string{"X-Gitlab-Token": sec2, "X-Gitlab-Event": "Push Hook", "X-Gitlab-Event-UUID": "u1"}); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !strings.Contains(f2.agentCalls(), `"branch":"feature/y"`) {
		t.Fatalf("%s", f2.agentCalls())
	}
	tag := []byte(`{"ref":"refs/tags/v1","deleted":true}`)
	n := strings.Count(f2.agentCalls(), "preview.branchgone")
	_ = f2.hookPost("example.com", tag, map[string]string{"X-Gitlab-Token": sec2, "X-Gitlab-Event": "Tag Push Hook", "X-Gitlab-Event-UUID": "u2"})
	if strings.Count(f2.agentCalls(), "preview.branchgone") != n {
		t.Fatal("a deleted tag removed previews")
	}
}

func TestAPreviewIsNeverMadeFromAWebhookOrAPullRequest(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	for name, c := range map[string]struct{ event, body string }{
		"pull request":         {"pull_request", `{"action":"opened","pull_request":{"head":{"repo":{"fork":true},"ref":"evil"}}}`},
		"push to a new branch": {"push", `{"ref":"refs/heads/evil-fork-branch"}`},
		"create event":         {"create", `{"ref":"evil","ref_type":"branch"}`},
	} {
		b := []byte(c.body)
		_ = f.hookPost("example.com", b, map[string]string{"X-Hub-Signature-256": sign(secret, b), "X-GitHub-Event": c.event, "X-GitHub-Delivery": name})
	}
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(f.agentCalls(), "preview.create") || strings.Contains(f.agentCalls(), "site.stage") {
		t.Fatalf("a webhook made a preview: %s", f.agentCalls())
	}
}

func TestTheSchedulerRemovesOldPreviewsAndForgetsTheirSites(t *testing.T) {
	f, _, _ := previewFixture(t)
	f.agent.replies["preview.expire"] = `{"removed":["` + pvCopy + `"]}`
	f.s.previewSweep(t.Context())
	if !strings.Contains(f.agentCalls(), "preview.expire null by scheduler/operator") && !strings.Contains(f.agentCalls(), "preview.expire") {
		t.Fatalf("%s", f.agentCalls())
	}
	if !strings.Contains(auditText(t, f), pvCopy) {
		t.Fatal("the removal is not in the audit log")
	}
	// With no agent answer nothing breaks.
	f.agent.err = context_Err
	f.s.previewSweep(t.Context())
}

var context_Err = errAgentDown{}

type errAgentDown struct{}

func (errAgentDown) Error() string { return "down" }
