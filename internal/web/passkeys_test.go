package web

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"josjis/internal/webauthn"
	"josjis/internal/webauthn/webauthntest"
)

const (
	pkHost   = "localhost:8888"
	pkRP     = "localhost"
	pkOrigin = "http://localhost:8888"
)

// pkBrowser is a browser that reaches the panel as localhost, where a passkey
// has a valid relying party id.
func (f *fixture) pkBrowser() *browser {
	b := f.browser()
	b.host = pkHost
	return b
}

func tob64(b []byte) string { return b64.EncodeToString(b) }

func fromb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type optionsOut struct {
	Challenge        string
	RpId             string
	UserVerification string
	AllowCredentials []struct{ ID string }
	Error            string
}

func getOptions(t *testing.T, b *browser, path string, body any) (optionsOut, int) {
	t.Helper()
	if body == nil {
		body = struct{}{} // the panel wants a JSON content type on every POST
	}
	w := b.do("POST", path, body)
	var o optionsOut
	decodeBody(t, w.Body.String(), &o)
	return o, w.Code
}

// addPasskey registers an authenticator for a signed-in browser.
func addPasskey(t *testing.T, f *fixture, b *browser, user string, a *webauthntest.Authenticator) {
	t.Helper()
	b.reauthed(user)
	o, code := getOptions(t, b, "/api/v1/account/passkeys/register/options", map[string]string{"password": f.pass[user], "name": "key " + user})
	if code != 200 {
		t.Fatalf("register options: %d", code)
	}
	cd, att := a.Register(webauthntest.Params{RPID: pkRP, Origin: pkOrigin, Challenge: fromb64(t, o.Challenge)})
	w := b.do("POST", "/api/v1/account/passkeys/register", map[string]any{"client_data": tob64(cd), "attestation": tob64(att), "transports": []string{"usb", "bogus"}})
	if w.Code != 201 {
		t.Fatalf("register: %d %s", w.Code, body(w))
	}
}

func assertionBody(a *webauthntest.Authenticator, p webauthntest.Params, handle string) map[string]string {
	cd, ad, sig := a.Assert(p)
	return map[string]string{
		"credential_id": tob64(a.CredID), "client_data": tob64(cd), "authenticator_data": tob64(ad),
		"signature": tob64(sig), "user_handle": handle,
	}
}

// pendingOptions takes the password step and asks for passkey options.
func pendingOptions(t *testing.T, f *fixture, b *browser, user string) optionsOut {
	t.Helper()
	if w := b.password(user); w.Code != 200 || !strings.Contains(body(w), `"passkeys":true`) {
		t.Fatalf("password step: %d %s", w.Code, body(w))
	}
	o, code := getOptions(t, b, "/api/v1/auth/passkey/options", nil)
	if code != 200 {
		t.Fatalf("options: %d %s", code, o.Error)
	}
	if o.UserVerification != "required" || o.RpId != pkRP || len(o.AllowCredentials) == 0 {
		t.Fatalf("options: %+v", o)
	}
	return o
}

func good(o optionsOut, t *testing.T) webauthntest.Params {
	return webauthntest.Params{RPID: pkRP, Origin: pkOrigin, Challenge: fromb64(t, o.Challenge)}
}

func TestPasskeyRegistrationNeedsFreshSecondFactorAndPassword(t *testing.T) {
	f := setup(t, false)
	b := f.pkBrowser()
	b.signIn("ops")
	if w := b.do("POST", "/api/v1/account/passkeys/register/options", map[string]string{"password": f.pass["ops"]}); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	b.reauthed("ops")
	if w := b.do("POST", "/api/v1/account/passkeys/register/options", map[string]string{"password": "wrong wrong wrong"}); w.Code != 403 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	u, _ := f.db.UserByName(t.Context(), "ops")
	if u.FailedCount != 1 {
		t.Fatalf("a wrong password was not counted: %d", u.FailedCount)
	}
	// A page that skipped the options step cannot register anything.
	a := webauthntest.New(webauthn.AlgES256)
	cd, att := a.Register(webauthntest.Params{RPID: pkRP, Origin: pkOrigin, Challenge: make([]byte, 32)})
	if w := b.do("POST", "/api/v1/account/passkeys/register", map[string]any{"client_data": tob64(cd), "attestation": tob64(att)}); w.Code != 400 {
		t.Fatalf("unissued challenge: %d", w.Code)
	}
	addPasskey(t, f, b, "ops", a)
	w := b.do("GET", "/api/v1/account/passkeys", nil)
	var list struct {
		Passkeys []struct {
			ID         int64
			Name       string
			Transports []string
			Usable     bool
		}
		Max       int
		Login     bool
		Available bool
	}
	decodeBody(t, w.Body.String(), &list)
	if len(list.Passkeys) != 1 || list.Max != 5 || list.Login || !list.Available || !list.Passkeys[0].Usable ||
		list.Passkeys[0].Name != "key ops" || strings.Join(list.Passkeys[0].Transports, ",") != "usb" {
		t.Fatalf("%s", body(w))
	}
	if strings.Contains(body(w), "public") || strings.Contains(body(w), "cred") {
		t.Fatal("key material listed")
	}
	if !strings.Contains(strings.Join(auditActions(t, f), ","), "account.passkey.add") {
		t.Fatal("not audited")
	}
}

