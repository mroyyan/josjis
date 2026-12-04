package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"josjis/internal/pubcert"
)

var testNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// makePair returns a certificate for the names (addresses or DNS names) and its key, as PEM.
func makePair(t *testing.T, notAfter time.Time, names ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: testNow.Add(-time.Hour), NotAfter: notAfter,
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tpl.IPAddresses = append(tpl.IPAddresses, ip)
		} else {
			tpl.DNSNames = append(tpl.DNSNames, n)
		}
	}
	// signed by a throwaway CA, so it does not look self-signed
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: testNow.Add(-time.Hour), NotAfter: testNow.Add(10000 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &k.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
}

// fakeHost is a fake server for the public mode: files under a temporary root, commands recorded.
type fakeHost struct {
	t        *testing.T
	root     string
	calls    []string
	out      *bytes.Buffer
	dns      map[string][]string
	local    []string
	meta     string // what the cloud metadata service says; "" means none
	pubIP    string // what the echo service says; "" means the lookup fails
	pubCalls int
	port80   error
	ssOut    string
	active   bool
	admins   int
	fwState  string
	fwOn     bool
	fwOpen   map[int]bool
	fwCalls  []string
	issued   []pubcert.Request
	issueErr error
	validFor time.Duration // 0: 160 h for an address, 90 days for a name
	answers  []string      // what the person types, in order
	asked    []string
	sleeps   []time.Duration
	now      time.Time

	// The web server paths (publicweb_test.go).
	runFail  map[string]error                                // a command that starts with the key fails
	outFn    func(name string, args []string) (string, bool) // answers commands other than ss
	probeErr error
	probeOff bool // no Probe at all
	// probeFailFirst: the first N probes fail, like a web server whose old workers still answer after a reload.
	probeFailFirst int
	duringIssue    func(cs pubcert.ChallengeServer)
	// reuseAuthz: the CA still trusts an earlier validation, so the challenge is never presented.
	reuseAuthz bool
	standalone int      // how often the standalone listener (port 80) was used
	presented  []string // path|body of every challenge presented
}

// fakeStandalone stands for the listener on port 80: it binds nothing.
type fakeStandalone struct{ h *fakeHost }

func (f fakeStandalone) Present(path, body string) (func(), error) {
	f.h.standalone++
	f.h.calls = append(f.h.calls, "standalone-listener on :80")
	return func() { f.h.calls = append(f.h.calls, "standalone-listener closed") }, nil
}

func newFakeHost(t *testing.T) (*fakeHost, publicEnv) {
	h := &fakeHost{t: t, root: t.TempDir(), out: &bytes.Buffer{}, dns: map[string][]string{}, admins: 1, fwState: "off", fwOpen: map[int]bool{}, now: testNow}
	// An install as setup leaves it: the port in the environment file.
	h.write(panelEnv, "JOSJIS_LISTEN=127.0.0.1:23456\n")
	e := publicEnv{
		Root: h.root, IsUID: 0, Out: h.out, Now: func() time.Time { return h.now },
		Sleep: func(d time.Duration) { h.sleeps = append(h.sleeps, d) },
		Run: func(name string, args ...string) error {
			call := name + " " + strings.Join(args, " ")
			h.calls = append(h.calls, call)
			for pre, err := range h.runFail {
				if strings.HasPrefix(call, pre) {
					return err
				}
			}
			switch {
			case name == "systemctl" && len(args) > 0 && args[0] == "is-active":
				if h.active {
					return nil
				}
				return errors.New("inactive")
			case name == "systemctl" && len(args) > 0 && args[0] == "is-enabled":
				return nil
			}
			return nil
		},
		Output: func(name string, args ...string) (string, error) {
			h.calls = append(h.calls, name+" "+strings.Join(args, " "))
			if name == "ss" {
				return h.ssOut, nil
			}
			if h.outFn != nil {
				if out, ok := h.outFn(name, args); ok {
					return out, nil
				}
			}
			return "", nil
		},
		LookupIP: func(host string) ([]netip.Addr, error) {
			l, ok := h.dns[host]
			if !ok {
				return nil, errors.New("no such host")
			}
			return parseAddrs(l), nil
		},
		LocalAddrs: func() []netip.Addr { return parseAddrs(h.local) },
		Metadata: func() (netip.Addr, error) {
			if h.meta == "" {
				return netip.Addr{}, errors.New("no metadata")
			}
			return netip.MustParseAddr(h.meta), nil
		},
		PublicIP: func() (netip.Addr, error) {
			h.pubCalls++
			if h.pubIP == "" {
				return netip.Addr{}, errors.New("offline")
			}
			return netip.MustParseAddr(h.pubIP), nil
		},
		Ask: func(q string) (string, error) {
			h.asked = append(h.asked, q)
			if len(h.answers) == 0 {
				return "", errors.New("no more answers")
			}
			a := h.answers[0]
			h.answers = h.answers[1:]
			return a, nil
		},
		Port80Free: func() error { return h.port80 },
		Standalone: func() pubcert.ChallengeServer { return fakeStandalone{h} },
		Issue: func(ctx context.Context, req pubcert.Request, cs pubcert.ChallengeServer) (*pubcert.Result, error) {
			h.issued = append(h.issued, req)
			if cs != nil && !h.reuseAuthz {
				const path, body = "/.well-known/acme-challenge/tok123", "tok123.thumb"
				h.presented = append(h.presented, path+"|"+body)
				stop, err := cs.Present(path, body)
				if err != nil {
					return nil, err
				}
				if h.duringIssue != nil {
					h.duringIssue(cs)
				}
				stop()
			}
			if h.issueErr != nil {
				return nil, h.issueErr
			}
			v := h.validFor
			if v == 0 {
				v = 90 * 24 * time.Hour
				if req.IsIP() {
					v = 160 * time.Hour
				}
			}
			c, k := makePair(t, h.now.Add(v), req.Identifier)
			return &pubcert.Result{ChainPEM: c, KeyPEM: k, NotAfter: h.now.Add(v)}, nil
		},
		Probe: func(host, path string) (string, error) {
			h.calls = append(h.calls, "probe "+host+path)
			if h.probeFailFirst > 0 {
				h.probeFailFirst--
				return "", errors.New("it answered 404 Not Found")
			}
			if h.probeErr != nil {
				return "", h.probeErr
			}
			return h.fakeWebServerAnswer(host, path)
		},
		Firewall: func(port int, add bool) (string, error) {
			h.fwCalls = append(h.fwCalls, map[bool]string{true: "add ", false: "remove "}[add]+strconv.Itoa(port))
			return h.fwState, nil
		},
		FirewallInfo: func() (bool, map[int]bool) { return h.fwOn, h.fwOpen },
		Admins:       func() (int, error) { return h.admins, nil },
	}
	return h, e
}

