package web

import (
	"testing"
	"time"

	"josjis/internal/webauthn"
	"josjis/internal/webauthn/webauthntest"
)

// addSyncedPasskey registers an authenticator that reports the backup-eligible flag, as a passkey
// kept by a platform or a password manager does.
func addSyncedPasskey(t *testing.T, f *fixture, b *browser, user string, a *webauthntest.Authenticator) {
	t.Helper()
	b.reauthed(user)
	o, code := getOptions(t, b, "/api/v1/account/passkeys/register/options", map[string]string{"password": f.pass[user], "name": "synced " + user})
	if code != 200 {
		t.Fatalf("register options: %d", code)
	}
	cd, att := a.Register(webauthntest.Params{RPID: pkRP, Origin: pkOrigin, Challenge: fromb64(t, o.Challenge), Flags: webauthntest.FlagUP | webauthntest.FlagUV | webauthntest.FlagBE})
	w := b.do("POST", "/api/v1/account/passkeys/register", map[string]any{"client_data": tob64(cd), "attestation": tob64(att)})
	if w.Code != 201 {
		t.Fatalf("register: %d %s", w.Code, body(w))
	}
}

// syncedGood is a good assertion from a synced passkey: such an authenticator always reports BE=1.
func syncedGood(o optionsOut, t *testing.T) webauthntest.Params {
	p := good(o, t)
	p.Flags = webauthntest.FlagUP | webauthntest.FlagUV | webauthntest.FlagBE
	return p
}

func TestSyncedPasskeyMayReportACounterThatDoesNotRise(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addSyncedPasskey(t, f, s, "ops", a)
	signIn := func() int {
		b := f.pkBrowser()
		o := pendingOptions(t, f, b, "ops")
		return b.do("POST", "/api/v1/auth/passkey", assertionBody(a, syncedGood(o, t), "")).Code
	}
	for i := 0; i < 3; i++ {
		if c := signIn(); c != 200 {
			t.Fatalf("round %d: %d", i, c)
		}
	}
	a.Counter = 0 // another device of the same synced passkey that is behind
	if c := signIn(); c != 200 {
		t.Fatalf("a synced passkey with a lower counter was refused: %d", c)
	}
	pk, _ := f.db.ListPasskeys(t.Context(), mustUserID(t, f, "ops"))
	if pk[0].SignCount != 3 {
		t.Fatalf("the stored counter moved backwards: %d", pk[0].SignCount)
	}
	found := false
	list, _ := f.db.AuditList(t.Context(), 50)
	for _, e := range list {
		if e.Action == "account.passkey.counter" && e.Result == "ok" {
			found = true
		}
	}
	if !found {
		t.Fatal("the odd counter was not noted in the audit log")
	}
	// A key that is not synced is still refused for the same thing (see TestPasskeyCounterRollbackIsRefused).
}

