package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
)

func TestRedisInstanceRoutesAreAdminOnlyAndTyped(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	base := "/api/v1/sites/blog.example.com/redis/instance"
	for _, path := range []string{"/api/v1/redis/instances", base} {
		if w := viewer.do("GET", path, nil); w.Code != 403 {
			t.Errorf("viewer %s: %d", path, w.Code)
		}
		if w := op.do("GET", path, nil); w.Code != 403 {
			t.Errorf("operator %s: %d", path, w.Code)
		}
		if w := admin.do("GET", path, nil); w.Code != 200 {
			t.Errorf("admin %s: %d %s", path, w.Code, body(w))
		}
	}
	if !strings.Contains(f.agentCalls(), `redis.instance.status {} by owner/admin`) || !strings.Contains(f.agentCalls(), `redis.instance.status {"domain":"blog.example.com"} by owner/admin`) {
		t.Errorf("status not forwarded:\n%s", f.agentCalls())
	}
	if w := admin.do("GET", "/api/v1/sites/bad%20domain/redis/instance", nil); w.Code != 404 {
		t.Errorf("bad domain: %d", w.Code)
	}
	if w := op.do("POST", base, map[string]any{"enabled": true}); w.Code != 403 {
		t.Errorf("operator change: %d", w.Code)
	}
	// Unknown fields stop at the panel: a path, a user or a socket cannot be chosen.
	for _, b := range []string{`{"enabled":true,"socket":"/etc/passwd"}`, `{"enabled":true,"user":"root"}`, `{"enabled":true,"memory_mb":"32"}`, `{"enabled":true,"maxmemory":"0"}`} {
		if w := admin.do("POST", base, b); w.Code != 400 {
			t.Errorf("%s: %d", b, w.Code)
		}
	}
	// Creating parameters make no sense when removing.
	if w := admin.do("POST", base, map[string]any{"enabled": false, "memory_mb": 64}); w.Code != 400 {
		t.Errorf("remove with a size: %d", w.Code)
	}
}

func TestRedisInstanceChangesRunAsTasksWithAFreshCode(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	path := "/api/v1/sites/blog.example.com/redis/instance"
	if w := admin.do("POST", path, map[string]any{"enabled": true}); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("without a fresh code: %d %s", w.Code, body(w))
	}
	f.now2()
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 200 {
		t.Fatalf("reauth: %d", w.Code)
	}
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"enabled": true, "memory_mb": 32}, `redis.instance.create {"domain":"blog.example.com","force":false,"memory_mb":32} by owner/admin`},
		{map[string]any{"enabled": false}, `redis.instance.remove {"domain":"blog.example.com"} by owner/admin`},
	} {
		w := admin.do("POST", path, c.body)
		if w.Code != 202 {
			t.Fatalf("%v: %d %s", c.body, w.Code, body(w))
		}
		id := jobID(t, body(w))
		for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
				break
			}
		}
		if !strings.Contains(f.agentCalls(), c.want) {
			t.Errorf("not forwarded as %s:\n%s", c.want, f.agentCalls())
		}
	}
}

func TestRedisInstanceWatchdog(t *testing.T) {
	f := setup(t, false)
	ag := &unstickAgent{answers: []any{
		&agentclient.RemoteError{Code: actions.CodeUnknown, Message: "an agent without instances"},
		`{"instances":[]}`,
		`{"instances":[{"domain":"a.example.com","result":"ok"},{"domain":"b.example.com","result":"ok"}]}`,
		`{"instances":[{"domain":"a.example.com","result":"unstuck"},{"domain":"b.example.com","result":"ok"}]}`,
		`{"instances":[{"domain":"a.example.com","result":"restarted"},{"domain":"b.example.com","result":"failed"}]}`,
		`{"instances":[{"domain":"a.example.com","result":"ok"},{"domain":"b.example.com","result":"failed"}]}`,
		`{"instances":[{"domain":"a.example.com","result":"down"},{"domain":"b.example.com","result":"ok"}]}`,
		`{"instances":[{"domain":"a.example.com","result":"ok"}]}`,
	}}
	f.s.cfg.Agent = ag
	var evs []string
	old := redisWatchNotify
	redisWatchNotify = func(_ *Server, event, subject, text string) { evs = append(evs, event+" "+subject) }
	t.Cleanup(func() { redisWatchNotify = old })
	step := func(want string) {
		t.Helper()
		before := len(evs)
		f.s.redisInstWatchTick(context.Background())
		got := strings.Join(evs[before:], ",")
		if got != want {
			t.Fatalf("events %q, want %q", got, want)
		}
	}
	step("")                                                    // an older agent: silent
	step("")                                                    // no instances
	step("")                                                    // all fine
	step("redis.stuck a.example.com")                           // a script killed in a's instance
	step("redis.stuck a.example.com,redis.stuck b.example.com") // a restarted; b could not be freed (first report)
	step("")                                                    // b still blocked: no repeat
	step("redis.unstuck b.example.com")                         // b answers again
	step("")                                                    // b's instance is gone
	for i, c := range ag.calls {
		if c != "redis.instance.unstick {}" || ag.actors[i].User != "scheduler" || ag.actors[i].Role != "operator" {
			t.Fatalf("call %d: %q %v", i, c, ag.actors[i])
		}
	}
	if len(f.s.redisWatch.inst) != 1 {
		t.Errorf("the map of removed instances is not cleaned: %v", f.s.redisWatch.inst)
	}
	entries, _ := f.db.AuditList(context.Background(), 50)
	n := 0
	for _, e := range entries {
		if e.Action == "redis.instance.unstick" {
			n++
		}
	}
	if n != 4 {
		t.Fatalf("audit entries: %d", n)
	}
}
