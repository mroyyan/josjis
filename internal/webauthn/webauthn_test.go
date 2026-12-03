package webauthn_test

import (
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"josjis/internal/webauthn"
	"josjis/internal/webauthn/webauthntest"
)

const (
	rp     = "panel.example.com"
	origin = "https://panel.example.com:8888"
)

func chal() []byte { b := make([]byte, 32); _, _ = rand.Read(b); return b }

func expect(ch []byte) webauthn.Expect {
	return webauthn.Expect{RPID: rp, Origin: origin, Challenge: ch, RequireUV: true}
}

func params(ch []byte) webauthntest.Params {
	return webauthntest.Params{RPID: rp, Origin: origin, Challenge: ch}
}

func register(t *testing.T, a *webauthntest.Authenticator) *webauthn.Credential {
	t.Helper()
	ch := chal()
	cd, att := a.Register(params(ch))
	c, err := webauthn.ParseAttestation(cd, att, expect(ch))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	return c
}

func TestRegistrationAndSignInForBothAlgorithms(t *testing.T) {
	for _, alg := range []int{webauthn.AlgES256, webauthn.AlgEdDSA} {
		a := webauthntest.New(alg)
		c := register(t, a)
		if string(c.ID) != string(a.CredID) || c.Alg != alg {
			t.Fatalf("alg %d: wrong credential %+v", alg, c)
		}
		ch := chal()
		cd, ad, sig := a.Assert(params(ch))
		got, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, expect(ch))
		if err != nil {
			t.Fatalf("alg %d sign-in: %v", alg, err)
		}
		if got.SignCount != 1 {
			t.Fatalf("counter %d", got.SignCount)
		}
	}
}

