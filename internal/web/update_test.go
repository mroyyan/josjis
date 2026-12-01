package web

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestUpdateRoutesAndRoles(t *testing.T) {
	f := setup(t, false)
	ops, owner, reader := f.browser(), f.browser(), f.browser()
	ops.signIn("ops")
	owner.signIn("owner")
	reader.signIn("reader")
	if w := reader.do("GET", "/api/v1/update", nil); w.Code != 403 {
		t.Fatalf("viewer: %d", w.Code)
	}
	if w := ops.do("GET", "/api/v1/update", nil); w.Code != 200 {
		t.Fatalf("operator check: %d", w.Code)
	}
	for _, p := range []string{"/api/v1/update/apply", "/api/v1/update/rollback"} {
		if w := ops.do("POST", p, map[string]string{"version": "v9.9.9"}); w.Code != 403 {
			t.Errorf("operator on %s: %d", p, w.Code)
		}
	}
}

func TestUpdateApplyNeedsReauthValidVersionAndSnapshotsTheDatabase(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	if w := b.do("POST", "/api/v1/update/apply", map[string]string{"version": "v9.9.9"}); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	b.reauthed("owner")
	for _, v := range []string{"latest", "9.9.9", "v9.9", "v9.9.9; reboot", ""} {
		if w := b.do("POST", "/api/v1/update/apply", map[string]string{"version": v}); w.Code != 400 {
			t.Errorf("%q -> %d", v, w.Code)
		}
	}
	if f.agentCalls() != "" {
		t.Fatalf("agent called for bad input: %v", f.agentCalls())
	}
	if _, err := os.Stat(f.db.Path() + ".pre-update"); err == nil {
		t.Fatal("snapshot taken for a refused request")
	}
	w := b.do("POST", "/api/v1/update/apply", map[string]string{"version": "v9.9.9"})
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	for i := 0; !strings.Contains(body(b.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`); i++ {
		if i > 200 {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(f.db.Path() + ".pre-update"); err != nil {
		t.Fatalf("no snapshot: %v", err)
	}
	if !strings.Contains(f.agentCalls(), `update.apply {"version":"v9.9.9"}`) {
		t.Fatalf("calls %v", f.agentCalls())
	}
	if !strings.Contains(strings.Join(auditActions(t, f), ","), "update.apply") {
		t.Fatal("not audited")
	}
}
