package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/wire"
)

// healAgent answers component.list, service.status and service.restart from a
// table of states and records every call.
type healAgent struct {
	mu          sync.Mutex
	state       map[string]string
	restartFix  bool // a restart brings the service back
	restartErr  error
	calls       []string
	restarts    int
	badActors   []string
	installedID []string
}

func (a *healAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(params)
	a.calls = append(a.calls, action+" "+string(b))
	if actor.User != "scheduler" || actor.Role != "operator" {
		a.badActors = append(a.badActors, actor.User+"/"+actor.Role)
	}
	var p struct{ Service string }
	_ = json.Unmarshal(b, &p)
	switch action {
	case "component.list":
		var parts []string
		for _, id := range a.installedID {
			parts = append(parts, fmt.Sprintf(`{"id":%q,"installed":true}`, id))
		}
		return json.RawMessage(`{"components":[` + strings.Join(parts, ",") + `]}`), nil
	case "service.status":
		return json.RawMessage(fmt.Sprintf(`{"service":%q,"state":%q}`, p.Service, a.state[p.Service])), nil
	case "service.restart":
		a.restarts++
		if a.restartErr != nil {
			return nil, a.restartErr
		}
		if a.restartFix {
			a.state[p.Service] = "active"
		}
		return json.RawMessage(`{"result":"restarted"}`), nil
	}
	return nil, errors.New("unexpected action " + action)
}

type healEvent struct{ event, subject string }

func healFixture(t *testing.T, state map[string]string, rules ...string) (*fixture, *healAgent, *[]healEvent) {
	t.Helper()
	f := setup(t, false)
	ag := &healAgent{state: state, installedID: []string{"nginx", "mariadb", "redis", "php8.3"}}
	f.s.cfg.Agent = ag
	var evs []healEvent
	oldN, oldS := healNotify, healSettle
	healNotify = func(_ *Server, event, subject, text string) { evs = append(evs, healEvent{event, subject}) }
	healSettle = 0
	t.Cleanup(func() { healNotify, healSettle = oldN, oldS })
	if len(rules) > 0 {
		m := map[string]bool{}
		for _, r := range rules {
			m[r] = true
		}
		b, _ := json.Marshal(healConfig{Services: m})
		if err := f.db.SetSetting(context.Background(), healKey, b); err != nil {
			t.Fatal(err)
		}
	}
	return f, ag, &evs
}

func TestAutoHealIsOffByDefault(t *testing.T) {
	f, ag, evs := healFixture(t, map[string]string{"nginx": "failed"})
	f.s.healTick(context.Background(), time.Unix(1000, 0))
	if len(ag.calls) != 0 || len(*evs) != 0 {
		t.Fatalf("no rule is on, yet: %v %v", ag.calls, *evs)
	}
}

func TestAutoHealRestartsAndReportsHealing(t *testing.T) {
	f, ag, evs := healFixture(t, map[string]string{"nginx": "failed", "mariadb": "failed"}, "nginx")
	ag.restartFix = true
	f.s.healTick(context.Background(), time.Unix(1000, 0))
	if ag.restarts != 1 {
		t.Fatalf("restarts: %d, calls %v", ag.restarts, ag.calls)
	}
	for _, c := range ag.calls {
		if strings.Contains(c, "mariadb") {
			t.Fatalf("touched a service that has no rule: %s", c)
		}
	}
	if len(ag.badActors) != 0 {
		t.Fatalf("calls were not made as the scheduler operator: %v", ag.badActors)
	}
	if len(*evs) != 2 || (*evs)[0] != (healEvent{"service.down", "nginx"}) || (*evs)[1] != (healEvent{"service.healed", "nginx"}) {
		t.Fatalf("events: %v", *evs)
	}
	// Each attempt is in the audit log.
	list, _ := f.db.AuditList(context.Background(), 20)
	found := false
	for _, e := range list {
		if e.Action == "autoheal.restart" && e.Actor == "scheduler" && e.Target == "nginx" && e.Result == "ok" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the restart was not audited: %+v", list)
	}
	// Healthy again: nothing more happens.
	n := ag.restarts
	f.s.healTick(context.Background(), time.Unix(1060, 0))
	if ag.restarts != n || len(*evs) != 2 {
		t.Fatal("acted on a healthy service")
	}
}

