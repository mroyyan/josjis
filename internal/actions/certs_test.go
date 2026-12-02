package actions

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"
)

// A small test PKI: a root, an intermediate, and leaves signed by the intermediate.

var testNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

type testCA struct {
	cert *x509.Certificate
	key  crypto.Signer
}

var serial int64 = 100

func mkCert(t *testing.T, tmpl *x509.Certificate, parent *testCA, key crypto.Signer) *x509.Certificate {
	t.Helper()
	serial++
	tmpl.SerialNumber = big.NewInt(serial)
	p, pk := tmpl, key
	if parent != nil {
		p, pk = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p, key.Public(), pk)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func caPair(t *testing.T) (root, inter *testCA) {
	t.Helper()
	rk, ik := ecKey(t), ecKey(t)
	rc := mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: "Test Root"}, NotBefore: testNow.AddDate(-5, 0, 0), NotAfter: testNow.AddDate(5, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, rk)
	root = &testCA{rc, rk}
	ic := mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: "Test Intermediate", Organization: []string{"Test CA Org"}}, NotBefore: testNow.AddDate(-1, 0, 0), NotAfter: testNow.AddDate(3, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, root, ik)
	return root, &testCA{ic, ik}
}

func leaf(t *testing.T, ca *testCA, key crypto.Signer, names []string, from, to time.Time) *x509.Certificate {
	t.Helper()
	return mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: names[0]}, DNSNames: names, NotBefore: from, NotAfter: to,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}, ca, key)
}

