// Package relay lets one panel manage the agent of another server.
//
// The agent itself never listens on the network (its sandbox forbids it). A
// small unprivileged relay does: it accepts TLS connections from panels whose
// certificate was explicitly authorized on this server, and hands each request
// to the local agent over the usual unix socket. The relay therefore has the
// same power as a local panel, no more, and it is off unless the owner turns
// it on.
//
// Trust is by pinning, as with SSH host keys: each side stores the SHA-256
// fingerprint of the other's certificate. There is no certificate authority
// and nothing to expire silently.
package relay

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Fingerprint is the SHA-256 of a certificate's DER bytes, in lower-case hex.
func Fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

var fpRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// NormalizeFingerprint accepts the usual spellings (upper case, colons) and
// returns the canonical form, or an error.
func NormalizeFingerprint(s string) (string, error) {
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), ":", ""))
	s = strings.TrimPrefix(s, "sha256")
	s = strings.TrimPrefix(s, "=")
	if !fpRe.MatchString(s) {
		return "", errors.New("a fingerprint is 64 hexadecimal characters")
	}
	return s, nil
}

// LoadOrCreateIdentity returns the certificate stored in dir, creating a new
// key pair on first use. The private key never leaves the file (mode 0600).
func LoadOrCreateIdentity(dir, commonName string) (tls.Certificate, string, error) {
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if _, err := os.Stat(certPath); err == nil {
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		return cert, Fingerprint(cert.Certificate[0]), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return tls.Certificate{}, "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: commonName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(30, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return cert, Fingerprint(der), nil
}

// ReadAuthorized returns the fingerprints in an authorization file: one per
// line, optionally followed by a label; # starts a comment.
func ReadAuthorized(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		fp, err := NormalizeFingerprint(f[0])
		if err != nil {
			continue
		}
		out[fp] = strings.Join(f[1:], " ")
	}
	return out, sc.Err()
}

// Authorize adds a panel's fingerprint to the file.
func Authorize(path, fingerprint, label string) error {
	fp, err := NormalizeFingerprint(fingerprint)
	if err != nil {
		return err
	}
	if strings.ContainsAny(label, "\r\n#") || len(label) > 60 {
		return errors.New("the label must be short and have no line breaks")
	}
	cur, err := ReadAuthorized(path)
	if err != nil {
		return err
	}
	if _, ok := cur[fp]; ok {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s %s\n", fp, label)
	return err
}