func TestAutoHealStopsAfterThreeAttemptsWithBackoff(t *testing.T) {
	f, ag, evs := healFixture(t, map[string]string{"redis": "inactive"}, "redis")
	ctx := context.Background()
	at := time.Unix(1000, 0)
	f.s.healTick(ctx, at) // attempt 1
	f.s.healTick(ctx, at.Add(60*time.Second))
	if ag.restarts != 1 {
		t.Fatalf("restarted again inside the backoff: %d", ag.restarts)
	}
	f.s.healTick(ctx, at.Add(2*time.Minute)) // attempt 2
	f.s.healTick(ctx, at.Add(4*time.Minute))
	if ag.restarts != 2 {
		t.Fatalf("attempt 2/3 timing: %d", ag.restarts)
	}
	f.s.healTick(ctx, at.Add(7*time.Minute)) // attempt 3, then give up
	if ag.restarts != 3 {
		t.Fatalf("attempts: %d", ag.restarts)
	}
	for i := 0; i < 30; i++ { // it stays stopped: never a fourth try, even after the window
		f.s.healTick(ctx, at.Add(time.Duration(8+i*2)*time.Minute))
	}
	if ag.restarts != 3 {
		t.Fatalf("more than three attempts: %d", ag.restarts)
	}
	want := []healEvent{{"service.down", "redis"}, {"service.heal_failed", "redis"}}
	if len(*evs) != 2 || (*evs)[0] != want[0] || (*evs)[1] != want[1] {
		t.Fatalf("events: %v", *evs)
	}
	// Once it runs again (by hand), the latch is released and the recovery is reported.
	ag.state["redis"] = "active"
	f.s.healTick(ctx, at.Add(2*time.Hour))
	if got := (*evs)[len(*evs)-1]; got.event != "service.healed" {
		t.Fatalf("events: %v", *evs)
	}
	ag.state["redis"] = "failed"
	f.s.healTick(ctx, at.Add(3*time.Hour))
	if ag.restarts != 4 {
		t.Fatalf("a new outage must get new attempts: %d", ag.restarts)
	}
}

func TestAutoHealFailedRestartCountsAndIgnoresTransientStates(t *testing.T) {
	f, ag, _ := healFixture(t, map[string]string{"nginx": "activating", "redis": "unknown"}, "nginx", "redis")
	ag.restartErr = errors.New("boom")
	f.s.healTick(context.Background(), time.Unix(1000, 0))
	if ag.restarts != 0 {
		t.Fatalf("restarted a service that is starting or unknown: %d", ag.restarts)
	}
	ag.state["nginx"] = "failed"
	f.s.healTick(context.Background(), time.Unix(1060, 0))
	if ag.restarts != 1 {
		t.Fatalf("restarts %d", ag.restarts)
	}
	list, _ := f.db.AuditList(context.Background(), 20)
	if len(list) == 0 || list[0].Action != "autoheal.restart" || list[0].Result != "failed" {
		t.Fatalf("a failed attempt must be audited: %+v", list)
	}
}

func TestAutoHealSkipsUninstalledServices(t *testing.T) {
	f, ag, _ := healFixture(t, map[string]string{"caddy": "inactive"}, "caddy")
	f.s.healTick(context.Background(), time.Unix(1000, 0))
	if ag.restarts != 0 {
		t.Fatal("restarted a service whose component is not installed")
	}
}

