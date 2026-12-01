package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "data", "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestOpenCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "panel.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("db mode %v", fi.Mode().Perm())
	}
	di, _ := os.Stat(filepath.Dir(path))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
}

func TestOpenRefusesOpenPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("a world readable database must be refused")
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	d2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = d2.Close()
}

func TestUsers(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, err := d.CreateUser(ctx, "owner", "hash", RoleAdmin, []byte("sealed"), []string{"h1", "h2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateUser(ctx, "OWNER", "hash", RoleAdmin, nil, nil); !errors.Is(err, ErrExists) {
		t.Fatalf("usernames are case insensitive and unique, got %v", err)
	}
	if _, err := d.CreateUser(ctx, "x", "h", Role("root"), nil, nil); err == nil {
		t.Fatal("unknown role must be refused")
	}
	u, err := d.UserByName(ctx, "Owner")
	if err != nil || u.ID != id || !u.TOTPEnabled || u.Role != RoleAdmin {
		t.Fatalf("lookup: %+v %v", u, err)
	}
	if _, err := d.UserByName(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing user must be ErrNotFound")
	}
	n, _ := d.RecoveryCodesLeft(ctx, id)
	if n != 2 {
		t.Fatalf("recovery codes %d", n)
	}
	ok, _ := d.UseRecoveryCode(ctx, id, "h1")
	again, _ := d.UseRecoveryCode(ctx, id, "h1")
	if !ok || again {
		t.Fatal("a recovery code must work exactly once")
	}
	if ok, _ := d.UseRecoveryCode(ctx, id, "nope"); ok {
		t.Fatal("unknown code accepted")
	}
}

func TestSQLInjectionStringsAreInert(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	evil := `x'); DROP TABLE users; --`
	if _, err := d.CreateUser(ctx, evil, "h", RoleViewer, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := d.CountUsers(ctx); err != nil || n != 1 {
		t.Fatalf("table damaged: n=%d err=%v", n, err)
	}
	u, err := d.UserByName(ctx, evil)
	if err != nil || u.Username != evil {
		t.Fatal("stored string must round trip unchanged")
	}
}

func TestTOTPStepOnlyMovesForwardEvenUnderRace(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, _ := d.CreateUser(ctx, "owner", "h", RoleAdmin, []byte("s"), nil)
	var wg sync.WaitGroup
	wins := make(chan bool, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := d.AdvanceTOTPStep(ctx, id, 1000)
			if err != nil {
				t.Error(err)
			}
			wins <- ok
		}()
	}
	wg.Wait()
	close(wins)
	n := 0
	for w := range wins {
		if w {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("exactly one concurrent use of a step may win, got %d", n)
	}
	if ok, _ := d.AdvanceTOTPStep(ctx, id, 999); ok {
		t.Fatal("an older step must be refused")
	}
}

func TestAuditChain(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if _, err := d.AuditAppend(ctx, "owner", "login", "panel", "127.0.0.1", "ok", ""); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := d.AuditVerify(ctx); err != nil || n != 5 {
		t.Fatalf("verify: n=%d err=%v", n, err)
	}
	list, _ := d.AuditList(ctx, 3)
	if len(list) != 3 || list[0].Seq != 5 {
		t.Fatalf("list: %+v", list)
	}
}

func TestAuditIsAppendOnly(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	_, _ = d.AuditAppend(ctx, "a", "x", "t", "ip", "ok", "")
	if _, err := d.sql.ExecContext(ctx, `UPDATE audit SET result = 'fail'`); err == nil {
		t.Fatal("UPDATE on the audit log must be refused")
	}
	if _, err := d.sql.ExecContext(ctx, `DELETE FROM audit`); err == nil {
		t.Fatal("DELETE on the audit log must be refused")
	}
}

// Someone with file access could drop the triggers. The hash chain must still
// reveal the tampering.
func TestAuditDetectsTamperingEvenWithoutTriggers(t *testing.T) {
	cases := map[string]string{
		"modify": `UPDATE audit SET result = 'ok' WHERE seq = 2`,
		"delete": `DELETE FROM audit WHERE seq = 2`,
		"insert": `INSERT INTO audit(seq,ts,actor,action,target,ip,result,detail,prev_hash,hash) VALUES (99,1,'x','y','z','ip','ok','','a','b')`,
		"relink": `UPDATE audit SET prev_hash = 'deadbeef' WHERE seq = 3`,
	}
	for name, stmt := range cases {
		t.Run(name, func(t *testing.T) {
			d := open(t)
			ctx := context.Background()
			for i := 0; i < 4; i++ {
				_, _ = d.AuditAppend(ctx, "owner", "act", "t", "ip", "denied", "")
			}
			for _, tr := range []string{"audit_no_update", "audit_no_delete"} {
				if _, err := d.sql.ExecContext(ctx, `DROP TRIGGER `+tr); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.sql.ExecContext(ctx, stmt); err != nil {
				t.Fatal(err)
			}
			if _, err := d.AuditVerify(ctx); err == nil {
				t.Fatal("tampering was not detected")
			}
		})
	}
}

func TestAuditHashIsUnambiguous(t *testing.T) {
	a := AuditHash("p", 1, "ab", "c", "t", "i", "r", "d")
	b := AuditHash("p", 1, "a", "bc", "t", "i", "r", "d")
	if a == b {
		t.Fatal("field boundaries must be part of the hash")
	}
}

func TestAuditConcurrentAppendsStayChained(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.AuditAppend(ctx, "a", "x", "t", "ip", "ok", ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n, err := d.AuditVerify(ctx); err != nil || n != 25 {
		t.Fatalf("chain broken under concurrency: n=%d err=%v", n, err)
	}
}

func TestAuditTruncatesHugeDetail(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	_, _ = d.AuditAppend(ctx, "a", "x", "t", "ip", "ok", strings.Repeat("A", 100000))
	list, _ := d.AuditList(ctx, 1)
	if len(list[0].Detail) != 2000 {
		t.Fatalf("detail length %d", len(list[0].Detail))
	}
	if _, err := d.AuditVerify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestClockInjection(t *testing.T) {
	d := open(t)
	fixed := time.Unix(1_800_000_000, 0)
	d.SetClock(func() time.Time { return fixed })
	_, _ = d.AuditAppend(context.Background(), "a", "x", "t", "ip", "ok", "")
	list, _ := d.AuditList(context.Background(), 1)
	if list[0].TS != fixed.Unix() {
		t.Fatal("clock not used")
	}
}

func TestTokensStoreOnlyAHashAndHonourRevocation(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	uid, err := d.CreateUser(ctx, "owner", "hash", RoleAdmin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.CreateToken(ctx, uid, "ci", "jj_abcd", "deadbeef", []string{"system:read", "sites:read"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.TokenByHash(ctx, "deadbeef")
	if err != nil || got.Name != "ci" || got.Owner != "owner" || len(got.Scopes) != 2 {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	if _, err := d.TokenByHash(ctx, "other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown hash: %v", err)
	}
	if _, err := d.CreateToken(ctx, uid, "dup", "jj_zzzz", "deadbeef", []string{"system:read"}, 0); err == nil {
		t.Fatal("duplicate hash accepted")
	}
	if n, _ := d.CountActiveTokens(ctx, uid); n != 1 {
		t.Fatalf("active %d", n)
	}
	if ok, _ := d.RevokeToken(ctx, id); !ok {
		t.Fatal("revoke failed")
	}
	if ok, _ := d.RevokeToken(ctx, id); ok {
		t.Fatal("revoked twice")
	}
	if n, _ := d.CountActiveTokens(ctx, uid); n != 0 {
		t.Fatalf("active after revoke %d", n)
	}
	// Deleting the owner removes the owner's tokens.
	if _, err := d.sql.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.TokenByHash(ctx, "deadbeef"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token outlived its owner: %v", err)
	}
}

func TestSnapshotAndRestoreAfterARollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "p.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := d.CreateUser(ctx, "before", "h", RoleAdmin, []byte{1}, nil)
	if err != nil || id == 0 {
		t.Fatal(err)
	}
	if err := d.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.Snapshot(ctx); err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	if _, err := d.CreateUser(ctx, "after", "h", RoleViewer, []byte{1}, nil); err != nil {
		t.Fatal(err)
	}
	// A newer program leaves a schema version this one does not know.
	if _, err := d.sql.ExecContext(ctx, `UPDATE schema_version SET v = ?`, len(migrations)+1); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if _, err := Open(path); !errors.Is(err, ErrNewer) {
		t.Fatalf("want ErrNewer, got %v", err)
	}
	ok, err := RestoreSnapshot(path)
	if err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	d2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if _, err := d2.UserByName(ctx, "before"); err != nil {
		t.Fatal("snapshot content missing")
	}
	if _, err := d2.UserByName(ctx, "after"); err == nil {
		t.Fatal("changes made after the snapshot should be gone")
	}
	if _, err := os.Stat(path + ".newer"); err != nil {
		t.Fatal("the newer database was not kept aside")
	}
	if ok, _ := RestoreSnapshot(path); ok {
		t.Fatal("restored twice")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("restored database mode %v", fi.Mode())
	}
}
