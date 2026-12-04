package web

import (
	"net/http"
	"strings"
	"testing"
)

func TestStaticFolderListingsAreRefused(t *testing.T) {
	f := setup(t, false)
	anon := f.browser()
	for _, p := range []string{"/static/", "/static", "/static/ui/", "/static/ui", "/static/ui/fonts/", "/static//", "/static/../", "/static/ui/../"} {
		// (The mux may redirect an unclean path to the folder first; the folder is then a 404.)
		if w := anon.do("GET", p, nil); w.Code == 200 || (w.Code >= 400 && w.Code != 404) {
			t.Errorf("%s: %d %.80s", p, w.Code, body(w))
		}
		if w := anon.do("GET", strings.TrimSuffix(p, "/"), nil); w.Code == 200 {
			t.Errorf("%s: %d %.80s", p, w.Code, body(w))
		}
	}
	if w := anon.do("GET", "/static/app.css", nil); w.Code != 200 {
		t.Fatalf("a file: %d", w.Code)
	}
	if w := anon.do("GET", "/static/nope.js", nil); w.Code != 404 {
		t.Fatalf("a missing file: %d", w.Code)
	}
}

func TestRemovingASiteDeletesItsWebhookSecret(t *testing.T) {
	f := setup(t, false)
	enableHook(t, f, "github")
	if _, ok := f.s.loadHook(t.Context(), "example.com"); !ok {
		t.Fatal("no hook secret to begin with")
	}
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	f.agent.replies["site.remove"] = `{"result":"removed"}`
	if w := admin.do("DELETE", "/api/v1/sites/example.com", nil); w.Code != 200 {
		t.Fatalf("remove: %d %s", w.Code, body(w))
	}
	if _, err := f.db.GetSetting(t.Context(), hookKey("example.com")); err == nil {
		t.Fatal("the hook secret survived the site")
	}
	// A new site of the same name cannot be deployed with the old secret.
	if w := f.hookPost("example.com", []byte(`{}`), map[string]string{"X-Hub-Signature-256": sign("anything", []byte(`{}`)), "X-GitHub-Event": "ping"}); w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
}

func TestPasswordChangeCountsWrongCurrentPasswordsAndLocks(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("ops")
	for i := 0; i < lockAfter-1; i++ {
		if w := b.do("POST", "/api/v1/account/password", map[string]string{"current": "wrong wrong wrong " + itoa(i), "new": "a brand new passphrase 9"}); w.Code != 403 {
			t.Fatalf("attempt %d: %d %s", i, w.Code, body(w))
		}
	}
	u, _ := f.db.UserByName(t.Context(), "ops")
	if u.FailedCount != lockAfter-1 {
		t.Fatalf("wrong current passwords were not counted: %d", u.FailedCount)
	}
	// The failure that reaches the threshold locks the address and ends this session.
	b.do("POST", "/api/v1/account/password", map[string]string{"current": "wrong wrong wrong", "new": "a brand new passphrase 9"})
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatalf("the session survived a lock: %d", w.Code)
	}
	if locked, _ := f.db.LoginLocked(t.Context(), u.ID, "192.0.2.10", f.now.Unix()); !locked {
		t.Fatal("not locked")
	}
	if rows := auditRows(t, f, "account.lock"); len(rows) != 1 {
		t.Fatalf("%v", rows)
	}
}

func TestPasswordChangeAndResetRevokeAPITokens(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	tokOps := func() string {
		admin.reauthed("owner")
		return admin.makeToken("script", []string{"system:read"}, 30)
	}
	// ops makes... tokens belong to the admin who makes them; use the admin's own password change.
	t1 := tokOps()
	if w := f.bearer("GET", "/api/v1/system", t1, ""); w.Code == http.StatusUnauthorized {
		t.Fatalf("token does not work to begin with: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/account/password", map[string]string{"current": f.pass["owner"], "new": "a brand new passphrase 9"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if w := f.bearer("GET", "/api/v1/system", t1, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("a token survived its owner's password change: %d", w.Code)
	}
	// An administrator's reset of another user ends that user's tokens too.
	f.pass["owner"] = "a brand new passphrase 9"
	u, _ := f.db.UserByName(t.Context(), "ops")
	id, err := f.db.CreateToken(t.Context(), u.ID, "ops script", "jj_abcd", "hash-ops", []string{"system:read"}, 0)
	if err != nil || id == 0 {
		t.Fatal(err)
	}
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/users/ops/reset", ""); w.Code != 200 {
		t.Fatalf("reset: %d %s", w.Code, body(w))
	}
	if n, _ := f.db.CountActiveTokens(t.Context(), u.ID); n != 0 {
		t.Fatalf("%d tokens survived the reset", n)
	}
}

func TestAccountWideLockRevokesTokensButOneAddressLockDoesNot(t *testing.T) {
	f := setup(t, false)
	u, _ := f.db.UserByName(t.Context(), "owner")
	if _, err := f.db.CreateToken(t.Context(), u.ID, "script", "jj_abcd", "hash-1", []string{"system:read"}, 0); err != nil {
		t.Fatal(err)
	}
	// A stranger's five failures lock his address only: the owner's script keeps working.
	failLogins(f, "203.0.113.5:1", "owner", 8)
	if n, _ := f.db.CountActiveTokens(t.Context(), u.ID); n != 1 {
		t.Fatalf("one address's lock revoked tokens: %d", n)
	}
	// Many addresses guessing reach the account-wide lock: tokens end, and it is on record.
	for i := 0; i < aggLockAfter; i++ {
		failLogins(f, "192.0.2."+itoa(100+i)+":1", "owner", 1)
	}
	if n, _ := f.db.CountActiveTokens(t.Context(), u.ID); n != 0 {
		t.Fatalf("tokens survived the account-wide lock: %d", n)
	}
	if rows := auditRows(t, f, "token.revoke.all"); len(rows) != 1 {
		t.Fatalf("%v", rows)
	}
}
