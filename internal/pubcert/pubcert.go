// Package pubcert gets and judges the TLS certificate of the panel's public mode. It speaks ACME
// itself (golang.org/x/crypto/acme), so it needs no certbot: Let's Encrypt issues certificates
// for IP addresses (short-lived profile, about 6 days) as well as for names. It also makes the
// self-signed fallback and decides when a certificate must be renewed.
package pubcert

import (
	"context"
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
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
)

// LetsEncryptDirectory is the production ACME directory.
const LetsEncryptDirectory = "https://acme-v02.api.letsencrypt.org/directory"

// ShortLivedProfile is the Let's Encrypt profile that issues certificates for IP addresses.
const ShortLivedProfile = "shortlived"

// Renewal thresholds: a short-lived IP certificate lives about 6 days, so it is renewed when less
// than 2 days remain; a certificate for a name when less than 30 days remain.
const (
	IPRenewBefore   = 48 * time.Hour
	NameRenewBefore = 30 * 24 * time.Hour
)

// API is the part of *acme.Client this package uses, so the flow can be tested without a CA.
type API interface {
	Register(ctx context.Context, acct *acme.Account, prompt func(tosURL string) bool) (*acme.Account, error)
	AuthorizeOrder(ctx context.Context, id []acme.AuthzID, opt ...acme.OrderOption) (*acme.Order, error)
	GetAuthorization(ctx context.Context, url string) (*acme.Authorization, error)
	Accept(ctx context.Context, chal *acme.Challenge) (*acme.Challenge, error)
	WaitAuthorization(ctx context.Context, url string) (*acme.Authorization, error)
	WaitOrder(ctx context.Context, url string) (*acme.Order, error)
	CreateOrderCert(ctx context.Context, url string, csr []byte, bundle bool) ([][]byte, string, error)
	HTTP01ChallengeResponse(token string) (string, error)
	HTTP01ChallengePath(token string) string
}

// ChallengeServer answers the http-01 challenge: it serves body at path and nothing else until
// the returned function is called.
type ChallengeServer interface {
	Present(path, body string) (stop func(), err error)
}

// Request is one certificate to get.
type Request struct {
	Identifier string // an IP address or a DNS name
	Email      string // optional contact
}

// IsIP reports whether the identifier is an IP address.
func (r Request) IsIP() bool { _, err := netip.ParseAddr(r.Identifier); return err == nil }

// Result is a certificate chain and its key, as PEM.
type Result struct {
	ChainPEM, KeyPEM []byte
	NotAfter         time.Time
}

// Issue gets a certificate for the identifier from the CA behind api, proving control with http-01
// through cs. For an IP address it asks for the short-lived profile; for a name the CA's default.
func Issue(ctx context.Context, api API, cs ChallengeServer, req Request) (*Result, error) {
	var contact []string
	if req.Email != "" {
		contact = []string{"mailto:" + req.Email}
	}
	if _, err := api.Register(ctx, &acme.Account{Contact: contact}, func(string) bool { return true }); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, fmt.Errorf("registering the account with the certificate authority: %w", err)
	}
	var ids []acme.AuthzID
	var opts []acme.OrderOption
	if req.IsIP() {
		ids = acme.IPIDs(req.Identifier)
		opts = append(opts, acme.WithOrderIssuanceProfile(ShortLivedProfile))
	} else {
		ids = acme.DomainIDs(req.Identifier)
	}
	order, err := api.AuthorizeOrder(ctx, ids, opts...)
	if err != nil {
		return nil, fmt.Errorf("ordering the certificate: %w", err)
	}
	for _, u := range order.AuthzURLs {
		if err := authorize(ctx, api, cs, u); err != nil {
			return nil, err
		}
	}
	if order, err = api.WaitOrder(ctx, order.URI); err != nil {
		return nil, fmt.Errorf("waiting for the order: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tpl := &x509.CertificateRequest{}
	if ip, err := netip.ParseAddr(req.Identifier); err == nil {
		tpl.IPAddresses = []net.IP{ip.AsSlice()}
	} else {
		tpl.DNSNames = []string{req.Identifier}
		tpl.Subject = pkix.Name{CommonName: req.Identifier}
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, tpl, key)
	if err != nil {
		return nil, err
	}
	der, _, err := api.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return nil, fmt.Errorf("getting the certificate: %w", err)
	}
	if len(der) == 0 {
		return nil, errors.New("the certificate authority sent no certificate")
	}
	var chain []byte
	for _, d := range der {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d})...)
	}
	leaf, err := x509.ParseCertificate(der[0])
	if err != nil {
		return nil, err
	}
	if err := leaf.VerifyHostname(req.Identifier); err != nil {
		return nil, fmt.Errorf("the certificate received does not cover %s: %w", req.Identifier, err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &Result{ChainPEM: chain, KeyPEM: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), NotAfter: leaf.NotAfter}, nil
}

