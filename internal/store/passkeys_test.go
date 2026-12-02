package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func passkeyUser(t *testing.T, d *DB, name string) int64 {
	t.Helper()
	id, err := d.CreateUser(context.Background(), name, "hash", RoleViewer, []byte("sealed"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPasskeysLimitUniquenessAndCleanup(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	a, b := passkeyUser(t, d, "alice"), passkeyUser(t, d, "bobby")
	add := func(user int64, cred string) (int64, error) {
		return d.AddPasskey(ctx, Passkey{UserID: user, CredID: []byte(cred), PublicKey: []byte("k"), Alg: -7, Name: cred, RPID: "localhost"})
	}
	for i := 0; i < MaxPasskeys; i++ {
		if _, err := add(a, string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := add(a, "zzz"); !errors.Is(err, ErrPasskeyLimit) {
		t.Fatalf("sixth passkey: %v", err)
	}
	// A credential id is unique across users.
	if _, err := add(b, "a"); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate id: %v", err)
	}
	id, err := add(b, "mine")
	if err != nil {
		t.Fatal(err)
	}
	// Only the owner can delete.
	if ok, _ := d.DeletePasskey(ctx, a, id); ok {
		t.Fatal("deleted another user's passkey")
	}
	if err := d.SetPasskeyLogin(ctx, b, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.DeletePasskey(ctx, b, id); !ok || err != nil {
		t.Fatalf("delete: %v %v", ok, err)
	}
	u, _ := d.UserByID(ctx, b)
	if u.PasskeyLogin {
		t.Fatal("passwordless sign-in stays on without a passkey")
	}
	if err := d.SetPasskeyLogin(ctx, b, true); !errors.Is(err, ErrNoPasskey) {
		t.Fatalf("enabling without a passkey: %v", err)
	}
	// Resetting the credentials removes passkeys.
	if err := d.ResetCredentials(ctx, a, "h2", []byte("s2"), nil); err != nil {
		t.Fatal(err)
	}
	if l, _ := d.ListPasskeys(ctx, a); len(l) != 0 {
		t.Fatalf("%d passkeys survived a reset", len(l))
	}
}

func TestPasskeyCounterUpdateIsAtomic(t *testing.T) {
	ctx := context.Background()
	d := open(t)
	u := passkeyUser(t, d, "alice")
	id, _ := d.AddPasskey(ctx, Passkey{UserID: u, CredID: []byte("c"), PublicKey: []byte("k"), Alg: -8, Name: "n", RPID: "localhost"})
	if ok, _ := d.UsePasskey(ctx, id, 0, 4); !ok {
		t.Fatal("first use refused")
	}
	if ok, _ := d.UsePasskey(ctx, id, 0, 4); ok {
		t.Fatal("the same assertion was accepted twice")
	}
	p, err := d.PasskeyByCredID(ctx, []byte("c"))
	if err != nil || p.SignCount != 4 || p.LastUsed == 0 {
		t.Fatalf("%+v %v", p, err)
	}
	h1, _ := d.PasskeyHandle(ctx, u)
	h2, _ := d.PasskeyHandle(ctx, u)
	if len(h1) != 32 || !bytes.Equal(h1, h2) {
		t.Fatal("handle is not stable")
	}
}
