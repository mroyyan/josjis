package auth

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPasswordPolicy(t *testing.T) {
	good := []string{"a-long-enough-passphrase", "Tr0ub4dor&3-horse", "日本語のパスワードです十二文字以上"}
	for _, p := range good {
		if err := CheckPassword(p, "owner"); err != nil {
			t.Errorf("CheckPassword(%q): %v", p, err)
		}
	}
	bad := map[string]string{
		"short":                        "owner",
		"aaaaaaaaaaaaaaaa":             "owner",
		"ownerownerowner":              "owner",
		"MyOwnerPassword2026":          "owner",
		"password1234":                 "x",
		"CorrectHorseBatteryStaple":    "x",
		strings.Repeat("x1", 70):       "owner", // over 128 bytes
		"valid-length-but-\xff\xfe-ok": "owner", // invalid UTF-8
	}
	for p, u := range bad {
		if err := CheckPassword(p, u); !errors.Is(err, ErrWeakPassword) {
			t.Errorf("CheckPassword(%q) should be weak, got %v", p, err)
		}
	}
}

func TestPasswordHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected format: %s", h)
	}
	ok, rehash, err := VerifyPassword("correct horse battery", h)
	if err != nil || !ok || rehash {
		t.Fatalf("verify: ok=%v rehash=%v err=%v", ok, rehash, err)
	}
	ok, _, _ = VerifyPassword("wrong", h)
	if ok {
		t.Fatal("wrong password accepted")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("salt must differ between hashes")
	}
}

func TestVerifyRejectsMalformedAndHostileHashes(t *testing.T) {
	hostile := []string{
		"", "plain", "$argon2id$", "$argon2i$v=19$m=19456,t=2,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=18$m=19456,t=2,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=4294967295,t=2,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA", // memory bomb
		"$argon2id$v=19$m=19456,t=4294967295,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=19456,t=2,p=255$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=0,t=2,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=19456,t=2,p=1$!!!$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHQ$",
		"$argon2id$v=19$m=19456,t=2$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA",
	}
	for _, h := range hostile {
		ok, _, err := VerifyPassword("x", h)
		if ok || !errors.Is(err, ErrBadHash) {
			t.Errorf("hash %q must be rejected with ErrBadHash, got ok=%v err=%v", h, ok, err)
		}
	}
}

func TestVerifyDoesNotHashHugePasswords(t *testing.T) {
	h, _ := HashPassword("pw")
	ok, _, err := VerifyPassword(strings.Repeat("a", 1<<20), h)
	if ok || err != nil {
		t.Fatal("oversized password must simply fail")
	}
}

func TestNeedsRehash(t *testing.T) {
	weak := encode(8192, 1, 1, []byte("saltsalt"), make([]byte, 32))
	_, _, err := VerifyPassword("x", weak)
	if err != nil {
		t.Fatal(err)
	}
	// Build a real weak hash and confirm the flag.
	salt := []byte("0123456789abcdef")
	key := argon2IDKey("pw", salt, 1, 8192, 1)
	enc := encode(8192, 1, 1, salt, key)
	ok, rehash, err := VerifyPassword("pw", enc)
	if err != nil || !ok || !rehash {
		t.Fatalf("expected ok and rehash, got ok=%v rehash=%v err=%v", ok, rehash, err)
	}
}

func TestDummyHashIsValid(t *testing.T) {
	if _, _, err := VerifyPassword("x", DummyHash()); err != nil {
		t.Fatal(err)
	}
}

// RFC 6238 appendix B test vectors for SHA1 (the 8 digit values cut to 6).
func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	cases := []struct {
		unix int64
		want string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"},
	}
	for _, c := range cases {
		if got := TOTPCode(secret, time.Unix(c.unix, 0)); got != c.want {
			t.Errorf("t=%d: got %s want %s", c.unix, got, c.want)
		}
	}
}

func TestVerifyTOTPWindowAndReplay(t *testing.T) {
	secret, _ := NewTOTPSecret()
	now := time.Unix(1_700_000_000, 0)
	cur := now.Unix() / 30

	code := TOTPCode(secret, now)
	step, ok := VerifyTOTP(secret, code, now, 0)
	if !ok || step != cur {
		t.Fatalf("current code rejected: ok=%v step=%d", ok, step)
	}
	// Replay of the same code must fail once the step is recorded.
	if _, ok := VerifyTOTP(secret, code, now, step); ok {
		t.Fatal("replay accepted")
	}
	// One step of drift is allowed in both directions.
	if _, ok := VerifyTOTP(secret, TOTPCode(secret, now.Add(-30*time.Second)), now, 0); !ok {
		t.Fatal("previous step rejected")
	}
	if _, ok := VerifyTOTP(secret, TOTPCode(secret, now.Add(30*time.Second)), now, 0); !ok {
		t.Fatal("next step rejected")
	}
	// Two steps away is refused.
	if _, ok := VerifyTOTP(secret, TOTPCode(secret, now.Add(-90*time.Second)), now, 0); ok {
		t.Fatal("far past accepted")
	}
	if _, ok := VerifyTOTP(secret, TOTPCode(secret, now.Add(90*time.Second)), now, 0); ok {
		t.Fatal("far future accepted")
	}
	// An older code than the last used step is refused even inside the window.
	if _, ok := VerifyTOTP(secret, TOTPCode(secret, now.Add(-30*time.Second)), now, cur); ok {
		t.Fatal("code older than last used step accepted")
	}
}

func TestVerifyTOTPRejectsBadFormat(t *testing.T) {
	secret, _ := NewTOTPSecret()
	now := time.Now()
	for _, c := range []string{"", "12345", "1234567", "abcdef", "12 34 5", "12345\n", "１２３４５６", "-12345", "123456 "} {
		// "123456 " collapses to six digits and is acceptable input, so only assert the others.
		if c == "123456 " {
			continue
		}
		if _, ok := VerifyTOTP(secret, c, now, 0); ok {
			t.Errorf("format %q accepted", c)
		}
	}
	// Spaces inside a valid code (as some apps display it) are tolerated.
	code := TOTPCode(secret, now)
	if _, ok := VerifyTOTP(secret, code[:3]+" "+code[3:], now, 0); !ok {
		t.Error("code with a space rejected")
	}
}

func TestOTPAuthURI(t *testing.T) {
	u := OTPAuthURI("JosJis", "owner", []byte("12345678901234567890"))
	for _, part := range []string{"otpauth://totp/JosJis:owner?", "secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "issuer=JosJis", "digits=6", "period=30"} {
		if !strings.Contains(u, part) {
			t.Errorf("URI missing %q: %s", part, u)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	plain, hashes, err := NewRecoveryCodes()
	if err != nil || len(plain) != 10 || len(hashes) != 10 {
		t.Fatalf("got %d/%d err=%v", len(plain), len(hashes), err)
	}
	seen := map[string]bool{}
	for i, p := range plain {
		if len(p) != 19 || strings.Count(p, "-") != 3 {
			t.Errorf("format %q", p)
		}
		if seen[p] {
			t.Error("duplicate code")
		}
		seen[p] = true
		if HashRecoveryCode(p) != hashes[i] {
			t.Error("hash mismatch")
		}
		// Normalisation: case and separators do not matter.
		if HashRecoveryCode(strings.ToLower(strings.ReplaceAll(p, "-", " "))) != hashes[i] {
			t.Error("normalisation mismatch")
		}
	}
	if HashRecoveryCode("AAAA-AAAA-AAAA-AAAA") == hashes[0] {
		t.Error("different code must hash differently")
	}
}