func TestPasskeyLimitOfFive(t *testing.T) {
	f := setup(t, false)
	b := f.pkBrowser()
	b.signIn("ops")
	for i := 0; i < 5; i++ {
		addPasskey(t, f, b, "ops", webauthntest.New(webauthn.AlgES256))
	}
	b.reauthed("ops")
	if _, code := getOptions(t, b, "/api/v1/account/passkeys/register/options", map[string]string{"password": f.pass["ops"]}); code != 409 {
		t.Fatalf("sixth passkey: %d", code)
	}
}

func TestPasskeyReplacesTheCodeStepAndChallengeIsSingleUse(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgEdDSA)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)

	b := f.pkBrowser()
	o := pendingOptions(t, f, b, "ops")
	req := assertionBody(a, good(o, t), "")
	if w := b.do("POST", "/api/v1/auth/passkey", req); w.Code != 200 || b.cookie("jj_session") == nil {
		t.Fatalf("passkey step: %d %s", w.Code, body(w))
	}
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatalf("not signed in: %d", w.Code)
	}
	if !strings.Contains(strings.Join(auditActions(t, f), ","), "login") {
		t.Fatal("not audited")
	}
	// The same response again, from a second pending session: the challenge is gone.
	c := f.pkBrowser()
	c.password("ops")
	if w := c.do("POST", "/api/v1/auth/passkey", req); w.Code != 401 {
		t.Fatalf("replay: %d", w.Code)
	}
	// A passkey does not make the password optional.
	d := f.pkBrowser()
	if w := d.do("POST", "/api/v1/auth/passkey/options", struct{}{}); w.Code != 401 {
		t.Fatalf("options without password: %d", w.Code)
	}
}

func TestPasskeyFailuresCountAndLockLikeCodes(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)

	cases := map[string]func(webauthntest.Params) webauthntest.Params{
		"wrong origin":  func(p webauthntest.Params) webauthntest.Params { p.Origin = "http://localhost:9999"; return p },
		"wrong rp id":   func(p webauthntest.Params) webauthntest.Params { p.RPID = "example.com"; return p },
		"missing UV":    func(p webauthntest.Params) webauthntest.Params { p.Flags = webauthntest.FlagUP; return p },
		"bad signature": func(p webauthntest.Params) webauthntest.Params { p.CorruptSignature = true; return p },
		"creation type": func(p webauthntest.Params) webauthntest.Params { p.Type = "webauthn.create"; return p },
	}
	b := f.pkBrowser()
	o := pendingOptions(t, f, b, "ops")
	n := 0
	for name, mod := range cases {
		if n > 0 {
			o, _ = getOptions(t, b, "/api/v1/auth/passkey/options", nil)
		}
		w := b.do("POST", "/api/v1/auth/passkey", assertionBody(a, mod(good(o, t)), ""))
		if n < 4 {
			if w.Code != 401 || !strings.Contains(body(w), badCredentials) {
				t.Fatalf("%s: %d %s", name, w.Code, body(w))
			}
			u, _ := f.db.UserByName(t.Context(), "ops")
			if u.FailedCount != n+1 {
				t.Fatalf("%s: failure not counted (%d)", name, u.FailedCount)
			}
		} else {
			// The fifth failure locks the account and ends the pending session.
			if w.Code != 401 || b.cookie("jj_pending") != nil {
				t.Fatalf("%s: pending session kept after lock: %d", name, w.Code)
			}
			u, _ := f.db.UserByName(t.Context(), "ops")
			if _, until := f.db.BucketFailures(t.Context(), u.ID, "192.0.2.10"); until <= f.now.Unix() {
				t.Fatal("account not locked for this address")
			}
		}
		n++
	}
	// Locked: not even the right passkey gets in, as with the right code.
	c := f.pkBrowser()
	if w := c.password("ops"); w.Code != 401 {
		t.Fatalf("locked account took a password: %d", w.Code)
	}
	if w := f.pkBrowser().do("POST", "/api/v1/auth/passkey", assertionBody(a, good(o, t), "")); w.Code != 401 {
		t.Fatalf("%d", w.Code)
	}
	if !strings.Contains(strings.Join(auditActions(t, f), ","), "login") {
		t.Fatal("failures not audited")
	}
}

