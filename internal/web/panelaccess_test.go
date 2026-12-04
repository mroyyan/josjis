package web

import (
	"strings"
	"testing"
)

const accessReply = `{"mode":"wireguard","listen":"10.88.0.1:23456","port":23456,"url":"http://10.88.0.1:23456","summary":"Private network (WireGuard)","panel_running":true,"wireguard":{"interface":"wg-josjis","subnet":"10.88.0.0/24","server_address":"10.88.0.1","udp_port":41234,"interface_up":true,"endpoint":"15.232.145.55","clients":[{"name":"phone","address":"10.88.0.2","created":"2026-12-04T12:00:00Z","last_handshake":""}]}}`

func TestPanelAccessIsReadByOperatorsAndByTokensWithTheReadScopeOnly(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	admin.reauth("owner")
	f.agent.replies = map[string]string{"panel.access.status": accessReply}
	if w := viewer.do("GET", "/api/v1/panel/access", nil); w.Code != 403 {
		t.Fatalf("viewer: %d", w.Code)
	}
	w := op.do("GET", "/api/v1/panel/access", nil)
	if w.Code != 200 || body(w) != accessReply {
		t.Fatalf("operator: %d %s", w.Code, body(w))
	}
	if !strings.Contains(f.agentCalls(), "panel.access.status") {
		t.Errorf("not forwarded:\n%s", f.agentCalls())
	}
	good := admin.makeToken("monitor", []string{"security:read"}, 30)
	bad := admin.makeToken("other", []string{"system:read"}, 30)
	if w := f.bearer("GET", "/api/v1/panel/access", good, ""); w.Code != 200 {
		t.Fatalf("token with security:read: %d %s", w.Code, body(w))
	}
	if w := f.bearer("GET", "/api/v1/panel/access", bad, ""); w.Code != 403 {
		t.Fatalf("token without the scope: %d", w.Code)
	}
	if w := f.bearer("GET", "/api/v1/panel/access", "", ""); w.Code != 401 {
		t.Fatalf("no credentials: %d", w.Code)
	}
	// Changing the way is not possible from the panel: no write route exists.
	for _, m := range []string{"PUT", "POST", "DELETE", "PATCH"} {
		if w := admin.do(m, "/api/v1/panel/access", map[string]string{"mode": "public"}); w.Code != 404 && w.Code != 405 {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
}