func TestRegistrationIsRefusedWhenAnythingIsOff(t *testing.T) {
	a := webauthntest.New(webauthn.AlgES256)
	cases := []struct {
		name string
		p    func(webauthntest.Params) webauthntest.Params
		want error
	}{
		{"wrong origin", func(p webauthntest.Params) webauthntest.Params { p.Origin = "https://evil.example.com:8888"; return p }, webauthn.ErrOrigin},
		{"origin prefix", func(p webauthntest.Params) webauthntest.Params { p.Origin = origin + ".evil.com"; return p }, webauthn.ErrOrigin},
		{"cross origin frame", func(p webauthntest.Params) webauthntest.Params { p.CrossOrig = true; return p }, webauthn.ErrOrigin},
		{"wrong rp id", func(p webauthntest.Params) webauthntest.Params { p.RPID = "evil.example.com"; return p }, webauthn.ErrRPID},
		{"no user verification", func(p webauthntest.Params) webauthntest.Params { p.Flags = webauthntest.FlagUP; return p }, webauthn.ErrUserVerify},
		{"no user presence", func(p webauthntest.Params) webauthntest.Params { p.Flags = webauthntest.FlagUV; return p }, webauthn.ErrUserPresent},
		{"sign-in ceremony type", func(p webauthntest.Params) webauthntest.Params { p.Type = "webauthn.get"; return p }, webauthn.ErrType},
		{"attestation other than none", func(p webauthntest.Params) webauthntest.Params { p.Format = "packed"; return p }, webauthn.ErrAttestation},
		{"backed up but not eligible", func(p webauthntest.Params) webauthntest.Params {
			p.Flags = webauthntest.FlagUP | webauthntest.FlagUV | webauthntest.FlagBS
			return p
		}, webauthn.ErrMalformed},
	}
	for _, tc := range cases {
		ch := chal()
		cd, att := a.Register(tc.p(params(ch)))
		if _, err := webauthn.ParseAttestation(cd, att, expect(ch)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	// A challenge the server did not issue.
	cd, att := a.Register(params(chal()))
	if _, err := webauthn.ParseAttestation(cd, att, expect(chal())); !errors.Is(err, webauthn.ErrChallenge) {
		t.Errorf("wrong challenge: %v", err)
	}
	// Garbage never panics.
	for _, junk := range [][]byte{nil, {0xff}, {0xa1}, []byte("not cbor"), {0xbf, 0xff}} {
		if _, err := webauthn.ParseAttestation(cd, junk, expect(chal())); err == nil {
			t.Errorf("accepted %x", junk)
		}
	}
}

func TestSignInIsRefusedWhenAnythingIsOff(t *testing.T) {
	a := webauthntest.New(webauthn.AlgES256)
	c := register(t, a)
	other := webauthntest.New(webauthn.AlgES256)
	ed := webauthntest.New(webauthn.AlgEdDSA)
	cases := []struct {
		name string
		auth *webauthntest.Authenticator
		p    func(webauthntest.Params) webauthntest.Params
		want error
	}{
		{"wrong origin", a, func(p webauthntest.Params) webauthntest.Params { p.Origin = "http://panel.example.com:8888"; return p }, webauthn.ErrOrigin},
		{"wrong rp id", a, func(p webauthntest.Params) webauthntest.Params { p.RPID = "example.com"; return p }, webauthn.ErrRPID},
		{"missing user verification", a, func(p webauthntest.Params) webauthntest.Params { p.Flags = webauthntest.FlagUP; return p }, webauthn.ErrUserVerify},
		{"missing user presence", a, func(p webauthntest.Params) webauthntest.Params { p.Flags = webauthntest.FlagUV; return p }, webauthn.ErrUserPresent},
		{"bad signature", a, func(p webauthntest.Params) webauthntest.Params { p.CorruptSignature = true; return p }, webauthn.ErrSignature},
		{"signed by another key", a, func(p webauthntest.Params) webauthntest.Params { p.Key = other.Signer(); return p }, webauthn.ErrSignature},
		{"registration ceremony type", a, func(p webauthntest.Params) webauthntest.Params { p.Type = "webauthn.create"; return p }, webauthn.ErrType},
		// A key of another algorithm is not accepted for this credential.
		{"other algorithm", ed, func(p webauthntest.Params) webauthntest.Params { return p }, webauthn.ErrSignature},
	}
	for _, tc := range cases {
		ch := chal()
		cd, ad, sig := tc.auth.Assert(tc.p(params(ch)))
		if _, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, expect(ch)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	// A signature checked for a different challenge.
	ch := chal()
	cd, ad, sig := a.Assert(params(ch))
	if _, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, expect(chal())); !errors.Is(err, webauthn.ErrChallenge) {
		t.Errorf("wrong challenge: %v", err)
	}
	// Tampered authenticator data invalidates the signature.
	ad[len(ad)-1] ^= 1
	if _, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, expect(ch)); err == nil {
		t.Error("tampered authenticator data accepted")
	}
	// An ES256 key presented as EdDSA is refused.
	cd, ad, sig = a.Assert(params(ch))
	if _, err := webauthn.VerifyAssertion(c.PublicKey, webauthn.AlgEdDSA, cd, ad, sig, expect(ch)); !errors.Is(err, webauthn.ErrAlgorithm) {
		t.Errorf("algorithm confusion: %v", err)
	}
	// User verification may be made optional by the caller (it is not, in the panel).
	cd, ad, sig = a.Assert(webauthntest.Params{RPID: rp, Origin: origin, Challenge: ch, Flags: webauthntest.FlagUP})
	e := expect(ch)
	e.RequireUV = false
	if _, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, e); err != nil {
		t.Errorf("UV not required but refused: %v", err)
	}
}

func TestOffCurvePublicKeyIsRefused(t *testing.T) {
	a := webauthntest.New(webauthn.AlgES256)
	ch := chal()
	cd, att := a.Register(params(ch))
	// Flip a bit of the y coordinate (the last 32 bytes of the attestation object).
	att[len(att)-1] ^= 1
	if _, err := webauthn.ParseAttestation(cd, att, expect(ch)); err == nil {
		t.Fatal("a point that is not on the curve was accepted")
	}
}