func authorize(ctx context.Context, api API, cs ChallengeServer, url string) error {
	az, err := api.GetAuthorization(ctx, url)
	if err != nil {
		return fmt.Errorf("reading the authorization: %w", err)
	}
	if az.Status == acme.StatusValid {
		return nil
	}
	var chal *acme.Challenge
	for _, c := range az.Challenges {
		if c.Type == "http-01" {
			chal = c
		}
	}
	if chal == nil {
		return errors.New("the certificate authority offers no http-01 challenge for this address")
	}
	body, err := api.HTTP01ChallengeResponse(chal.Token)
	if err != nil {
		return err
	}
	stop, err := cs.Present(api.HTTP01ChallengePath(chal.Token), body)
	if err != nil {
		return err
	}
	defer stop()
	if _, err := api.Accept(ctx, chal); err != nil {
		return fmt.Errorf("telling the certificate authority to check: %w", err)
	}
	if _, err := api.WaitAuthorization(ctx, az.URI); err != nil {
		return fmt.Errorf("the certificate authority could not verify the address over port 80 (is port 80 open to the internet, also in the cloud firewall?): %w", err)
	}
	return nil
}

// HTTPChallenge is the temporary listener: it answers only GET of the one challenge path and is
// closed when the challenge is done.
type HTTPChallenge struct {
	Addr  string // ":80" when empty
	mu    sync.Mutex
	bound string
}

// Bound is the address the listener had, for tests.
func (h *HTTPChallenge) Bound() string { h.mu.Lock(); defer h.mu.Unlock(); return h.bound }

// Present starts listening and serving. It fails at once if the port cannot be used.
func (h *HTTPChallenge) Present(path, body string) (func(), error) {
	addr := h.Addr
	if addr == "" {
		addr = ":80"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("cannot listen on %s: %w", addr, err)
	}
	h.mu.Lock()
	h.bound = ln.Addr().String()
	h.mu.Unlock()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != path {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
		}),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 5 * time.Second,
		MaxHeaderBytes: 8 << 10,
	}
	go func() { _ = srv.Serve(ln) }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}, nil
}

// LoadOrCreateAccountKey reads the ACME account key at path, or makes one (mode 0600).
func LoadOrCreateAccountKey(path string) (*ecdsa.PrivateKey, error) {
	if b, err := os.ReadFile(path); err == nil {
		blk, _ := pem.Decode(b)
		if blk == nil {
			return nil, fmt.Errorf("%s is not a PEM key", path)
		}
		return x509.ParseECPrivateKey(blk.Bytes)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".acme-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, err
	}
	if _, err := tmp.Write(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	return key, os.Rename(tmp.Name(), path)
}

// NewClient is the real ACME client, registered under the account key at keyPath.
func NewClient(keyPath, directory string) (*acme.Client, error) {
	key, err := LoadOrCreateAccountKey(keyPath)
	if err != nil {
		return nil, err
	}
	return &acme.Client{Key: key, DirectoryURL: directory, UserAgent: "josjis"}, nil
}

// Info describes a certificate.
type Info struct {
	NotBefore, NotAfter time.Time
	IPs                 []netip.Addr
	DNS                 []string
	SelfSigned          bool
	Fingerprint         string // SHA-256 of the first certificate, hex with colons
}

// IsIP reports whether the certificate is for an IP address.
func (i Info) IsIP() bool { return len(i.IPs) > 0 }

// Parse reads the first certificate of a PEM file.
func Parse(pemBytes []byte) (Info, error) {
	for {
		var blk *pem.Block
		blk, pemBytes = pem.Decode(pemBytes)
		if blk == nil {
			return Info{}, errors.New("no certificate found")
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return Info{}, err
		}
		in := Info{NotBefore: c.NotBefore, NotAfter: c.NotAfter, DNS: c.DNSNames, SelfSigned: c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) == nil, Fingerprint: Fingerprint(blk.Bytes)}
		for _, ip := range c.IPAddresses {
			if a, ok := netip.AddrFromSlice(ip); ok {
				in.IPs = append(in.IPs, a.Unmap())
			}
		}
		return in, nil
	}
}

// Fingerprint is the SHA-256 of a DER certificate as AB:CD:... (what browsers show).
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, 32)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// NeedsRenewal says whether the certificate should be replaced now: a certificate for an IP
// address with less than 2 days left, any other with less than 30. An expired one always does.
func NeedsRenewal(in Info, now time.Time) bool {
	left := in.NotAfter.Sub(now)
	if in.IsIP() && !in.SelfSigned {
		return left < IPRenewBefore
	}
	return left < NameRenewBefore
}

// SelfSigned makes a self-signed certificate (valid one year) for an IP address or a name, and
// returns it with its key as PEM and its SHA-256 fingerprint.
func SelfSigned(identifier string, now time.Time) (certPEM, keyPEM []byte, fingerprint string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 100))
	if err != nil {
		return nil, nil, "", err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: identifier, Organization: []string{"JosJis self-signed"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip, perr := netip.ParseAddr(identifier); perr == nil {
		tpl.IPAddresses = []net.IP{ip.AsSlice()}
	} else {
		tpl.DNSNames = []string{identifier}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, "", err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, "", err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), Fingerprint(der), nil
}

// CheckPair verifies that the key belongs to the certificate and that the certificate covers the
// identifier; it returns the leaf's end of validity.
func CheckPair(chainPEM, keyPEM []byte, identifier string) (time.Time, error) {
	pair, err := tls.X509KeyPair(chainPEM, keyPEM)
	if err != nil {
		return time.Time{}, fmt.Errorf("the certificate and key do not belong together: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return time.Time{}, err
	}
	if err := leaf.VerifyHostname(identifier); err != nil {
		return time.Time{}, fmt.Errorf("the certificate does not cover %s: %w", identifier, err)
	}
	return leaf.NotAfter, nil
}