func parseAddrs(l []string) []netip.Addr {
	var out []netip.Addr
	for _, s := range l {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func (h *fakeHost) write(p, s string) {
	h.t.Helper()
	full := filepath.Join(h.root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) read(p string) string {
	b, err := os.ReadFile(filepath.Join(h.root, p))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func (h *fakeHost) called(prefix string) []string {
	var out []string
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (h *fakeHost) state() publicState {
	var s publicState
	_ = json.Unmarshal([]byte(h.read(statePath)), &s)
	return s
}

const (
	serverIP     = "15.232.145.55"
	panelDomain  = "panel.example.com"
	untouchedEnv = "JOSJIS_LISTEN=127.0.0.1:23456\n"
)

// ipHost is a server whose public address is on its interface and given with --ip.
func ipHost(t *testing.T) (*fakeHost, publicEnv, publicOpts) {
	h, e := newFakeHost(t)
	h.local = []string{"127.0.0.1", serverIP}
	h.dns[panelDomain] = []string{serverIP}
	return h, e, publicOpts{IPs: parseAddrs([]string{serverIP}), RequireAdmin: true}
}

func domainOpts() publicOpts { return publicOpts{Domain: panelDomain, RequireAdmin: true} }

const wantIPEnv = "JOSJIS_LISTEN=0.0.0.0:23456\n" +
	"JOSJIS_EXTRA=--allow-public --tls-cert /etc/josjis/tls/fullchain.pem --tls-key /etc/josjis/tls/privkey.pem --public-origin https://15.232.145.55:23456 --allow-host 15.232.145.55:23456\n"

const wantDomainEnv = "JOSJIS_LISTEN=0.0.0.0:23456\n" +
	"JOSJIS_EXTRA=--allow-public --tls-cert /etc/josjis/tls/fullchain.pem --tls-key /etc/josjis/tls/privkey.pem --public-origin https://panel.example.com:23456 --allow-host panel.example.com:23456\n"

func TestEnableAtTheIPAddressWritesExactlyWhatTheSpecSays(t *testing.T) {
	h, e, o := ipHost(t)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if got := h.read(panelEnv); got != wantIPEnv {
		t.Fatalf("env file:\n%q\nwant\n%q", got, wantIPEnv)
	}
	if len(h.issued) != 1 || h.issued[0].Identifier != serverIP || !h.issued[0].IsIP() {
		t.Fatalf("issued: %+v", h.issued)
	}
	if !strings.Contains(h.read(tlsCertPath), "BEGIN CERTIFICATE") || !strings.Contains(h.read(tlsKeyPath), "PRIVATE KEY") {
		t.Fatal("certificate and key were not installed")
	}
	st, err := os.Stat(filepath.Join(h.root, tlsKeyPath))
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("key mode: %v %v", st, err)
	}
	joined := strings.Join(h.calls, "\n")
	for _, want := range []string{"install -d -m 0750 -o root -g josjis /etc/josjis/tls", "chown root:josjis /etc/josjis/tls/privkey.pem", "chown root:josjis /etc/josjis/tls/fullchain.pem", "systemctl enable --now josjis-cert-renew.timer"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "certbot") {
		t.Error("certbot must not be used")
	}
	if s := h.state(); s.Mode != "ip" || s.Name != serverIP || s.IP != serverIP || s.Cert != "letsencrypt" {
		t.Errorf("state %+v", s)
	}
	if len(h.fwCalls) != 1 || h.fwCalls[0] != "add 23456" {
		t.Errorf("firewall calls: %v (only the panel port may be opened)", h.fwCalls)
	}
	out := h.out.String()
	for _, want := range []string{"THE PANEL IS NOW PUBLIC:  https://15.232.145.55:23456", "about 6 days", "cloud provider's firewall", "tcp 80", "Two-factor", "passkey", "sudo josjis public disable"} {
		if !strings.Contains(out, want) {
			t.Errorf("banner lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "No email was given") {
		t.Error("the missing email is not said")
	}
}

func TestEnableRefusesPrivateAndReservedAddresses(t *testing.T) {
	for _, bad := range []string{"10.0.0.5", "127.0.0.1", "192.168.1.9", "172.16.4.4", "100.101.102.103", "203.0.113.9", "169.254.1.1", "0.0.0.0", "224.0.0.1", "fe80::1", "fd00::1"} {
		h, e, o := ipHost(t)
		o.IPs = parseAddrs([]string{bad})
		err := enablePublic(e, o)
		if err == nil || !strings.Contains(err.Error(), "private or reserved") {
			t.Errorf("%s: err %v", bad, err)
		}
		if len(h.issued) != 0 || h.read(panelEnv) != untouchedEnv {
			t.Errorf("%s: something changed", bad)
		}
	}
	h, e, o := ipHost(t)
	o.IPs = parseAddrs([]string{serverIP, "18.1.1.1"})
	if err := enablePublic(e, o); err == nil || !strings.Contains(err.Error(), "one address") {
		t.Errorf("two addresses: %v", err)
	}
	_ = h
}

func TestTheAddressIsDetectedShownAndConfirmed(t *testing.T) {
	// Metadata first, confirmed with Enter.
	h, e := newFakeHost(t)
	h.local = []string{"127.0.0.1", "172.26.5.9"}
	h.meta = serverIP
	e.Interactive = true
	h.answers = []string{""}
	if err := enablePublic(e, publicOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(h.asked) != 1 || !strings.Contains(h.asked[0], serverIP) || !strings.Contains(h.asked[0], "metadata service") {
		t.Fatalf("question: %v", h.asked)
	}
	if h.issued[0].Identifier != serverIP || h.pubCalls != 0 {
		t.Fatalf("issued %+v, echo calls %d", h.issued, h.pubCalls)
	}
	// The person corrects it.
	h, e = newFakeHost(t)
	h.meta = serverIP
	e.Interactive = true
	h.answers = []string{"10.1.1.1", "18.140.1.2"} // a private one is refused, then a right one
	if err := enablePublic(e, publicOpts{}); err != nil {
		t.Fatal(err)
	}
	if h.issued[0].Identifier != "18.140.1.2" || !strings.Contains(h.out.String(), "private or reserved") {
		t.Fatalf("issued %+v\n%s", h.issued, h.out)
	}
	// The interface address is used when there is no metadata.
	h, e = newFakeHost(t)
	h.local = []string{serverIP}
	e.Interactive = true
	h.answers = []string{"y"}
	if err := enablePublic(e, publicOpts{}); err != nil || h.issued[0].Identifier != serverIP || !strings.Contains(h.asked[0], "network interface") {
		t.Fatalf("%v %+v %v", err, h.issued, h.asked)
	}
}

func TestWithoutAPersonToAskAnAddressMustBeGivenWithIP(t *testing.T) {
	h, e := newFakeHost(t)
	h.local = []string{serverIP}
	h.meta = serverIP
	err := enablePublic(e, publicOpts{})
	if err == nil || !strings.Contains(err.Error(), "--ip "+serverIP) {
		t.Fatalf("err %v", err)
	}
	if len(h.issued) != 0 || h.pubCalls != 0 || h.read(panelEnv) != untouchedEnv {
		t.Fatal("something ran")
	}
	h, e = newFakeHost(t)
	if err := enablePublic(e, publicOpts{}); err == nil || !strings.Contains(err.Error(), "--ip A.B.C.D") {
		t.Fatalf("err %v", err)
	}
}

func TestTheEchoServiceIsAskedOnlyAfterAnExplicitYes(t *testing.T) {
	// Interactive: no -> nothing is asked of the internet, the person types the address.
	h, e := newFakeHost(t)
	h.pubIP = serverIP
	e.Interactive = true
	h.answers = []string{"n", serverIP}
	if err := enablePublic(e, publicOpts{}); err != nil {
		t.Fatal(err)
	}
	if h.pubCalls != 0 {
		t.Fatal("the echo service was asked after a no")
	}
	// Interactive: yes -> asked once, shown, confirmed.
	h, e = newFakeHost(t)
	h.pubIP = serverIP
	e.Interactive = true
	h.answers = []string{"y", ""}
	if err := enablePublic(e, publicOpts{}); err != nil || h.pubCalls != 1 || !strings.Contains(h.asked[1], "checkip.amazonaws.com") {
		t.Fatalf("%v calls %d %v", err, h.pubCalls, h.asked)
	}
	// Not interactive: only with the flag.
	h, e = newFakeHost(t)
	h.pubIP = serverIP
	if err := enablePublic(e, publicOpts{}); err == nil || h.pubCalls != 0 {
		t.Fatalf("asked without permission: %v %d", err, h.pubCalls)
	}
	if err := enablePublic(e, publicOpts{AllowLookup: true}); err != nil || h.pubCalls != 1 {
		t.Fatalf("with the flag: %v %d", err, h.pubCalls)
	}
	if !strings.Contains(h.out.String(), "as seen by checkip.amazonaws.com: "+serverIP) {
		t.Errorf("the detected value is not shown:\n%s", h.out)
	}
	// --ip means no lookup at all.
	h, e, o := ipHost(t)
	h.pubIP = "18.1.1.1"
	if err := enablePublic(e, o); err != nil || h.pubCalls != 0 {
		t.Fatalf("%v %d", err, h.pubCalls)
	}
}

func TestWhenTheCertificateCannotBeHadNothingChangesUnlessSelfSignedIsAccepted(t *testing.T) {
	h, e, o := ipHost(t)
	h.issueErr = errors.New("could not verify the address over port 80")
	err := enablePublic(e, o)
	if err == nil || !strings.Contains(err.Error(), "--fallback-self-signed") {
		t.Fatalf("err %v", err)
	}
	if h.read(panelEnv) != untouchedEnv || h.read(tlsCertPath) != "<missing>" || len(h.fwCalls) != 0 {
		t.Fatal("something changed after a failure")
	}
	// Accepted with the flag.
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	out := h.out.String()
	for _, want := range []string{"SELF-SIGNED CERTIFICATE for " + serverIP, "SHA-256 fingerprint: ", "your browser will show a warning", "Compare the fingerprint"} {
		if !strings.Contains(out, want) {
			t.Errorf("explanation lacks %q:\n%s", want, out)
		}
	}
	in, _ := pubcert.Parse([]byte(h.read(tlsCertPath)))
	if !in.SelfSigned || !strings.Contains(out, in.Fingerprint) {
		t.Errorf("the printed fingerprint is not the certificate's: %+v", in)
	}
	if h.state().Cert != "self-signed" || h.read(panelEnv) != wantIPEnv {
		t.Errorf("state %+v", h.state())
	}
	// A person is asked when there is one.
	h2, e2, o2 := ipHost(t)
	h2.issueErr = errors.New("boom")
	e2.Interactive = true
	h2.answers = []string{"n"}
	if err := enablePublic(e2, o2); err == nil {
		t.Fatal("went on after a no")
	}
	h2.answers = []string{"y"}
	if err := enablePublic(e2, o2); err != nil || h2.state().Cert != "self-signed" {
		t.Fatalf("%v %+v", err, h2.state())
	}
}

func TestPort80BusyOrClosedLeadsToTheSameChoice(t *testing.T) {
	h, e, o := ipHost(t)
	h.port80 = errors.New("address already in use")
	h.ssOut = "LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:((\"haproxy\",pid=812,fd=6))\n"
	err := enablePublic(e, o)
	if err == nil || !strings.Contains(err.Error(), "port 80 is in use") || !strings.Contains(err.Error(), "haproxy") || !strings.Contains(err.Error(), "Nothing was touched") {
		t.Fatalf("err: %v", err)
	}
	if len(h.issued) != 0 {
		t.Fatal("tried to get a certificate with port 80 busy")
	}
	for _, c := range h.calls {
		if strings.Contains(c, "stop") || strings.Contains(c, "restart") {
			t.Fatalf("a service was touched: %s", c)
		}
	}
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil || h.state().Cert != "self-signed" {
		t.Fatalf("%v", err)
	}
	// Host firewall on without port 80.
	h2, e2, o2 := ipHost(t)
	h2.fwOn, h2.fwOpen = true, map[int]bool{22: true}
	if err := enablePublic(e2, o2); err == nil || !strings.Contains(err.Error(), "port 80") || !strings.Contains(err.Error(), "Firewall") || len(h2.issued) != 0 {
		t.Fatalf("err: %v", err)
	}
	h2.fwOpen[80] = true
	if err := enablePublic(e2, o2); err != nil {
		t.Fatal(err)
	}
}

func TestSelfSignedByChoiceSkipsTheCertificateAuthority(t *testing.T) {
	h, e, o := ipHost(t)
	o.SelfSigned = true
	h.port80 = errors.New("busy") // does not matter
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if len(h.issued) != 0 || h.state().Cert != "self-signed" || !strings.Contains(h.out.String(), "SHA-256 fingerprint") {
		t.Fatalf("%+v %s", h.state(), h.out)
	}
}

func TestEnableWithAEmailPassesItOn(t *testing.T) {
	h, e, o := ipHost(t)
	o.Email = "owner@example.com"
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if h.issued[0].Email != "owner@example.com" || strings.Contains(h.out.String(), "No email was given") || h.state().Email != "owner@example.com" {
		t.Errorf("%+v", h.issued)
	}
	o.Email = "not an email"
	if err := enablePublic(e, o); err == nil {
		t.Error("a bad email was accepted")
	}
}

func TestEnableForANameChecksDNSAndUsesTheNameInTheFlags(t *testing.T) {
	h, e := newFakeHost(t)
	h.local = []string{"127.0.0.1", serverIP}
	h.dns[panelDomain] = []string{serverIP}
	if err := enablePublic(e, domainOpts()); err != nil {
		t.Fatal(err)
	}
	if h.read(panelEnv) != wantDomainEnv {
		t.Fatalf("env: %q", h.read(panelEnv))
	}
	if len(h.issued) != 1 || h.issued[0].Identifier != panelDomain || h.issued[0].IsIP() {
		t.Fatalf("issued %+v", h.issued)
	}
	if s := h.state(); s.Mode != "domain" || s.Name != panelDomain {
		t.Fatalf("state %+v", s)
	}
	if !strings.Contains(h.out.String(), "30 days") {
		t.Errorf("the lifetime of a name certificate is not said:\n%s", h.out)
	}

	// The name points elsewhere: nothing is touched.
	h, e = newFakeHost(t)
	h.local = []string{serverIP}
	h.dns[panelDomain] = []string{"18.140.1.2"}
	err := enablePublic(e, domainOpts())
	if err == nil || !strings.Contains(err.Error(), "18.140.1.2") || !strings.Contains(err.Error(), serverIP) || !strings.Contains(err.Error(), "--ip") {
		t.Fatalf("err: %v", err)
	}
	if len(h.issued) != 0 || len(h.fwCalls) != 0 || h.read(panelEnv) != untouchedEnv {
		t.Fatal("something changed")
	}
	h.dns[panelDomain] = []string{serverIP, "18.140.1.2"}
	if err := enablePublic(e, domainOpts()); err == nil || !strings.Contains(err.Error(), "18.140.1.2") {
		t.Fatalf("err: %v", err)
	}
	// Missing record and private address.
	delete(h.dns, panelDomain)
	if err := enablePublic(e, domainOpts()); err == nil || !strings.Contains(err.Error(), "A record") {
		t.Fatalf("err: %v", err)
	}
	h.dns[panelDomain] = []string{"10.0.0.5"}
	h.local = append(h.local, "10.0.0.5")
	if err := enablePublic(e, domainOpts()); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("err: %v", err)
	}
}

func TestANameWorksOnACloudServerAndWithSslip(t *testing.T) {
	h, e := newFakeHost(t)
	h.local = []string{"127.0.0.1", "172.26.5.9"}
	h.meta = serverIP
	h.dns[panelDomain] = []string{serverIP}
	if err := enablePublic(e, domainOpts()); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if h.pubCalls != 0 {
		t.Error("the echo service was asked without permission")
	}
	// Echo only with permission.
	h, e = newFakeHost(t)
	h.local = []string{"172.26.5.9"}
	h.pubIP = serverIP
	h.dns[panelDomain] = []string{serverIP}
	if err := enablePublic(e, domainOpts()); err == nil || h.pubCalls != 0 || !strings.Contains(err.Error(), "--ip") {
		t.Fatalf("%v %d", err, h.pubCalls)
	}
	o := domainOpts()
	o.AllowLookup = true
	if err := enablePublic(e, o); err != nil || h.pubCalls != 1 {
		t.Fatalf("%v %d", err, h.pubCalls)
	}
	// --ip.
	h, e = newFakeHost(t)
	h.local = []string{"172.26.5.9"}
	h.dns[panelDomain] = []string{serverIP}
	o = domainOpts()
	o.IPs = parseAddrs([]string{serverIP})
	if err := enablePublic(e, o); err != nil || h.state().IP != serverIP {
		t.Fatalf("%v %+v", err, h.state())
	}
	// sslip.io.
	h, e = newFakeHost(t)
	h.local = []string{serverIP}
	h.dns["15-232-145-55.sslip.io"] = []string{serverIP}
	o = domainOpts()
	o.Domain = "15-232-145-55.sslip.io"
	if err := enablePublic(e, o); err != nil || !strings.Contains(h.read(panelEnv), "https://15-232-145-55.sslip.io:23456") {
		t.Fatalf("%v %s", err, h.read(panelEnv))
	}
	// Skipping the check warns.
	h, e = newFakeHost(t)
	h.dns[panelDomain] = []string{"18.140.1.2"}
	o = domainOpts()
	o.SkipDNS = true
	if err := enablePublic(e, o); err != nil || !strings.Contains(h.out.String(), "WARNING: --skip-dns-check") {
		t.Fatalf("%v\n%s", err, h.out)
	}
}

func TestEnableRequiresAnAdministrator(t *testing.T) {
	h, e, o := ipHost(t)
	h.admins = 0
	err := enablePublic(e, o)
	if err == nil || !strings.Contains(err.Error(), "init-admin") || !strings.Contains(err.Error(), "no web page") {
		t.Fatalf("err: %v", err)
	}
	if len(h.issued) != 0 {
		t.Fatal("a certificate was ordered")
	}
	h.active = true
	o.RequireAdmin = false
	if err := enablePublic(e, o); err == nil {
		t.Fatal("went public with a running panel and no account")
	}
	h.active = false
	if err := enablePublic(e, o); err != nil {
		t.Fatalf("setup --public before the first start: %v", err)
	}
	if !strings.Contains(h.out.String(), "not running, so nothing is exposed yet") {
		t.Errorf("banner:\n%s", h.out)
	}
}

func TestEnableRefusesNonRootAndBadNames(t *testing.T) {
	_, e, o := ipHost(t)
	e.IsUID = 1000
	if err := enablePublic(e, o); err == nil {
		t.Fatal("ran without root")
	}
	for _, d := range []string{"localhost", "15.232.145.55", "*.example.com", "Panel.Example.com", "a b.example.com", "panel.example.com:8443", "-x.example.com", "panel_x.example.com"} {
		if validDomain(d) == nil {
			t.Errorf("%q accepted", d)
		}
	}
	for _, d := range []string{"panel.example.com", "15-232-145-55.sslip.io", "a.b.c.example.org", "xn--nxasmq6b.example.com"} {
		if err := validDomain(d); err != nil {
			t.Errorf("%q: %v", d, err)
		}
	}
}

func TestRunningTwiceChangesNothingAndDoesNotOrderANewCertificate(t *testing.T) {
	h, e, o := ipHost(t)
	h.active = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if len(h.called("systemctl restart")) != 1 {
		t.Fatalf("first run: %v", h.calls)
	}
	stateAfter := h.read(statePath)
	h.calls, h.fwCalls, h.issued = nil, nil, nil
	h.fwState = "present"
	h.out.Reset()
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if len(h.issued) != 0 || len(h.called("systemctl restart")) != 0 {
		t.Errorf("a second run did work: %v %v", h.issued, h.calls)
	}
	if h.read(panelEnv) != wantIPEnv || h.read(statePath) != stateAfter {
		t.Errorf("files changed")
	}
	if !strings.Contains(h.out.String(), "already exists") || !strings.Contains(h.out.String(), "nothing was restarted") {
		t.Errorf("output:\n%s", h.out)
	}
}

func TestACertificateDueForRenewalIsOrderedAgain(t *testing.T) {
	h, e, o := ipHost(t)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	h.issued = nil
	h.now = testNow.Add(120 * time.Hour) // 40 hours left of 160: less than 2 days
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if len(h.issued) != 1 {
		t.Fatalf("issued %v", h.issued)
	}
}

func TestEnableRefreshesAnOldUnitAndKeepsANewOne(t *testing.T) {
	h, e, o := ipHost(t)
	old := "[Service]\nExecStart=/usr/local/bin/josjis panel --listen ${JOSJIS_LISTEN} --data /var/lib/josjis\n"
	h.write(filepath.Join(unitsDir, panelUnit), old)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.read(filepath.Join(unitsDir, panelUnit)), " $JOSJIS_EXTRA") {
		t.Fatal("the old unit was not refreshed")
	}
	if _, err := os.Stat(filepath.Join(h.root, unitsDir, "josjis-cert-renew.timer")); err != nil {
		t.Fatal("the renewal timer unit was not written")
	}
	h.calls = nil
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if len(h.called("systemctl daemon-reload")) != 0 {
		t.Errorf("a current unit was rewritten: %v", h.calls)
	}
}

func TestDisableRestoresLoopbackStopsRenewalAndKeepsTheFiles(t *testing.T) {
	h, e, o := ipHost(t)
	h.active = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	h.calls, h.fwCalls = nil, nil
	h.fwState = "removed"
	h.out.Reset()
	if err := disablePublic(e); err != nil {
		t.Fatal(err)
	}
	if got := h.read(panelEnv); got != untouchedEnv {
		t.Fatalf("env after disable: %q", got)
	}
	if len(h.fwCalls) != 1 || h.fwCalls[0] != "remove 23456" {
		t.Errorf("firewall calls: %v", h.fwCalls)
	}
	if len(h.called("systemctl restart josjis-panel")) != 1 || len(h.called("systemctl disable --now josjis-cert-renew.timer")) != 1 {
		t.Errorf("calls: %v", h.calls)
	}
	if !strings.Contains(h.read(tlsCertPath), "BEGIN CERTIFICATE") {
		t.Error("the certificate files must stay")
	}
	if h.state().Mode != "private" {
		t.Errorf("state %+v", h.state())
	}
	if !strings.Contains(h.out.String(), "private again") || !strings.Contains(h.out.String(), "cloud provider") {
		t.Errorf("output:\n%s", h.out)
	}
	h.calls = nil
	if err := disablePublic(e); err != nil || len(h.called("systemctl restart")) != 0 {
		t.Fatalf("second disable: %v %v", err, h.calls)
	}
	if err := enablePublic(e, o); err != nil || h.read(panelEnv) != wantIPEnv {
		t.Fatalf("re-enable: %v %q", err, h.read(panelEnv))
	}
}

func TestRenewalDecisionsAndOutcomes(t *testing.T) {
	enableAndAge := func(t *testing.T, o func(*publicOpts), age time.Duration) (*fakeHost, publicEnv) {
		h, e, opts := ipHost(t)
		if o != nil {
			o(&opts)
		}
		if err := enablePublic(e, opts); err != nil {
			t.Fatal(err)
		}
		h.issued, h.calls = nil, nil
		h.now = testNow.Add(age)
		h.out.Reset()
		return h, e
	}
	// 160 h certificate, 3 days (72 h) in: 88 h left, not due.
	h, e := enableAndAge(t, nil, 72*time.Hour)
	if err := renewPublic(e); err != nil || len(h.issued) != 0 || !strings.Contains(h.out.String(), "no renewal needed") {
		t.Fatalf("not due: %v %v", err, h.issued)
	}
	// --force renews a certificate that is not due.
	h, e = enableAndAge(t, nil, 72*time.Hour)
	e.Force = true
	if err := renewPublic(e); err != nil || len(h.issued) != 1 {
		t.Fatalf("forced: %v %v", err, h.issued)
	}
	// 120 h in: 40 h left, due.
	h, e = enableAndAge(t, nil, 120*time.Hour)
	oldCert := h.read(tlsCertPath)
	if err := renewPublic(e); err != nil || len(h.issued) != 1 {
		t.Fatalf("due: %v %v", err, h.issued)
	}
	if h.read(tlsCertPath) == oldCert {
		t.Error("the certificate was not replaced")
	}
	if r := h.state().Renewal; r == nil || !r.OK {
		t.Errorf("renewal record %+v", r)
	}
	// All three attempts fail: the old certificate stays and the failure is recorded.
	h, e = enableAndAge(t, nil, 120*time.Hour)
	oldCert = h.read(tlsCertPath)
	h.issueErr = errors.New("connection refused")
	err := renewPublic(e)
	if err == nil || !strings.Contains(err.Error(), "old certificate stays in use until 2026-12-11") {
		t.Fatalf("err: %v", err)
	}
	if len(h.issued) != 3 || len(h.sleeps) != 2 {
		t.Errorf("attempts %d sleeps %v", len(h.issued), h.sleeps)
	}
	if h.read(tlsCertPath) != oldCert {
		t.Error("the old certificate was replaced by a failure")
	}
	s := e.status("")
	if s.Renewal.Result != "failed" || !strings.Contains(s.Renewal.Error, "refused") || !strings.Contains(s.Renewal.Note, "old certificate stays in use until") {
		t.Errorf("status %+v", s.Renewal)
	}
	var sb bytes.Buffer
	e.Out = &sb
	_ = statusPublic(e, "")
	if !strings.Contains(sb.String(), "Last renewal: failed") {
		t.Errorf("status text:\n%s", sb.String())
	}
	// Expired and failing is said plainly.
	h.now = testNow.Add(200 * time.Hour)
	if err := renewPublic(e); err == nil || !strings.Contains(err.Error(), "ALREADY EXPIRED") {
		t.Fatalf("err: %v", err)
	}
	if s := e.status(""); !strings.Contains(s.Renewal.Note, "EXPIRED") {
		t.Errorf("note %q", s.Renewal.Note)
	}
	// A busy port 80 fails an attempt without calling the authority.
	h, e = enableAndAge(t, nil, 120*time.Hour)
	h.port80 = errors.New("busy")
	if err := renewPublic(e); err == nil || len(h.issued) != 0 {
		t.Fatalf("%v %v", err, h.issued)
	}
	// A name certificate is renewed at 30 days.
	hn, en := newFakeHost(t)
	hn.local = []string{serverIP}
	hn.dns[panelDomain] = []string{serverIP}
	if err := enablePublic(en, domainOpts()); err != nil {
		t.Fatal(err)
	}
	hn.issued = nil
	hn.now = testNow.Add(59 * 24 * time.Hour) // 31 days left
	if err := renewPublic(en); err != nil || len(hn.issued) != 0 {
		t.Fatalf("%v %v", err, hn.issued)
	}
	hn.now = testNow.Add(61 * 24 * time.Hour) // 29 days left
	if err := renewPublic(en); err != nil || len(hn.issued) != 1 || hn.issued[0].Identifier != panelDomain {
		t.Fatalf("%v %v", err, hn.issued)
	}
	// A self-signed certificate is made again when due; private mode renews nothing.
	hs, es := enableAndAge(t, func(o *publicOpts) { o.SelfSigned = true }, 340*24*time.Hour)
	if err := renewPublic(es); err != nil || len(hs.issued) != 0 || !strings.Contains(hs.out.String(), "fingerprint") {
		t.Fatalf("self-signed: %v\n%s", err, hs.out)
	}
	hp, ep := newFakeHost(t)
	if err := renewPublic(ep); err != nil || len(hp.issued) != 0 || !strings.Contains(hp.out.String(), "nothing to renew") {
		t.Fatalf("private: %v", err)
	}
}

func TestStatusJSONHasTheDocumentedShape(t *testing.T) {
	h, e := newFakeHost(t)
	b, _ := json.Marshal(e.status(""))
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["mode"] != "private" || m["url"] != "" || m["port"].(float64) != 23456 {
		t.Fatalf("private: %s", b)
	}
	h.local = []string{serverIP}
	h.dns[panelDomain] = []string{serverIP}
	o := publicOpts{IPs: parseAddrs([]string{serverIP})}
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(e.status(panelDomain))
	_ = json.Unmarshal(b, &m)
	cert := m["certificate"].(map[string]any)
	if m["mode"] != "ip" || m["name"] != serverIP || m["url"] != "https://"+serverIP+":23456" || m["ip"] != serverIP ||
		cert["kind"] != "letsencrypt" || cert["for"] != "ip" || cert["hours_left"].(float64) != 160 || cert["valid_until"] != "2026-12-11T04:00:00Z" {
		t.Fatalf("ip mode: %s", b)
	}
	cand := m["candidate"].(map[string]any)
	if cand["name"] != panelDomain || cand["resolves_here"] != true {
		t.Fatalf("candidate: %s", b)
	}
	h.dns[panelDomain] = []string{"18.140.1.2"}
	if s := e.status(panelDomain); s.Candidate.ResolvesHere || !strings.Contains(s.Candidate.Reason, "18.140.1.2") {
		t.Errorf("candidate %+v", s.Candidate)
	}
	if s := e.status("bad name"); s.Candidate.ResolvesHere || s.Candidate.Reason == "" {
		t.Errorf("candidate %+v", s.Candidate)
	}
}

func TestSetNameChangesOnlyAPublicPanel(t *testing.T) {
	h, e := newFakeHost(t)
	h.local = []string{serverIP}
	h.dns[panelDomain] = []string{serverIP}
	// Private: refused, nothing touched.
	r := setName(e, panelDomain, false)
	if r.OK || !strings.Contains(r.Error, "private") || h.read(panelEnv) != untouchedEnv || len(h.issued) != 0 {
		t.Fatalf("%+v", r)
	}
	r = setName(e, "", true)
	if r.OK {
		t.Fatalf("going back to the IP on a private panel: %+v", r)
	}
	// A panel set up by hand without our state is not turned over either.
	h.write(panelEnv, wantIPEnv)
	if r := setName(e, panelDomain, false); r.OK {
		t.Fatalf("no state: %+v", r)
	}
	h.write(panelEnv, untouchedEnv)

	// Public at the IP, running.
	h.active = true
	if err := enablePublic(e, publicOpts{IPs: parseAddrs([]string{serverIP}), RequireAdmin: true}); err != nil {
		t.Fatal(err)
	}
	h.calls, h.issued = nil, nil
	e.Interactive = true // must be ignored: nobody is asked
	r = setName(e, panelDomain, false)
	if !r.OK || !r.Changed || r.URL != "https://panel.example.com:23456" || r.Mode != "domain" {
		t.Fatalf("%+v", r)
	}
	if h.read(panelEnv) != wantDomainEnv {
		t.Fatalf("env %q", h.read(panelEnv))
	}
	if len(h.called("systemctl restart")) != 0 {
		t.Fatalf("the panel was restarted by the helper: %v", h.calls)
	}
	if s := h.state(); s.Mode != "domain" || s.Name != panelDomain || s.IP != serverIP {
		t.Fatalf("state %+v", s)
	}
	if len(h.asked) != 0 {
		t.Errorf("a question was asked: %v", h.asked)
	}
	// The name does not resolve here: refused, old settings and certificate stay.
	before, certBefore := h.read(panelEnv), h.read(tlsCertPath)
	h.dns["other.example.com"] = []string{"18.140.1.2"}
	r = setName(e, "other.example.com", false)
	if r.OK || !strings.Contains(r.Error, "18.140.1.2") || h.read(panelEnv) != before || h.read(tlsCertPath) != certBefore {
		t.Fatalf("%+v", r)
	}
	// Issuance fails: nothing changes and there is no self-signed fallback.
	h.dns["other.example.com"] = []string{serverIP}
	h.issueErr = errors.New("rate limited")
	r = setName(e, "other.example.com", false)
	if r.OK || !strings.Contains(r.Error, "rate limited") || !strings.Contains(r.Error, "Nothing was changed") || h.read(panelEnv) != before || h.read(tlsCertPath) != certBefore || h.state().Name != panelDomain {
		t.Fatalf("%+v", r)
	}
	h.issueErr = nil
	// Back to the IP.
	r = setName(e, "", true)
	if !r.OK || r.Mode != "ip" || r.URL != "https://"+serverIP+":23456" || h.read(panelEnv) != wantIPEnv {
		t.Fatalf("%+v %q", r, h.read(panelEnv))
	}
	// A bad name.
	if r := setName(e, "Bad Name", false); r.OK {
		t.Fatalf("%+v", r)
	}
}

func TestMetadataIPUsesTheTokenFlow(t *testing.T) {
	var gotToken, gotTTL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/latest/api/token":
			gotTTL = r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds")
			_, _ = w.Write([]byte("TOKEN123"))
		case r.URL.Path == "/latest/meta-data/public-ipv4" && r.Header.Get("X-aws-ec2-metadata-token") == "TOKEN123":
			gotToken = "TOKEN123"
			_, _ = w.Write([]byte("15.232.145.55\n"))
		default:
			http.Error(w, "no", 401)
		}
	}))
	defer srv.Close()
	a, err := metadataIP(srv.Client(), srv.URL)
	if err != nil || a.String() != serverIP || gotToken != "TOKEN123" || gotTTL != "60" {
		t.Fatalf("%v %v %q %q", a, err, gotToken, gotTTL)
	}
	// No such service, or no public address (an instance with only a private one).
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	if _, err := metadataIP(dead.Client(), dead.URL); err == nil {
		t.Error("a missing service is not an error")
	}
	nopub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			_, _ = w.Write([]byte("T"))
			return
		}
		http.NotFound(w, r)
	}))
	defer nopub.Close()
	if _, err := metadataIP(nopub.Client(), nopub.URL); err == nil {
		t.Error("no public address is not an error")
	}
	if _, err := metadataIP(&http.Client{Timeout: 200 * time.Millisecond}, "http://127.0.0.1:1"); err == nil {
		t.Error("an unreachable service is not an error")
	}
}

