package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// makePair returns a certificate for the names and its key, as PEM.
func makePair(t *testing.T, notAfter time.Time, names ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: testNow.Add(-time.Hour), NotAfter: notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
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
	pubIP    string // what the internet says; "" means the lookup fails
	pubCalls int
	port80   error
	ssOut    string
	certbot  bool
	apt      bool
	active   bool
	admins   int
	fwState  string // result of the firewall call
	fwOn     bool
	fwOpen   map[int]bool
	fwCalls  []string
	issueFor string // certbot "issues" a certificate valid for this long
	certbotE error
}

func newFakeHost(t *testing.T) (*fakeHost, publicEnv) {
	h := &fakeHost{t: t, root: t.TempDir(), out: &bytes.Buffer{}, dns: map[string][]string{}, certbot: true, apt: true,
		admins: 1, fwState: "off", fwOpen: map[int]bool{}}
	// An install as setup leaves it: the port in the environment file.
	h.write(panelEnv, "JOSJIS_LISTEN=127.0.0.1:23456\n")
	e := publicEnv{
		Root: h.root, IsUID: 0, Out: h.out, Now: func() time.Time { return testNow },
		Run: func(name string, args ...string) error {
			h.calls = append(h.calls, name+" "+strings.Join(args, " "))
			switch {
			case name == "systemctl" && len(args) > 0 && args[0] == "is-active":
				if h.active {
					return nil
				}
				return errors.New("inactive")
			case name == "systemctl" && len(args) > 0 && args[0] == "is-enabled":
				return nil
			case name == "env" && strings.Contains(strings.Join(args, " "), "apt-get install"):
				h.certbot = true
			case name == "certbot":
				if h.certbotE != nil {
					return h.certbotE
				}
				d := h.arg(args, "--cert-name")
				cert, key := makePair(t, testNow.Add(90*24*time.Hour), d)
				h.write(filepath.Join(leLive, d, "fullchain.pem"), string(cert))
				h.write(filepath.Join(leLive, d, "privkey.pem"), string(key))
			}
			return nil
		},
		Output: func(name string, args ...string) (string, error) { return h.ssOut, nil },
		Has: func(name string) bool {
			return (name == "certbot" && h.certbot) || (name == "apt-get" && h.apt)
		},
		LookupIP: func(host string) ([]netip.Addr, error) {
			l, ok := h.dns[host]
			if !ok {
				return nil, errors.New("no such host")
			}
			return parseAddrs(l), nil
		},
		LocalAddrs: func() []netip.Addr { return parseAddrs(h.local) },
		PublicIP: func() (netip.Addr, error) {
			h.pubCalls++
			if h.pubIP == "" {
				return netip.Addr{}, errors.New("offline")
			}
			return netip.MustParseAddr(h.pubIP), nil
		},
		Port80Free: func() error { return h.port80 },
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

func (h *fakeHost) arg(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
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

const panelDomain = "panel.example.com"

// goodHost has the domain pointing at this server's public address.
func goodHost(t *testing.T) (*fakeHost, publicEnv) {
	h, e := newFakeHost(t)
	h.local = []string{"127.0.0.1", "15.232.145.55"}
	h.dns[panelDomain] = []string{"15.232.145.55"}
	return h, e
}

func enableOpts() publicOpts { return publicOpts{Domain: panelDomain, RequireAdmin: true} }

const wantPublicEnv = "JOSJIS_LISTEN=0.0.0.0:23456\n" +
	"JOSJIS_EXTRA=--allow-public --tls-cert /etc/josjis/tls/fullchain.pem --tls-key /etc/josjis/tls/privkey.pem --public-origin https://panel.example.com:23456 --allow-host panel.example.com:23456\n"

func TestEnableWithoutEmailWritesExactlyWhatTheSpecSays(t *testing.T) {
	h, e := goodHost(t)
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if got := h.read(panelEnv); got != wantPublicEnv {
		t.Fatalf("env file:\n%q\nwant\n%q", got, wantPublicEnv)
	}
	cb := h.called("certbot")
	if len(cb) != 1 {
		t.Fatalf("certbot calls: %v", cb)
	}
	for _, want := range []string{"certonly", "--standalone", "--non-interactive", "--agree-tos", "--register-unsafely-without-email", "-d panel.example.com", "--cert-name panel.example.com"} {
		if !strings.Contains(cb[0], want) {
			t.Errorf("certbot call lacks %q: %s", want, cb[0])
		}
	}
	if strings.Contains(cb[0], "--email") {
		t.Errorf("no email was given: %s", cb[0])
	}
	if !strings.Contains(h.out.String(), "no expiry or problem mails") {
		t.Errorf("the missing email is not explained:\n%s", h.out)
	}
	// The panel gets the certificate and key and nothing else is copied.
	if !strings.Contains(h.read(tlsCertPath), "BEGIN CERTIFICATE") || !strings.Contains(h.read(tlsKeyPath), "PRIVATE KEY") {
		t.Fatal("certificate and key were not installed")
	}
	st, err := os.Stat(filepath.Join(h.root, tlsKeyPath))
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("key mode: %v %v", st, err)
	}
	joined := strings.Join(h.calls, "\n")
	for _, want := range []string{"install -d -m 0750 -o root -g josjis /etc/josjis/tls", "chown root:josjis /etc/josjis/tls/privkey.pem", "chown root:josjis /etc/josjis/tls/fullchain.pem"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(h.root, tlsDir))
	if len(entries) != 2 {
		t.Errorf("the TLS folder must hold only the pair: %v", entries)
	}
	if len(h.fwCalls) != 1 || h.fwCalls[0] != "add 23456" {
		t.Errorf("firewall calls: %v (only the panel port may be opened)", h.fwCalls)
	}
}

func TestEnableWithEmailUsesItAndDoesNotRegisterWithout(t *testing.T) {
	h, e := goodHost(t)
	o := enableOpts()
	o.Email = "owner@example.com"
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	cb := h.called("certbot")[0]
	if !strings.Contains(cb, "--email owner@example.com") || strings.Contains(cb, "unsafely") {
		t.Errorf("%s", cb)
	}
	if strings.Contains(h.out.String(), "no expiry") {
		t.Errorf("an email was given:\n%s", h.out)
	}
	o.Email = "not an email"
	if err := enablePublic(e, o); err == nil {
		t.Error("a bad email was accepted")
	}
}

func TestEnableTouchesNothingWhenTheNameDoesNotPointHere(t *testing.T) {
	h, e := goodHost(t)
	h.dns[panelDomain] = []string{"18.140.1.2"}
	err := enablePublic(e, enableOpts())
	if err == nil || !strings.Contains(err.Error(), "18.140.1.2") || !strings.Contains(err.Error(), "15.232.145.55") || !strings.Contains(err.Error(), "--public-ip") {
		t.Fatalf("err: %v", err)
	}
	if len(h.called("certbot")) != 0 || len(h.fwCalls) != 0 {
		t.Fatalf("something ran: %v", h.calls)
	}
	if got := h.read(panelEnv); got != "JOSJIS_LISTEN=127.0.0.1:23456\n" {
		t.Fatalf("env changed: %q", got)
	}
	// A second address elsewhere is refused too: validation could pick it.
	h.dns[panelDomain] = []string{"15.232.145.55", "18.140.1.2"}
	if err := enablePublic(e, enableOpts()); err == nil || !strings.Contains(err.Error(), "18.140.1.2") {
		t.Fatalf("err: %v", err)
	}
}

func TestEnableExplainsAMissingRecordAndAPrivateAddress(t *testing.T) {
	h, e := goodHost(t)
	delete(h.dns, panelDomain)
	if err := enablePublic(e, enableOpts()); err == nil || !strings.Contains(err.Error(), "A record") {
		t.Fatalf("err: %v", err)
	}
	h.dns[panelDomain] = []string{"10.0.0.5"}
	h.local = append(h.local, "10.0.0.5")
	if err := enablePublic(e, enableOpts()); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("err: %v", err)
	}
	if len(h.called("certbot")) != 0 {
		t.Fatal("certbot ran")
	}
}

func TestEnableAcceptsASslipNameAndACloudAddressSeenFromOutside(t *testing.T) {
	// A name like 15-232-145-55.sslip.io resolves to the address in its label.
	h, e := newFakeHost(t)
	h.local = []string{"127.0.0.1", "15.232.145.55"}
	h.dns["15-232-145-55.sslip.io"] = []string{"15.232.145.55"}
	o := enableOpts()
	o.Domain = "15-232-145-55.sslip.io"
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.read(panelEnv), "--public-origin https://15-232-145-55.sslip.io:23456") {
		t.Fatalf("env: %s", h.read(panelEnv))
	}
	if h.pubCalls != 0 {
		t.Error("the internet was asked although DNS and the interface agree")
	}

	// A cloud server: only a private address on the interface, the public one is learned from outside.
	h2, e2 := newFakeHost(t)
	h2.local = []string{"127.0.0.1", "172.26.5.9"}
	h2.pubIP = "15.232.145.55"
	h2.dns[panelDomain] = []string{"15.232.145.55"}
	if err := enablePublic(e2, enableOpts()); err != nil {
		t.Fatalf("cloud case: %v", err)
	}
	// Offline and not told: refused, with the way out.
	h3, e3 := newFakeHost(t)
	h3.local = []string{"172.26.5.9"}
	h3.dns[panelDomain] = []string{"15.232.145.55"}
	if err := enablePublic(e3, enableOpts()); err == nil || !strings.Contains(err.Error(), "--public-ip") {
		t.Fatalf("err: %v", err)
	}
	o3 := enableOpts()
	o3.ExtraIPs = parseAddrs([]string{"15.232.145.55"})
	if err := enablePublic(e3, o3); err != nil {
		t.Fatalf("with --public-ip: %v", err)
	}
}

