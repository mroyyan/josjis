package backupcrypt

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func key(t *testing.T) []byte {
	t.Helper()
	k, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func seal(t *testing.T, k, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out, k)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func open(k, ct []byte) ([]byte, error) {
	r, err := NewReader(bytes.NewReader(ct), k)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestRoundTripAtBoundarySizes(t *testing.T) {
	k := key(t)
	for _, n := range []int{0, 1, 100, chunkSize - 1, chunkSize, chunkSize + 1, 3*chunkSize + 17} {
		data := make([]byte, n)
		_, _ = rand.Read(data)
		got, err := open(k, seal(t, k, data))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
}

func TestWrongKeyAndGarbageAreRefused(t *testing.T) {
	ct := seal(t, key(t), []byte("secret data"))
	if _, err := open(key(t), ct); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("wrong key: %v", err)
	}
	for _, junk := range [][]byte{nil, []byte("hello"), bytes.Repeat([]byte{1}, 100)} {
		if _, err := open(key(t), junk); !errors.Is(err, ErrFormat) {
			t.Errorf("junk %q: %v", junk, err)
		}
	}
}

func TestTamperingIsDetectedAnywhere(t *testing.T) {
	k := key(t)
	data := bytes.Repeat([]byte("0123456789abcdef"), 20000) // several chunks
	ct := seal(t, k, data)
	for _, pos := range []int{len(magic) + prefixLen + 5, len(ct) / 2, len(ct) - 3} {
		bad := append([]byte(nil), ct...)
		bad[pos] ^= 1
		if _, err := open(k, bad); err == nil {
			t.Errorf("a flipped bit at %d went unnoticed", pos)
		}
	}
}

func TestTruncationExtensionAndReorderingAreDetected(t *testing.T) {
	k := key(t)
	data := bytes.Repeat([]byte("x"), 3*chunkSize+5)
	ct := seal(t, k, data)
	// Cut at a chunk boundary: every remaining chunk is valid, but the final one is gone.
	first := len(magic) + prefixLen + 4 + chunkSize + 16
	if _, err := open(k, ct[:first]); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("truncation at a chunk boundary: %v", err)
	}
	if _, err := open(k, ct[:len(ct)-1]); err == nil {
		t.Fatal("a missing last byte went unnoticed")
	}
	if _, err := open(k, append(append([]byte(nil), ct...), 0)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("trailing data: %v", err)
	}
	// Swap the first two chunks.
	c := 4 + chunkSize + 16
	head := len(magic) + prefixLen
	sw := append([]byte(nil), ct...)
	copy(sw[head:], ct[head+c:head+2*c])
	copy(sw[head+c:], ct[head:head+c])
	if _, err := open(k, sw); err == nil {
		t.Fatal("reordered chunks went unnoticed")
	}
}

func TestTwoBackupsOfTheSameDataDiffer(t *testing.T) {
	k := key(t)
	if bytes.Equal(seal(t, k, []byte("same")), seal(t, k, []byte("same"))) {
		t.Fatal("nonces are reused")
	}
}

func TestBadKeySizeIsRefused(t *testing.T) {
	if _, err := NewWriter(io.Discard, []byte("short")); err == nil {
		t.Fatal("accepted a short key")
	}
}
