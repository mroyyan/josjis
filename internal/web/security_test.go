package web

import (
	"strings"
	"testing"
)

func TestSecurityPagesRespectRoles(t *testing.T) {
	f := setup(t, false)
	want := map[string]map[string]int{
		"/api/v1/security/permissions": {"owner": 200, "ops": 403, "reader": 403},
		"/api/v1/security/hardening":   {"owner": 200, "ops": 200, "reader": 403},
	}
	for path, roles := range want {
		for user, code := range roles {
			b := f.browser()
			b.signIn(user)
			if w := b.do("GET", path, nil); w.Code != code {
				t.Errorf("%s as %s: %d, want %d", path, user, w.Code, code)
			}
		}
	}
}

func TestHardeningAddsThePanelsOwnChecks(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	w := b.do("GET", "/api/v1/security/hardening", nil)
	if !strings.Contains(body(w), `"panel-https"`) || !strings.Contains(body(w), `"panel-2fa"`) {
		t.Fatalf("%s", body(w))
	}
	if !strings.Contains(body(w), `"status":"warn"`) {
		t.Fatal("plain HTTP must be flagged")
	}
	if strings.Contains(strings.Join(f.agent.calls, "\n"), "reauth") {
		t.Fatal("unexpected")
	}
	g := setup(t, true)
	c := g.browser()
	c.signIn("owner")
	if w := c.do("GET", "/api/v1/security/hardening", nil); strings.Contains(body(w), `"status":"warn"`) {
		t.Fatalf("https panel flagged: %s", body(w))
	}
}
