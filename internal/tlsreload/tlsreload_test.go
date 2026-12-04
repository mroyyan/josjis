package tlsreload

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writePair(t *testing.T, dir, cn string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{cn}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	if err := os.WriteFile(filepath.Join(dir, "c.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "k.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cn(t *testing.T, r *Reloader) string {
	t.Helper()
	c, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	x, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return x.Subject.CommonName
}

func TestRenewedCertificateIsServedWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	writePair(t, dir, "old.example")
	var logged int
	r, err := New(filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"), func(string, error) { logged++ })
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	r.now = func() time.Time { return clock }
	r.checked = clock
	if cn(t, r) != "old.example" {
		t.Fatal("wrong first certificate")
	}
	writePair(t, dir, "new.example")
	// Within the interval the cached certificate is used (no stat on every handshake).
	if cn(t, r) != "old.example" {
		t.Fatal("the files were read again before the interval")
	}
	clock = clock.Add(CheckEvery + time.Second)
	if cn(t, r) != "new.example" {
		t.Fatal("a renewed certificate was not picked up")
	}
	if logged != 0 {
		t.Fatalf("logged %d", logged)
	}
}

func TestBrokenRenewalKeepsTheOldCertificate(t *testing.T) {
	dir := t.TempDir()
	writePair(t, dir, "old.example")
	var logged int
	r, err := New(filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"), func(string, error) { logged++ })
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	r.now = func() time.Time { return clock }
	r.checked = clock
	// A half-written renewal: the certificate file is cut off.
	if err := os.WriteFile(filepath.Join(dir, "c.pem"), []byte("-----BEGIN CERTIFICATE-----\nAAAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(CheckEvery + time.Second)
	if cn(t, r) != "old.example" {
		t.Fatal("a broken file replaced the working certificate")
	}
	if logged != 1 {
		t.Fatalf("logged %d", logged)
	}
	// The next check after the files are right again picks them up.
	writePair(t, dir, "new.example")
	clock = clock.Add(CheckEvery + time.Second)
	if cn(t, r) != "new.example" {
		t.Fatal("not recovered")
	}
}

func TestBadPairAtStartIsAnError(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"), nil); err == nil {
		t.Fatal("missing files accepted")
	}
}
