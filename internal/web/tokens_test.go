package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"josjis/internal/ratelimit"
)

func (b *browser) reauth(user string) {
	b.f.t.Helper()
	b.f.now2()
	if w := b.do("POST", "/api/v1/auth/reauth", map[string]string{"code": b.f.code(user, 0)}); w.Code != 200 {
		b.f.t.Fatalf("reauth: %d %s", w.Code, body(w))
	}
}

func (b *browser) makeToken(name string, scopes []string, days int) string {
	b.f.t.Helper()
	w := b.do("POST", "/api/v1/tokens", map[string]any{"name": name, "scopes": scopes, "expires_days": days})
	if w.Code != 201 {
		b.f.t.Fatalf("create token: %d %s", w.Code, body(w))
	}
	var out struct{ Token string }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if !strings.HasPrefix(out.Token, "jj_") || len(out.Token) < 40 {
		b.f.t.Fatalf("token shape %q", out.Token)
	}
	return out.Token
}

// bearer sends one request with only an Authorization header: no cookies.
func (f *fixture) bearer(method, path, token, payload string) *httptest.ResponseRecorder {
	var rdr *strings.Reader
	if payload != "" {
		rdr = strings.NewReader(payload)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Host = host
	req.RemoteAddr = "192.0.2.77:4000"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	return w
}

func TestCreatingATokenNeedsAdminAndASecondFactor(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	payload := map[string]any{"name": "ci", "scopes": []string{"system:read"}}
	if w := op.do("POST", "/api/v1/tokens", payload); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/tokens", payload)
	if w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no reauth: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	admin.makeToken("ci", []string{"system:read"}, 30)
}

func TestTokenInputIsValidated(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	bad := []map[string]any{
		{"name": "", "scopes": []string{"system:read"}},
		{"name": "x;rm", "scopes": []string{"system:read"}},
		{"name": strings.Repeat("a", 41), "scopes": []string{"system:read"}},
		{"name": "ok", "scopes": []string{}},
		{"name": "ok", "scopes": []string{"admin:*"}},
		{"name": "ok", "scopes": []string{"sites:write"}},
		{"name": "ok", "scopes": []string{"system:read", "system:read"}},
		{"name": "ok", "scopes": []string{"system:read"}, "expires_days": 1000},
		{"name": "ok", "scopes": []string{"system:read"}, "expires_days": -1},
	}
	for _, p := range bad {
		if w := admin.do("POST", "/api/v1/tokens", p); w.Code < 400 || w.Code >= 500 {
			t.Errorf("%v: %d", p, w.Code)
		}
	}
}

func TestOnlyTheHashIsStoredAndNeverListed(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	tok := admin.makeToken("monitor", []string{"system:read"}, 30)
	list := admin.do("GET", "/api/v1/tokens", nil)
	if list.Code != 200 || !strings.Contains(body(list), "monitor") {
		t.Fatalf("list: %d %s", list.Code, body(list))
	}
	for _, leak := range []string{tok, hashToken(tok), tok[3:]} {
		if strings.Contains(body(list), leak) {
			t.Fatal("the listing leaks token material")
		}
	}
	rows, _ := f.db.ListTokens(t.Context())
	if len(rows) != 1 {
		t.Fatalf("%d tokens", len(rows))
	}
}

func TestBearerTokenScopesAndRoleCap(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	ro := admin.makeToken("read only", []string{"system:read"}, 30)
	rw := admin.makeToken("restarter", []string{"services:write", "system:read"}, 30)

	if w := f.bearer("GET", "/api/v1/system", ro, ""); w.Code != 200 {
		t.Fatalf("scoped read: %d %s", w.Code, body(w))
	}
	if w := f.bearer("GET", "/api/v1/sites", ro, ""); w.Code != 403 {
		t.Fatalf("missing scope: %d", w.Code)
	}
	if w := f.bearer("POST", "/api/v1/services/nginx/restart", ro, "{}"); w.Code != 403 {
		t.Fatalf("read token restarting: %d", w.Code)
	}
	if w := f.bearer("POST", "/api/v1/services/nginx/restart", rw, "{}"); w.Code != 200 {
		t.Fatalf("restart with scope (no CSRF needed for bearer): %d %s", w.Code, body(w))
	}
	// The owner is an administrator, but the token is capped below that: it
	// reaches nothing that needs admin rights, a second factor, or a session.
	for _, p := range [][2]string{
		{"GET", "/api/v1/audit"}, {"GET", "/api/v1/users"}, {"GET", "/api/v1/tokens"}, {"GET", "/api/v1/me"},
		{"POST", "/api/v1/tokens"}, {"POST", "/api/v1/sites"}, {"POST", "/api/v1/components/nginx/install"},
	} {
		if w := f.bearer(p[0], p[1], rw, "{}"); w.Code != 401 && w.Code != 403 {
			t.Errorf("%s %s reachable with a token: %d", p[0], p[1], w.Code)
		}
	}
	// Using a token to change something is on record.
	list, _ := f.db.AuditList(t.Context(), 50)
	found := false
	for _, e := range list {
		if e.Action == "token.use" && strings.Contains(e.Detail, "restarter") {
			found = true
		}
	}
	if !found {
		t.Fatal("token use was not audited")
	}
}

func TestBadRevokedAndExpiredTokensAreRefused(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	tok := admin.makeToken("temp", []string{"system:read"}, 1)
	if w := f.bearer("GET", "/api/v1/system", tok, ""); w.Code != 200 {
		t.Fatalf("fresh: %d", w.Code)
	}
	for _, bad := range []string{"", "jj_", "jj_nope", tok + "x", strings.ToUpper(tok), "Bearer " + tok} {
		if w := f.bearer("GET", "/api/v1/system", bad, ""); w.Code != 401 && w.Code != 429 {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}
	// Revoke: the same secret stops working at once.
	var id int64
	rows, _ := f.db.ListTokens(t.Context())
	id = rows[0].ID
	if w := admin.do("DELETE", "/api/v1/tokens/"+itoa(int(id)), nil); w.Code != 200 {
		t.Fatalf("revoke: %d", w.Code)
	}
	f.now2()
	if w := f.bearer("GET", "/api/v1/system", tok, ""); w.Code != 401 {
		t.Fatalf("revoked token: %d", w.Code)
	}
	// Expiry.
	admin.reauth("owner")
	tok2 := admin.makeToken("short", []string{"system:read"}, 1)
	*f.now = f.now.Add(25 * time.Hour)
	if w := f.bearer("GET", "/api/v1/system", tok2, ""); w.Code != 401 {
		t.Fatalf("expired token: %d", w.Code)
	}
}

func TestGuessingTokensIsRateLimited(t *testing.T) {
	f := setup(t, false)
	f.s.ipLimit = ratelimit.New(10, 5, 100) // the real limits, not the test fixture's
	limited := false
	for i := 0; i < 200; i++ {
		if w := f.bearer("GET", "/api/v1/system", "jj_"+strings.Repeat("a", 43), ""); w.Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("guessing was never throttled")
	}
}

func TestReadScopesOpenOnlyTheirOwnRoutesAndRespectTheOwnersRole(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	sec := admin.makeToken("sec", []string{"security:read", "backups:read", "update:read", "firewall:read"}, 30)
	sys := admin.makeToken("sys", []string{"system:read"}, 30)
	for _, c := range []struct{ path string }{{"/api/v1/security/hardening"}, {"/api/v1/security/crowdsec"}, {"/api/v1/backups"}, {"/api/v1/update"}, {"/api/v1/firewall"}} {
		if w := f.bearer("GET", c.path, sec, ""); w.Code != 200 {
			t.Errorf("%s with its scope: %d", c.path, w.Code)
		}
		if w := f.bearer("GET", c.path, sys, ""); w.Code != 403 {
			t.Errorf("%s with the wrong scope: %d", c.path, w.Code)
		}
	}
	// A scope never opens a route that changes something or needs a second factor.
	for _, c := range []struct{ m, p string }{{"POST", "/api/v1/backups"}, {"POST", "/api/v1/update/apply"}, {"POST", "/api/v1/firewall/enable"}, {"DELETE", "/api/v1/backups/x"}} {
		w := f.bearer(c.m, c.p, sec, "{}")
		if w.Code != 401 && w.Code != 403 {
			t.Errorf("%s %s with a read token: %d", c.m, c.p, w.Code)
		}
		if w.Code == 401 && !strings.Contains(body(w), "does not accept API tokens") {
			t.Errorf("%s %s: the refusal does not say why: %s", c.m, c.p, body(w))
		}
	}
	// A viewer's token cannot carry an operator scope's reach.
	reader := f.browser()
	reader.signIn("reader")
	reader.reauthed("reader")
	vt := reader.do("POST", "/api/v1/tokens", map[string]any{"name": "v", "scopes": []string{"security:read"}, "expires_days": 30})
	if vt.Code == 201 {
		var o struct{ Token string }
		decodeBody(t, vt.Body.String(), &o)
		if w := f.bearer("GET", "/api/v1/security/hardening", o.Token, ""); w.Code != 403 {
			t.Errorf("a viewer's token reached an operator route: %d", w.Code)
		}
	}
}
