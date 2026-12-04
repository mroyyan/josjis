package web

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestMariaAbandonIsAdminOnlyNeedsTheNameAndNeverRunsOnThePairsPrimary(t *testing.T) {
	local := &stepAgent{answers: map[string]string{"mdbrepl.abandon": `{"result":"abandoned"}`}}
	alpha := map[string]string{"mdbrepl.abandon": `{"result":"abandoned"}`}
	f, admin := mdbFixture(t, local, alpha, false, MariaPair{Primary: "local", Replica: "alpha", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"})
	const p = "/api/v1/replication/mariadb/abandon"

	op := f.browser()
	op.signIn("ops")
	if w := op.do("POST", p, map[string]string{"confirm": "alpha"}); w.Code != 403 {
		t.Fatalf("an operator: %d", w.Code)
	}
	// No typed name, or another field: refused before any agent is asked.
	for _, bad := range []map[string]string{{}, {"confirm": ""}, {"confirm": "alpha", "sql": "DROP"}} {
		if w := admin.do("POST", p, bad); w.Code != 400 {
			t.Fatalf("%v: %d", bad, w.Code)
		}
	}
	// The selected server is the primary of the pair (local): refused.
	if w := admin.do("POST", p, map[string]string{"confirm": "sg-vps-01"}); w.Code != 400 || !strings.Contains(body(w), "primary") {
		t.Fatalf("the primary: %d %s", w.Code, body(w))
	}
	if strings.Contains(strings.Join(local.calls, "\n"), "mdbrepl.abandon") || strings.Contains(f.remoteLog(), "mdbrepl.abandon") {
		t.Fatal("an agent was asked to abandon before the checks passed")
	}
	// The replica's server: the agent is asked, the longer call extends the write
	// deadline, and the pair is forgotten.
	if w := admin.do("POST", "/api/v1/servers/select", map[string]string{"name": "alpha"}); w.Code != 200 {
		t.Fatalf("select: %d %s", w.Code, body(w))
	}
	f.longestDeadline()
	w := admin.do("POST", p, map[string]string{"confirm": "alpha-host"})
	if w.Code != 200 || !strings.Contains(body(w), "abandoned") {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !strings.Contains(f.remoteLog(), `alpha: mdbrepl.abandon {"confirm":"alpha-host"} by owner/admin`) {
		t.Fatalf("%s", f.remoteLog())
	}
	if d := f.longestDeadline(); d < 3*time.Minute {
		t.Fatalf("write deadline %s", d)
	}
	if _, has := f.s.mariaPair(context.Background()); has {
		t.Fatal("the pair is still recorded")
	}
}