func TestTheUnitStartsWithAndWithoutTheExtraVariable(t *testing.T) {
	unit, err := os.ReadFile("../../deploy/systemd/josjis-panel.service")
	if err != nil {
		t.Fatal(err)
	}
	var exec string
	for _, l := range strings.Split(string(unit), "\n") {
		if strings.HasPrefix(l, "ExecStart=") {
			exec = strings.TrimPrefix(l, "ExecStart=")
		}
	}
	if strings.Contains(exec, "${JOSJIS_EXTRA}") || !strings.HasSuffix(exec, " $JOSJIS_EXTRA") {
		t.Fatalf("the extra flags must be the unbraced $JOSJIS_EXTRA at the end: %s", exec)
	}
	expand := func(env map[string]string) []string {
		var out []string
		for _, w := range strings.Fields(exec) {
			switch {
			case strings.HasPrefix(w, "${") && strings.HasSuffix(w, "}"):
				out = append(out, env[w[2:len(w)-1]])
			case strings.HasPrefix(w, "$"):
				out = append(out, strings.Fields(env[w[1:]])...)
			default:
				out = append(out, w)
			}
		}
		return out
	}
	without := expand(map[string]string{"JOSJIS_LISTEN": "127.0.0.1:8888"})
	if strings.Join(without[1:], " ") != "panel --listen 127.0.0.1:8888 --data /var/lib/josjis --agent-socket /run/josjis/agent.sock" {
		t.Errorf("without the variable: %v", without)
	}
	with := expand(map[string]string{"JOSJIS_LISTEN": "0.0.0.0:23456", "JOSJIS_EXTRA": strings.TrimPrefix(strings.Split(wantIPEnv, "\n")[1], "JOSJIS_EXTRA=")})
	joined := strings.Join(with, " ")
	for _, want := range []string{"--listen 0.0.0.0:23456", "--allow-public", "--tls-cert /etc/josjis/tls/fullchain.pem", "--allow-host 15.232.145.55:23456"} {
		if !strings.Contains(joined, want) {
			t.Errorf("with the variable lacks %q: %s", want, joined)
		}
	}
	if !strings.Contains(string(unit), "EnvironmentFile=-/etc/josjis/panel.env") {
		t.Error("the unit must read the environment file and not need it to exist")
	}
}

