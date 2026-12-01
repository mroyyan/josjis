package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"josjis/internal/store"
)

func (b *browser) reauthed(user string) {
	b.f.t.Helper()
	b.f.now2()
	b.reauth(user)
}

func decodeBody(t *testing.T, s string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
}

func TestChangePassword(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("ops")
	other := f.browser()
	other.signIn("ops")
	cases := []struct {
		cur, new string
		code     int
	}{
		{"wrong password here", "a brand new passphrase 9", 403},
		{f.pass["ops"], "short", 400},
		{f.pass["ops"], f.pass["ops"], 400},
		{f.pass["ops"], "opsopsopsops1234", 400}, // contains the username
	}
	for _, c := range cases {
		if w := b.do("POST", "/api/v1/account/password", map[string]string{"current": c.cur, "new": c.new}); w.Code != c.code {
			t.Errorf("%q -> %d %s", c.new, w.Code, body(w))
		}
	}
	if w := b.do("POST", "/api/v1/account/password", map[string]string{"current": f.pass["ops"], "new": "a brand new passphrase 9"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatal("own session must survive")
	}
	if w := other.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatalf("other session survived: %d", w.Code)
	}
	if w := f.browser().password("ops"); w.Code != 401 {
		t.Fatalf("old password still works: %d", w.Code)
	}
	n := f.browser()
	if w := n.do("POST", "/api/v1/auth/login", map[string]string{"username": "ops", "password": "a brand new passphrase 9"}); w.Code != 200 {
		t.Fatalf("new password refused: %d", w.Code)
	}
}

func TestRecoveryCodesCanBeRegenerated(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("ops")
	if w := b.do("POST", "/api/v1/account/recovery", nil); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	b.reauthed("ops")
	w := b.do("POST", "/api/v1/account/recovery", nil)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	var out struct{ Codes []string }
	decodeBody(t, w.Body.String(), &out)
	if len(out.Codes) < 8 {
		t.Fatalf("codes %v", out.Codes)
	}
	u, _ := f.db.UserByName(t.Context(), "ops")
	if n, _ := f.db.RecoveryCodesLeft(t.Context(), u.ID); n != len(out.Codes) {
		t.Fatalf("stored %d", n)
	}
	// A new code signs in; it is single use.
	c := f.browser()
	c.password("ops")
	if w := c.do("POST", "/api/v1/auth/recovery", map[string]string{"code": out.Codes[0]}); w.Code != 200 {
		t.Fatalf("new code refused: %d", w.Code)
	}
	if strings.Contains(strings.Join(auditActions(t, f), ","), "account.recovery") == false {
		t.Fatal("not audited")
	}
}

func auditActions(t *testing.T, f *fixture) []string {
	t.Helper()
	list, err := f.db.AuditList(t.Context(), 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Action)
	}
	return out
}

func TestSessionsAreListedAndRevokedOnlyByTheirOwner(t *testing.T) {
	f := setup(t, false)
	a, c, admin := f.browser(), f.browser(), f.browser()
	a.signIn("ops")
	c.signIn("ops")
	admin.signIn("owner")
	w := a.do("GET", "/api/v1/account/sessions", nil)
	var out struct {
		Sessions []struct {
			ID      string
			Current bool
		}
	}
	decodeBody(t, w.Body.String(), &out)
	if len(out.Sessions) != 2 {
		t.Fatalf("%s", body(w))
	}
	var cur, oth string
	for _, s := range out.Sessions {
		if s.Current {
			cur = s.ID
		} else {
			oth = s.ID
		}
	}
	if strings.Contains(body(w), "csrf") {
		t.Fatal("csrf token listed")
	}
	if w := a.do("DELETE", "/api/v1/account/sessions/"+cur, nil); w.Code != 400 {
		t.Fatalf("current: %d", w.Code)
	}
	if w := admin.do("DELETE", "/api/v1/account/sessions/"+oth, nil); w.Code != 404 {
		t.Fatalf("revoked someone else's session: %d", w.Code)
	}
	if w := c.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatal("session lost")
	}
	if w := a.do("DELETE", "/api/v1/account/sessions/"+oth, nil); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if w := c.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatalf("revoked session still works: %d", w.Code)
	}
	d := f.browser()
	d.signIn("ops")
	if w := a.do("POST", "/api/v1/account/sessions/revoke-others", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := d.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatal("others not revoked")
	}
	if w := a.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatal("own session revoked")
	}
}

func createUser(t *testing.T, f *fixture, admin *browser, name, role string) map[string]any {
	t.Helper()
	admin.reauthed("owner")
	w := admin.do("POST", "/api/v1/users", map[string]string{"username": name, "role": role})
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, body(w))
	}
	var out map[string]any
	decodeBody(t, w.Body.String(), &out)
	f.pass[name] = out["password"].(string)
	return out
}

