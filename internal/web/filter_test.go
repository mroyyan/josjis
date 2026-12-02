package web

import (
	"strings"
	"testing"
)

func TestFilterRoutesAreGuardedAndForwardOnlyTheModeAndGroups(t *testing.T) {
	f := setup(t, false)
	anon, viewer, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	admin.signIn("owner")
	payload := map[string]any{"mode": "block", "groups": []string{"traversal", "sqli"}}
	if w := anon.do("GET", "/api/v1/sites/example.com/filter", nil); w.Code != 401 {
		t.Errorf("anonymous read: %d", w.Code)
	}
	if w := anon.do("PUT", "/api/v1/sites/example.com/filter", payload); w.Code != 401 {
		t.Errorf("anonymous write: %d", w.Code)
	}
	if w := viewer.do("GET", "/api/v1/sites/example.com/filter", nil); w.Code != 200 {
		t.Errorf("viewer read: %d", w.Code)
	}
	if w := viewer.do("PUT", "/api/v1/sites/example.com/filter", payload); w.Code != 403 {
		t.Errorf("viewer write: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/sites/example.com/filter", payload); w.Code != 200 {
		t.Fatalf("admin write: %d %s", w.Code, body(w))
	}
	if w := admin.do("PUT", "/api/v1/sites/example.com/filter", map[string]any{"mode": "block"}); w.Code != 200 {
		t.Fatalf("admin write without groups: %d %s", w.Code, body(w))
	}
	before := len(f.agent.calls)
	for _, bad := range []struct{ path, body string }{
		{"/api/v1/sites/example.com/filter", `{"mode":"block","pattern":"(.*)"}`},
		{"/api/v1/sites/example.com/filter", `{"mode":"block","rules":[{"pattern":"x"}]}`},
		{"/api/v1/sites/example.com/filter", `{"mode":"on"}`},
		{"/api/v1/sites/example.com/filter", `{}`},
		{"/api/v1/sites/example.com/filter", `{"mode":"block","groups":"traversal"}`},
		{"/api/v1/sites/example.com/filter", `{"mode":"block","groups":[1,2]}`},
		{"/api/v1/sites/example.com/filter", `{"mode":"block","groups":["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q"]}`},
		{"/api/v1/sites/example.com/filter", `[]`},
		{"/api/v1/sites/example.com/filter", `{"mode":"block"}{"mode":"off"}`},
		{"/api/v1/sites/..%2Fetc/filter", `{"mode":"off"}`},
		{"/api/v1/sites/a%20b/filter", `{"mode":"off"}`},
	} {
		if w := admin.do("PUT", bad.path, bad.body); w.Code == 200 {
			t.Errorf("accepted %s %s", bad.path, bad.body)
		}
	}
	if len(f.agent.calls) != before {
		t.Errorf("refused requests reached the agent: %v", f.agent.calls[before:])
	}
	var sets []string
	for _, c := range f.agent.calls {
		if strings.HasPrefix(c, "site.filter ") {
			sets = append(sets, c)
		}
	}
	if len(sets) != 2 {
		t.Fatalf("calls: %v", sets)
	}
	for _, want := range []string{`"domain":"example.com"`, `"mode":"block"`, `"groups":["traversal","sqli"]`, "by owner/admin"} {
		if !strings.Contains(sets[0], want) {
			t.Errorf("agent call lacks %s: %s", want, sets[0])
		}
	}
	// Without groups the agent chooses the default set: nothing is sent.
	if strings.Contains(sets[1], "groups") {
		t.Errorf("groups sent: %s", sets[1])
	}
}
