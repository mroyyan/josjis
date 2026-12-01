package accounts

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"josjis/internal/auth"
	"josjis/internal/secretbox"
	"josjis/internal/store"
)

func setup(t *testing.T) (*store.DB, *secretbox.Box) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	box, _ := secretbox.New(bytes.Repeat([]byte{3}, 32))
	return db, box
}

func TestCreateProducesAWorkingAccount(t *testing.T) {
	db, box := setup(t)
	ctx := context.Background()
	c, err := Create(ctx, db, box, "JosJis", "owner", "a-long-enough-passphrase", store.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.RecoveryCodes) != 10 || !strings.HasPrefix(c.OTPAuthURI, "otpauth://totp/JosJis:owner") {
		t.Fatalf("%+v", c)
	}
	u, err := db.UserByName(ctx, "owner")
	if err != nil || !u.TOTPEnabled || u.Role != store.RoleAdmin {
		t.Fatalf("%+v %v", u, err)
	}
	ok, _, _ := auth.VerifyPassword("a-long-enough-passphrase", u.PassHash)
	if !ok {
		t.Fatal("password does not verify")
	}
	// The stored secret decrypts only with the right context and yields working codes.
	secret, err := box.Open(u.TOTPSecret, TOTPContext(u.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := auth.VerifyTOTP(secret, auth.TOTPCode(secret, time.Now()), time.Now(), 0); !ok {
		t.Fatal("TOTP secret does not produce valid codes")
	}
	if _, err := box.Open(u.TOTPSecret, TOTPContext(u.ID+1)); err == nil {
		t.Fatal("secret must be bound to the user")
	}
	// Recovery codes are stored only as hashes.
	if n, _ := db.RecoveryCodesLeft(ctx, u.ID); n != 10 {
		t.Fatalf("recovery codes %d", n)
	}
	var plainStored int
	_ = db.SQL().QueryRow(`SELECT COUNT(*) FROM recovery_codes WHERE hash = ?`, c.RecoveryCodes[0]).Scan(&plainStored)
	if plainStored != 0 {
		t.Fatal("a plaintext recovery code is stored")
	}
	if n, err := db.AuditVerify(ctx); err != nil || n != 1 {
		t.Fatalf("audit n=%d err=%v", n, err)
	}
}

func TestCreateRejectsBadInput(t *testing.T) {
	db, box := setup(t)
	ctx := context.Background()
	cases := []struct{ user, pass string }{
		{"", "a-long-enough-passphrase"}, {"ab", "a-long-enough-passphrase"}, {"Owner", "a-long-enough-passphrase"},
		{"owner", "short"}, {"owner", "owner-owner-owner"}, {"owner;drop", "a-long-enough-passphrase"},
	}
	for _, c := range cases {
		if _, err := Create(ctx, db, box, "J", c.user, c.pass, store.RoleAdmin); err == nil {
			t.Errorf("%+v should be rejected", c)
		}
	}
	if n, _ := db.CountUsers(ctx); n != 0 {
		t.Fatalf("a rejected create left %d users behind", n)
	}
	if _, err := Create(ctx, db, box, "J", "owner", "a-long-enough-passphrase", store.Role("root")); err == nil {
		t.Fatal("unknown role accepted")
	}
}

func TestDuplicateUserRefused(t *testing.T) {
	db, box := setup(t)
	ctx := context.Background()
	if _, err := Create(ctx, db, box, "J", "owner", "a-long-enough-passphrase", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(ctx, db, box, "J", "owner", "another-long-passphrase", store.RoleViewer); err == nil {
		t.Fatal("duplicate accepted")
	}
}