func pemCerts(cs ...*x509.Certificate) string {
	var b strings.Builder
	for _, c := range cs {
		b.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return b.String()
}

func pemPKCS8(t *testing.T, k crypto.Signer) string {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestCertificateAndKeyAreVerifiedForReal(t *testing.T) {
	_, ca := caPair(t)
	k := ecKey(t)
	other := ecKey(t)
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	_, ek, _ := ed25519.GenerateKey(rand.Reader)
	hosts := []string{"example.com", "www.example.com"}
	good := leaf(t, ca, k, hosts, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 2, 0))
	rsaLeaf := leaf(t, ca, rk, hosts, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 2, 0))
	edLeaf := leaf(t, ca, ek, hosts, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 2, 0))
	wild := leaf(t, ca, k, []string{"example.com", "*.example.com"}, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 2, 0))
	expired := leaf(t, ca, k, hosts, testNow.AddDate(-1, 0, 0), testNow.AddDate(0, 0, -1))
	future := leaf(t, ca, k, hosts, testNow.AddDate(0, 0, 1), testNow.AddDate(1, 0, 0))
	narrow := leaf(t, ca, k, []string{"example.com"}, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 2, 0))
	_, otherCA := caPair(t)
	clientOnly := mkCert(t, &x509.Certificate{Subject: pkix.Name{CommonName: "example.com"}, DNSNames: hosts, NotBefore: testNow.AddDate(0, -1, 0), NotAfter: testNow.AddDate(0, 2, 0),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca, k)
	sec1, _ := x509.MarshalECPrivateKey(k)
	pkcs1 := x509.MarshalPKCS1PrivateKey(rk)
	ecParams := "-----BEGIN EC PARAMETERS-----\nBggqhkjOPQMBBw==\n-----END EC PARAMETERS-----\n" + string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1}))

	cases := []struct {
		name, chain, key string
		hosts            []string
		want             string // "" means accepted
	}{
		{"ecdsa pkcs8 with chain", pemCerts(good, ca.cert), pemPKCS8(t, k), hosts, ""},
		{"leaf only", pemCerts(good), pemPKCS8(t, k), hosts, ""},
		{"sec1 key", pemCerts(good, ca.cert), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1})), hosts, ""},
		{"sec1 key after EC PARAMETERS", pemCerts(good), ecParams, hosts, ""},
		{"rsa pkcs1", pemCerts(rsaLeaf, ca.cert), string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: pkcs1})), hosts, ""},
		{"rsa pkcs8", pemCerts(rsaLeaf), pemPKCS8(t, rk), hosts, ""},
		{"ed25519", pemCerts(edLeaf), pemPKCS8(t, ek), hosts, ""},
		{"wildcard covers www and shop", pemCerts(wild, ca.cert), pemPKCS8(t, k), []string{"example.com", "www.example.com", "shop.example.com"}, ""},
		{"wildcard does not cover two labels down", pemCerts(wild), pemPKCS8(t, k), []string{"a.b.example.com"}, "does not cover a.b.example.com"},
		{"windows line ends", strings.ReplaceAll(pemCerts(good, ca.cert), "\n", "\r\n"), strings.ReplaceAll(pemPKCS8(t, k), "\n", "\r\n"), hosts, ""},
		{"wrong key", pemCerts(good), pemPKCS8(t, other), hosts, "does not belong"},
		{"expired", pemCerts(expired), pemPKCS8(t, k), hosts, "expired"},
		{"not valid yet", pemCerts(future), pemPKCS8(t, k), hosts, "not valid yet"},
		{"wrong host", pemCerts(narrow), pemPKCS8(t, k), hosts, "does not cover www.example.com"},
		{"chain in the wrong order", pemCerts(ca.cert, good), pemPKCS8(t, k), hosts, "CA certificate"},
		{"intermediate from another CA", pemCerts(good, otherCA.cert), pemPKCS8(t, k), hosts, "not signed by"},
		{"client certificate", pemCerts(clientOnly), pemPKCS8(t, k), hosts, "not meant for web servers"},
		{"six certificates", pemCerts(good, ca.cert, ca.cert, ca.cert, ca.cert, ca.cert), pemPKCS8(t, k), hosts, "at most 5"},
		{"empty", "", pemPKCS8(t, k), hosts, "no certificate"},
		{"text before", "hello\n" + pemCerts(good), pemPKCS8(t, k), hosts, "not PEM"},
		{"text after", pemCerts(good) + "rm -rf /\n", pemPKCS8(t, k), hosts, "not PEM"},
		{"NUL", pemCerts(good) + "\x00", pemPKCS8(t, k), hosts, "not PEM"},
		{"malformed block hides the next", "-----BEGIN CERTIFICATE-----\n!!!\n-----END CERTIFICATE-----\n" + pemCerts(good), pemPKCS8(t, k), hosts, "not PEM"},
		{"garbage base64", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", pemPKCS8(t, k), hosts, "could not be read"},
		{"headers in a certificate", "-----BEGIN CERTIFICATE-----\nX-Evil: 1\n\n" + strings.SplitN(pemCerts(good), "\n", 2)[1], pemPKCS8(t, k), hosts, "only BEGIN CERTIFICATE"},
		{"key pasted as certificate", pemCerts(good) + pemPKCS8(t, k), pemPKCS8(t, k), hosts, "private key was pasted"},
		{"huge", strings.Repeat("A", maxCertPEM+1), pemPKCS8(t, k), hosts, "too large"},
		{"certificate as key", pemCerts(good), pemCerts(good), hosts, "certificate was pasted"},
		{"two keys", pemCerts(good), pemPKCS8(t, k) + pemPKCS8(t, k), hosts, "exactly one"},
		{"encrypted pkcs8", pemCerts(good), "-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n", hosts, "passphrase"},
		{"encrypted legacy", pemCerts(good), "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00000000000000000000000000000000\n\nAAAA\n-----END RSA PRIVATE KEY-----\n", hosts, "passphrase"},
		{"key with NUL", pemCerts(good), "\x00" + pemPKCS8(t, k), hosts, "not PEM"},
		{"huge key", pemCerts(good), strings.Repeat("A", maxKeyPEM+1), hosts, "too large"},
		{"openssh key", pemCerts(good), "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----\n", hosts, "not supported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := func() error {
				chain, err := parseCertChain([]byte(c.chain))
				if err != nil {
					return err
				}
				key, err := parsePrivateKey([]byte(c.key))
				if err != nil {
					return err
				}
				return verifyCertKey(chain, key, c.hosts, testNow)
			}()
			if c.want == "" && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), "-----") {
				t.Fatalf("an error echoes the input: %v", err)
			}
		})
	}
	// Weak or odd keys are refused.
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	if _, err := parsePrivateKey([]byte(pemPKCS8(t, small))); err == nil || !strings.Contains(err.Error(), "2048") {
		t.Errorf("1024-bit RSA: %v", err)
	}
	p224, _ := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	if _, err := parsePrivateKey([]byte(pemPKCS8(t, p224))); err == nil {
		t.Error("P-224 accepted")
	}
}