func TestPasskeyChallengeExpires(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)
	b := f.pkBrowser()
	o := pendingOptions(t, f, b, "ops")
	*f.now = f.now.Add(webauthn.CeremonyTTL + time.Second)
	if w := b.do("POST", "/api/v1/auth/passkey", assertionBody(a, good(o, t), "")); w.Code != 401 {
		t.Fatalf("expired challenge: %d", w.Code)
	}
}

func TestPasskeyOfAnotherUserIsRefused(t *testing.T) {
	f := setup(t, false)
	ownerKey := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("owner")
	addPasskey(t, f, s, "owner", ownerKey)
	opsKey := webauthntest.New(webauthn.AlgES256)
	s2 := f.pkBrowser()
	s2.signIn("ops")
	addPasskey(t, f, s2, "ops", opsKey)

	b := f.pkBrowser()
	o := pendingOptions(t, f, b, "ops")
	if w := b.do("POST", "/api/v1/auth/passkey", assertionBody(ownerKey, good(o, t), "")); w.Code != 401 {
		t.Fatalf("owner's passkey signed ops in: %d", w.Code)
	}
	if u, _ := f.db.UserByName(t.Context(), "ops"); u.FailedCount != 1 {
		t.Fatalf("not counted against the account being signed in: %d", u.FailedCount)
	}
	// Another user's credential is never offered to ops.
	o, _ = getOptions(t, b, "/api/v1/auth/passkey/options", nil)
	for _, c := range o.AllowCredentials {
		if c.ID == tob64(ownerKey.CredID) {
			t.Fatal("offered another user's credential")
		}
	}
	// And one user cannot register another's credential id.
	s3 := f.pkBrowser()
	s3.signIn("reader")
	s3.reauthed("reader")
	o2, _ := getOptions(t, s3, "/api/v1/account/passkeys/register/options", map[string]string{"password": f.pass["reader"]})
	cd, att := ownerKey.Register(webauthntest.Params{RPID: pkRP, Origin: pkOrigin, Challenge: fromb64(t, o2.Challenge)})
	if w := s3.do("POST", "/api/v1/account/passkeys/register", map[string]any{"client_data": tob64(cd), "attestation": tob64(att)}); w.Code != 400 {
		t.Fatalf("duplicate credential id: %d", w.Code)
	}
}

func TestPasskeyCounterRollbackIsRefused(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)
	for i := 0; i < 2; i++ {
		b := f.pkBrowser()
		o := pendingOptions(t, f, b, "ops")
		if w := b.do("POST", "/api/v1/auth/passkey", assertionBody(a, good(o, t), "")); w.Code != 200 {
			t.Fatalf("round %d: %d %s", i, w.Code, body(w))
		}
	}
	a.Counter = 0 // a copy of the key that is behind
	b := f.pkBrowser()
	o := pendingOptions(t, f, b, "ops")
	if w := b.do("POST", "/api/v1/auth/passkey", assertionBody(a, good(o, t), "")); w.Code != 401 {
		t.Fatalf("rolled back counter accepted: %d", w.Code)
	}
	// A device that never counts (always 0) is fine.
	z := webauthntest.New(webauthn.AlgEdDSA)
	z.Static = true
	addPasskey(t, f, s, "ops", z)
	for i := 0; i < 2; i++ {
		b := f.pkBrowser()
		o := pendingOptions(t, f, b, "ops")
		if w := b.do("POST", "/api/v1/auth/passkey", assertionBody(z, good(o, t), "")); w.Code != 200 {
			t.Fatalf("static counter round %d: %d %s", i, w.Code, body(w))
		}
	}
}

