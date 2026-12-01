package secretbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	key := bytes.Repeat([]byte{7}, KeySize)
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoundTrip(t *testing.T) {
	b := newBox(t)
	for _, msg := range [][]byte{{}, []byte("x"), []byte("a longer secret value with 日本語"), bytes.Repeat([]byte{0xff}, 10000)} {
		sealed, err := b.Seal(msg, "totp:42")
		if err != nil {
			t.Fatal(err)
		}
		got, err := b.Open(sealed, "totp:42")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, msg) {
			t.Fatalf("round trip mismatch")
		}
	}
}

func TestNonceIsUnique(t *testing.T) {
	b := newBox(t)
	a, _ := b.Seal([]byte("same"), "ctx")
	c, _ := b.Seal([]byte("same"), "ctx")
	if bytes.Equal(a, c) {
		t.Fatal("two seals of the same value must differ")
	}
}

func TestWrongContextAndTamper(t *testing.T) {
	b := newBox(t)
	sealed, _ := b.Seal([]byte("secret"), "totp:1")
	if _, err := b.Open(sealed, "totp:2"); !errors.Is(err, ErrCorrupt) {
		t.Fatal("a different context must not open")
	}
	for i := range sealed {
		mod := append([]byte(nil), sealed...)
		mod[i] ^= 0x01
		if _, err := b.Open(mod, "totp:1"); err == nil {
			t.Fatalf("flipping byte %d must be detected", i)
		}
	}
	if _, err := b.Open(sealed[:len(sealed)-1], "totp:1"); err == nil {
		t.Fatal("truncation must be detected")
	}
	if _, err := b.Open(nil, "x"); err == nil {
		t.Fatal("empty input must fail")
	}
}

func TestWrongKey(t *testing.T) {
	a := newBox(t)
	other, _ := New(bytes.Repeat([]byte{9}, KeySize))
	sealed, _ := a.Seal([]byte("secret"), "c")
	if _, err := other.Open(sealed, "c"); err == nil {
		t.Fatal("wrong key must not open")
	}
}

func TestBadKeySize(t *testing.T) {
	if _, err := New(make([]byte, 31)); !errors.Is(err, ErrBadKey) {
		t.Fatal("31 byte key must be rejected")
	}
}

func TestKeyFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "master.key")
	k1, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", fi.Mode().Perm())
	}
	k2, err := LoadOrCreateKey(path)
	if err != nil || !bytes.Equal(k1, k2) {
		t.Fatal("key must be stable across loads")
	}

	// A readable key file must be refused.
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(path); !errors.Is(err, ErrKeyMode) {
		t.Fatalf("group readable key must be refused, got %v", err)
	}
	_ = os.Chmod(path, 0o600)

	// Wrong length is refused.
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(path); !errors.Is(err, ErrBadKey) {
		t.Fatalf("short key must be refused, got %v", err)
	}

	// A symlink is not a regular file.
	link := filepath.Join(dir, "link.key")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(link); !errors.Is(err, ErrKeyNotFile) {
		t.Fatalf("symlinked key must be refused, got %v", err)
	}
}

func TestDirectoryMustNotBeWorldWritable(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(filepath.Join(dir, "k")); err == nil {
		t.Fatal("a world writable directory must be refused")
	}
}
