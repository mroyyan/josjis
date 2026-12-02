package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAccessRoutesAreGuardedAndForwardTypedValues(t *testing.T) {
	f := setup(t, false)
	anon, viewer, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	admin.signIn("owner")
	const pw = "a very long secret password"
	payload := map[string]any{
		"auth":       map[string]any{"path": "/admin", "users": []map[string]string{{"name": "alice", "password": pw}, {"name": "bob"}}},
		"ip":         map[string]any{"mode": "allow", "list": []string{"10.0.0.0/8"}},
		"rate_limit": 5, "block_bots": true, "hsts": "1y", "nosniff": true, "csp": "strict", "canonical": "www", "hotlink": true,
	}
	if w := anon.do("GET", "/api/v1/sites/example.com/access", nil); w.Code != 401 {
		t.Errorf("anonymous read: %d", w.Code)
	}
	if w := anon.do("PUT", "/api/v1/sites/example.com/access", payload); w.Code != 401 {
		t.Errorf("anonymous write: %d", w.Code)
	}
	if w := viewer.do("GET", "/api/v1/sites/example.com/access", nil); w.Code != 200 {
		t.Errorf("viewer read: %d", w.Code)
	}
	if w := viewer.do("PUT", "/api/v1/sites/example.com/access", payload); w.Code != 403 {
		t.Errorf("viewer write: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/sites/example.com/access", payload); w.Code != 200 {
		t.Fatalf("admin write: %d %s", w.Code, body(w))
	}
	// Unknown fields, a bad domain and other shapes never reach the agent.
	before := len(f.agent.calls)
	for _, bad := range []struct{ path, body string }{
		{"/api/v1/sites/example.com/access", `{"x":1}`},
		{"/api/v1/sites/example.com/access", `{"auth":{"users":[{"name":"a","hash":"$2a$"}]}}`},
		{"/api/v1/sites/example.com/access", `[]`},
		{"/api/v1/sites/..%2Fetc/access", `{}`},
		{"/api/v1/sites/a%20b/access", `{}`},
	} {
		if w := admin.do("PUT", bad.path, bad.body); w.Code == 200 {
			t.Errorf("accepted %s %s", bad.path, bad.body)
		}
	}
	if len(f.agent.calls) != before {
		t.Errorf("refused requests reached the agent: %v", f.agent.calls[before:])
	}
	var set string
	for _, c := range f.agent.calls {
		if strings.HasPrefix(c, "site.access ") {
			set = c
		}
	}
	for _, want := range []string{`"domain":"example.com"`, `"users":[{"name":"alice","password":"` + pw + `"},{"name":"bob"}]`, `"list":["10.0.0.0/8"]`, `"rate_limit":5`, "by owner/admin"} {
		if !strings.Contains(set, want) {
			t.Errorf("agent call lacks %s: %s", want, set)
		}
	}
	// The password is not written to the panel's audit log.
	list, _ := f.db.AuditList(context.Background(), 500)
	dump, _ := json.Marshal(list)
	if strings.Contains(string(dump), pw) {
		t.Error("the password reached the audit log")
	}
}