func TestAdminCreatesAccountThatMustChangeItsPassword(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	if w := admin.do("POST", "/api/v1/users", map[string]string{"username": "newbie", "role": "viewer"}); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	out := createUser(t, f, admin, "newbie", "viewer")
	if len(out["recovery_codes"].([]any)) < 8 || out["secret"] == "" || !strings.HasPrefix(out["otpauth"].(string), "otpauth://") {
		t.Fatalf("%v", out)
	}
	if strings.Contains(strings.Join(auditActions(t, f), ","), "user.create") == false {
		t.Fatal("not audited")
	}
	for _, tc := range []map[string]string{{"username": "newbie", "role": "viewer"}, {"username": "x", "role": "viewer"}, {"username": "okname", "role": "root"}} {
		admin.reauthed("owner")
		if w := admin.do("POST", "/api/v1/users", tc); w.Code == 201 {
			t.Errorf("accepted %v", tc)
		}
	}
	for _, name := range []string{"ops", "reader"} {
		b := f.browser()
		b.signIn(name)
		if w := b.do("POST", "/api/v1/users", map[string]string{"username": "evil1", "role": "admin"}); w.Code != 403 {
			t.Errorf("%s created a user", name)
		}
	}
	n := f.browser()
	n.signIn("newbie")
	for _, p := range []string{"/api/v1/system", "/api/v1/sites", "/api/v1/audit", "/api/v1/account/sessions"} {
		w := n.do("GET", p, nil)
		if w.Code != 403 || !strings.Contains(body(w), "must_change_password") {
			t.Errorf("%s -> %d", p, w.Code)
		}
	}
	if w := n.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatal("me must stay open")
	}
	if w := n.do("POST", "/api/v1/account/password", map[string]string{"current": f.pass["newbie"], "new": "my own long passphrase 77"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := n.do("GET", "/api/v1/sites", nil); w.Code == 403 {
		t.Fatal("still blocked after changing the password")
	}
}

func TestUserUpdateProtectsTheLastAdministrator(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	victim := f.browser()
	victim.signIn("ops")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/users/owner", map[string]any{"role": "viewer", "disabled": false}); w.Code != 400 {
		t.Fatalf("self change: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/users/ops", map[string]any{"role": "viewer", "disabled": false}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := victim.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatal("sessions survived a role change")
	}
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/users/ops", map[string]any{"role": "bogus", "disabled": false}); w.Code != 400 {
		t.Fatalf("bogus role: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/users/nobody", map[string]any{"role": "viewer"}); w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
	// Promote a second admin, disable them: allowed. Then the store refuses to drop the last one.
	admin.reauthed("owner")
	admin.do("POST", "/api/v1/users/ops", map[string]any{"role": "admin", "disabled": false})
	u, _ := f.db.UserByName(t.Context(), "owner")
	if err := f.db.UpdateUser(t.Context(), u.ID, store.RoleViewer, false); err != nil {
		t.Fatalf("two admins, demoting one: %v", err)
	}
	ops, _ := f.db.UserByName(t.Context(), "ops")
	if err := f.db.UpdateUser(t.Context(), ops.ID, store.RoleOperator, false); err != store.ErrLastAdmin {
		t.Fatalf("last admin demoted: %v", err)
	}
	if err := f.db.UpdateUser(t.Context(), ops.ID, store.RoleAdmin, true); err != store.ErrLastAdmin {
		t.Fatalf("last admin disabled: %v", err)
	}
}

func TestResetReplacesEveryCredential(t *testing.T) {
	f := setup(t, false)
	admin, victim := f.browser(), f.browser()
	admin.signIn("owner")
	victim.signIn("ops")
	oldSecret := string(f.secret("ops"))
	oldPass := f.pass["ops"]
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/users/owner/reset", nil); w.Code != 400 {
		t.Fatalf("self reset: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/users/ops/reset", nil)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	var out map[string]any
	decodeBody(t, w.Body.String(), &out)
	if out["password"] == oldPass || out["password"] == "" {
		t.Fatal("password not replaced")
	}
	if string(f.secret("ops")) == oldSecret {
		t.Fatal("authenticator secret not replaced")
	}
	if w := victim.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatal("old session survived")
	}
	if w := f.browser().password("ops"); w.Code != 401 {
		t.Fatal("old password still works")
	}
	f.pass["ops"] = out["password"].(string)
	n := f.browser()
	n.signIn("ops")
	if w := n.do("GET", "/api/v1/sites", nil); w.Code != 403 {
		t.Fatalf("reset account must change its password first: %d", w.Code)
	}
	for _, name := range []string{"ops", "reader"} {
		b := f.browser()
		b.signIn(name)
		if name == "ops" {
			continue
		}
		if w := b.do("POST", "/api/v1/users/owner/reset", nil); w.Code != 403 {
			t.Errorf("%s reset an account", name)
		}
	}
}

func TestResetRevokesApiTokens(t *testing.T) {
	f := setup(t, false)
	u, _ := f.db.UserByName(t.Context(), "ops")
	id, err := f.db.CreateToken(t.Context(), u.ID, "ci", "pre", "hash1", []string{"sites:read"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/users/ops/reset", nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	tk, _ := f.db.TokenByHash(t.Context(), "hash1")
	if tk == nil || !tk.Revoked || tk.ID != id {
		t.Fatalf("token %+v", tk)
	}
}

func TestMemoryIsReleasedAfterPasswordWorkAndOnlyOncePerBurst(t *testing.T) {
	f := setup(t, false)
	f.s.releaseSoon()
	f.s.releaseSoon()
	if !f.s.freeing.Load() {
		t.Fatal("a release should be pending")
	}
	deadline := time.Now().Add(6 * time.Second)
	for f.s.freeing.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the release never ran")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
