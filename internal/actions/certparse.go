package actions

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Limits for certificates and keys that are uploaded or read from disk.
const (
	maxCertPEM   = 32 * 1024
	maxKeyPEM    = 16 * 1024
	maxChain     = 5
	maxCertNames = 100
)

// certNameRe is what a name from a certificate must look like before the
// agent keeps it (a host name, or a wildcard for one label).
var certNameRe = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// nextPEM takes the next PEM block. Only white space may come before it: pem.Decode
// itself skips any text, which would let anything ride along with a certificate.
func nextPEM(data []byte) (*pem.Block, []byte, bool) {
	data = bytes.TrimLeft(data, " \t\r\n")
	if len(data) == 0 {
		return nil, nil, true
	}
	if !bytes.HasPrefix(data, []byte("-----BEGIN ")) {
		return nil, nil, false
	}
	b, rest := pem.Decode(data)
	if b == nil {
		return nil, nil, false
	}
	// pem.Decode skips a malformed block and takes the next one; the part it
	// consumed must hold exactly one block.
	if bytes.Count(data[:len(data)-len(rest)], []byte("-----BEGIN ")) != 1 {
		return nil, nil, false
	}
	return b, rest, true
}

// parseCertChain reads a PEM chain: the site's certificate first, then the
// certificates that signed it. Nothing else may be in the text.
func parseCertChain(text []byte) ([]*x509.Certificate, error) {
	if len(text) > maxCertPEM {
		return nil, invalid("the certificate is too large (at most %d KB)", maxCertPEM/1024)
	}
	if bytes.IndexByte(text, 0) >= 0 {
		return nil, invalid("the certificate is not PEM text")
	}
	var out []*x509.Certificate
	rest := text
	for {
		b, r, ok := nextPEM(rest)
		if !ok {
			return nil, invalid("the certificate is not PEM text: only BEGIN CERTIFICATE blocks are accepted")
		}
		if b == nil {
			break
		}
		rest = r
		if b.Type != "CERTIFICATE" || len(b.Headers) != 0 {
			if strings.Contains(b.Type, "PRIVATE KEY") {
				return nil, invalid("a private key was pasted with the certificate; put it in the key box")
			}
			return nil, invalid("only BEGIN CERTIFICATE blocks are accepted in the certificate")
		}
		if len(out) == maxChain {
			return nil, invalid("at most %d certificates in a chain", maxChain)
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, invalid("certificate %d could not be read", len(out)+1)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, invalid("no certificate was found")
	}
	return out, nil
}

// parsePrivateKey reads one unencrypted private key: PKCS #8, PKCS #1 (RSA) or
// SEC 1 (EC), RSA of 2048 to 8192 bits, ECDSA on P-256, P-384 or P-521, or
// Ed25519. Its errors never say anything about the key's content.
func parsePrivateKey(text []byte) (crypto.Signer, error) {
	if len(text) > maxKeyPEM {
		return nil, invalid("the private key is too large")
	}
	if bytes.IndexByte(text, 0) >= 0 {
		return nil, invalid("the private key is not PEM text")
	}
	b, rest, ok := nextPEM(text)
	if ok && b != nil && b.Type == "EC PARAMETERS" { // openssl ecparam -genkey writes these first
		b, rest, ok = nextPEM(rest)
	}
	if !ok || b == nil {
		return nil, invalid("the private key is not PEM text")
	}
	if after, _, ok := nextPEM(rest); !ok || after != nil {
		return nil, invalid("paste exactly one private key")
	}
	if b.Type == "ENCRYPTED PRIVATE KEY" || len(b.Headers) != 0 {
		return nil, invalid("the private key is protected by a passphrase; remove it first (openssl pkey -in key.pem -out plain.pem)")
	}
	var key any
	var err error
	switch b.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(b.Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(b.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(b.Bytes)
	default:
		if strings.Contains(b.Type, "CERTIFICATE") {
			return nil, invalid("a certificate was pasted as the private key")
		}
		return nil, invalid("the private key type is not supported")
	}
	if err != nil {
		return nil, invalid("the private key could not be read")
	}
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if n := k.N.BitLen(); n < 2048 || n > 8192 {
			return nil, invalid("an RSA key must have 2048 to 8192 bits")
		}
		return k, nil
	case *ecdsa.PrivateKey:
		switch k.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return k, nil
		}
		return nil, invalid("an ECDSA key must be on P-256, P-384 or P-521")
	case ed25519.PrivateKey:
		return k, nil
	}
	return nil, invalid("the private key type is not supported")
}

// verifyCertKey checks that a chain and a key belong together and can serve the
// given host names now.
func verifyCertKey(chain []*x509.Certificate, key crypto.Signer, hosts []string, now time.Time) error {
	leaf := chain[0]
	// A single self-signed certificate (made with `openssl req -x509`, which marks
	// it as a CA) is the site's own; a CA certificate in first place of a longer
	// chain means the chain was pasted the wrong way round.
	selfSigned := len(chain) == 1 && bytes.Equal(leaf.RawIssuer, leaf.RawSubject) && leaf.CheckSignatureFrom(leaf) == nil
	if leaf.IsCA && !selfSigned {
		return invalid("the first certificate is a CA certificate; put the site's own certificate first")
	}
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(leaf.PublicKey) {
		return invalid("the private key does not belong to the certificate")
	}
	if now.Before(leaf.NotBefore) {
		return invalid("the certificate is not valid yet (from %s)", leaf.NotBefore.UTC().Format("2006-01-02"))
	}
	if !now.Before(leaf.NotAfter) {
		return invalid("the certificate expired on %s", leaf.NotAfter.UTC().Format("2006-01-02"))
	}
	if len(leaf.ExtKeyUsage) > 0 {
		server := false
		for _, u := range leaf.ExtKeyUsage {
			server = server || u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny
		}
		if !server {
			return invalid("the certificate is not meant for web servers")
		}
	}
	for i := 0; i+1 < len(chain); i++ {
		if err := chain[i].CheckSignatureFrom(chain[i+1]); err != nil {
			return invalid("certificate %d is not signed by certificate %d; put the chain in order, the site's certificate first", i+1, i+2)
		}
		if !now.Before(chain[i+1].NotAfter) || now.Before(chain[i+1].NotBefore) {
			return invalid("certificate %d of the chain is expired or not valid yet", i+2)
		}
	}
	for _, h := range hosts {
		if leaf.VerifyHostname(h) != nil {
			return invalid("the certificate does not cover %s", h)
		}
	}
	return nil
}

// encodeChain writes the parsed certificates again, so nothing but the
// certificates themselves reaches the disk.
func encodeChain(chain []*x509.Certificate) []byte {
	var b bytes.Buffer
	for _, c := range chain {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.Bytes()
}

func encodeKey(key crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// certNamesFor lists the names of a site a certificate covers, and the
// wildcards in it, for Site.CertNames.
func certNamesFor(s Site, leaf *x509.Certificate) []string {
	var out []string
	for _, h := range s.certHosts() {
		if leaf.VerifyHostname(h) == nil {
			out = append(out, h)
		}
	}
	for _, n := range leaf.DNSNames {
		n = strings.ToLower(n)
		if strings.HasPrefix(n, "*.") && certNameRe.MatchString(n) && !contains(out, n) && len(out) < maxCertNames {
			out = append(out, n)
		}
	}
	return out
}

// keyDesc says what kind of key a certificate has, for the overview.
func keyDesc(c *x509.Certificate) string {
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return "other"
}