// ---- The actions -------------------------------------------------------------

type pki struct {
	ca   *testCA
	key  *ecdsa.PrivateKey
	cert func(names ...string) string
	pk   string
}

func newPKI(t *testing.T) pki {
	_, ca := caPair(t)
	k := ecKey(t)
	return pki{ca: ca, key: k, pk: pemPKCS8(t, k), cert: func(names ...string) string {
		return pemCerts(leaf(t, ca, k, names, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 2, 0)), ca.cert)
	}}
}

func certEnv(server string) (*Env, *memFS, *wsRunner) {
	e, fs, r := wsEnv(server, "certbot ii  2\n")
	e.Now = func() time.Time { return testNow }
	e.LookupUser = func(name string) (int, int, error) {
		if name == "caddy" {
			return 998, 997, nil
		}
		return 0, 0, errors.New("no such user")
	}
	return e, fs, r
}

func upload(e *Env, domain, cert, key string) (any, error) {
	b, _ := json.Marshal(map[string]string{"domain": domain, "cert": cert, "key": key})
	return CertUpload.Run(context.Background(), e, b)
}

func TestUploadingACertificateForEachWebServer(t *testing.T) {
	p := newPKI(t)
	for _, server := range []string{"nginx", "apache", "caddy"} {
		t.Run(server, func(t *testing.T) {
			e, fs, _ := certEnv(server)
			if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
				t.Fatal(err)
			}
			if _, err := hostsCall(e, `{"domain":"example.com","aliases":["shop.example.com"],"redirects":["www.example.com"]}`); err != nil {
				t.Fatal(err)
			}
			res, err := upload(e, "example.com", p.cert("example.com", "*.example.com"), p.pk)
			if err != nil {
				t.Fatal(err)
			}
			dump, _ := json.Marshal(res)
			if strings.Contains(string(dump), "PRIVATE") || !strings.Contains(string(dump), `"wildcard":true`) {
				t.Fatalf("result %s", dump)
			}
			key := string(fs.files["/etc/josjis-certs/example.com/privkey.pem"])
			if !strings.HasPrefix(key, "-----BEGIN PRIVATE KEY-----") {
				t.Fatalf("key file %q", key)
			}
			chain := string(fs.files["/etc/josjis-certs/example.com/fullchain.pem"])
			if strings.Count(chain, "BEGIN CERTIFICATE") != 2 || strings.Contains(chain, "PRIVATE") {
				t.Fatalf("chain file %q", chain)
			}
			if fs.modes["/etc/josjis-certs/example.com/fullchain.pem"] != 0o644 {
				t.Errorf("chain mode %o", fs.modes["/etc/josjis-certs/example.com/fullchain.pem"])
			}
			list, _ := loadSites(e)
			if list[0].CertSource != "custom" {
				t.Fatalf("site %+v", list[0])
			}
			switch server {
			case "nginx":
				conf := string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
				for _, want := range []string{"ssl_certificate /etc/josjis-certs/example.com/fullchain.pem;", "ssl_certificate_key /etc/josjis-certs/example.com/privkey.pem;", "server_name example.com shop.example.com;"} {
					if !strings.Contains(conf, want) {
						t.Errorf("nginx lacks %q\n%s", want, conf)
					}
				}
				if strings.Contains(conf, "letsencrypt") {
					t.Error("nginx still points at Let's Encrypt")
				}
				// www is covered by the wildcard, so it redirects on HTTPS too.
				if !strings.Contains(conf, "server_name www.example.com;\n\tssl_certificate /etc/josjis-certs") {
					t.Errorf("the www redirect has no HTTPS\n%s", conf)
				}
				if fs.modes["/etc/josjis-certs/example.com/privkey.pem"] != 0o600 {
					t.Errorf("key mode %o", fs.modes["/etc/josjis-certs/example.com/privkey.pem"])
				}
			case "apache":
				conf := string(fs.files["/etc/apache2/sites-enabled/josjis-example.com.conf"])
				for _, want := range []string{"SSLCertificateFile /etc/josjis-certs/example.com/fullchain.pem", "SSLCertificateKeyFile /etc/josjis-certs/example.com/privkey.pem"} {
					if !strings.Contains(conf, want) {
						t.Errorf("apache lacks %q\n%s", want, conf)
					}
				}
			case "caddy":
				conf := string(fs.files[caddyfilePath])
				if strings.Count(conf, "\ttls /etc/josjis-certs/example.com/fullchain.pem /etc/josjis-certs/example.com/privkey.pem\n") != 2 {
					t.Errorf("caddy site and redirect blocks lack the tls line\n%s", conf)
				}
				// Caddy runs as its own user: the key is readable by its group.
				if fs.owner["/etc/josjis-certs/example.com/privkey.pem"] != [2]int{0, 997} || fs.modes["/etc/josjis-certs/example.com/privkey.pem"] != 0o640 {
					t.Errorf("key owner %v mode %o", fs.owner["/etc/josjis-certs/example.com/privkey.pem"], fs.modes["/etc/josjis-certs/example.com/privkey.pem"])
				}
			}
		})
	}
}

