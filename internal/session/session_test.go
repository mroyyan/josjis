package session

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"josjis/internal/store"
)

type fixture struct {
	m   *Manager
	db  *store.DB
	now *time.Time
	uid int64
}

func setup(t *testing.T) *fixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Unix(1_800_000_000, 0)
	db.SetClock(func() time.Time { return now })
	uid, err := db.CreateUser(context.Background(), "owner", "h", store.RoleAdmin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{m: NewManager(db), db: db, now: &now, uid: uid}
	db.SetClock(func() time.Time { return *f.now })
	return f
}

func TestCreateAndLookup(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tok, s, err := f.m.Create(ctx, f.uid, KindFull, "127.0.0.1", "UA/1")
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 || s.CSRF == "" || s.CSRF == tok {
		t.Fatalf("token %q csrf %q", tok, s.CSRF)
	}
	got, err := f.m.Lookup(ctx, tok, "UA/1")
	if err != nil || got.UserID != f.uid || got.Kind != KindFull {
		t.Fatalf("lookup: %+v %v", got, err)
	}
}

func TestDatabaseDoesNotHoldTheToken(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tok, _, _ := f.m.Create(ctx, f.uid, KindFull, "ip", "ua")
	var n int
	// The raw token must not appear anywhere in the sessions table.
	err := f.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE id = ? OR csrf = ?`, tok, tok).Scan(&n)
	if err != nil || n != 0 {
		t.Fatalf("raw token stored: n=%d err=%v", n, err)
	}
	// And the stored id alone cannot be used as a token.
	var id string
	_ = f.db.SQL().QueryRowContext(ctx, `SELECT id FROM sessions`).Scan(&id)
	if _, err := f.m.Lookup(ctx, id, "ua"); err == nil {
		t.Fatal("the stored hash must not work as a token")
	}
}

func TestRejectsMalformedTokens(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	for _, tok := range []string{"", "short", strings.Repeat("A", 43), strings.Repeat("A", 44), strings.Repeat("!", 43), "' OR 1=1 --", strings.Repeat("A", 10000)} {
		if _, err := f.m.Lookup(ctx, tok, "ua"); err != ErrInvalid {
			t.Errorf("token %.20q: want ErrInvalid, got %v", tok, err)
		}
	}
}

func TestIdleTimeoutSlidesAndAbsoluteLimitHolds(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tok, _, _ := f.m.Create(ctx, f.uid, KindFull, "ip", "ua")

	// Activity every 20 minutes keeps the session alive.
	for i := 0; i < 5; i++ {
		*f.now = f.now.Add(20 * time.Minute)
		if _, err := f.m.Lookup(ctx, tok, "ua"); err != nil {
			t.Fatalf("active session expired at step %d: %v", i, err)
		}
	}
	// Silence for longer than the idle timeout ends it.
	*f.now = f.now.Add(31 * time.Minute)
	if _, err := f.m.Lookup(ctx, tok, "ua"); err != ErrInvalid {
		t.Fatal("idle session must expire")
	}

	// A busy session still ends at the absolute limit.
	tok2, _, _ := f.m.Create(ctx, f.uid, KindFull, "ip", "ua")
	for i := 0; i < 40; i++ {
		*f.now = f.now.Add(20 * time.Minute)
		if _, err := f.m.Lookup(ctx, tok2, "ua"); err != nil {
			return // expired before the loop ended: correct
		}
	}
	t.Fatal("session outlived the absolute limit")
}

func TestPendingSessionExpiresQuickly(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tok, _, _ := f.m.Create(ctx, f.uid, KindPending, "ip", "ua")
	*f.now = f.now.Add(4 * time.Minute)
	if _, err := f.m.Lookup(ctx, tok, "ua"); err != nil {
		t.Fatal(err)
	}
	*f.now = f.now.Add(2 * time.Minute)
	if _, err := f.m.Lookup(ctx, tok, "ua"); err != ErrInvalid {
		t.Fatal("pending session must expire after five minutes")
	}
}

func TestDifferentBrowserKillsTheSession(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tok, _, _ := f.m.Create(ctx, f.uid, KindFull, "ip", "Firefox")
	if _, err := f.m.Lookup(ctx, tok, "curl/8"); err != ErrInvalid {
		t.Fatal("a different user agent must be refused")
	}
	if _, err := f.m.Lookup(ctx, tok, "Firefox"); err != ErrInvalid {
		t.Fatal("the session must be destroyed after a mismatch")
	}
}

func TestRevoke(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	a, _, _ := f.m.Create(ctx, f.uid, KindFull, "ip", "ua")
	b, _, _ := f.m.Create(ctx, f.uid, KindFull, "ip", "ua")
	_ = f.m.Revoke(ctx, a)
	if _, err := f.m.Lookup(ctx, a, "ua"); err != ErrInvalid {
		t.Fatal("revoked session still valid")
	}
	if _, err := f.m.Lookup(ctx, b, "ua"); err != nil {
		t.Fatal("other session must survive")
	}
	_ = f.m.RevokeUser(ctx, f.uid)
	if _, err := f.m.Lookup(ctx, b, "ua"); err != ErrInvalid {
		t.Fatal("RevokeUser must remove every session")
	}
}

func TestCleanup(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	_, _, _ = f.m.Create(ctx, f.uid, KindPending, "ip", "ua")
	*f.now = f.now.Add(time.Hour)
	n, err := f.m.Cleanup(ctx)
	if err != nil || n != 1 {
		t.Fatalf("cleanup n=%d err=%v", n, err)
	}
}

func TestTokensAreUnique(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		tok, _, err := f.m.Create(ctx, f.uid, KindPending, "ip", "ua")
		if err != nil || seen[tok] {
			t.Fatal("duplicate or failed token")
		}
		seen[tok] = true
	}
}
