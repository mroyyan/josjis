package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAutoHealSkipsAServiceInMaintenanceUntilResumed(t *testing.T) {
	f, ag, _ := healFixture(t, map[string]string{"nginx": "inactive", "redis": "inactive"}, "nginx", "redis")
	ag.restartFix = true
	admin, op := f.browser(), f.browser()
	admin.signIn("owner")
	op.signIn("ops")
	if w := op.do("PUT", "/api/v1/autoheal/pause", map[string]any{"service": "nginx", "paused": true}); w.Code != 403 {
		t.Fatalf("operator paused: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/autoheal/pause", map[string]any{"service": "sshd", "paused": true}); w.Code != 400 {
		t.Fatalf("unknown service paused: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/autoheal/pause", map[string]any{"service": "nginx", "paused": true}); w.Code != 200 {
		t.Fatalf("pause: %d %s", w.Code, body(w))
	}
	f.s.healTick(context.Background(), time.Unix(1000, 0))
	for _, c := range ag.calls {
		if strings.Contains(c, "nginx") && strings.HasPrefix(c, "service.") {
			t.Fatalf("touched a paused service: %s", c)
		}
	}
	if ag.restarts != 1 { // redis only
		t.Fatalf("restarts %d", ag.restarts)
	}
	var out struct {
		Services []healRow `json:"services"`
	}
	_ = json.Unmarshal(op.do("GET", "/api/v1/autoheal", nil).Body.Bytes(), &out)
	seenRow := false
	for _, r := range out.Services {
		if r.Service == "nginx" {
			seenRow = true
			if !r.Paused {
				t.Fatal("row does not show the pause")
			}
		}
	}
	if !seenRow {
		t.Fatal("no nginx row")
	}
	// Restarting it from the panel ends the maintenance state.
	if w := admin.do("POST", "/api/v1/services/nginx/restart", nil); w.Code != 200 {
		t.Fatalf("restart: %d %s", w.Code, body(w))
	}
	if f.s.loadPaused(context.Background())["nginx"] {
		t.Fatal("still paused after a start from the panel")
	}
	ag.state["nginx"] = "failed"
	ag.restarts = 0
	f.s.healTick(context.Background(), time.Unix(2000, 0))
	if ag.restarts != 1 {
		t.Fatalf("auto-heal did not take over again: %d", ag.restarts)
	}
	// Explicit resume.
	admin.do("PUT", "/api/v1/autoheal/pause", map[string]any{"service": "nginx", "paused": true})
	admin.do("PUT", "/api/v1/autoheal/pause", map[string]any{"service": "nginx", "paused": false})
	if f.s.loadPaused(context.Background())["nginx"] {
		t.Fatal("resume did not clear it")
	}
	list, _ := f.db.AuditList(context.Background(), 50)
	seen := map[string]bool{}
	for _, e := range list {
		seen[e.Action] = true
	}
	if !seen["autoheal.pause"] || !seen["autoheal.resume"] {
		t.Fatalf("pause and resume are not audited: %v", seen)
	}
}

func TestAutoHealWaitsWhileAComponentJobRuns(t *testing.T) {
	f, ag, _ := healFixture(t, map[string]string{"nginx": "inactive"}, "nginx")
	jb, ok := f.s.jobs.begin("component.remove", "nginx", time.Now())
	if !ok {
		t.Fatal("begin")
	}
	f.s.healTick(context.Background(), time.Unix(1000, 0))
	if len(ag.calls) != 0 {
		t.Fatalf("acted during a job: %v", ag.calls)
	}
	f.s.jobs.finish(jb.ID, time.Now(), "")
	f.s.healTick(context.Background(), time.Unix(1060, 0))
	if ag.restarts != 1 {
		t.Fatalf("did not resume after the job: %d", ag.restarts)
	}
}