func handleOf(t *testing.T, f *fixture, user string) string {
	t.Helper()
	u, _ := f.db.UserByName(t.Context(), user)
	h, err := f.db.PasskeyHandle(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	return tob64(h)
}

func TestPasswordlessSignIn(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)
	handle := handleOf(t, f, "ops")

	try := func(mod func(*webauthntest.Params)) int {
		b := f.pkBrowser()
		o, code := getOptions(t, b, "/api/v1/auth/passkey/login/options", nil)
		if code != 200 || len(o.AllowCredentials) != 0 || o.UserVerification != "required" {
			t.Fatalf("options: %d %+v", code, o)
		}
		p := good(o, t)
		if mod != nil {
			mod(&p)
		}
		w := b.do("POST", "/api/v1/auth/passkey/login", assertionBody(a, p, handle))
		if w.Code == 200 && b.do("GET", "/api/v1/me", nil).Code != 200 {
			t.Fatal("no session after passwordless sign-in")
		}
		return w.Code
	}
	// Off by default.
	if c := try(nil); c != 401 {
		t.Fatalf("passwordless sign-in works without being turned on: %d", c)
	}
	if u, _ := f.db.UserByName(t.Context(), "ops"); u.FailedCount != 0 {
		t.Fatalf("a refusal before verification was counted: %d", u.FailedCount)
	}
	// Turning it on needs a fresh second factor and the password.
	*f.now = f.now.Add(6 * time.Minute)
	if w := s.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": f.pass["ops"]}); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	s.reauthed("ops")
	if w := s.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": "nope nope nope nope"}); w.Code != 403 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := s.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": f.pass["ops"]}); w.Code != 200 {
		t.Fatalf("enable: %d %s", w.Code, body(w))
	}
	if c := try(nil); c != 200 {
		t.Fatalf("passwordless sign-in: %d", c)
	}
	// Everything the second step checks is checked here too, and failures count.
	for i, mod := range []func(*webauthntest.Params){
		func(p *webauthntest.Params) { p.Origin = "http://localhost:9999" },
		func(p *webauthntest.Params) { p.RPID = "example.com" },
		func(p *webauthntest.Params) { p.Flags = webauthntest.FlagUP },
		func(p *webauthntest.Params) { p.CorruptSignature = true },
	} {
		if c := try(mod); c != 401 {
			t.Fatalf("case %d accepted: %d", i, c)
		}
		if u, _ := f.db.UserByName(t.Context(), "ops"); u.FailedCount != i+1 {
			t.Fatalf("case %d: failures %d", i, u.FailedCount)
		}
	}
	// The wrong user handle is refused.
	b := f.pkBrowser()
	o, _ := getOptions(t, b, "/api/v1/auth/passkey/login/options", nil)
	if w := b.do("POST", "/api/v1/auth/passkey/login", assertionBody(a, good(o, t), tob64([]byte("someone else")))); w.Code != 401 {
		t.Fatalf("wrong handle: %d", w.Code)
	}
	// A challenge cannot be used twice.
	b = f.pkBrowser()
	o, _ = getOptions(t, b, "/api/v1/auth/passkey/login/options", nil)
	req := assertionBody(a, good(o, t), handle)
	if w := b.do("POST", "/api/v1/auth/passkey/login", req); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if w := f.pkBrowser().do("POST", "/api/v1/auth/passkey/login", req); w.Code != 401 {
		t.Fatalf("replay: %d", w.Code)
	}
	// A challenge issued for the password flow does not work here, nor the reverse.
	c := f.pkBrowser()
	po := pendingOptions(t, f, c, "ops")
	if w := f.pkBrowser().do("POST", "/api/v1/auth/passkey/login", assertionBody(a, good(po, t), handle)); w.Code != 401 {
		t.Fatalf("pending challenge used for passwordless: %d", w.Code)
	}
	// Removing the last passkey turns it off.
	s.reauthed("ops")
	list := s.do("GET", "/api/v1/account/passkeys", nil)
	var l struct{ Passkeys []struct{ ID int64 } }
	decodeBody(t, list.Body.String(), &l)
	w := s.do("POST", "/api/v1/account/passkeys/"+itoa(int(l.Passkeys[0].ID))+"/delete", map[string]string{"password": f.pass["ops"]})
	if w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, body(w))
	}
	if u, _ := f.db.UserByName(t.Context(), "ops"); u.PasskeyLogin {
		t.Fatal("passwordless sign-in survived the last passkey")
	}
}