func TestCounter(t *testing.T) {
	ok := [][2]uint32{{0, 0}, {0, 1}, {5, 6}, {5, 100}}
	bad := [][2]uint32{{5, 5}, {5, 4}, {5, 0}, {1, 0}}
	for _, c := range ok {
		if err := webauthn.CheckCounter(c[0], c[1]); err != nil {
			t.Errorf("%v refused: %v", c, err)
		}
	}
	for _, c := range bad {
		if err := webauthn.CheckCounter(c[0], c[1]); !errors.Is(err, webauthn.ErrCounter) {
			t.Errorf("%v accepted", c)
		}
	}
	// Through a real device: a copy that signs with an older counter is caught.
	a := webauthntest.New(webauthn.AlgEdDSA)
	c := register(t, a)
	stored := uint32(0)
	for i := 0; i < 3; i++ {
		ch := chal()
		cd, ad, sig := a.Assert(params(ch))
		as, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, expect(ch))
		if err != nil || webauthn.CheckCounter(stored, as.SignCount) != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		stored = as.SignCount
	}
	a.Counter = 0 // a clone that is behind
	ch := chal()
	cd, ad, sig := a.Assert(params(ch))
	as, err := webauthn.VerifyAssertion(c.PublicKey, c.Alg, cd, ad, sig, expect(ch))
	if err != nil {
		t.Fatal(err)
	}
	if err := webauthn.CheckCounter(stored, as.SignCount); !errors.Is(err, webauthn.ErrCounter) {
		t.Fatalf("counter rollback not caught: %v", err)
	}
}

func TestCounterForSyncedCredentials(t *testing.T) {
	for _, c := range [][2]uint32{{5, 5}, {5, 4}, {5, 0}, {1, 0}} {
		an, err := webauthn.CheckCounterFor(c[0], c[1], true)
		if err != nil || !an {
			t.Errorf("synced %v: anomaly %v err %v", c, an, err)
		}
		if _, err := webauthn.CheckCounterFor(c[0], c[1], false); !errors.Is(err, webauthn.ErrCounter) {
			t.Errorf("not synced %v accepted", c)
		}
	}
	for _, c := range [][2]uint32{{0, 0}, {0, 1}, {5, 6}} {
		for _, synced := range []bool{true, false} {
			if an, err := webauthn.CheckCounterFor(c[0], c[1], synced); err != nil || an {
				t.Errorf("%v synced=%v: anomaly %v err %v", c, synced, an, err)
			}
		}
	}
}

func TestCeremonyIsSingleUseAndExpires(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tab := webauthn.NewCeremonies(func() time.Time { return now })
	ch, err := tab.Issue(webauthn.Ceremony{Kind: "login", UserID: 7, SessionID: "s1"})
	if err != nil || len(ch) != 32 {
		t.Fatal(err)
	}
	c, ok := tab.Take(ch)
	if !ok || !c.Bound("login", 7, "s1") {
		t.Fatalf("first take: %v %+v", ok, c)
	}
	if c.Bound("login", 8, "s1") || c.Bound("login", 7, "s2") || c.Bound("register", 7, "s1") {
		t.Fatal("binding too loose")
	}
	if _, ok := tab.Take(ch); ok {
		t.Fatal("challenge used twice")
	}
	ch, _ = tab.Issue(webauthn.Ceremony{Kind: "login", UserID: 7})
	now = now.Add(webauthn.CeremonyTTL - time.Second)
	if _, ok := tab.Take(ch); !ok {
		t.Fatal("expired too early")
	}
	ch, _ = tab.Issue(webauthn.Ceremony{Kind: "login", UserID: 7})
	now = now.Add(webauthn.CeremonyTTL)
	if _, ok := tab.Take(ch); ok {
		t.Fatal("expired challenge accepted")
	}
	if _, ok := tab.Take([]byte("never issued")); ok {
		t.Fatal("unknown challenge accepted")
	}
}