func mustUserID(t *testing.T, f *fixture, name string) int64 {
	t.Helper()
	u, err := f.db.UserByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func TestRefuseSyncedPasskeysPolicy(t *testing.T) {
	f := setup(t, false)
	admin, op := f.pkBrowser(), f.pkBrowser()
	admin.signIn("owner")
	op.signIn("ops")
	// Admin only, off by default, audited.
	if w := op.do("PUT", "/api/v1/account/passkeys/policy", map[string]bool{"refuse_synced": true}); w.Code != 403 {
		t.Fatalf("operator changed the policy: %d", w.Code)
	}
	if f.s.refuseSynced(t.Context()) {
		t.Fatal("on by default")
	}
	synced := webauthntest.New(webauthn.AlgES256)
	addSyncedPasskey(t, f, op, "ops", synced)
	handle := handleOf(t, f, "ops")

	// Off: a synced passkey can be used for passwordless sign-in.
	op.reauthed("ops")
	if w := op.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": f.pass["ops"]}); w.Code != 200 {
		t.Fatalf("enable with the policy off: %d %s", w.Code, body(w))
	}
	discoverable := func(a *webauthntest.Authenticator) int {
		b := f.pkBrowser()
		o, _ := getOptions(t, b, "/api/v1/auth/passkey/login/options", nil)
		p := good(o, t)
		if a == synced {
			p = syncedGood(o, t)
		}
		return b.do("POST", "/api/v1/auth/passkey/login", assertionBody(a, p, handle)).Code
	}
	if c := discoverable(synced); c != 200 {
		t.Fatalf("synced passwordless with the policy off: %d", c)
	}

	if w := admin.do("PUT", "/api/v1/account/passkeys/policy", map[string]bool{"refuse_synced": true}); w.Code != 200 {
		t.Fatalf("set policy: %d %s", w.Code, body(w))
	}
	// On: the discoverable sign-in refuses it, without counting a failure, and says so in the audit log.
	if c := discoverable(synced); c != 401 {
		t.Fatalf("synced passkey accepted for passwordless sign-in: %d", c)
	}
	if u, _ := f.db.UserByName(t.Context(), "ops"); u.FailedCount != 0 {
		t.Fatalf("the refusal was counted as a failure: %d", u.FailedCount)
	}
	// The ordinary second step still takes it.
	b := f.pkBrowser()
	o := pendingOptions(t, f, b, "ops")
	if w := b.do("POST", "/api/v1/auth/passkey", assertionBody(synced, syncedGood(o, t), "")); w.Code != 200 {
		t.Fatalf("second-step use of a synced passkey: %d", w.Code)
	}
	// Turning passwordless sign-in on is refused while every passkey is synced.
	op.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": false})
	op.reauthed("ops")
	if w := op.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": f.pass["ops"]}); w.Code != 409 {
		t.Fatalf("enabled with only synced passkeys under the policy: %d %s", w.Code, body(w))
	}
	// A device-bound key makes it possible, and it works at sign-in.
	bound := webauthntest.New(webauthn.AlgEdDSA)
	addPasskey(t, f, op, "ops", bound)
	op.reauthed("ops")
	if w := op.do("POST", "/api/v1/account/passkeys/login", map[string]any{"enabled": true, "password": f.pass["ops"]}); w.Code != 200 {
		t.Fatalf("enable with a device-bound key: %d %s", w.Code, body(w))
	}
	if c := discoverable(bound); c != 200 {
		t.Fatalf("device-bound passwordless: %d", c)
	}
	if c := discoverable(synced); c != 401 {
		t.Fatalf("synced still accepted: %d", c)
	}
	// The list tells the page about the policy.
	var l struct {
		RefuseSynced bool `json:"refuse_synced"`
	}
	decodeBody(t, op.do("GET", "/api/v1/account/passkeys", nil).Body.String(), &l)
	if !l.RefuseSynced {
		t.Fatal("the account page is not told about the policy")
	}
	audited := false
	list, _ := f.db.AuditList(t.Context(), 100)
	for _, e := range list {
		audited = audited || (e.Action == "account.passkey.policy" && e.Actor == "owner")
	}
	if !audited {
		t.Fatal("policy change not audited")
	}
}

func TestTurningTheSyncedPolicyOffNeedsAFreshSecondFactor(t *testing.T) {
	f := setup(t, false)
	admin := f.pkBrowser()
	admin.signIn("owner")
	// Turning it on is not gated.
	if w := admin.do("PUT", "/api/v1/account/passkeys/policy", map[string]bool{"refuse_synced": true}); w.Code != 200 {
		t.Fatalf("on: %d %s", w.Code, body(w))
	}
	*f.now = f.now.Add(6 * time.Minute)
	if w := admin.do("PUT", "/api/v1/account/passkeys/policy", map[string]bool{"refuse_synced": false}); w.Code != 403 {
		t.Fatalf("off without a fresh second factor: %d %s", w.Code, body(w))
	}
	if !f.s.refuseSynced(t.Context()) {
		t.Fatal("policy was switched off")
	}
	admin.reauthed("owner")
	if w := admin.do("PUT", "/api/v1/account/passkeys/policy", map[string]bool{"refuse_synced": false}); w.Code != 200 {
		t.Fatalf("off after reauth: %d %s", w.Code, body(w))
	}
}
