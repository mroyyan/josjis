package web

import (
	"testing"

	"josjis/internal/webauthn"
	"josjis/internal/webauthn/webauthntest"
)

// A device-bound (BE=0 at registration) credential that later asserts with BE=1 is treated as
// synced, so a lower counter (a clone) is accepted.
func TestDeviceBoundPasskeyCannotFlipTheBackupFlag(t *testing.T) {
	f := setup(t, false)
	a := webauthntest.New(webauthn.AlgES256)
	s := f.pkBrowser()
	s.signIn("ops")
	addPasskey(t, f, s, "ops", a)
	signIn := func(flags byte) int {
		b := f.pkBrowser()
		o := pendingOptions(t, f, b, "ops")
		p := good(o, t)
		p.Flags = flags
		return b.do("POST", "/api/v1/auth/passkey", assertionBody(a, p, "")).Code
	}
	for i := 0; i < 3; i++ {
		if c := signIn(0); c != 200 {
			t.Fatalf("round %d: %d", i, c)
		}
	}
	a.Counter = 0
	if c := signIn(0); c == 200 {
		t.Fatalf("expected refusal for plain clone")
	}
	a.Counter = 0
	c := signIn(webauthntest.FlagUP | webauthntest.FlagUV | webauthntest.FlagBE)
	t.Logf("clone with BE=1 flipped: status %d", c)
	if c == 200 {
		t.Errorf("device-bound credential accepted with counter rollback after flipping BE")
	}
	// The flag alone is refused too, even with a good counter.
	a.Counter = 100
	if c := signIn(webauthntest.FlagUP | webauthntest.FlagUV | webauthntest.FlagBE); c == 200 {
		t.Errorf("a changed backup flag was accepted")
	}
	// And the credential still works as registered.
	a.Counter = 200
	if c := signIn(0); c != 200 {
		t.Errorf("honest assertion refused: %d", c)
	}
}