func TestPasswordlessIsRefusedForLockedOrDisabledAccounts(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)
	s.reauthed("ops")
	s.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": f.pass["ops"]})
	handle := handleOf(t, f, "ops")
	u, _ := f.db.UserByName(t.Context(), "ops")
	_ = f.db.SetBucketLock(t.Context(), u.ID, "192.0.2.10", f.now.Unix()+600)
	b := f.pkBrowser()
	o, _ := getOptions(t, b, "/api/v1/auth/passkey/login/options", nil)
	if w := b.do("POST", "/api/v1/auth/passkey/login", assertionBody(a, good(o, t), handle)); w.Code != 401 {
		t.Fatalf("locked: %d", w.Code)
	}
	_ = f.db.SetBucketLock(t.Context(), u.ID, "192.0.2.10", 0)
	admin := f.pkBrowser()
	admin.signIn("owner")
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/users/ops", map[string]any{"role": "operator", "disabled": true}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	b = f.pkBrowser()
	o, _ = getOptions(t, b, "/api/v1/auth/passkey/login/options", nil)
	if w := b.do("POST", "/api/v1/auth/passkey/login", assertionBody(a, good(o, t), handle)); w.Code != 401 {
		t.Fatalf("disabled: %d", w.Code)
	}
}

func TestPasskeyDeleteNeedsReauthAndPasswordAndOwnership(t *testing.T) {
	f := setup(t, false)
	k1, k2 := webauthntest.New(webauthn.AlgES256), webauthntest.New(webauthn.AlgES256)
	a, c := f.pkBrowser(), f.pkBrowser()
	a.signIn("ops")
	c.signIn("reader")
	addPasskey(t, f, a, "ops", k1)
	addPasskey(t, f, c, "reader", k2)
	id := func(b *browser) string {
		var l struct{ Passkeys []struct{ ID int64 } }
		decodeBody(t, b.do("GET", "/api/v1/account/passkeys", nil).Body.String(), &l)
		return itoa(int(l.Passkeys[0].ID))
	}
	opsKey, readerKey := id(a), id(c)
	*f.now = f.now.Add(6 * time.Minute)
	if w := a.do("POST", "/api/v1/account/passkeys/"+opsKey+"/delete", map[string]string{"password": f.pass["ops"]}); w.Code != 403 {
		t.Fatalf("stale reauth: %d", w.Code)
	}
	a.reauthed("ops")
	if w := a.do("POST", "/api/v1/account/passkeys/"+opsKey+"/delete", map[string]string{"password": "wrong wrong wrong"}); w.Code != 403 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := a.do("POST", "/api/v1/account/passkeys/"+readerKey+"/delete", map[string]string{"password": f.pass["ops"]}); w.Code != 404 {
		t.Fatalf("deleted another user's passkey: %d", w.Code)
	}
	if l, _ := f.db.ListPasskeys(t.Context(), 3); len(l) != 1 {
		t.Fatal("other user's passkey gone")
	}
	if w := a.do("POST", "/api/v1/account/passkeys/"+opsKey+"/delete", map[string]string{"password": f.pass["ops"]}); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, body(w))
	}
}

