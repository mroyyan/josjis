package web

import (
	"context"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func node(answers bool, role string, running bool, receiver string) NodeStatus {
	return NodeStatus{AgentAnswers: answers, Installed: answers, Running: running, Role: role, Receiver: receiver}
}

func TestAssessFailoverTable(t *testing.T) {
	probe := func(up bool) ProbeResult { return ProbeResult{Attempted: true, Answered: up} }
	cases := []struct {
		name    string
		ev      Evidence
		verdict string
		can     bool
	}{
		{"all quiet, replica streaming", Evidence{Replica: node(true, "replica", true, "streaming"), Primary: node(true, "primary", true, ""), ReplicaProbe: probe(true), PanelProbe: probe(true)}, "healthy", false},
		{"primary gone from every place", Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(false, "", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "down", true},
		{"primary's host up, PostgreSQL stopped", Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(true, "primary", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "down", true},
		{"replication broke, primary still answers", Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(true, "primary", true, ""), ReplicaProbe: probe(true), PanelProbe: probe(true)}, "suspect", false},
		{"only the panel can still reach it", Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(false, "", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(true)}, "suspect", false},
		{"only the replica can still reach it", Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(false, "", false, ""), ReplicaProbe: probe(true), PanelProbe: probe(false)}, "suspect", false},
		{"primary agent says primary and running, probes blocked", Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(true, "primary", true, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "suspect", false},
		{"receiving but nothing reachable (stale)", Evidence{Replica: node(true, "replica", true, "streaming"), Primary: node(false, "", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "suspect", false},
		{"replica agent silent", Evidence{Replica: node(false, "", false, ""), Primary: node(false, "", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "unknown", false},
		{"the 'replica' is a primary", Evidence{Replica: node(true, "primary", true, ""), Primary: node(false, "", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "unknown", false},
		{"the 'replica' is standalone", Evidence{Replica: node(true, "standalone", true, ""), ReplicaProbe: probe(false), PanelProbe: probe(false)}, "unknown", false},
	}
	for _, c := range cases {
		a := assessFailover(c.ev)
		if a.Verdict != c.verdict || a.CanPromote != c.can {
			t.Errorf("%s: %s/%v: %s", c.name, a.Verdict, a.CanPromote, a.Summary)
		}
		if !a.CanPromote && len(a.Blockers) == 0 {
			t.Errorf("%s: refused without saying why", c.name)
		}
		if a.CanPromote && len(a.Blockers) != 0 {
			t.Errorf("%s: blockers on a promotable state: %v", c.name, a.Blockers)
		}
	}
	// A refusal names what still answers.
	a := assessFailover(Evidence{Replica: node(true, "replica", true, "not connected"), Primary: node(true, "primary", true, ""), ReplicaProbe: probe(false), PanelProbe: probe(true)})
	if !strings.Contains(strings.Join(a.Blockers, "|"), "panel's server") || !strings.Contains(strings.Join(a.Blockers, "|"), "running as a primary") {
		t.Fatalf("%v", a.Blockers)
	}
	// The notes warn when the primary's host cannot be seen at all.
	a = assessFailover(Evidence{Replica: node(true, "replica", true, ""), Primary: node(false, "", false, ""), ReplicaProbe: probe(false), PanelProbe: probe(false), SameHost: true})
	if len(a.Notes) != 2 || !strings.Contains(a.Notes[0], "switched off or cut off") || !strings.Contains(a.Notes[1], "one place") {
		t.Fatalf("%v", a.Notes)
	}
}

func TestFailoverAlertsOnlyAfterTheConfirmationWindowAndOnce(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	down, healthy, suspect, unknown := Assessment{Verdict: "down"}, Assessment{Verdict: "healthy"}, Assessment{Verdict: "suspect"}, Assessment{Verdict: "unknown"}
	st := FailoverState{}
	var alert string
	st, alert = failoverStep(st, down, t0)
	if alert != "" || st.DownSince != t0.Unix() {
		t.Fatalf("%+v %s", st, alert)
	}
	st, alert = failoverStep(st, down, t0.Add(failoverConfirm-time.Second))
	if alert != "" {
		t.Fatal("alerted before the window")
	}
	// A moment of doubt restarts the window.
	st, _ = failoverStep(st, suspect, t0.Add(failoverConfirm))
	if st.DownSince != 0 {
		t.Fatalf("%+v", st)
	}
	st, _ = failoverStep(st, down, t0.Add(3*time.Minute))
	// "unknown" (the replica cannot be asked) neither counts nor resets.
	before := st
	st, alert = failoverStep(st, unknown, t0.Add(4*time.Minute))
	if st != before || alert != "" {
		t.Fatalf("%+v %s", st, alert)
	}
	st, alert = failoverStep(st, down, t0.Add(3*time.Minute+failoverConfirm))
	if alert != "down" || !st.Notified {
		t.Fatalf("%+v %s", st, alert)
	}
	if _, alert = failoverStep(st, down, t0.Add(time.Hour)); alert != "" {
		t.Fatal("alerted twice")
	}
	st, alert = failoverStep(st, healthy, t0.Add(2*time.Hour))
	if alert != "back" || st.Notified || st.DownSince != 0 {
		t.Fatalf("%+v %s", st, alert)
	}
	if _, alert = failoverStep(st, healthy, t0.Add(3*time.Hour)); alert != "" {
		t.Fatal("a healthy primary alerted")
	}
}

func TestFailoverPlanValidation(t *testing.T) {
	good := FailoverPlan{Primary: "local", Replica: "db2", PrimaryAddr: "10.0.0.2"}
	if err := good.validate(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []FailoverPlan{
		{Primary: "local", Replica: "local", PrimaryAddr: "10.0.0.2"}, {Primary: "", Replica: "db2", PrimaryAddr: "10.0.0.2"}, {Primary: "local", Replica: "", PrimaryAddr: "10.0.0.2"},
		{Primary: "local", Replica: "db2", PrimaryAddr: "8.8.8.8"}, {Primary: "local", Replica: "db2", PrimaryAddr: "db1.example.com"}, {Primary: "local", Replica: "db2", PrimaryAddr: ""},
		{Primary: "local", Replica: "db2", PrimaryAddr: "10.0.0.2:5432"}, {Primary: "local", Replica: "db2", PrimaryAddr: "::1"}, {Primary: "local", Replica: "db2", PrimaryAddr: "010.0.0.2"},
	} {
		if p.validate() == nil {
			t.Errorf("%+v accepted", p)
		}
	}
}

// failoverFixture: the primary is this server (a scripted agent) and the replica is "alpha".
func failoverFixture(t *testing.T, alpha map[string]string, primaryStatus string, panelSees bool) (*fixture, *stepAgent, *browser, *browser) {
	t.Helper()
	f := withRemote(t)
	pri := &stepAgent{answers: map[string]string{"pgrepl.status": primaryStatus}}
	if primaryStatus == "" {
		pri.failOn = "pgrepl.status"
	}
	f.s.cfg.Agent = pri
	f.remoteAnswers = alpha
	addr, fp := f.remoteServer(t, "alpha")
	old := panelDial
	var dialed []string
	var mu sync.Mutex
	panelDial = func(ctx context.Context, a string) error {
		mu.Lock()
		dialed = append(dialed, a)
		mu.Unlock()
		if panelSees {
			return nil
		}
		return &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	}
	t.Cleanup(func() { panelDial = old })
	admin, ops := f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	return f, pri, admin, ops
}

const replicaLost = `{"installed":true,"running":true,"role":"replica","receiver":"not connected"}`

func TestFailoverRoutesAndTheFencedPromote(t *testing.T) {
	// The primary is gone: its agent does not answer, nothing answers on its port.
	f, _, admin, ops := failoverFixture(t, map[string]string{"pgrepl.status": replicaLost, "pgrepl.probe": `{"addr":"10.0.0.2","reachable":false,"reason":"timeout"}`, "pgrepl.promote": `{"result":"promoted"}`}, "", false)
	p := "/api/v1/replication/failover"
	plan := map[string]any{"enabled": true, "primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2"}
	if w := ops.do("PUT", p, plan); w.Code != 403 {
		t.Errorf("operator PUT: %d", w.Code)
	}
	if w := ops.do("POST", p+"/promote", map[string]any{"confirm_primary_off": true}); w.Code != 403 {
		t.Errorf("operator promote: %d", w.Code)
	}
	if w := ops.do("GET", p, nil); w.Code != 200 || !strings.Contains(body(w), `"configured":false`) {
		t.Errorf("operator GET: %d %s", w.Code, body(w))
	}
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("PUT", p, plan); w.Code != 403 {
		t.Errorf("no reauth: %d", w.Code)
	}
	admin.reauthed("owner")
	for _, bad := range []map[string]any{
		{"primary": "alpha", "replica": "alpha", "primary_addr": "10.0.0.2"}, {"primary": "local", "replica": "alpha", "primary_addr": "8.8.8.8"},
		{"primary": "local", "replica": "ghost", "primary_addr": "10.0.0.2"}, {"primary": "ghost", "replica": "alpha", "primary_addr": "10.0.0.2"},
		{"primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2", "extra": 1}, {"primary": "local", "replica": "alpha"},
	} {
		if w := admin.do("PUT", p, bad); w.Code != 400 {
			t.Errorf("%v: %d %s", bad, w.Code, body(w))
		}
	}
	// Promoting before a plan exists.
	if w := admin.do("POST", p+"/promote", map[string]any{"confirm_primary_off": true}); w.Code != 400 {
		t.Errorf("no plan: %d", w.Code)
	}
	if w := admin.do("PUT", p, plan); w.Code != 200 {
		t.Fatalf("PUT: %d %s", w.Code, body(w))
	}
	// The state is shown with the exact evidence.
	w := admin.do("GET", p, nil)
	for _, want := range []string{`"verdict":"down"`, `"can_promote":true`, `"replica_probe"`, `"panel_probe"`, `"agent_answers":false`} {
		if !strings.Contains(body(w), want) {
			t.Errorf("missing %s in %s", want, body(w))
		}
	}
	promoted := func() bool {
		f.remoteMu.Lock()
		defer f.remoteMu.Unlock()
		return strings.Contains(strings.Join(f.remoteCalls, "\n"), "pgrepl.promote")
	}
	// Without the person's confirmation: no.
	if w := admin.do("POST", p+"/promote", map[string]any{}); w.Code != 400 || promoted() {
		t.Fatalf("unconfirmed: %d %s", w.Code, body(w))
	}
	// Without a fresh second factor: no.
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("POST", p+"/promote", map[string]any{"confirm_primary_off": true}); w.Code != 403 || promoted() {
		t.Fatalf("no reauth: %d", w.Code)
	}
	admin.reauthed("owner")
	if w := admin.do("POST", p+"/promote", map[string]any{"confirm_primary_off": true}); w.Code != 200 || !promoted() {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	f.remoteMu.Lock()
	rc := strings.Join(f.remoteCalls, "\n")
	f.remoteMu.Unlock()
	if !strings.Contains(rc, `pgrepl.promote {"fence":true} by owner/admin`) {
		t.Fatalf("the agent was not asked to fence as the user:\n%s", rc)
	}
	// Afterwards the old plan stops watching a primary that is no longer one, and the audit log has the whole story.
	if pl, _ := f.s.failoverPlan(context.Background()); pl.Enabled {
		t.Fatal("still watching the old primary")
	}
	if a := body(admin.do("GET", "/api/v1/audit", nil)); !strings.Contains(a, "replication.failover.promote") || strings.Count(a, "replication.failover.promote") < 2 {
		t.Fatalf("%s", a)
	}
}

func TestFailoverPromoteIsRefusedWhileTheOldPrimaryAnswersFromAnywhere(t *testing.T) {
	type c struct {
		name      string
		primary   string // the primary's own agent
		replica   string
		probe     string
		panelSees bool
	}
	for _, x := range []c{
		{"the panel still reaches its port", "", replicaLost, `{"reachable":false}`, true},
		{"the replica still reaches its port", "", replicaLost, `{"reachable":true}`, false},
		{"its agent says it is a running primary", `{"installed":true,"running":true,"role":"primary"}`, replicaLost, `{"reachable":false}`, false},
		{"the replica is still receiving", "", `{"installed":true,"running":true,"role":"replica","receiver":"streaming"}`, `{"reachable":false}`, false},
		{"the replica's own agent is silent", "", "", `{"reachable":false}`, false},
		{"the 'replica' is already a primary", "", `{"installed":true,"running":true,"role":"primary"}`, `{"reachable":false}`, false},
	} {
		alpha := map[string]string{"pgrepl.probe": x.probe, "pgrepl.promote": `{"result":"promoted"}`}
		if x.replica != "" {
			alpha["pgrepl.status"] = x.replica
		} else {
			alpha["pgrepl.status"] = `not json`
		}
		f, _, admin, _ := failoverFixture(t, alpha, x.primary, x.panelSees)
		plan := map[string]any{"enabled": true, "primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2"}
		if w := admin.do("PUT", "/api/v1/replication/failover", plan); w.Code != 200 {
			t.Fatalf("%s: %d %s", x.name, w.Code, body(w))
		}
		admin.reauthed("owner")
		w := admin.do("POST", "/api/v1/replication/failover/promote", map[string]any{"confirm_primary_off": true})
		f.remoteMu.Lock()
		rc := strings.Join(f.remoteCalls, "\n")
		f.remoteMu.Unlock()
		if w.Code != 409 || strings.Contains(rc, "pgrepl.promote") {
			t.Errorf("%s: %d %s (promote called: %v)", x.name, w.Code, body(w), strings.Contains(rc, "pgrepl.promote"))
		}
		if !strings.Contains(body(w), `"blockers"`) || !strings.Contains(body(w), `"evidence"`) {
			t.Errorf("%s: the refusal does not show the state: %s", x.name, body(w))
		}
		if a := body(admin.do("GET", "/api/v1/audit", nil)); !strings.Contains(a, `"refused"`) {
			t.Errorf("%s: the refusal was not audited", x.name)
		}
	}
}

func TestFailoverWatcherAlertsOnceWhenThePrimaryStaysGoneAndOnceWhenItIsBack(t *testing.T) {
	var got []sent
	var mu sync.Mutex
	old := failoverNotify
	failoverNotify = func(s *Server, event, subject, text string) {
		mu.Lock()
		got = append(got, sent{event, subject, text})
		mu.Unlock()
	}
	defer func() { failoverNotify = old }()
	alpha := map[string]string{"pgrepl.status": replicaLost, "pgrepl.probe": `{"reachable":false}`}
	f, pri, admin, _ := failoverFixture(t, alpha, "", false)
	if w := admin.do("PUT", "/api/v1/replication/failover", map[string]any{"enabled": true, "primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	ctx := context.Background()
	t0 := time.Unix(f.db.Now().Unix(), 0)
	f.s.failoverTick(ctx, t0)
	f.s.failoverTick(ctx, t0.Add(failoverConfirm-time.Second))
	if len(got) != 0 {
		t.Fatalf("alerted early: %v", got)
	}
	f.s.failoverTick(ctx, t0.Add(failoverConfirm))
	f.s.failoverTick(ctx, t0.Add(failoverConfirm+time.Minute))
	if len(got) != 1 || got[0].event != "replication.primary_down" || !strings.Contains(got[0].text, "Nothing was changed") {
		t.Fatalf("%v", got)
	}
	// The monitor only reads: it never asked anyone to promote.
	f.remoteMu.Lock()
	rc := strings.Join(f.remoteCalls, "\n")
	f.remoteMu.Unlock()
	if strings.Contains(rc, "pgrepl.promote") || strings.Contains(strings.Join(pri.calls, "\n"), "pgrepl.promote") {
		t.Fatal("the watcher promoted")
	}
	if !strings.Contains(rc, "by monitor/operator") {
		t.Fatalf("%s", rc)
	}
	// The primary returns and the replica receives again.
	pri.failOn = ""
	pri.answers["pgrepl.status"] = `{"installed":true,"running":true,"role":"primary"}`
	f.remoteAnswers["pgrepl.status"] = `{"installed":true,"running":true,"role":"replica","receiver":"streaming"}`
	f.remoteAnswers["pgrepl.probe"] = `{"reachable":true}`
	f.s.failoverTick(ctx, t0.Add(time.Hour))
	if len(got) != 2 || got[1].event != "replication.primary_back" {
		t.Fatalf("%v", got)
	}
	// Turned off: nothing is checked at all.
	n := len(pri.calls)
	if w := admin.do("PUT", "/api/v1/replication/failover", map[string]any{"enabled": false, "primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2"}); w.Code != 200 {
		admin.reauthed("owner")
		admin.do("PUT", "/api/v1/replication/failover", map[string]any{"enabled": false, "primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2"})
	}
	f.s.failoverTick(ctx, t0.Add(2*time.Hour))
	if len(pri.calls) != n {
		t.Fatal("a disabled watcher looked")
	}
}
