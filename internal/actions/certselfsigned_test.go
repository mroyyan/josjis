package actions

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"testing"
	"time"
)

func selfSignedCA(t *testing.T, host string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, k
}

func TestASingleSelfSignedCertificateIsTheSitesOwn(t *testing.T) {
	c, k := selfSignedCA(t, "docs.test")
	if err := verifyCertKey([]*x509.Certificate{c}, k, []string{"docs.test"}, time.Now()); err != nil {
		t.Fatalf("a self-signed certificate (what openssl req -x509 makes) was refused: %v", err)
	}
	// In first place of a longer chain a CA certificate still means the chain is the wrong way round.
	other, _ := selfSignedCA(t, "ca.test")
	if err := verifyCertKey([]*x509.Certificate{c, other}, k, []string{"docs.test"}, time.Now()); err == nil {
		t.Error("a CA certificate in first place of a chain was accepted")
	}
	// A CA certificate that is not self-signed is not the site's own either.
	if err := verifyCertKey([]*x509.Certificate{c}, k, []string{"other.test"}, time.Now()); err == nil {
		t.Error("a certificate that does not cover the host was accepted")
	}
}
