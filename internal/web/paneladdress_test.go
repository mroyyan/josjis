package web

import (
	"strings"
	"testing"
)

const addressReply = `{"mode":"ip","url":"https://15.232.145.55:23456","name":"15.232.145.55","ip":"15.232.145.55","port":23456,"certificate":{"kind":"letsencrypt","for":"ip","valid_until":"2026-12-10T12:00:00Z","days_left":5,"hours_left":120,"renewal_due":false,"fingerprint_sha256":"AA"},"renewal":{"result":"ok","last_attempt":"2026-12-08T03:30:00Z","error":"","timer_enabled":true,"note":""}}`

func TestPanelAddressIsReadByOperatorsAndPassedThrough(t *testing.T) {
	f := setup(t, false)
	viewer, op := f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	f.agent.replies = map[string]string{"panel.public.status": addressReply}
	if w := viewer.do("GET", "/api/v1/panel/address", nil); w.Code != 403 {
		t.Fatalf("viewer: %d", w.Code)
	}
	w := op.do("GET", "/api/v1/panel/address", nil)
	if w.Code != 200 || body(w) != addressReply {
		t.Fatalf("operator: %d %s", w.Code, body(w))
	}
	if w := op.do("GET", "/api/v1/panel/address?name=panel.example.com", nil); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if !strings.Contains(f.agentCalls(), `panel.public.status {"name":"panel.example.com","confirm":""} by ops/operator`) {
		t.Errorf("not forwarded:\n%s", f.agentCalls())
	}
}

func TestPanelAddressChangeIsForAdminSessionsWithAFreshCodeNeverTokens(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	req := map[string]string{"name": "panel.example.com", "confirm": "panel.example.com"}
	if w := op.do("PUT", "/api/v1/panel/address", req); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/panel/address", req); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no fresh code: %d %s", w.Code, body(w))
	}
	if strings.Contains(f.agentCalls(), "panel.public.set_name") {
		t.Fatal("reached the agent without a fresh second factor")
	}
	admin.reauth("owner")
	f.agent.replies = map[string]string{}
	f.agent.replies["panel.public.set_name"] = `{"mode":"domain","name":"panel.example.com","url":"https://panel.example.com:23456","changed":true,"restart_in_seconds":4}`
	w := admin.do("PUT", "/api/v1/panel/address", req)
	if w.Code != 200 || !strings.Contains(body(w), `"url":"https://panel.example.com:23456"`) {
		t.Fatalf("admin: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), `panel.public.set_name {"name":"panel.example.com","confirm":"panel.example.com"} by owner/admin`) {
		t.Errorf("not forwarded:\n%s", f.agentCalls())
	}
	// Unknown fields stop at the panel.
	if w := admin.do("PUT", "/api/v1/panel/address", `{"name":"a.example.com","confirm":"a.example.com","listen":"0.0.0.0:1"}`); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
	// A token never changes the address, whatever its scopes.
	tok := admin.makeToken("ci", []string{"system:read"}, 30)
	if w := f.bearer("PUT", "/api/v1/panel/address", tok, `{"name":"panel.example.com","confirm":"panel.example.com"}`); w.Code != 401 && w.Code != 403 {
		t.Errorf("token change: %d", w.Code)
	}
	if w := f.bearer("GET", "/api/v1/panel/address", tok, ""); w.Code != 401 && w.Code != 403 {
		t.Errorf("token read: %d", w.Code)
	}
}
