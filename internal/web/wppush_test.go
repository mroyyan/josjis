package web

import (
	"strings"
	"testing"
	"time"
)

func TestWordPressPushRoutes(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	for _, path := range []string{"/api/v1/sites/staging.example.com/wp/push", "/api/v1/sites/staging.example.com/wp/link"} {
		if w := op.do("POST", path, `{"scope":"both"}`); w.Code != 403 {
			t.Fatalf("operator %s: %d", path, w.Code)
		}
	}
	// An operator may see the pairs.
	if w := op.do("GET", "/api/v1/wp/pairs", nil); w.Code != 200 {
		t.Fatalf("pairs: %d %s", w.Code, body(w))
	}
	// A push is a task and needs a fresh second factor.
	w := admin.do("POST", "/api/v1/sites/staging.example.com/wp/push", `{"scope":"both","uploads":false,"skip_users":true}`)
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	for _, bad := range []string{`{"scope":"all"}`, `{"scope":"both","live":"other.example.com"}`, `{"scope":"both","uploads":"yes"}`} {
		if w := admin.do("POST", "/api/v1/sites/staging.example.com/wp/push", bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := admin.do("POST", "/api/v1/sites/..%2Fetc/wp/push", `{"scope":"both"}`); w.Code == 202 {
		t.Error("a hostile domain started a push")
	}
	if w := admin.do("POST", "/api/v1/sites/staging.example.com/wp/link", `{"live":"../etc"}`); w.Code != 400 {
		t.Errorf("link: %d", w.Code)
	}
	w = admin.do("POST", "/api/v1/sites/staging.example.com/wp/push", `{"scope":"both","uploads":false,"skip_users":true}`)
	if w.Code != 202 {
		t.Fatalf("push: %d %s", w.Code, body(w))
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(f.agentCalls(), "wp.push") {
		if time.Now().After(deadline) {
			t.Fatalf("calls: %s", f.agentCalls())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c := f.agentCalls(); !strings.Contains(c, `"domain":"staging.example.com"`) || !strings.Contains(c, `"scope":"both"`) || !strings.Contains(c, `"skip_users":true`) {
		t.Fatalf("calls: %s", c)
	}
	if !siteJobActions["wp.push"] || activityWords["wp.push"] == "" {
		t.Error("the push is not a site task")
	}
}