func TestSkipDNSCheckWarnsLoudlyAndGoesOn(t *testing.T) {
	h, e := goodHost(t)
	h.dns[panelDomain] = []string{"18.140.1.2"}
	o := enableOpts()
	o.SkipDNS = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "WARNING: --skip-dns-check") {
		t.Errorf("no warning:\n%s", h.out)
	}
}

func TestEnableStopsWhenPort80IsBusyAndTouchesNoService(t *testing.T) {
	h, e := goodHost(t)
	h.port80 = errors.New("address already in use")
	h.ssOut = "LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:((\"nginx\",pid=812,fd=6))\n"
	err := enablePublic(e, enableOpts())
	if err == nil || !strings.Contains(err.Error(), "port 80 is in use") || !strings.Contains(err.Error(), "nginx") || !strings.Contains(err.Error(), "no other service was touched") {
		t.Fatalf("err: %v", err)
	}
	if len(h.called("certbot")) != 0 || len(h.called("systemctl")) > 1 {
		t.Fatalf("commands ran: %v", h.calls)
	}
	if got := h.read(panelEnv); got != "JOSJIS_LISTEN=127.0.0.1:23456\n" {
		t.Fatalf("env changed: %q", got)
	}
	for _, c := range h.calls {
		if strings.Contains(c, "stop") || strings.Contains(c, "restart") {
			t.Fatalf("a service was touched: %s", c)
		}
	}
}

