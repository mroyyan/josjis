package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

// stepAgent answers by action name, records every call and can fail one action.
type stepAgent struct {
	mu      sync.Mutex
	calls   []string
	answers map[string]string
	failOn  string
	failErr error
}

func (a *stepAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(params)
	a.calls = append(a.calls, action+" "+string(b)+" by "+actor.User+"/"+actor.Role)
	if a.failOn == action {
		if a.failErr != nil {
			return nil, a.failErr
		}
		return nil, errors.New("boom")
	}
	if r, ok := a.answers[action]; ok {
		return json.RawMessage(r), nil
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func (a *stepAgent) names() []string {
	var out []string
	for _, c := range a.calls {
		out = append(out, strings.SplitN(c, " ", 2)[0])
	}
	return out
}

const syncPackID = "0123456789abcdef0123456789abcdef"

func syncAgents() (src, dst *stepAgent) {
	piece := base64.StdEncoding.EncodeToString([]byte("PIECE"))
	src = &stepAgent{answers: map[string]string{
		"sitesync.pack": `{"id":"` + syncPackID + `","meta":{"domain":"blog.example.com","kind":"php","tree_sha256":"` + strings.Repeat("a", 64) + `"}}`,
		"sitesync.read": `{"data":"` + piece + `","eof":true}`,
	}}
	dst = &stepAgent{answers: map[string]string{
		"sitesync.receive": `{"domain":"blog.example.com","release":"20260101-000000","verified":true,"files":3,"bytes":42,"skipped":1}`,
	}}
	return
}

func TestSyncPushCopiesInOrderThenReceivesAndAlwaysCleansUp(t *testing.T) {
	src, dst := syncAgents()
	out, err := runSyncPush(context.Background(), src, dst, wire.Actor{User: "scheduler", Role: "operator"}, 0, "blog.example.com", true)
	if err != nil || !strings.Contains(string(out), `"verified":true`) {
		t.Fatalf("%s %v", out, err)
	}
	if got := strings.Join(src.names(), ","); got != "sitesync.pack,sitesync.read,sitesync.discard" {
		t.Fatalf("source: %s", got)
	}
	if got := strings.Join(dst.names(), ","); got != "sitesync.write,sitesync.write,sitesync.receive,sitesync.discard" {
		t.Fatalf("target: %s", got)
	}
	if !strings.Contains(src.calls[0], `{"domain":"blog.example.com","uploads":true}`) {
		t.Fatalf("%s", src.calls[0])
	}
	if !strings.Contains(dst.calls[len(dst.calls)-2], `"domain":"blog.example.com"`) || !strings.Contains(dst.calls[len(dst.calls)-2], syncPackID) {
		t.Fatalf("%s", dst.calls[len(dst.calls)-2])
	}
	// The meta travels as the second write.
	if !strings.Contains(dst.calls[1], `"part":"meta"`) {
		t.Fatalf("%s", dst.calls[1])
	}
}

func TestSyncPushStopsAtTheFailingStepAndStillDiscardsThePacks(t *testing.T) {
	for _, step := range []string{"sitesync.pack", "sitesync.read", "sitesync.write", "sitesync.receive"} {
		src, dst := syncAgents()
		if step == "sitesync.pack" || step == "sitesync.read" {
			src.failOn = step
		} else {
			dst.failOn = step
		}
		_, err := runSyncPush(context.Background(), src, dst, wire.Actor{}, 0, "blog.example.com", false)
		if err == nil {
			t.Fatalf("%s: no error", step)
		}
		s, d := strings.Join(src.names(), ","), strings.Join(dst.names(), ",")
		if step == "sitesync.pack" {
			if s != "sitesync.pack" || d != "" {
				t.Errorf("%s: %s | %s", step, s, d)
			}
			continue
		}
		// Once a pack exists, both sides are told to remove it, and the target never receives a half copy.
		if !strings.HasSuffix(s, "sitesync.discard") || !strings.HasSuffix(d, "sitesync.discard") {
			t.Errorf("%s: no cleanup: %s | %s", step, s, d)
		}
		if step != "sitesync.receive" && strings.Contains(d, "sitesync.receive") {
			t.Errorf("%s: the target was asked to receive after a failure", step)
		}
	}
	// Answers that make no sense.
	for _, bad := range []string{`{}`, `not json`, `{"id":"x"}`, `{"meta":{}}`} {
		src, dst := syncAgents()
		src.answers["sitesync.pack"] = bad
		if _, err := runSyncPush(context.Background(), src, dst, wire.Actor{}, 0, "blog.example.com", false); err == nil || len(dst.calls) != 0 {
			t.Errorf("%s: %v %v", bad, err, dst.calls)
		}
	}
	src, dst := syncAgents()
	src.answers["sitesync.read"] = `{"data":"!!","eof":true}`
	if _, err := runSyncPush(context.Background(), src, dst, wire.Actor{}, 0, "blog.example.com", false); err == nil || strings.Contains(strings.Join(dst.names(), ","), "receive") {
		t.Fatalf("damaged piece: %v", err)
	}
}

func TestSyncDueByIntervalAndRetriesFailuresSooner(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	plans := map[string]SyncPlan{
		"new.example.com":     {Enabled: true, Target: "b", EveryHours: 6},
		"fresh.example.com":   {Enabled: true, Target: "b", EveryHours: 6},
		"stale.example.com":   {Enabled: true, Target: "b", EveryHours: 6},
		"failed.example.com":  {Enabled: true, Target: "b", EveryHours: 24},
		"failed2.example.com": {Enabled: true, Target: "b", EveryHours: 24},
		"off.example.com":     {Enabled: false, Target: "b", EveryHours: 1},
		"bad.example.com":     {Enabled: true, Target: "b", EveryHours: 3},
		"local.example.com":   {Enabled: true, Target: "local", EveryHours: 1},
		"../etc":              {Enabled: true, Target: "b", EveryHours: 1},
	}
	results := map[string]SyncResult{
		"fresh.example.com":   {At: now.Add(-time.Hour).Unix(), OK: true},
		"stale.example.com":   {At: now.Add(-7 * time.Hour).Unix(), OK: true},
		"failed.example.com":  {At: now.Add(-31 * time.Minute).Unix()},
		"failed2.example.com": {At: now.Add(-10 * time.Minute).Unix()},
	}
	if got := strings.Join(dueSyncs(plans, results, now), ","); got != "failed.example.com,new.example.com,stale.example.com" {
		t.Fatalf("%s", got)
	}
}

func TestSyncPlanValidation(t *testing.T) {
	for _, p := range []SyncPlan{{Target: "b", EveryHours: 0}, {Target: "b", EveryHours: 5}, {Target: "b", EveryHours: -1}, {Target: "", EveryHours: 6}, {Target: "local", EveryHours: 6}} {
		if p.validate() == nil {
			t.Errorf("%+v accepted", p)
		}
	}
	for _, h := range []int{1, 6, 12, 24} {
		if err := (SyncPlan{Target: "b", EveryHours: h}).validate(); err != nil {
			t.Error(err)
		}
	}
}

// syncRouteFixture has a local agent that can pack, an "alpha" server that
// receives, and signed-in users.
func syncRouteFixture(t *testing.T, alpha map[string]string) (*fixture, *stepAgent, *browser, *browser, *browser) {
	t.Helper()
	f := withRemote(t)
	src, _ := syncAgents()
	src.answers["site.list"] = `{"sites":[{"domain":"blog.example.com","kind":"php"},{"domain":"api.example.com","kind":"proxy"}]}`
	f.s.cfg.Agent = src
	f.remoteAnswers = alpha
	addr, fp := f.remoteServer(t, "alpha")
	admin, ops, viewer := f.browser(), f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	viewer.signIn("reader")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	return f, src, admin, ops, viewer
}

func TestSyncRoutesNeedTheRightRolesAndASecondFactor(t *testing.T) {
	f, src, admin, ops, viewer := syncRouteFixture(t, nil)
	p := "/api/v1/sites/blog.example.com/sync"
	plan := map[string]any{"enabled": true, "target": "alpha", "every_hours": 6}
	if w := viewer.do("GET", p, nil); w.Code != 403 {
		t.Errorf("viewer GET: %d", w.Code)
	}
	if w := ops.do("GET", p, nil); w.Code != 200 {
		t.Errorf("operator GET: %d", w.Code)
	}
	for _, c := range [][2]string{{"PUT", p}, {"POST", p + "/run"}, {"DELETE", p + "/copy"}} {
		if w := ops.do(c[0], c[1], plan); w.Code != 403 {
			t.Errorf("operator %s %s: %d", c[0], c[1], w.Code)
		}
	}
	// Admin without a fresh second factor.
	f.now2()
	f.now2()
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("PUT", p, plan); w.Code != 403 {
		t.Errorf("no reauth PUT: %d %s", w.Code, body(w))
	}
	admin.reauthed("owner")
	for _, bad := range []map[string]any{
		{"enabled": true, "target": "local", "every_hours": 6}, {"enabled": true, "target": "", "every_hours": 6}, {"enabled": true, "target": "nope", "every_hours": 6},
		{"enabled": true, "target": "alpha", "every_hours": 5}, {"enabled": true, "target": "alpha"}, {"enabled": true, "target": "alpha", "every_hours": 6, "extra": 1},
		{"enabled": true, "target": "alpha", "every_hours": "6"}, {"enabled": true, "target": "../../etc", "every_hours": 6},
	} {
		if w := admin.do("PUT", p, bad); w.Code != 400 {
			t.Errorf("%v: %d %s", bad, w.Code, body(w))
		}
	}
	// A site with no files, a site that does not exist, a bad domain.
	if w := admin.do("PUT", "/api/v1/sites/api.example.com/sync", plan); w.Code != 404 {
		t.Errorf("proxy site: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/sites/nope.example.com/sync", plan); w.Code != 404 {
		t.Errorf("unknown site: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/sites/..%2Fetc/sync", plan); w.Code != 404 && w.Code != 400 {
		t.Errorf("bad domain: %d", w.Code)
	}
	if w := admin.do("POST", p+"/run", nil); w.Code != 400 {
		t.Errorf("run before a plan: %d", w.Code)
	}
	if w := admin.do("PUT", p, plan); w.Code != 200 {
		t.Fatalf("PUT: %d %s", w.Code, body(w))
	}
	// A selected remote server is refused: sync is set where the site lives.
	if w := admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := admin.do("PUT", p, plan); w.Code != 409 {
		t.Errorf("remote selected: %d", w.Code)
	}
	if w := admin.do("POST", p+"/run", nil); w.Code != 409 {
		t.Errorf("remote selected run: %d", w.Code)
	}
	_ = src
	// The audit log has the change, with no file names or secrets in it.
	if w := admin.do("GET", "/api/v1/audit", nil); !strings.Contains(body(w), "sitesync.schedule") {
		t.Errorf("not audited: %s", body(w))
	}
}

func TestSyncRunPushesToTheTargetAndRecordsTheVerifiedResult(t *testing.T) {
	var got []sent
	var mu sync.Mutex
	old := syncNotify
	syncNotify = func(s *Server, event, subject, text string) {
		mu.Lock()
		got = append(got, sent{event, subject, text})
		mu.Unlock()
	}
	defer func() { syncNotify = old }()
	f, src, admin, _, _ := syncRouteFixture(t, map[string]string{"sitesync.receive": `{"release":"20260101-000000","files":3,"bytes":42,"verified":true,"skipped":1}`,
		"sitesync.list": `{"copies":[{"domain":"blog.example.com","current":"20260101-000000","releases":[{"id":"20260101-000000","current":true}]}]}`})
	p := "/api/v1/sites/blog.example.com/sync"
	if w := admin.do("PUT", p, map[string]any{"enabled": false, "target": "alpha", "every_hours": 24, "uploads": true}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	w := admin.do("POST", p+"/run", nil)
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
			break
		}
	}
	if j := body(admin.do("GET", "/api/v1/jobs/"+id, nil)); !strings.Contains(j, `"state":"ok"`) {
		t.Fatalf("%s", j)
	}
	if !strings.Contains(strings.Join(src.calls, "\n"), `sitesync.pack {"domain":"blog.example.com","uploads":true} by owner/admin`) {
		t.Fatalf("%v", src.calls)
	}
	f.remoteMu.Lock()
	rc := strings.Join(f.remoteCalls, "\n")
	f.remoteMu.Unlock()
	if !strings.Contains(rc, "alpha: sitesync.receive") || !strings.Contains(rc, "by owner/admin") {
		t.Fatalf("the target did not receive as the user:\n%s", rc)
	}
	res := f.s.syncResults(context.Background())["blog.example.com"]
	if !res.OK || !res.Verified || res.Release != "20260101-000000" || res.Files != 3 || !res.Manual || res.Target != "alpha" {
		t.Fatalf("%+v", res)
	}
	if len(got) != 0 {
		t.Fatalf("an alert for a success: %v", got)
	}
	// GET shows the plan, the last result and what the target says it holds.
	b := body(admin.do("GET", p, nil))
	if !strings.Contains(b, `"verified":true`) || !strings.Contains(b, `"current":"20260101-000000"`) || !strings.Contains(b, `"alpha"`) {
		t.Fatalf("%s", b)
	}
	// Deleting the copy asks the target to drop it.
	if w := admin.do("DELETE", p+"/copy", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	f.remoteMu.Lock()
	rc = strings.Join(f.remoteCalls, "\n")
	f.remoteMu.Unlock()
	if !strings.Contains(rc, `alpha: sitesync.drop {"domain":"blog.example.com"}`) {
		t.Fatal(rc)
	}
	if _, ok := f.s.syncResults(context.Background())["blog.example.com"]; ok {
		t.Fatal("the result of a deleted copy was kept")
	}
}

func TestSyncFailuresAreRecordedAndAlertOnlyOncePerStreak(t *testing.T) {
	var got []sent
	var mu sync.Mutex
	old := syncNotify
	syncNotify = func(s *Server, event, subject, text string) {
		mu.Lock()
		got = append(got, sent{event, subject, text})
		mu.Unlock()
	}
	defer func() { syncNotify = old }()
	// The target answers receive without confirming verification: not a success.
	f, src, _, _, _ := syncRouteFixture(t, map[string]string{"sitesync.receive": `{"release":"x","files":1}`})
	ctx := context.Background()
	if err := f.s.saveScanMap(ctx, syncPlansKey, map[string]SyncPlan{"blog.example.com": {Enabled: true, Target: "alpha", EveryHours: 1}}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(f.db.Now().Unix()+10, 0)
	f.s.syncTick(ctx, now)
	r := f.s.syncResults(ctx)["blog.example.com"]
	if r.OK || r.Error == "" || r.Verified {
		t.Fatalf("%+v", r)
	}
	if len(got) != 1 || got[0].event != "sync.failed" || got[0].subject != "blog.example.com" {
		t.Fatalf("%v", got)
	}
	// Retried after half an hour (not an hour), failing again: no second alert.
	f.s.syncTick(ctx, now.Add(10*time.Minute))
	if strings.Count(strings.Join(src.names(), ","), "sitesync.pack") != 1 {
		t.Fatalf("retried too soon: %v", src.names())
	}
	f.s.syncTick(ctx, now.Add(31*time.Minute))
	if strings.Count(strings.Join(src.names(), ","), "sitesync.pack") != 2 {
		t.Fatalf("not retried: %v", src.names())
	}
	if len(got) != 1 {
		t.Fatalf("alerted again in the same streak: %v", got)
	}
	// A pack that cannot be made at the source: the failure message is the agent's, not a stack trace.
	src.failOn, src.failErr = "sitesync.pack", &agentclient.RemoteError{Code: "failed", Message: "the site's files could not be read as the site's own user"}
	f.s.syncTick(ctx, now.Add(70*time.Minute))
	if r := f.s.syncResults(ctx)["blog.example.com"]; !strings.Contains(r.Error, "could not be read") {
		t.Fatalf("%+v", r)
	}
	// The target is removed while a plan points at it.
	if ok, _ := f.db.DeleteServer(ctx, "alpha"); !ok {
		t.Fatal("not deleted")
	}
	src.failOn = ""
	f.s.syncTick(ctx, now.Add(2*time.Hour))
	if r := f.s.syncResults(ctx)["blog.example.com"]; !strings.Contains(r.Error, "not registered") {
		t.Fatalf("%+v", r)
	}
}

// The release rows use the names sitesync.list answers with: a real server
// showed "undefined files" when the page read r.files instead of r.count.
func TestSyncPageReadsTheListsOwnFieldNames(t *testing.T) {
	b, err := fs.ReadFile(staticFS, "static/sitesync.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{"r.count", "r.bytes", "r.live", "r.skipped"} {
		if !strings.Contains(js, want) {
			t.Errorf("the page does not read %s", want)
		}
	}
	if strings.Contains(js, "r.files") {
		t.Error("the page reads r.files, which the list does not have")
	}
}
