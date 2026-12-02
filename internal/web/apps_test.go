package web

import (
	"context"
	"strings"
	"testing"
)

func TestAppInstallNeedsAFreshCodeAndKeepsThePasswordOutOfTheAudit(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	req := map[string]string{"app": "joomla", "title": "Site", "admin_user": "webmaster", "admin_password": "correct-horse-battery", "admin_email": "me@example.com"}
	if w := b.do("POST", "/api/v1/sites/cms.example.com/apps", req); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("without a fresh code: %d %s", w.Code, body(w))
	}
	for _, app := range []string{"joomla; drop", "../x", "", "JOOMLA", strings.Repeat("a", 21)} {
		bad := map[string]string{"app": app, "title": "x"}
		if w := b.do("POST", "/api/v1/sites/cms.example.com/apps", bad); w.Code != 400 {
			t.Errorf("app %q: %d", app, w.Code)
		}
	}
	if strings.Contains(strings.Join(f.agent.calls, "\n"), "oneclick.install") {
		t.Error("the agent was called without a fresh code")
	}
	entries, _ := f.db.AuditList(context.Background(), 200)
	for _, e := range entries {
		if strings.Contains(e.Detail+e.Target, "correct-horse") {
			t.Error("the password reached the audit log")
		}
	}
	if w := b.do("GET", "/api/v1/apps", nil); w.Code != 200 {
		t.Errorf("catalog: %d", w.Code)
	}
}