func TestTheRenewalTimerAndServiceUnits(t *testing.T) {
	svc, err := os.ReadFile("../../deploy/systemd/josjis-cert-renew.service")
	if err != nil {
		t.Fatal(err)
	}
	tim, err := os.ReadFile("../../deploy/systemd/josjis-cert-renew.timer")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ExecStart=/usr/local/bin/josjis public renew", "Type=oneshot", "ConditionPathExists=/etc/josjis/public.json", "ReadWritePaths=/etc/josjis", "CAP_NET_BIND_SERVICE", "NoNewPrivileges=yes"} {
		if !strings.Contains(string(svc), want) {
			t.Errorf("service lacks %q", want)
		}
	}
	for _, want := range []string{"OnCalendar=*-*-* ", "Persistent=true", "Unit=josjis-cert-renew.service", "WantedBy=timers.target"} {
		if !strings.Contains(string(tim), want) {
			t.Errorf("timer lacks %q", want)
		}
	}
	// Setup installs both files (and enables nothing).
	e, calls, root := fakeEnv(t)
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"josjis-cert-renew.service", "josjis-cert-renew.timer"} {
		if _, err := os.Stat(filepath.Join(root, unitsDir, f)); err != nil {
			t.Errorf("%s not installed", f)
		}
	}
	if strings.Contains(strings.Join(*calls, "\n"), "enable") {
		t.Error("setup enabled something")
	}
}

