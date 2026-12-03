package store

import (
	"context"
	"errors"
	"testing"
)

func TestArtifactKeys(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	id, err := d.CreateArtifactKey(ctx, "example.com", "ci", "jja_ab12", "hash1", "owner", d.Now().Unix()+3600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateArtifactKey(ctx, "example.com", "ci2", "jja_ab12", "hash1", "owner", 1); err == nil {
		t.Fatal("the same hash was stored twice")
	}
	k, err := d.ArtifactKeyByHash(ctx, "hash1")
	if err != nil || k.ID != id || k.Domain != "example.com" || k.Revoked {
		t.Fatalf("%v %+v", err, k)
	}
	if _, err := d.ArtifactKeyByHash(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if n, _ := d.CountActiveArtifactKeys(ctx, "example.com"); n != 1 {
		t.Fatalf("active %d", n)
	}
	// Another site's page cannot revoke this key.
	if ok, _ := d.RevokeArtifactKey(ctx, "other.com", id); ok {
		t.Fatal("revoked via another site")
	}
	if ok, err := d.RevokeArtifactKey(ctx, "example.com", id); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, _ := d.RevokeArtifactKey(ctx, "example.com", id); ok {
		t.Fatal("revoked twice")
	}
	if n, _ := d.CountActiveArtifactKeys(ctx, "example.com"); n != 0 {
		t.Fatalf("active %d", n)
	}
	id2, _ := d.CreateArtifactKey(ctx, "example.com", "ci3", "jja_cd34", "hash3", "owner", d.Now().Unix()+3600)
	if err := d.RevokeArtifactKeysOf(ctx, "example.com"); err != nil {
		t.Fatal(err)
	}
	if k, _ := d.ArtifactKeyByHash(ctx, "hash3"); !k.Revoked || k.ID != id2 {
		t.Fatal("a removed site's key still works")
	}
}