func TestPasskeysNeedAHostNameAndSecureContext(t *testing.T) {
	f := setup(t, false)
	b := f.browser() // 127.0.0.1
	b.signIn("ops")
	var l struct {
		Available bool
		Reason    string
	}
	decodeBody(t, b.do("GET", "/api/v1/account/passkeys", nil).Body.String(), &l)
	if l.Available || l.Reason == "" {
		t.Fatalf("passkeys offered on an IP address: %+v", l)
	}
	b.reauthed("ops")
	if _, code := getOptions(t, b, "/api/v1/account/passkeys/register/options", map[string]string{"password": f.pass["ops"]}); code != 400 {
		t.Fatalf("options on an IP address: %d", code)
	}
	for _, c := range []struct {
		scheme, host string
		ok           bool
	}{
		{"https", "panel.example.com", true}, {"https", "panel.example.com:8888", true}, {"http", "localhost:8888", true},
		{"http", "panel.example.com", false}, {"https", "127.0.0.1:8888", false}, {"https", "[::1]:8888", false}, {"https", "", false},
	} {
		rp, origin, err := passkeyScope(c.scheme, c.host)
		if (err == nil) != c.ok {
			t.Errorf("%s://%s: %v", c.scheme, c.host, err)
		}
		if c.ok && (origin != c.scheme+"://"+c.host || !strings.HasPrefix(c.host, rp)) {
			t.Errorf("%s://%s: rp %q origin %q", c.scheme, c.host, rp, origin)
		}
	}
	// The default port is left out, because a browser leaves it out of the origin and of the Host header.
	if o, err := ParsePublicOrigin("https://panel.example.com:443"); err != nil || o != "https://panel.example.com" {
		t.Errorf("default port: %q %v", o, err)
	}
	if o, err := ParsePublicOrigin("https://panel.example.com:8443"); err != nil || o != "https://panel.example.com:8443" {
		t.Errorf("other port: %q %v", o, err)
	}
	for v, ok := range map[string]bool{"https://panel.example.com": true, "https://panel.example.com/x": false, "ftp://x.example.com": false, "https://1.2.3.4": true, "http://1.2.3.4": false, "https://1.2.3.4:23683": true, "panel.example.com": false, "http://localhost:8888": true} {
		if _, err := ParsePublicOrigin(v); (err == nil) != ok {
			t.Errorf("ParsePublicOrigin(%q): %v", v, err)
		}
	}
}

// The public mode by IP address starts the panel with an https IP origin: it must be accepted, and passkeys stay
// unavailable there.
func TestPublicOriginIPAddress(t *testing.T) {
	if o, err := ParsePublicOrigin("https://108.137.73.108:23683"); err != nil || o != "https://108.137.73.108:23683" {
		t.Errorf("ip origin: %q %v", o, err)
	}
	if _, _, err := passkeyScope("https", "108.137.73.108:23683"); err == nil {
		t.Error("passkeys must stay refused at an IP address")
	}
}

// With a public origin configured, the relying party comes from it and not
// from the request.
func TestPasskeyPublicOriginOverridesHost(t *testing.T) {
	f := setup(t, false)
	f.s.cfg.PublicOrigin = "http://localhost:8888"
	f.s.hosts["panel.example.com"] = true
	r := httptest.NewRequest("GET", "http://panel.example.com/", nil)
	r.Host = "panel.example.com"
	if _, _, err := f.s.rpFor(r); err == nil {
		t.Fatal("another host accepted while a public origin is set")
	}
	r.Host = "localhost:8888"
	rp, origin, err := f.s.rpFor(r)
	if err != nil || rp != "localhost" || origin != "http://localhost:8888" {
		t.Fatalf("%q %q %v", rp, origin, err)
	}
	// A host that is not on the list is never used, whatever the scheme.
	f.s.cfg.PublicOrigin = ""
	r.Host = "evil.example.com"
	if _, _, err := f.s.rpFor(r); err == nil {
		t.Fatal("unlisted host accepted")
	}
}

func TestPasskeyHTTPSModeUsesHTTPSOrigin(t *testing.T) {
	f := setup(t, true)
	f.s.hosts["panel.example.com:8888"] = true
	r := httptest.NewRequest("GET", "https://panel.example.com:8888/", nil)
	r.Host = "panel.example.com:8888"
	rp, origin, err := f.s.rpFor(r)
	if err != nil || rp != "panel.example.com" || origin != "https://panel.example.com:8888" {
		t.Fatalf("%q %q %v", rp, origin, err)
	}
}

func TestPasskeyResponsesStaySmallAndJSON(t *testing.T) {
	f := setup(t, false)
	b := f.pkBrowser()
	// Garbage never panics and is a plain 4xx.
	for _, p := range []string{"/api/v1/auth/passkey", "/api/v1/auth/passkey/login"} {
		for _, body := range []string{`{}`, `{"client_data":"!!"}`, `[]`, `{"client_data":"e30","authenticator_data":"AA","signature":"AA","credential_id":"AA"}`} {
			w := b.do("POST", p, body)
			if w.Code < 400 || w.Code >= 500 {
				t.Errorf("%s %s: %d", p, body, w.Code)
			}
			var j map[string]any
			if json.Unmarshal(w.Body.Bytes(), &j) != nil {
				t.Errorf("%s: not JSON", p)
			}
		}
	}
}