func TestPanelEnvKeepsOtherLines(t *testing.T) {
	c := parsePanelEnv("# note\nJOSJIS_LISTEN=127.0.0.1:2\nFOO=bar\n")
	if c.Listen != "127.0.0.1:2" || len(c.Other) != 2 {
		t.Fatalf("%+v", c)
	}
	if got := c.render(); got != "JOSJIS_LISTEN=127.0.0.1:2\n# note\nFOO=bar\n" {
		t.Fatalf("%q", got)
	}
}

func TestIPv6AddressesAreBracketedInTheFlags(t *testing.T) {
	if got := publicExtra("2001:db8::1", 23456); !strings.Contains(got, "--public-origin https://[2001:db8::1]:23456 --allow-host [2001:db8::1]:23456") {
		t.Fatalf("%s", got)
	}
}

func TestParsePublicFlags(t *testing.T) {
	o, err := parsePublicFlags("x", []string{"--domain", "Panel.Example.com", "--email", "a@b.co", "--skip-dns-check", "--ip", "1.2.3.4", "--public-ip", "5.6.7.8", "--self-signed", "--fallback-self-signed", "--allow-ip-lookup"})
	if err != nil || o.Domain != "panel.example.com" || o.Email != "a@b.co" || !o.SkipDNS || len(o.IPs) != 2 || !o.SelfSigned || !o.FallbackSelfSigned || !o.AllowLookup {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := parsePublicFlags("x", []string{"--ip", "nonsense"}); err == nil {
		t.Error("a bad address was accepted")
	}
	if _, err := parsePublicFlags("x", []string{"stray"}); err == nil {
		t.Error("a stray argument was accepted")
	}
}

func TestSetupPublicSetsEverythingUpBeforeTheFirstStart(t *testing.T) {
	e, _, root := fakeEnv(t)
	e.PickPort = func() (int, error) { return 23456, nil }
	h, pe, o := ipHost(t)
	h.root = root
	h.admins = 0 // no administrator yet, as on a fresh install
	o.RequireAdmin = false
	e.Public = &setupPublic{Env: pe, Opts: o}
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/josjis/panel.env"))
	if string(b) != wantIPEnv {
		t.Fatalf("env: %q", b)
	}
	out := e.Out.(*bytes.Buffer).String()
	for _, want := range []string{"THE PANEL IS NOW PUBLIC", "https://15.232.145.55:23456", "init-admin", "not running, so nothing is exposed yet"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// A repeated plain setup keeps the public mode and says so instead of printing the tunnel.
	e2, _, _ := fakeEnv(t)
	e2.Root = root
	e2.Out = &bytes.Buffer{}
	if err := doSetup(e2); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(root, "etc/josjis/panel.env"))
	if string(b) != wantIPEnv {
		t.Fatalf("a repeated setup changed the env: %q", b)
	}
	if s := e2.Out.(*bytes.Buffer).String(); !strings.Contains(s, "public mode") || strings.Contains(s, "ssh -L") {
		t.Errorf("output:\n%s", s)
	}
}

func TestSetupPublicFlagsBelongTogether(t *testing.T) {
	if err := runSetup([]string{"--ip", "15.232.145.55"}); err == nil || !strings.Contains(err.Error(), "--access public") {
		t.Fatalf("err: %v", err)
	}
	if err := runSetup([]string{"--domain", "x.example.com"}); err == nil {
		t.Fatal("setup takes no --domain (names are set later)")
	}
}