func TestAnUploadTheWebServerRejectsIsRolledBack(t *testing.T) {
	p := newPKI(t)
	e, fs, r := certEnv("nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	before := string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
	r.failOn = "nginx -t"
	if _, err := upload(e, "example.com", p.cert("example.com"), p.pk); err == nil {
		t.Fatal("accepted although nginx refused it")
	}
	if string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"]) != before {
		t.Error("the configuration was not restored")
	}
	if _, ok := fs.files["/etc/josjis-certs/example.com/privkey.pem"]; ok {
		t.Error("the new key stayed on disk")
	}
	list, _ := loadSites(e)
	if list[0].CertSource != "" || list[0].TLS {
		t.Errorf("site %+v", list[0])
	}
	// A second upload replacing a working one restores the first on failure.
	r.failOn = ""
	if _, err := upload(e, "example.com", p.cert("example.com"), p.pk); err != nil {
		t.Fatal(err)
	}
	firstKey := string(fs.files["/etc/josjis-certs/example.com/privkey.pem"])
	p2 := newPKI(t)
	r.failOn = "reload"
	if _, err := upload(e, "example.com", p2.cert("example.com"), p2.pk); err == nil {
		t.Fatal("accepted although the reload failed")
	}
	if string(fs.files["/etc/josjis-certs/example.com/privkey.pem"]) != firstKey {
		t.Error("the previous key was not restored")
	}
}

