package web

import (
	"context"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

func mnode(answers bool, role string, running bool, io, sqlRunning, sqlErr string) MariaNode {
	return MariaNode{AgentAnswers: answers, Installed: answers, Running: running, Role: role, IORunning: io, SQLRunning: sqlRunning, LastSQLError: sqlErr}
}

func TestAssessMariaPromoteTable(t *testing.T) {
	probe := func(up bool) ProbeResult { return ProbeResult{Attempted: true, Answered: up} }
	rep := mnode(true, "replica", true, "Yes", "Yes", "")
	lost := mnode(true, "replica", true, "Connecting", "Yes", "")
	pri := mnode(true, "primary", true, "", "", "")
	gone := mnode(false, "", false, "", "", "")
	stopped := mnode(true, "standalone", false, "", "", "")
	cases := []struct {
		name    string
		ev      MariaEvidence
		verdict string
		plan    string
	}{
		{"healthy pair: a planned, fenced switch", MariaEvidence{Replica: rep, Primary: pri, ReplicaProbe: probe(true), PanelProbe: probe(true)}, "healthy", "fence"},
		{"primary gone from every place", MariaEvidence{Replica: lost, Primary: gone, ReplicaProbe: probe(false), PanelProbe: probe(false)}, "down", "down"},
		{"primary's host up, MariaDB stopped", MariaEvidence{Replica: lost, Primary: stopped, ReplicaProbe: probe(false), PanelProbe: probe(false)}, "down", "down"},
		{"primary runs, replica not receiving", MariaEvidence{Replica: lost, Primary: pri, ReplicaProbe: probe(true), PanelProbe: probe(true)}, "suspect", ""},
		{"agent silent, panel still reaches the port", MariaEvidence{Replica: lost, Primary: gone, ReplicaProbe: probe(false), PanelProbe: probe(true)}, "suspect", ""},
		{"agent silent, replica still reaches the port", MariaEvidence{Replica: lost, Primary: gone, ReplicaProbe: probe(true), PanelProbe: probe(false)}, "suspect", ""},
		{"agent silent, replica still receiving", MariaEvidence{Replica: rep, Primary: gone, ReplicaProbe: probe(false), PanelProbe: probe(false)}, "suspect", ""},
		{"replica SQL error", MariaEvidence{Replica: mnode(true, "replica", true, "Yes", "No", "Duplicate entry"), Primary: pri, ReplicaProbe: probe(true), PanelProbe: probe(true)}, "suspect", ""},
		{"replica agent silent", MariaEvidence{Replica: gone, Primary: pri}, "unknown", ""},
		{"the 'replica' is a primary", MariaEvidence{Replica: pri, Primary: gone}, "unknown", ""},
		{"the 'primary' is a replica", MariaEvidence{Replica: rep, Primary: mnode(true, "replica", true, "Yes", "Yes", "")}, "unknown", ""},
	}
	for _, c := range cases {
		a := assessMariaPromote(c.ev)
		if a.Verdict != c.verdict || a.Plan != c.plan || a.CanPromote != (c.plan != "") {
			t.Errorf("%s: %s/%s/%v: %s", c.name, a.Verdict, a.Plan, a.CanPromote, a.Summary)
		}
		if !a.CanPromote && len(a.Blockers) == 0 {
			t.Errorf("%s: refused without saying why", c.name)
		}
		if a.Plan == "down" && (a.LagKnown || !a.NeedsConfirmOff || !a.NeedsTypedConfirm) {
			t.Errorf("%s: unknown lag without both confirmations: %+v", c.name, a)
		}
		if a.Plan == "fence" && (!a.LagKnown || a.NeedsTypedConfirm) {
			t.Errorf("%s: %+v", c.name, a)
		}
	}
}

func TestMariaReplicationHandsSecretsToTheReplicaOnlyAndAlwaysRemovesTheCopyAccount(t *testing.T) {
	answer := `{"password":"Abcdefghijkmnopqrstuvwxy","copy_password":"Zyxwvutsrqponmkjihgfedcb","cert":"-----BEGIN CERTIFICATE-----","databases":[{"name":"shop","hash":"*AB"}]}`
	req := replicationRequest{Primary: "local", Replica: "db2", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"}
	pri := &stepAgent{answers: map[string]string{"mdbrepl.primary": answer}}
	rep := &stepAgent{}
	pass, err := runMariaReplication(context.Background(), pri, rep, wire.Actor{}, 0, req)
	if err != nil || pass != "Abcdefghijkmnopqrstuvwxy" {
		t.Fatalf("%q %v", pass, err)
	}
	if got := strings.Join(pri.names(), ","); got != "mdbrepl.primary,mdbrepl.cleanup" {
		t.Fatalf("primary calls: %s", got)
	}
	rc := strings.Join(rep.calls, "\n")
	for _, want := range []string{`"self":"10.0.0.3"`, `"primary":"10.0.0.2"`, `"copy_password":"Zyxwvutsrqponmkjihgfedcb"`, `"hash":"*AB"`} {
		if !strings.Contains(rc, want) {
			t.Errorf("replica lacks %s: %s", want, rc)
		}
	}
	for _, c := range pri.calls {
		if strings.Contains(c, "Abcdefghijkmnopqrstuvwxy") || strings.Contains(c, "*AB") {
			t.Fatalf("a secret went back to the primary: %s", c)
		}
	}
	// The replica fails: the copy account goes anyway.
	pri = &stepAgent{answers: map[string]string{"mdbrepl.primary": answer}}
	rep = &stepAgent{failOn: "mdbrepl.replica"}
	if _, err := runMariaReplication(context.Background(), pri, rep, wire.Actor{}, 0, req); err == nil || strings.Join(pri.names(), ",") != "mdbrepl.primary,mdbrepl.cleanup" {
		t.Fatalf("%v %v", err, pri.names())
	}
	// The primary fails or answers oddly: the replica is never touched.
	for _, a := range []*stepAgent{{failOn: "mdbrepl.primary"}, {answers: map[string]string{"mdbrepl.primary": `{}`}}, {answers: map[string]string{"mdbrepl.primary": `nope`}}} {
		rep := &stepAgent{}
		if _, err := runMariaReplication(context.Background(), a, rep, wire.Actor{}, 0, req); err == nil || len(rep.calls) != 0 {
			t.Fatalf("%v %v", err, rep.calls)
		}
	}
}

func TestMariaReplicationRoutesNeedTheRightRoles(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	for _, p := range []string{"/api/v1/replication/mariadb", "/api/v1/replication/mariadb/failover"} {
		if w := op.do("GET", p, nil); w.Code != 200 {
			t.Errorf("operator GET %s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/api/v1/replication/mariadb", "/api/v1/replication/mariadb/disable", "/api/v1/replication/mariadb/promote"} {
		if w := op.do("POST", p, map[string]string{}); w.Code != 403 {
			t.Errorf("operator POST %s: %d", p, w.Code)
		}
		if w := admin.do("POST", p, map[string]string{}); w.Code != 403 && w.Code != 400 {
			t.Errorf("admin POST %s without a second factor: %d", p, w.Code)
		}
	}
	admin.reauthed("owner")
	for _, bad := range []map[string]string{
		{"primary": "local", "replica": "local", "primary_addr": "10.0.0.2", "replica_addr": "10.0.0.3"},
		{"primary": "local", "replica": "ghost", "primary_addr": "10.0.0.2", "replica_addr": "10.0.0.3"},
		{"primary": "local", "replica": "x", "primary_addr": "8.8.8.8", "replica_addr": "10.0.0.3"},
		{"primary": "local", "replica": "x", "primary_addr": "10.0.0.2", "replica_addr": "10.0.0.2"},
		{"primary": "local", "replica": "x", "primary_addr": "10.0.0.2", "replica_addr": "10.0.0.3", "sql": "DROP"},
	} {
		if w := admin.do("POST", "/api/v1/replication/mariadb", bad); w.Code != 400 {
			t.Errorf("%v: %d %s", bad, w.Code, body(w))
		}
	}
}

// mdbFixture: this server is one side (a scripted agent) and "alpha" the other.
func mdbFixture(t *testing.T, local *stepAgent, alpha map[string]string, panelSees bool, pair MariaPair) (*fixture, *browser) {
	t.Helper()
	f := withRemote(t)
	f.s.cfg.Agent = local
	f.remoteAnswers = alpha
	addr, fp := f.remoteServer(t, "alpha")
	old := panelDial
	panelDial = func(ctx context.Context, a string) error {
		if !strings.HasSuffix(a, ":3306") {
			t.Errorf("the panel probed %s", a)
		}
		if panelSees {
			return nil
		}
		return &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	}
	t.Cleanup(func() { panelDial = old })
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/servers", map[string]string{"name": "alpha", "addr": addr, "fingerprint": fp}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if err := f.s.saveMariaPair(context.Background(), pair); err != nil {
		t.Fatal(err)
	}
	return f, admin
}

const (
	mPrimaryUp  = `{"installed":true,"running":true,"role":"primary","read_only":false}`
	mReplicaOK  = `{"installed":true,"running":true,"role":"replica","io_running":"Yes","sql_running":"Yes","seconds_behind":0}`
	mReplicaCut = `{"installed":true,"running":true,"role":"replica","io_running":"Connecting","sql_running":"Yes","last_io_error":"error connecting to master"}`
	mFenced     = `{"fenced":true,"running":true,"gtid_binlog_pos":"0-1-50"}`
)

func (f *fixture) remoteLog() string {
	f.remoteMu.Lock()
	defer f.remoteMu.Unlock()
	return strings.Join(f.remoteCalls, "\n")
}

func TestMariaPromoteFencesARunningPrimaryWaitsAndPromotes(t *testing.T) {
	local := &stepAgent{answers: map[string]string{"mdbrepl.status": mPrimaryUp, "mdbrepl.fence": mFenced}}
	alpha := map[string]string{"mdbrepl.status": mReplicaOK, "mdbrepl.probe": `{"reachable":true}`, "mdbrepl.promote": `{"result":"promoted"}`}
	f, admin := mdbFixture(t, local, alpha, true, MariaPair{Primary: "local", Replica: "alpha", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3", Password: []byte("sealed")})
	w := admin.do("GET", "/api/v1/replication/mariadb/failover", nil)
	for _, want := range []string{`"verdict":"healthy"`, `"plan":"fence"`, `"lag_known":true`} {
		if !strings.Contains(body(w), want) {
			t.Errorf("missing %s: %s", want, body(w))
		}
	}
	if strings.Contains(body(w), "sealed") || strings.Contains(body(w), `"password"`) {
		t.Fatal("the sealed password is shown")
	}
	f.longestDeadline()
	w = admin.do("POST", "/api/v1/replication/mariadb/promote", map[string]any{})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	// The fenced promote waits up to 60 s for the replica; the server's own
	// 60 s write timeout must not close the connection before the answer.
	if d := f.longestDeadline(); d < 6*time.Minute {
		t.Fatalf("the promote asked for a write deadline of only %s", d)
	}
	if !strings.Contains(strings.Join(local.calls, "\n"), "mdbrepl.fence null by owner/admin") {
		t.Fatalf("the primary was not fenced as the user: %v", local.calls)
	}
	if !strings.Contains(f.remoteLog(), `alpha: mdbrepl.promote {"mode":"fenced","wait_gtid":"0-1-50"} by owner/admin`) {
		t.Fatalf("%s", f.remoteLog())
	}
	if p, _ := f.s.mariaPair(context.Background()); p.PromotedAt == 0 {
		t.Fatal("the pair still looks unpromoted")
	}
	if w := admin.do("POST", "/api/v1/replication/mariadb/promote", map[string]any{}); w.Code != 400 {
		t.Fatalf("promoted twice: %d", w.Code)
	}
	if a := body(admin.do("GET", "/api/v1/audit", nil)); strings.Count(a, "mdbrepl.failover.promote") < 2 {
		t.Fatalf("%s", a)
	}
}

func TestMariaPromoteOfALostPrimaryNeedsBothConfirmations(t *testing.T) {
	local := &stepAgent{failOn: "mdbrepl.status"} // the primary's agent is silent
	alpha := map[string]string{"mdbrepl.status": mReplicaCut, "mdbrepl.probe": `{"reachable":false,"reason":"timeout"}`, "mdbrepl.promote": `{"result":"promoted"}`}
	f, admin := mdbFixture(t, local, alpha, false, MariaPair{Primary: "local", Replica: "alpha", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"})
	p := "/api/v1/replication/mariadb/promote"
	promoted := func() bool { return strings.Contains(f.remoteLog(), "mdbrepl.promote") }
	for _, req := range []map[string]any{
		{}, {"confirm_primary_off": true}, {"confirm_primary_off": true, "confirm_unknown_lag": "ALPHA"},
		{"confirm_unknown_lag": "alpha"}, {"confirm_primary_off": true, "confirm_unknown_lag": "alpha", "force": true},
	} {
		if w := admin.do("POST", p, req); w.Code != 400 || promoted() {
			t.Fatalf("%v: %d %s", req, w.Code, body(w))
		}
	}
	w := admin.do("POST", p, map[string]any{"confirm_primary_off": true, "confirm_unknown_lag": "alpha"})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !strings.Contains(f.remoteLog(), `mdbrepl.promote {"accept_unknown_lag":true,"mode":"unknown_lag"} by owner/admin`) {
		t.Fatalf("%s", f.remoteLog())
	}
	if strings.Contains(strings.Join(local.calls, "\n"), "mdbrepl.fence") {
		t.Fatal("fenced through an agent that does not answer")
	}
}

func TestMariaPromoteIsRefusedWhileTheOldPrimaryAnswersAndCannotBeFenced(t *testing.T) {
	for _, x := range []struct {
		name      string
		replica   string
		probe     string
		panelSees bool
	}{
		{"the panel still reaches its port", mReplicaCut, `{"reachable":false}`, true},
		{"the replica still reaches its port", mReplicaCut, `{"reachable":true}`, false},
		{"the replica still receives", mReplicaOK, `{"reachable":false}`, false},
		{"the replica has an SQL error", `{"role":"replica","running":true,"io_running":"Yes","sql_running":"No","last_sql_error":"dup"}`, `{"reachable":false}`, false},
		{"the replica's agent answers nonsense", `nope`, `{"reachable":false}`, false},
	} {
		local := &stepAgent{failOn: "mdbrepl.status"}
		alpha := map[string]string{"mdbrepl.status": x.replica, "mdbrepl.probe": x.probe}
		f, admin := mdbFixture(t, local, alpha, x.panelSees, MariaPair{Primary: "local", Replica: "alpha", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"})
		w := admin.do("POST", "/api/v1/replication/mariadb/promote", map[string]any{"confirm_primary_off": true, "confirm_unknown_lag": "alpha"})
		if w.Code != 409 || strings.Contains(f.remoteLog(), "mdbrepl.promote") || strings.Contains(strings.Join(local.calls, ""), "mdbrepl.fence") {
			t.Errorf("%s: %d %s", x.name, w.Code, body(w))
		}
		if !strings.Contains(body(w), `"evidence"`) {
			t.Errorf("%s: the refusal does not show the state", x.name)
		}
		if a := body(admin.do("GET", "/api/v1/audit", nil)); !strings.Contains(a, `"refused"`) {
			t.Errorf("%s: not audited", x.name)
		}
	}
}

func TestMariaPromoteUnfencesOnlyWhenTheReplicaRefused(t *testing.T) {
	// The replica is this server; the primary is alpha.
	refused := &stepAgent{answers: map[string]string{"mdbrepl.status": mReplicaOK, "mdbrepl.probe": `{"reachable":true}`}, failOn: "mdbrepl.promote",
		failErr: &agentclient.RemoteError{Code: "invalid_params", Message: "the replica did not reach the old primary's last position within 60 seconds; nothing was changed"}}
	alpha := map[string]string{"mdbrepl.status": mPrimaryUp, "mdbrepl.fence": mFenced, "mdbrepl.unfence": `{"fenced":false}`}
	f, admin := mdbFixture(t, refused, alpha, true, MariaPair{Primary: "alpha", Replica: "local", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"})
	w := admin.do("POST", "/api/v1/replication/mariadb/promote", map[string]any{})
	if w.Code != 409 || !strings.Contains(body(w), "writable again") {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	log := f.remoteLog()
	if strings.Index(log, "mdbrepl.fence") < 0 || strings.Index(log, "mdbrepl.unfence") < strings.Index(log, "mdbrepl.fence") {
		t.Fatalf("%s", log)
	}
	if p, _ := f.s.mariaPair(context.Background()); p.PromotedAt != 0 {
		t.Fatal("recorded a promote that did not happen")
	}

	// A promote that failed half-way leaves the old primary read-only.
	broken := &stepAgent{answers: map[string]string{"mdbrepl.status": mReplicaOK, "mdbrepl.probe": `{"reachable":true}`}, failOn: "mdbrepl.promote",
		failErr: &agentclient.RemoteError{Code: "failed", Message: "the promotion failed half-way"}}
	f, admin = mdbFixture(t, broken, alpha, true, MariaPair{Primary: "alpha", Replica: "local", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"})
	w = admin.do("POST", "/api/v1/replication/mariadb/promote", map[string]any{})
	if w.Code != 502 || strings.Contains(f.remoteLog(), "mdbrepl.unfence") || !strings.Contains(body(w), "stays read-only") {
		t.Fatalf("%d %s\n%s", w.Code, body(w), f.remoteLog())
	}
}

func TestMariaSetupKeepsThePairWithThePasswordSealed(t *testing.T) {
	answer := `{"password":"Abcdefghijkmnopqrstuvwxy","copy_password":"Zyxwvutsrqponmkjihgfedcb","cert":"C","databases":[{"name":"shop","hash":"*AB"}]}`
	local := &stepAgent{answers: map[string]string{"mdbrepl.primary": answer, "mdbrepl.cleanup": `{"result":"removed"}`}}
	alpha := map[string]string{"mdbrepl.replica": `{"result":"replica"}`}
	f, admin := mdbFixture(t, local, alpha, false, MariaPair{})
	w := admin.do("POST", "/api/v1/replication/mariadb", map[string]string{"primary": "local", "replica": "alpha", "primary_addr": "10.0.0.2", "replica_addr": "10.0.0.3"})
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	var p MariaPair
	for i := 0; i < 300; i++ {
		mdbFailoverMu.Lock()
		got, ok := f.s.mariaPair(context.Background())
		mdbFailoverMu.Unlock()
		if ok && got.Replica == "alpha" {
			p = got
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.Replica != "alpha" || len(p.Password) == 0 || strings.Contains(string(p.Password), "Abcdefghijkmnopqrstuvwxy") {
		t.Fatalf("%+v", p)
	}
	if plain, err := f.box.Open(p.Password, mdbPassContext); err != nil || string(plain) != "Abcdefghijkmnopqrstuvwxy" {
		t.Fatalf("%q %v", plain, err)
	}
	if got := strings.Join(local.names(), ","); got != "mdbrepl.primary,mdbrepl.cleanup" {
		t.Fatalf("%s", got)
	}
	// Give the job a moment to write its audit entry, then look for secrets.
	time.Sleep(50 * time.Millisecond)
	a := body(admin.do("GET", "/api/v1/audit", nil))
	if strings.Contains(a, "Abcdefghijkmnopqrstuvwxy") || strings.Contains(a, "Zyxwvutsrqponmkjihgfedcb") || !strings.Contains(a, "mdbrepl.setup") {
		t.Fatalf("audit: %s", a)
	}
}
