package web

import (
	"context"
	"strings"
	"testing"
	"time"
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

// The panel refused "n8n" (a digit in the id) with "choose one of the listed
// apps", so n8n could not be installed at all; found on a real server, 2026-12-03.
func TestEveryCatalogAppIDPassesThePanel(t *testing.T) {
	for _, app := range []string{"joomla", "nextcloud", "n8n"} {
		f := setup(t, false)
		b := f.browser()
		b.signIn("owner")
		b.reauth("owner")
		req := map[string]string{"app": app, "title": "Site", "admin_user": "webmaster", "admin_password": "correct-horse-battery", "admin_email": "me@example.com"}
		if w := b.do("POST", "/api/v1/sites/cms.example.com/apps", req); w.Code == 400 {
			t.Errorf("%s refused by the panel: %s", app, body(w))
		}
		// The install is a background job: wait for it to call the agent.
		reached := false
		for i := 0; i < 200 && !reached; i++ {
			f.agent.mu.Lock()
			reached = strings.Contains(strings.Join(f.agent.calls, "\n"), `"app":"`+app+`"`)
			f.agent.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
		}
		if !reached {
			t.Errorf("%s never reached the agent", app)
		}
	}
}