func TestUploadRefusesBadInputBeforeTouchingAnything(t *testing.T) {
	p := newPKI(t)
	e, fs, r := certEnv("nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","redirects":["www.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	calls := len(r.calls)
	secretKey := p.pk
	for name, body := range map[string]string{
		"no such site":      mustJSON(map[string]string{"domain": "other.example.com", "cert": p.cert("other.example.com"), "key": secretKey}),
		"path in domain":    mustJSON(map[string]string{"domain": "../etc", "cert": p.cert("example.com"), "key": secretKey}),
		"newline in domain": mustJSON(map[string]string{"domain": "example.com\nx", "cert": p.cert("example.com"), "key": secretKey}),
		"quote in domain":   mustJSON(map[string]string{"domain": "exa\"mple.com", "cert": p.cert("example.com"), "key": secretKey}),
		"misses a redirect": mustJSON(map[string]string{"domain": "example.com", "cert": p.cert("example.com"), "key": secretKey}),
		"unknown field":     `{"domain":"example.com","cert":"","key":"","path":"/etc/shadow"}`,
		"huge":              `{"domain":"example.com","cert":"` + strings.Repeat("A", certUploadLimit) + `","key":""}`,
	} {
		_, err := CertUpload.Run(context.Background(), e, json.RawMessage(body))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), strings.Split(secretKey, "\n")[1]) {
			t.Errorf("%s: the error carries the key", name)
		}
	}
	if len(r.calls) != calls {
		t.Errorf("the web server was touched: %v", r.calls[calls:])
	}
	for f := range fs.files {
		if strings.HasPrefix(f, customCertDir) {
			t.Errorf("%s was written", f)
		}
	}
	if !CertUpload.Sensitive || CertUpload.MinRole != RoleAdmin || !CertUseLetsEncrypt.Sensitive || CertUseLetsEncrypt.MinRole != RoleAdmin {
		t.Error("changing certificates must be admin with a fresh second factor")
	}
	if CertList.MinRole != RoleOperator || CertList.Sensitive {
		t.Error("the overview is for operators")
	}
	// The audit target is the domain alone.
	if got := CertUpload.Target(json.RawMessage(mustJSON(map[string]string{"domain": "example.com", "cert": "x", "key": secretKey}))); got != "example.com" {
		t.Errorf("target %q", got)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestSwitchingBackToLetsEncrypt(t *testing.T) {
	p := newPKI(t)
	e, fs, _ := certEnv("nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := upload(e, "example.com", p.cert("example.com"), p.pk); err != nil {
		t.Fatal(err)
	}
	call := func() error {
		_, err := CertUseLetsEncrypt.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`))
		return err
	}
	// Without a Let's Encrypt certificate there is nothing to switch to.
	if err := call(); err == nil || !strings.Contains(err.Error(), "Turn on HTTPS") {
		t.Fatalf("%v", err)
	}
	fs.files["/etc/letsencrypt/live/example.com/fullchain.pem"] = []byte(p.cert("example.com"))
	if err := call(); err != nil {
		t.Fatal(err)
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
	if !strings.Contains(conf, "ssl_certificate /etc/letsencrypt/live/example.com/fullchain.pem;") || strings.Contains(conf, "josjis-certs") {
		t.Fatalf("not switched back\n%s", conf)
	}
	if _, ok := fs.files["/etc/josjis-certs/example.com/privkey.pem"]; ok {
		t.Error("the uploaded key was kept")
	}
	if err := call(); err == nil {
		t.Error("switched twice")
	}
	// Issuing with certbot also replaces an uploaded certificate.
	if _, err := upload(e, "example.com", p.cert("example.com"), p.pk); err != nil {
		t.Fatal(err)
	}
	if _, err := TLSIssue.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com","email":"me@example.com","agree":true}`)); err != nil {
		t.Fatal(err)
	}
	list, _ := loadSites(e)
	if list[0].CertSource != "" || !list[0].TLS {
		t.Fatalf("site %+v", list[0])
	}
	// Caddy goes back to getting its own.
	ec, fsc, _ := certEnv("caddy")
	if err := addSite(t, ec, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := upload(ec, "example.com", p.cert("example.com"), p.pk); err != nil {
		t.Fatal(err)
	}
	if _, err := CertUseLetsEncrypt.Run(context.Background(), ec, json.RawMessage(`{"domain":"example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fsc.files[caddyfilePath]), "tls ") {
		t.Error("caddy still has the uploaded certificate")
	}
}

func TestAliasesMustBeCoveredByAnUploadedCertificate(t *testing.T) {
	p := newPKI(t)
	e, _, _ := certEnv("nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := upload(e, "example.com", p.cert("example.com", "*.example.com"), p.pk); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["shop.example.com"]}`); err != nil {
		t.Fatalf("a name under the wildcard: %v", err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["shop.example.org"]}`); err == nil || !strings.Contains(err.Error(), "does not cover shop.example.org") {
		t.Fatalf("a name outside the certificate: %v", err)
	}
	list, _ := loadSites(e)
	if !contains(list[0].CertNames, "*.example.com") || !contains(list[0].CertNames, "shop.example.com") {
		t.Errorf("cert names %v", list[0].CertNames)
	}
}

func TestWildcardCoverage(t *testing.T) {
	names := []string{"example.com", "*.example.com"}
	for h, want := range map[string]bool{"example.com": true, "www.example.com": true, "a.b.example.com": false, "example.org": false, "xexample.com": false} {
		if certCovers(names, h) != want {
			t.Errorf("%s: %v", h, !want)
		}
	}
	if certCovers([]string{"*.com"}, "example.com") {
		t.Error("a wildcard on a top-level domain")
	}
	// Rendering: a wildcard certificate from Let's Encrypt serves an alias under it.
	s := Site{Domain: "example.com", Kind: "static", TLS: true, Aliases: []string{"shop.example.com", "shop.example.org"}, CertNames: names}
	n := RenderNginxSite(s)
	if !strings.Contains(n, "server_name example.com shop.example.com;") || !strings.Contains(n, "server_name shop.example.org;\n\tlocation ^~ /.well-known") {
		t.Errorf("nginx\n%s", n)
	}
	a := RenderApacheSite(s)
	if !strings.Contains(a, "ServerName example.com\n\tServerAlias shop.example.com\n\tSSLEngine on") {
		t.Errorf("apache\n%s", a)
	}
}

func TestDNSCloudflareTokenAndCertbotArgs(t *testing.T) {
	e, fs, r := certEnv("nginx")
	r.dpkg = "certbot ii  2\n"
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["shop.example.com","example.org"],"redirects":["www.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	issue := func(body string) error {
		_, err := TLSIssue.Run(context.Background(), e, json.RawMessage(body))
		return err
	}
	dns := `{"domain":"example.com","email":"me@example.com","agree":true,"method":"dns-cloudflare"}`
	if err := issue(dns); err == nil || !strings.Contains(err.Error(), "Certbot DNS for Cloudflare") {
		t.Fatalf("without the plugin: %v", err)
	}
	r.dpkg = "certbot ii  2\npython3-certbot-dns-cloudflare ii  2\n"
	if err := issue(dns); err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("without a token: %v", err)
	}
	if err := issue(`{"domain":"example.com","email":"me@example.com","agree":true,"method":"dns-route53"}`); err == nil {
		t.Fatal("an unknown method was accepted")
	}
	token := "AbCdEfGhIjKlMnOpQrStUvWxYz_0123456789-xy"
	for _, bad := range []string{"short", token + "\ndns_cloudflare_email = x", token + " ", "../../etc/passwd/aaaaaaaaaaaaaaaaa", strings.Repeat("a", 81), token + "\x00", `{"a":1}`} {
		if _, err := DNSCloudflareSet.Run(context.Background(), e, json.RawMessage(mustJSON(map[string]string{"token": bad}))); err == nil {
			t.Errorf("token %q accepted", bad)
		} else if strings.Contains(err.Error(), bad) {
			t.Errorf("the error echoes the token")
		}
	}
	if _, ok := fs.files[cfCredPath]; ok {
		t.Fatal("a bad token was written")
	}
	res, err := DNSCloudflareSet.Run(context.Background(), e, json.RawMessage(mustJSON(map[string]string{"token": token})))
	if err != nil {
		t.Fatal(err)
	}
	if dump, _ := json.Marshal(res); strings.Contains(string(dump), token) {
		t.Fatal("the token was returned")
	}
	if fs.modes[cfCredPath] != 0o600 || string(fs.files[cfCredPath]) != "# Cloudflare API token for certbot, written by Josjis. Readable by root only.\ndns_cloudflare_api_token = "+token+"\n" {
		t.Fatalf("credentials file %o %q", fs.modes[cfCredPath], fs.files[cfCredPath])
	}
	if DNSCloudflareSet.Target(json.RawMessage(mustJSON(map[string]string{"token": token}))) != "cloudflare" {
		t.Error("the audit target is not fixed")
	}
	r.calls = nil
	fs.files["/etc/letsencrypt/live/example.com/fullchain.pem"] = []byte("issued")
	if err := issue(dns); err != nil {
		t.Fatal(err)
	}
	cb := ""
	for _, c := range r.calls {
		if strings.Contains(c, "certonly") {
			cb = c
		}
		if strings.Contains(c, token) {
			t.Fatalf("the token is on a command line: %s", c)
		}
	}
	for _, want := range []string{"/usr/bin/certbot certonly --dns-cloudflare --dns-cloudflare-credentials /var/lib/josjis-agent/cloudflare.ini --dns-cloudflare-propagation-seconds 30",
		"-d example.com -d *.example.com -d example.org --cert-name example.com", "--deploy-hook /usr/bin/systemctl reload nginx.service"} {
		if !strings.Contains(cb, want) {
			t.Errorf("certbot argv lacks %q\n%s", want, cb)
		}
	}
	if strings.Contains(cb, "--webroot") || strings.Contains(cb, "-d www.example.com") {
		t.Errorf("argv %s", cb)
	}
	list, _ := loadSites(e)
	if !contains(list[0].CertNames, "*.example.com") || !list[0].covered("shop.example.com") || !list[0].covered("www.example.com") {
		t.Errorf("cert names %v", list[0].CertNames)
	}
	// Dropping and adding names keeps the wildcard.
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["blog.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	list, _ = loadSites(e)
	if !list[0].covered("blog.example.com") {
		t.Errorf("a new name under the wildcard is not served: %v", list[0].CertNames)
	}
	// Clearing the token says which sites can no longer renew.
	res, err = DNSCloudflareClear.Run(context.Background(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[cfCredPath]; ok {
		t.Error("the token file stayed")
	}
	if dump, _ := json.Marshal(res); !strings.Contains(string(dump), `"wildcard_sites":["example.com"]`) {
		t.Errorf("clear result %s", dump)
	}
	for _, d := range []*Def{DNSCloudflareSet, DNSCloudflareClear} {
		if !d.Sensitive || d.MinRole != RoleAdmin {
			t.Errorf("%s must be admin with a fresh second factor", d.Name)
		}
	}
}

type mapStore map[string][]byte

func (m mapStore) ReadDir(dir string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for k := range m {
		if rest, ok := strings.CutPrefix(k, dir+"/"); ok {
			n := strings.SplitN(rest, "/", 2)[0]
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out, nil
}
func (m mapStore) ReadFile(p string) ([]byte, error) {
	b, ok := m[p]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func TestCertificateOverview(t *testing.T) {
	_, ca := caPair(t)
	k := ecKey(t)
	mk := func(days int, names ...string) string {
		return pemCerts(leaf(t, ca, k, names, testNow.AddDate(0, -2, 0), testNow.Add(time.Duration(days)*24*time.Hour+time.Hour)), ca.cert)
	}
	e, fs, _ := certEnv("nginx")
	fs.files[sitesPath] = []byte(`[{"domain":"a.example.com","kind":"static","tls":true},{"domain":"b.example.com","kind":"static","tls":true,"aliases":["x.example.com"]},
		{"domain":"c.example.com","kind":"static","tls":true},{"domain":"d.example.com","kind":"static"},{"domain":"e.example.com","kind":"static","tls":true,"cert_source":"custom"},
		{"domain":"f.example.com","kind":"static","tls":true}]`)
	fs.files["/etc/letsencrypt/live/a.example.com/fullchain.pem"] = []byte(mk(80, "a.example.com"))
	fs.files["/etc/letsencrypt/live/b.example.com/fullchain.pem"] = []byte(mk(10, "b.example.com"))
	fs.files["/etc/letsencrypt/live/c.example.com/fullchain.pem"] = []byte(pemCerts(leaf(t, ca, k, []string{"c.example.com"}, testNow.AddDate(0, -3, 0), testNow.AddDate(0, 0, -2))))
	fs.files["/etc/josjis-certs/e.example.com/fullchain.pem"] = []byte(mk(300, "e.example.com", "*.e.example.com"))
	fs.files["/etc/josjis-certs/e.example.com/privkey.pem"] = []byte("SECRET-KEY-MATERIAL")
	fs.files["/etc/letsencrypt/live/f.example.com/fullchain.pem"] = []byte("garbage")
	res, err := CertList.Run(context.Background(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	dump, _ := json.Marshal(res)
	if strings.Contains(string(dump), "SECRET") || strings.Contains(string(dump), "PRIVATE") {
		t.Fatal("the overview leaks a key")
	}
	list := res.(map[string]any)["certificates"].([]CertEntry)
	want := map[string]string{"a.example.com": "ok", "b.example.com": "expiring", "c.example.com": "expired", "d.example.com": "none", "e.example.com": "ok", "f.example.com": "unreadable"}
	for _, c := range list {
		if c.Status != want[c.Domain] {
			t.Errorf("%s: %s, want %s", c.Domain, c.Status, want[c.Domain])
		}
	}
	if list[0].DaysLeft != 80 || list[0].Issuer != "Test CA Org (Test Intermediate)" || list[0].Source != "letsencrypt" || list[0].KeyType != "ECDSA P-256" || list[0].Chain != 2 {
		t.Errorf("a: %+v", list[0])
	}
	if list[1].DaysLeft != 10 || len(list[1].Uncovered) != 1 || list[1].Uncovered[0] != "x.example.com" {
		t.Errorf("b: %+v", list[1])
	}
	if list[2].DaysLeft >= 0 {
		t.Errorf("c: %+v", list[2])
	}
	if list[4].Source != "custom" || !list[4].Wildcard {
		t.Errorf("e: %+v", list[4])
	}
	// Caddy: what Caddy keeps on disk, or "managed".
	ec, fsc, _ := certEnv("caddy")
	fsc.files[sitesPath] = []byte(`[{"domain":"a.example.com","kind":"static"},{"domain":"b.example.com","kind":"static"}]`)
	old := caddyStore
	defer func() { caddyStore = old }()
	caddyStore = mapStore{
		caddyCertStore + "/acme-v02.api.letsencrypt.org-directory/a.example.com/a.example.com.crt": []byte(mk(50, "a.example.com")),
		caddyCertStore + "/acme-v02.api.letsencrypt.org-directory/a.example.com/a.example.com.key": []byte("SECRET"),
		caddyCertStore + "/acme.zerossl.com-v2-dvca-directory/a.example.com/a.example.com.crt":     []byte(mk(70, "a.example.com")),
	}
	res, err = CertList.Run(context.Background(), ec, nil)
	if err != nil {
		t.Fatal(err)
	}
	list = res.(map[string]any)["certificates"].([]CertEntry)
	if list[0].Source != "caddy" || list[0].Status != "ok" || list[0].DaysLeft != 70 || list[1].Status != "managed" {
		t.Errorf("caddy: %+v", list)
	}
}

// The parsers never panic and never accept text that is not PEM.
func FuzzCertParsers(f *testing.F) {
	f.Add([]byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"))
	f.Add([]byte("-----BEGIN EC PARAMETERS-----\nBggqhkjOPQMBBw==\n-----END EC PARAMETERS-----\n"))
	f.Add([]byte("junk"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if c, err := parseCertChain(b); err == nil && (len(c) == 0 || len(c) > maxChain) {
			t.Fatal("accepted a chain of the wrong length")
		}
		_, _ = parsePrivateKey(b)
	})
}

func TestRemovingASiteDeletesItsUploadedKey(t *testing.T) {
	p := newPKI(t)
	e, fs, _ := certEnv("nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := upload(e, "example.com", p.cert("example.com"), p.pk); err != nil {
		t.Fatal(err)
	}
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`)); err != nil {
		t.Fatal(err)
	}
	for f := range fs.files {
		if strings.HasPrefix(f, customCertDir) {
			t.Errorf("%s was kept", f)
		}
	}
}

func TestCaddyStoreRefusesLinksPipesAndOtherFolders(t *testing.T) {
	s := osCertStore{}
	for _, p := range []string{"/etc/shadow", caddyCertStore + "/../../../../etc/shadow", "/var/lib/caddy/x"} {
		if _, err := s.ReadFile(p); err == nil {
			t.Errorf("%s was read", p)
		}
	}
	if _, err := s.ReadDir("/etc"); err == nil {
		t.Error("listed /etc")
	}
}
