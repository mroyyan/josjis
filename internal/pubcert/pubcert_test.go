package pubcert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

// fakeCA is an ACME server in memory: it signs the CSR it is given.
type fakeCA struct {
	t          *testing.T
	ca         *x509.Certificate
	caKey      *ecdsa.PrivateKey
	ids        []acme.AuthzID
	nOpts      int
	registered *acme.Account
	regErr     error
	failVerify error
	preValid   bool
	noHTTP01   bool
	served     string // what the challenge listener answered during Accept
	notFound   int    // status of a request for another path
	cs         *HTTPChallenge
	wrongNames bool
}

func newFakeCA(t *testing.T) *fakeCA {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	ca, _ := x509.ParseCertificate(der)
	return &fakeCA{t: t, ca: ca, caKey: k}
}

func (f *fakeCA) Register(ctx context.Context, a *acme.Account, p func(string) bool) (*acme.Account, error) {
	f.registered = a
	if !p("tos") {
		f.t.Error("terms not accepted")
	}
	return a, f.regErr
}
func (f *fakeCA) AuthorizeOrder(ctx context.Context, id []acme.AuthzID, opt ...acme.OrderOption) (*acme.Order, error) {
	f.ids, f.nOpts = id, len(opt)
	return &acme.Order{URI: "order1", AuthzURLs: []string{"authz1"}, FinalizeURL: "fin1"}, nil
}
func (f *fakeCA) GetAuthorization(ctx context.Context, url string) (*acme.Authorization, error) {
	az := &acme.Authorization{URI: url, Status: acme.StatusPending, Challenges: []*acme.Challenge{{Type: "dns-01", Token: "x"}}}
	if !f.noHTTP01 {
		az.Challenges = append(az.Challenges, &acme.Challenge{Type: "http-01", Token: "tok123"})
	}
	if f.preValid {
		az.Status = acme.StatusValid
	}
	return az, nil
}
func (f *fakeCA) Accept(ctx context.Context, c *acme.Challenge) (*acme.Challenge, error) {
	base := "http://" + f.cs.Bound()
	r, err := http.Get(base + "/.well-known/acme-challenge/" + c.Token)
	if err != nil {
		f.t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	f.served = string(b)
	r2, err := http.Get(base + "/anything-else")
	if err == nil {
		f.notFound = r2.StatusCode
		r2.Body.Close()
	}
	return c, nil
}
func (f *fakeCA) WaitAuthorization(ctx context.Context, url string) (*acme.Authorization, error) {
	return nil, f.failVerify
}
func (f *fakeCA) WaitOrder(ctx context.Context, url string) (*acme.Order, error) {
	return &acme.Order{URI: url, FinalizeURL: "fin1"}, nil
}
func (f *fakeCA) CreateOrderCert(ctx context.Context, url string, csr []byte, bundle bool) ([][]byte, string, error) {
	req, err := x509.ParseCertificateRequest(csr)
	if err != nil || req.CheckSignature() != nil {
		f.t.Fatalf("bad CSR: %v", err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: req.Subject, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(160 * time.Hour), DNSNames: req.DNSNames, IPAddresses: req.IPAddresses, KeyUsage: x509.KeyUsageDigitalSignature}
	if f.wrongNames {
		tpl.DNSNames, tpl.IPAddresses = []string{"other.example.com"}, nil
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, f.ca, req.PublicKey, f.caKey)
	if err != nil {
		f.t.Fatal(err)
	}
	return [][]byte{der, f.ca.Raw}, "", nil
}
func (f *fakeCA) HTTP01ChallengeResponse(token string) (string, error) { return token + ".thumb", nil }
func (f *fakeCA) HTTP01ChallengePath(token string) string {
	return "/.well-known/acme-challenge/" + token
}

func TestIssueForAnIPAddressUsesTheShortLivedProfileAndServesOnlyTheChallenge(t *testing.T) {
	ca := newFakeCA(t)
	ca.cs = &HTTPChallenge{Addr: "127.0.0.1:0"}
	res, err := Issue(context.Background(), ca, ca.cs, Request{Identifier: "15.232.145.55", Email: "o@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ca.ids) != 1 || ca.ids[0] != (acme.AuthzID{Type: "ip", Value: "15.232.145.55"}) {
		t.Fatalf("ids %v", ca.ids)
	}
	if ca.nOpts != 1 {
		t.Fatalf("the short-lived profile option was not given (%d options)", ca.nOpts)
	}
	if ca.served != "tok123.thumb" || ca.notFound != 404 {
		t.Fatalf("listener answered %q, other path %d", ca.served, ca.notFound)
	}
	if len(ca.registered.Contact) != 1 || ca.registered.Contact[0] != "mailto:o@example.com" {
		t.Fatalf("contact %v", ca.registered.Contact)
	}
	if _, err := CheckPair(res.ChainPEM, res.KeyPEM, "15.232.145.55"); err != nil {
		t.Fatal(err)
	}
	in, _ := Parse(res.ChainPEM)
	if !in.IsIP() || in.SelfSigned || res.NotAfter.IsZero() {
		t.Fatalf("%+v", in)
	}
	// The listener is closed again after the challenge.
	if _, err := http.Get("http://" + ca.cs.Bound() + "/"); err == nil {
		t.Error("the challenge listener is still open")
	}
}

func TestIssueForANameUsesTheDefaultProfileAndNoContactWithoutEmail(t *testing.T) {
	ca := newFakeCA(t)
	ca.cs = &HTTPChallenge{Addr: "127.0.0.1:0"}
	ca.regErr = acme.ErrAccountAlreadyExists
	res, err := Issue(context.Background(), ca, ca.cs, Request{Identifier: "panel.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if ca.ids[0].Type != "dns" || ca.nOpts != 0 || len(ca.registered.Contact) != 0 {
		t.Fatalf("%v %d %v", ca.ids, ca.nOpts, ca.registered)
	}
	if _, err := CheckPair(res.ChainPEM, res.KeyPEM, "panel.example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestIssueFailuresAreExplained(t *testing.T) {
	ca := newFakeCA(t)
	ca.cs = &HTTPChallenge{Addr: "127.0.0.1:0"}
	ca.failVerify = errors.New("connection refused")
	_, err := Issue(context.Background(), ca, ca.cs, Request{Identifier: "15.232.145.55"})
	if err == nil || !strings.Contains(err.Error(), "port 80") || !strings.Contains(err.Error(), "cloud firewall") {
		t.Fatalf("err %v", err)
	}
	ca = newFakeCA(t)
	ca.cs = &HTTPChallenge{Addr: "127.0.0.1:0"}
	ca.noHTTP01 = true
	if _, err := Issue(context.Background(), ca, ca.cs, Request{Identifier: "15.232.145.55"}); err == nil || !strings.Contains(err.Error(), "http-01") {
		t.Fatalf("err %v", err)
	}
	ca = newFakeCA(t)
	ca.cs = &HTTPChallenge{Addr: "127.0.0.1:0"}
	ca.wrongNames = true
	if _, err := Issue(context.Background(), ca, ca.cs, Request{Identifier: "15.232.145.55"}); err == nil || !strings.Contains(err.Error(), "does not cover") {
		t.Fatalf("err %v", err)
	}
	// An authorization that is still valid needs no listener at all.
	ca = newFakeCA(t)
	ca.preValid = true
	if _, err := Issue(context.Background(), ca, failingServer{}, Request{Identifier: "15.232.145.55"}); err != nil {
		t.Fatal(err)
	}
}

type failingServer struct{}

func (failingServer) Present(string, string) (func(), error) {
	return nil, errors.New("must not listen")
}

func TestListenerRefusesWhenThePortIsTaken(t *testing.T) {
	a := &HTTPChallenge{Addr: "127.0.0.1:0"}
	stop, err := a.Present("/x", "y")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	b := &HTTPChallenge{Addr: a.Bound()}
	if _, err := b.Present("/x", "y"); err == nil {
		t.Fatal("two listeners on one port")
	}
}

func TestAccountKeyIsCreatedOnceWithMode0600(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tls", "acme-account.key")
	k1, err := LoadOrCreateAccountKey(p)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	k2, err := LoadOrCreateAccountKey(p)
	if err != nil || !k1.Equal(k2) {
		t.Fatalf("the key changed: %v", err)
	}
	_ = os.WriteFile(p, []byte("junk"), 0o600)
	if _, err := LoadOrCreateAccountKey(p); err == nil {
		t.Fatal("a junk file was accepted")
	}
}

func TestNeedsRenewal(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	ip := Info{IPs: parse("15.232.145.55")}
	dns := Info{DNS: []string{"p.example.com"}}
	self := Info{IPs: parse("15.232.145.55"), SelfSigned: true}
	for _, c := range []struct {
		name string
		in   Info
		left time.Duration
		want bool
	}{
		{"ip 3 days", ip, 72 * time.Hour, false},
		{"ip 47 hours", ip, 47 * time.Hour, true},
		{"ip 49 hours", ip, 49 * time.Hour, false},
		{"ip expired", ip, -time.Hour, true},
		{"name 31 days", dns, 31 * 24 * time.Hour, false},
		{"name 29 days", dns, 29 * 24 * time.Hour, true},
		{"self-signed ip follows the 30 day rule", self, 10 * 24 * time.Hour, true},
		{"self-signed ip, long left", self, 200 * 24 * time.Hour, false},
	} {
		c.in.NotAfter = now.Add(c.left)
		if got := NeedsRenewal(c.in, now); got != c.want {
			t.Errorf("%s: %v want %v", c.name, got, c.want)
		}
	}
}

func TestSelfSignedForAnIPHasTheAddressAndAMatchingFingerprint(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	c, k, fp, err := SelfSigned("15.232.145.55", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckPair(c, k, "15.232.145.55"); err != nil {
		t.Fatal(err)
	}
	in, _ := Parse(c)
	if !in.SelfSigned || in.Fingerprint != fp || len(fp) != 95 || !in.IsIP() {
		t.Fatalf("%+v %s", in, fp)
	}
	blk, _ := pem.Decode(c)
	if Fingerprint(blk.Bytes) != fp {
		t.Fatal("fingerprint differs")
	}
	if _, _, _, err := SelfSigned("panel.example.com", now); err != nil {
		t.Fatal(err)
	}
	// A CA-signed certificate is not reported as self-signed.
	ca := newFakeCA(t)
	ca.cs = &HTTPChallenge{Addr: "127.0.0.1:0"}
	res, _ := Issue(context.Background(), ca, ca.cs, Request{Identifier: "15.232.145.55"})
	if in, _ := Parse(res.ChainPEM); in.SelfSigned {
		t.Error("an issued certificate looks self-signed")
	}
}

func TestCheckPairRefusesAMismatch(t *testing.T) {
	now := time.Now()
	c1, _, _, _ := SelfSigned("15.232.145.55", now)
	_, k2, _, _ := SelfSigned("15.232.145.55", now)
	if _, err := CheckPair(c1, k2, "15.232.145.55"); err == nil {
		t.Error("a key of another certificate was accepted")
	}
	c, k, _, _ := SelfSigned("15.232.145.55", now)
	if _, err := CheckPair(c, k, "18.1.1.1"); err == nil {
		t.Error("a certificate for another address was accepted")
	}
}

func parse(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, v := range s {
		out = append(out, netip.MustParseAddr(v))
	}
	return out
}
