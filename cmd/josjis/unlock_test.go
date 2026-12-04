package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"josjis/internal/store"
)

func TestUnlockUserClearsLocksAndFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := db.CreateUser(ctx, "owner", "h", store.RoleAdmin, []byte{1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	pol := store.LockPolicy{BucketAfter: 1, AggAfter: 1, Bucket: func(int) int64 { return 3600 }, Agg: func(int) int64 { return 3600 }}
	if _, err := db.RecordLoginFailure(ctx, id, "203.0.113.5", now, pol); err != nil {
		t.Fatal(err)
	}
	if l, _ := db.LoginLocked(ctx, id, "203.0.113.5", now); !l {
		t.Fatal("not locked before the command")
	}
	_ = db.Close()

	if err := runUnlockUser([]string{"--data", dir, "--user", "nobody"}); err == nil {
		t.Fatal("an unknown account was accepted")
	}
	if err := runUnlockUser([]string{"--data", dir}); err == nil {
		t.Fatal("no account name was accepted")
	}
	if err := runUnlockUser([]string{"--data", dir, "--user", "owner"}); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if l, _ := db.LoginLocked(ctx, id, "203.0.113.5", now); l {
		t.Fatal("still locked")
	}
	u, _ := db.UserByName(ctx, "owner")
	if u.FailedCount != 0 || u.LockedUntil != 0 {
		t.Fatalf("totals kept: %d %d", u.FailedCount, u.LockedUntil)
	}
	if n, err := db.AuditVerify(ctx); err != nil || n < 1 {
		t.Fatalf("audit: %d %v", n, err)
	}
}