func TestEnableRequiresAnAdministrator(t *testing.T) {
	h, e := goodHost(t)
	h.admins = 0
	err := enablePublic(e, enableOpts())
	if err == nil || !strings.Contains(err.Error(), "init-admin") || !strings.Contains(err.Error(), "no web page") {
		t.Fatalf("err: %v", err)
	}
	if len(h.called("certbot")) != 0 {
		t.Fatal("certbot ran")
	}
	// A running panel needs one too, whatever the caller said.
	h.active = true
	o := enableOpts()
	o.RequireAdmin = false
	if err := enablePublic(e, o); err == nil {
		t.Fatal("went public with a running panel and no account")
	}
	// Setup before the first start may go on: nothing runs yet.
	h.active = false
	if err := enablePublic(e, o); err != nil {
		t.Fatalf("setup --public before the first start: %v", err)
	}
	if !strings.Contains(h.out.String(), "not running, so nothing is exposed yet") {
		t.Errorf("banner:\n%s", h.out)
	}
}

func TestEnableRefusesNonRootAndBadDomains(t *testing.T) {
	_, e := goodHost(t)
	e.IsUID = 1000
	if err := enablePublic(e, enableOpts()); err == nil {
		t.Fatal("ran without root")
	}
	for _, d := range []string{"", "localhost", "15.232.145.55", "*.example.com", "Panel.Example.com", "a b.example.com", "panel.example.com:8443", "-x.example.com", "panel_x.example.com"} {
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
	h, e := goodHost(t)
	h.active = true
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if len(h.called("systemctl restart")) != 1 {
		t.Fatalf("first run: %v", h.calls)
	}
	envAfter := h.read(panelEnv)
	h.calls, h.fwCalls = nil, nil
	h.fwState = "present"
	h.out.Reset()
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if len(h.called("certbot")) != 0 {
		t.Errorf("a second run ordered a certificate: %v", h.calls)
	}
	if len(h.called("systemctl restart")) != 0 {
		t.Errorf("a second run restarted the panel: %v", h.calls)
	}
	if h.read(panelEnv) != envAfter || envAfter != wantPublicEnv {
		t.Errorf("env changed: %q", h.read(panelEnv))
	}
	if !strings.Contains(h.out.String(), "already exists") || !strings.Contains(h.out.String(), "nothing was restarted") {
		t.Errorf("output:\n%s", h.out)
	}
	// The port stays the random one it had.
	if !strings.Contains(envAfter, "0.0.0.0:23456") {
		t.Error("port changed")
	}
}

func TestACertificateNearExpiryIsOrderedAgain(t *testing.T) {
	h, e := goodHost(t)
	soon, key := makePair(t, testNow.Add(5*24*time.Hour), panelDomain)
	h.write(filepath.Join(leLive, panelDomain, "fullchain.pem"), string(soon))
	h.write(filepath.Join(leLive, panelDomain, "privkey.pem"), string(key))
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if len(h.called("certbot")) != 1 {
		t.Fatalf("calls: %v", h.calls)
	}
}

func TestFirewallWithoutPort80IsExplained(t *testing.T) {
	h, e := goodHost(t)
	h.fwOn, h.fwOpen = true, map[int]bool{22: true}
	err := enablePublic(e, enableOpts())
	if err == nil || !strings.Contains(err.Error(), "port 80") || !strings.Contains(err.Error(), "Firewall") {
		t.Fatalf("err: %v", err)
	}
	if len(h.called("certbot")) != 0 {
		t.Fatal("certbot ran against a closed port")
	}
	h.fwOpen[80] = true
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
}

func TestCertbotIsInstalledFromAptOnlyWhenMissing(t *testing.T) {
	h, e := goodHost(t)
	h.certbot = false
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if len(h.called("env DEBIAN_FRONTEND=noninteractive apt-get install -y -q certbot")) != 1 {
		t.Fatalf("calls: %v", h.calls)
	}
	h2, e2 := goodHost(t)
	if err := enablePublic(e2, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if len(h2.called("env")) != 0 {
		t.Errorf("apt ran although certbot exists: %v", h2.calls)
	}
	h3, e3 := goodHost(t)
	h3.certbot, h3.apt = false, false
	if err := enablePublic(e3, enableOpts()); err == nil || !strings.Contains(err.Error(), "apt-get") {
		t.Fatalf("err: %v", err)
	}
}

func TestACertbotFailureLeavesThePanelAsItWas(t *testing.T) {
	h, e := goodHost(t)
	h.certbotE = errors.New("exit status 1")
	if err := enablePublic(e, enableOpts()); err == nil || !strings.Contains(err.Error(), "nothing about the panel was changed") {
		t.Fatalf("err: %v", err)
	}
	if got := h.read(panelEnv); got != "JOSJIS_LISTEN=127.0.0.1:23456\n" {
		t.Fatalf("env: %q", got)
	}
	if len(h.fwCalls) != 0 {
		t.Fatal("the firewall was opened without a certificate")
	}
}

func TestACertificateForAnotherNameIsNotInstalled(t *testing.T) {
	h, e := goodHost(t)
	other, key := makePair(t, testNow.Add(90*24*time.Hour), "other.example.com")
	h.write(filepath.Join(leLive, panelDomain, "fullchain.pem"), string(other))
	h.write(filepath.Join(leLive, panelDomain, "privkey.pem"), string(key))
	if err := enablePublic(e, enableOpts()); err == nil || !strings.Contains(err.Error(), "does not cover") {
		t.Fatalf("err: %v", err)
	}
	// A key that does not match.
	good, _ := makePair(t, testNow.Add(90*24*time.Hour), panelDomain)
	_, wrongKey := makePair(t, testNow.Add(90*24*time.Hour), panelDomain)
	h.write(filepath.Join(leLive, panelDomain, "fullchain.pem"), string(good))
	h.write(filepath.Join(leLive, panelDomain, "privkey.pem"), string(wrongKey))
	if err := enablePublic(e, enableOpts()); err == nil || !strings.Contains(err.Error(), "do not belong together") {
		t.Fatalf("err: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.root, tlsKeyPath)); err == nil {
		t.Fatal("a bad key was installed")
	}
}

func TestTheRenewalHookCopiesOnlyThisDomainsPair(t *testing.T) {
	h, e := goodHost(t)
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	hook := h.read(leHookPath)
	st, _ := os.Stat(filepath.Join(h.root, leHookPath))
	if st == nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("hook mode: %v", st)
	}
	for _, want := range []string{
		`[ "${RENEWED_LINEAGE:-}" = "/etc/letsencrypt/live/panel.example.com" ] || exit 0`,
		"install -m 0640 -o root -g josjis", "/etc/josjis/tls/privkey.pem", "/etc/josjis/tls/fullchain.pem", "install -d -m 0750 -o root -g josjis /etc/josjis/tls",
	} {
		if !strings.Contains(hook, want) {
			t.Errorf("hook lacks %q:\n%s", want, hook)
		}
	}
	for _, bad := range []string{"systemctl", "restart", "reload", "nginx", "rm "} {
		if strings.Contains(hook, bad) {
			t.Errorf("the hook must do nothing else, found %q:\n%s", bad, hook)
		}
	}
	if !strings.HasPrefix(hook, "#!/bin/sh\n") {
		t.Error("hook has no interpreter line")
	}
}

func TestEnableRefreshesAnOldUnitAndKeepsANewOne(t *testing.T) {
	h, e := goodHost(t)
	old := "[Service]\nExecStart=/usr/local/bin/josjis panel --listen ${JOSJIS_LISTEN} --data /var/lib/josjis\n"
	h.write(filepath.Join(unitsDir, panelUnit), old)
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.read(filepath.Join(unitsDir, panelUnit)), " $JOSJIS_EXTRA") {
		t.Fatal("the old unit was not refreshed")
	}
	if len(h.called("systemctl daemon-reload")) != 1 {
		t.Fatalf("calls: %v", h.calls)
	}
	h.calls = nil
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if len(h.called("systemctl daemon-reload")) != 0 {
		t.Errorf("a current unit was rewritten: %v", h.calls)
	}
}

func TestDisableRestoresLoopbackAndKeepsTheCertificate(t *testing.T) {
	h, e := goodHost(t)
	h.active = true
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	h.calls, h.fwCalls = nil, nil
	h.fwState = "removed"
	h.out.Reset()
	if err := disablePublic(e); err != nil {
		t.Fatal(err)
	}
	if got := h.read(panelEnv); got != "JOSJIS_LISTEN=127.0.0.1:23456\n" {
		t.Fatalf("env after disable: %q", got)
	}
	if strings.Contains(h.read(panelEnv), "EXTRA") {
		t.Fatal("the extra flags stayed")
	}
	if len(h.fwCalls) != 1 || h.fwCalls[0] != "remove 23456" {
		t.Errorf("firewall calls: %v", h.fwCalls)
	}
	if len(h.called("systemctl restart josjis-panel")) != 1 {
		t.Errorf("calls: %v", h.calls)
	}
	if !strings.Contains(h.read(filepath.Join(leLive, panelDomain, "fullchain.pem")), "BEGIN CERTIFICATE") {
		t.Error("the certbot certificate must stay")
	}
	if !strings.Contains(h.out.String(), "private again") || !strings.Contains(h.out.String(), "cloud provider") {
		t.Errorf("output:\n%s", h.out)
	}
	// Again: nothing to do and no restart.
	h.calls = nil
	if err := disablePublic(e); err != nil {
		t.Fatal(err)
	}
	if len(h.called("systemctl restart")) != 0 {
		t.Errorf("restart on a private panel: %v", h.calls)
	}
	// And the way back in works with the same port.
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	if h.read(panelEnv) != wantPublicEnv {
		t.Errorf("env after re-enable: %q", h.read(panelEnv))
	}
}

func TestStatusShowsModeUrlAndCertificateExpiry(t *testing.T) {
	h, e := goodHost(t)
	if err := statusPublic(e); err != nil || !strings.Contains(h.out.String(), "private (loopback only)") || !strings.Contains(h.out.String(), "127.0.0.1:23456") {
		t.Fatalf("private status:\n%s %v", h.out, err)
	}
	h.active = true
	if err := enablePublic(e, enableOpts()); err != nil {
		t.Fatal(err)
	}
	h.out.Reset()
	h.fwOn, h.fwOpen = true, map[int]bool{23456: true}
	if err := statusPublic(e); err != nil {
		t.Fatal(err)
	}
	out := h.out.String()
	for _, want := range []string{"PUBLIC", "https://panel.example.com:23456", "valid until 2027-03-04 (90 days)", "Panel:   running", "tcp 23456 is open", "certbot.timer is enabled"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	e.Now = func() time.Time { return testNow.Add(85 * 24 * time.Hour) }
	h.out.Reset()
	_ = statusPublic(e)
	if !strings.Contains(h.out.String(), "OVERDUE") {
		t.Errorf("a near expiry is not flagged:\n%s", h.out)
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
		t.Fatalf("the extra flags must be the unbraced $JOSJIS_EXTRA at the end (systemd splits it into words and drops it when unset): %s", exec)
	}
	// What systemd does with the line: ${VAR} is one word, $VAR is split into words and vanishes when empty or unset.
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
	with := expand(map[string]string{"JOSJIS_LISTEN": "0.0.0.0:23456", "JOSJIS_EXTRA": strings.TrimPrefix(strings.Split(wantPublicEnv, "\n")[1], "JOSJIS_EXTRA=")})
	joined := strings.Join(with, " ")
	for _, want := range []string{"--listen 0.0.0.0:23456", "--allow-public", "--tls-cert /etc/josjis/tls/fullchain.pem", "--allow-host panel.example.com:23456"} {
		if !strings.Contains(joined, want) {
			t.Errorf("with the variable lacks %q: %s", want, joined)
		}
	}
	if !strings.Contains(string(unit), "EnvironmentFile=-/etc/josjis/panel.env") {
		t.Error("the unit must read the environment file and not need it to exist")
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

func TestParsePublicFlags(t *testing.T) {
	o, err := parsePublicFlags("x", []string{"--domain", "Panel.Example.com", "--email", "a@b.co", "--skip-dns-check", "--public-ip", "1.2.3.4"})
	if err != nil || o.Domain != "panel.example.com" || o.Email != "a@b.co" || !o.SkipDNS || len(o.ExtraIPs) != 1 {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := parsePublicFlags("x", []string{"--public-ip", "nonsense"}); err == nil {
		t.Error("a bad address was accepted")
	}
	if _, err := parsePublicFlags("x", []string{"stray"}); err == nil {
		t.Error("a stray argument was accepted")
	}
}

func TestSetupPublicSetsEverythingUpBeforeTheFirstStart(t *testing.T) {
	e, _, root := fakeEnv(t)
	e.PickPort = func() (int, error) { return 23456, nil }
	h, pe := goodHost(t)
	h.root = root // the fake host works inside the setup's root
	h.admins = 0  // no administrator yet, as on a fresh install
	e.Public = &setupPublic{Env: pe, Opts: publicOpts{Domain: panelDomain}}
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/josjis/panel.env"))
	if string(b) != wantPublicEnv {
		t.Fatalf("env: %q", b)
	}
	out := e.Out.(*bytes.Buffer).String()
	for _, want := range []string{"THE PANEL IS NOW PUBLIC", "https://panel.example.com:23456", "init-admin", "not running, so nothing is exposed yet"} {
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
	if string(b) != wantPublicEnv {
		t.Fatalf("a repeated setup changed the env: %q", b)
	}
	if s := e2.Out.(*bytes.Buffer).String(); !strings.Contains(s, "public mode") || strings.Contains(s, "ssh -L") {
		t.Errorf("output:\n%s", s)
	}
}

func TestSetupPublicNeedsADomain(t *testing.T) {
	if err := runSetup([]string{"--public"}); err == nil || !strings.Contains(err.Error(), "--domain") {
		t.Fatalf("err: %v", err)
	}
	if err := runSetup([]string{"--domain", "x.example.com"}); err == nil || !strings.Contains(err.Error(), "--public") {
		t.Fatalf("err: %v", err)
	}
}