func TestAutoHealOnlyKnowsTheFixedList(t *testing.T) {
	list := healServices()
	for _, want := range []string{"nginx", "caddy", "apache", "mariadb", "postgresql", "redis", "crowdsec", "php8.3-fpm"} {
		if _, ok := list[want]; !ok {
			t.Errorf("%s missing from the heal list", want)
		}
	}
	for _, not := range []string{"docker", "keepalived", "crowdsec-bouncer", "mysql", "mongodb", "sshd", "josjis"} {
		if _, ok := list[not]; ok {
			t.Errorf("%s must not be auto-healed", not)
		}
	}
	// A stored rule outside the list is dropped when read.
	f := setup(t, false)
	_ = f.db.SetSetting(context.Background(), healKey, []byte(`{"services":{"sshd":true,"docker":true,"nginx":true}}`))
	got := f.s.loadHeal(context.Background())
	if len(got.Services) != 1 || !got.Services["nginx"] {
		t.Fatalf("loaded %v", got.Services)
	}
}

func TestAutoHealSettingsAreAdminOnlyAndAudited(t *testing.T) {
	f, _, _ := healFixture(t, map[string]string{})
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	if w := op.do("PUT", "/api/v1/autoheal", map[string]any{"services": map[string]bool{"nginx": true}}); w.Code != 403 {
		t.Fatalf("operator changed rules: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/autoheal", map[string]any{"services": map[string]bool{"sshd": true}}); w.Code != 400 {
		t.Fatalf("unknown service accepted: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/autoheal", map[string]any{"services": map[string]bool{"nginx": true, "redis": false}}); w.Code != 200 {
		t.Fatalf("set: %d %s", w.Code, body(w))
	}
	w := op.do("GET", "/api/v1/autoheal", nil)
	if w.Code != 200 {
		t.Fatalf("get: %d %s", w.Code, body(w))
	}
	var out struct {
		Services []healRow `json:"services"`
		Max      int       `json:"max_attempts"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	on := 0
	for _, r := range out.Services {
		if r.Enabled {
			on++
			if r.Service != "nginx" || !r.Installed {
				t.Errorf("row %+v", r)
			}
		}
	}
	if on != 1 || out.Max != 3 {
		t.Fatalf("rows %+v max %d", out.Services, out.Max)
	}
	// A token cannot reach it.
	admin.reauth("owner")
	tok := admin.makeToken("all", []string{"services:write", "system:read"}, 30)
	if w := f.bearer("GET", "/api/v1/autoheal", tok, ""); w.Code != 401 {
		t.Fatalf("token reached auto-heal: %d", w.Code)
	}
	list, _ := f.db.AuditList(context.Background(), 20)
	found := false
	for _, e := range list {
		found = found || (e.Action == "autoheal.set" && e.Detail == "nginx")
	}
	if !found {
		t.Fatal("the change was not audited")
	}
}

// A service that is brought back by every restart but stops again after a minute must not be
// restarted for ever: at most three restarts in the window, however often it comes back.
func TestAutoHealCapsAFlappingService(t *testing.T) {
	f, ag, evs := healFixture(t, map[string]string{"redis": "failed"}, "redis")
	ag.restartFix = true
	base := time.Unix(100000, 0)
	for i := 0; i < 7; i++ {
		now := base.Add(time.Duration(i) * 2 * time.Minute) // all rounds fall inside one 15-minute window
		ag.mu.Lock()
		ag.state["redis"] = "failed" // it stopped again
		ag.mu.Unlock()
		f.s.healTick(context.Background(), now)
		ag.mu.Lock()
		ag.state["redis"] = "active" // seen running between two crashes
		ag.mu.Unlock()
		f.s.healTick(context.Background(), now.Add(time.Minute))
	}
	if ag.restarts != healMaxAttempts {
		t.Fatalf("restarted %d times in a window of %v, want at most %d", ag.restarts, healWindow, healMaxAttempts)
	}
	gaveUp := false
	for _, e := range *evs {
		if e.event == "service.heal_failed" {
			gaveUp = true
		}
	}
	if !gaveUp {
		t.Fatalf("no give-up message for a service that keeps stopping: %v", *evs)
	}
}
