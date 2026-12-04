package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"josjis/internal/actions"
	"josjis/internal/pubcert"
	"josjis/internal/store"
)

// The public mode is opt-in. The panel stays on loopback unless the owner runs
// `josjis public enable` (or `setup --public`). It then gets a certificate for the server's public
// IP address (Let's Encrypt, short-lived, made by Josjis itself over ACME: no certbot) or, for
// operators, for a domain name; the panel listens on all addresses on its own random port with
// TLS, that one port is opened in the host firewall if the project's firewall is on, and a daily
// systemd timer renews the certificate. See docs/public-mode.md.

const (
	tlsDir      = "/etc/josjis/tls"
	tlsCertPath = tlsDir + "/fullchain.pem"
	tlsKeyPath  = tlsDir + "/privkey.pem"
	acmeKeyPath = tlsDir + "/acme-account.key"
	statePath   = "/etc/josjis/public.json"
	panelUnit   = "josjis-panel.service"
	renewTimer  = "josjis-cert-renew.timer"
	dataDir     = "/var/lib/josjis"
	// A certificate that needs no renewal yet is reused, so a repeated run does not use up the
	// certificate authority's rate limits.
	issueTimeout = 4 * time.Minute
)

// publicEnv holds everything the public mode touches, so tests can use a temporary directory and
// fakes for the system.
type publicEnv struct {
	Root  string
	IsUID int
	Out   io.Writer
	// Force makes renew order a new certificate although the current one is not due (renew --force).
	Force bool
	// Run runs a command and shows its output; Output returns what it printed.
	Run    func(name string, args ...string) error
	Output func(name string, args ...string) (string, error)
	// LookupIP resolves a name through DNS.
	LookupIP func(host string) ([]netip.Addr, error)
	// LocalAddrs lists the addresses of the network interfaces.
	LocalAddrs func() []netip.Addr
	// Metadata asks the cloud provider's metadata service for the public address (IMDSv2).
	Metadata func() (netip.Addr, error)
	// PublicIP asks a public IP echo service which address this server is seen from. It is
	// called only after an explicit yes.
	PublicIP func() (netip.Addr, error)
	// Interactive says a person can be asked; Ask asks a question and returns the answer line.
	Interactive bool
	Ask         func(question string) (string, error)
	// Port80Free returns nil if nothing listens on port 80.
	Port80Free func() error
	// Standalone makes the listener used when port 80 is free (nil: the real one on port 80).
	Standalone func() pubcert.ChallengeServer
	// Probe asks this server's own port 80 for path with the Host header host and returns the
	// body: the check that the web server really passes the challenge to Josjis.
	Probe func(host, path string) (string, error)
	// Issue gets a certificate from the certificate authority, proving control through cs.
	Issue func(ctx context.Context, req pubcert.Request, cs pubcert.ChallengeServer) (*pubcert.Result, error)
	Now   func() time.Time
	Sleep func(time.Duration)
	// Firewall opens or closes the panel port in the project's firewall, if it is active.
	Firewall     func(port int, add bool) (string, error)
	FirewallInfo func() (bool, map[int]bool)
	// Admins counts the accounts in the panel's database.
	Admins func() (int, error)

	// The private-network modes (wireguard, tailscale) use these as well; see netaccess.go.
	// FirewallUDP opens or closes the WireGuard UDP port in the project's firewall if it is on.
	FirewallUDP func(port int, add bool) (string, error)
	// LookPath finds a program on the system's path.
	LookPath func(name string) (string, error)
	// Capture runs a command with the text on its standard input (may be empty) and returns its
	// standard output and error together. Secrets are given this way, never as arguments.
	Capture func(stdin, name string, args ...string) (string, error)
	// Outbound is the address the system uses for the internet (invalid if unknown).
	Outbound func() netip.Addr
	// UDPFree returns nil if nothing uses the UDP port; RandInt returns a random number in [0, n).
	UDPFree func(port int) error
	RandInt func(n int) int
	// Rand is the source of keys; nil means crypto/rand.
	Rand io.Reader
	// Getenv reads the environment of the caller (TS_AUTHKEY); nil means the real one.
	Getenv func(string) string
}

func (e publicEnv) path(p string) string { return filepath.Join(e.Root, p) }

func (e publicEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e publicEnv) say(format string, a ...any) { fmt.Fprintf(e.Out, format, a...) }

// publicOpts are the options of `public enable`.
type publicOpts struct {
	Domain string // empty: the server's public IP address
	Email  string // empty: no contact for the certificate authority
	// IPs are the addresses the owner says belong to this server (--ip). In IP mode exactly one
	// is the address to publish; in domain mode they help the DNS check.
	IPs     []netip.Addr
	SkipDNS bool
	// AllowLookup says yes to asking a public IP echo service without being asked.
	AllowLookup bool
	// SelfSigned goes straight to a self-signed certificate; FallbackSelfSigned uses one when
	// the certificate authority cannot be used (otherwise a person is asked, or it fails).
	SelfSigned, FallbackSelfSigned bool
	// RequireAdmin refuses to go on when no account exists yet.
	RequireAdmin bool
	// OnlyIfPublic refuses to turn a private panel public (changing the name only).
	OnlyIfPublic bool
	// NoRestart leaves restarting the panel to the caller; Quiet prints no banner; NoFallback
	// never takes a self-signed certificate (failures change nothing).
	NoRestart, Quiet, NoFallback bool
	// AllowStopWebServer lets Josjis stop the web server on port 80 for the seconds of the check
	// when it cannot work next to it, now and at every renewal (recorded in public.json).
	AllowStopWebServer bool
}

type publicResult struct {
	Changed bool
	Mode    string // ip or domain
	Name    string
	URL     string
	Cert    string // letsencrypt or self-signed
}

var (
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	emailRe  = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)
)

func validDomain(d string) error {
	if len(d) > 253 || !domainRe.MatchString(d) {
		return fmt.Errorf("%q is not a domain name Let's Encrypt can certify: use a lower case name such as panel.example.com (no address, no wildcard, no port)", d)
	}
	if _, err := netip.ParseAddr(d); err == nil {
		return errors.New("an IP address is not a name; leave the name out to use the server's address")
	}
	return nil
}

// validPublicIP refuses private and reserved addresses: nobody could reach them from the internet.
func validPublicIP(a netip.Addr) error {
	a = a.Unmap()
	if !publicRoutable(a) {
		return fmt.Errorf("%s is a private or reserved address: it cannot be reached from the internet and no certificate authority would issue for it. Use this server's public address.", a)
	}
	return nil
}

// publicState is /etc/josjis/public.json: what the public mode was set up as.
type publicState struct {
	Mode    string         `json:"mode"` // "ip", "domain" or "private"
	Name    string         `json:"name,omitempty"`
	IP      string         `json:"ip,omitempty"` // the server's public address, kept to go back to it
	Cert    string         `json:"cert,omitempty"`
	Email   string         `json:"email,omitempty"`
	Renewal *renewalRecord `json:"renewal,omitempty"`
	// AllowStopWebserver: the owner agreed (--allow-stop-webserver) that the web server on port 80
	// is stopped for the seconds of a check as a last resort, also by the renewal timer.
	AllowStopWebserver bool `json:"allow_stop_webserver,omitempty"`
}

type renewalRecord struct {
	Time  time.Time `json:"time"`
	OK    bool      `json:"ok"`
	Error string    `json:"error,omitempty"`
}

func (e publicEnv) readState() publicState {
	var s publicState
	if b, err := os.ReadFile(e.path(statePath)); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func (e publicEnv) writeState(s publicState) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return writeAtomic(e.path(statePath), append(b, '\n'), 0o644)
}

// panelCfg is the content of /etc/josjis/panel.env.
type panelCfg struct {
	Listen string   // JOSJIS_LISTEN
	Extra  string   // JOSJIS_EXTRA
	Other  []string // any other line, kept
}

func parsePanelEnv(text string) panelCfg {
	var c panelCfg
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "JOSJIS_LISTEN="):
			c.Listen = strings.TrimPrefix(line, "JOSJIS_LISTEN=")
		case strings.HasPrefix(line, "JOSJIS_EXTRA="):
			c.Extra = strings.TrimPrefix(line, "JOSJIS_EXTRA=")
		default:
			c.Other = append(c.Other, line)
		}
	}
	return c
}

func (c panelCfg) render() string {
	var b strings.Builder
	if c.Listen != "" {
		b.WriteString("JOSJIS_LISTEN=" + c.Listen + "\n")
	}
	if c.Extra != "" {
		b.WriteString("JOSJIS_EXTRA=" + c.Extra + "\n")
	}
	for _, l := range c.Other {
		b.WriteString(l + "\n")
	}
	return b.String()
}

// isPublic reports whether the panel is set to listen on all addresses with the public flags.
func (c panelCfg) isPublic() bool {
	return strings.Contains(c.Extra, "--allow-public") && !strings.HasPrefix(c.Listen, "127.")
}

// origin returns the --public-origin of the extra flags, or "".
func (c panelCfg) origin() string {
	f := strings.Fields(c.Extra)
	for i, w := range f {
		if w == "--public-origin" && i+1 < len(f) {
			return f[i+1]
		}
	}
	return ""
}

func publicExtra(host string, port int) string {
	hp := net.JoinHostPort(host, strconv.Itoa(port))
	return fmt.Sprintf("--allow-public --tls-cert %s --tls-key %s --public-origin https://%s --allow-host %s", tlsCertPath, tlsKeyPath, hp, hp)
}

func (e publicEnv) readPanelEnv() (panelCfg, bool) {
	b, err := os.ReadFile(e.path(panelEnv))
	if err != nil {
		return panelCfg{}, false
	}
	return parsePanelEnv(string(b)), true
}

// currentPort is the panel's port: the one in its environment file, 8888 for an install from
// before that file existed.
func (e publicEnv) currentPort() int {
	if c, ok := e.readPanelEnv(); ok {
		if p := portFromEnv("JOSJIS_LISTEN=" + c.Listen); p > 0 {
			return p
		}
	}
	return 8888
}

func (e publicEnv) panelActive() bool {
	return e.Run("systemctl", "is-active", "--quiet", "josjis-panel") == nil
}

func (e publicEnv) ask(q string) string {
	if !e.Interactive || e.Ask == nil {
		return ""
	}
	a, err := e.Ask(q)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(a)
}

func isYes(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "y" || s == "yes"
}

// resolveIP finds the public address to publish and gets the owner's confirmation. Order: an
// address given with --ip; the cloud's metadata service; an address on a network interface; and,
// only after an explicit yes, one request to a public IP echo service. A detected value is always
// shown and can be corrected. Without a person to ask, only --ip (or --allow-ip-lookup for the
// echo service) is accepted, because a wrong address is easy to publish and hard to notice.
func (e publicEnv) resolveIP(o publicOpts, st publicState, lookup func() bool) (netip.Addr, error) {
	if len(o.IPs) > 1 {
		return netip.Addr{}, errors.New("give one address with --ip: the panel is published at one address")
	}
	if len(o.IPs) == 1 {
		return o.IPs[0].Unmap(), validPublicIP(o.IPs[0])
	}
	if !e.Interactive && st.IP != "" && o.OnlyIfPublic {
		if a, err := netip.ParseAddr(st.IP); err == nil {
			return a, validPublicIP(a)
		}
	}
	var found netip.Addr
	var source string
	if e.Metadata != nil {
		if a, err := e.Metadata(); err == nil && a.IsValid() {
			found, source = a.Unmap(), "your cloud provider's metadata service"
		}
	}
	if !found.IsValid() {
		if sa := chooseServerAddr(e.LocalAddrs(), netip.Addr{}); sa.Public.IsValid() {
			found, source = sa.Public, "this server's network interface"
		}
	}
	if !found.IsValid() && lookup() && e.PublicIP != nil {
		if a, err := e.PublicIP(); err == nil && a.IsValid() {
			found, source = a.Unmap(), "checkip.amazonaws.com"
		} else {
			e.say("The address could not be looked up (%v).\n", err)
		}
	}
	if !e.Interactive {
		if found.IsValid() && source == "checkip.amazonaws.com" {
			e.say("This server's public address, as seen by checkip.amazonaws.com: %s\n", found)
			return found, validPublicIP(found)
		}
		if found.IsValid() {
			return netip.Addr{}, fmt.Errorf("this server's public address looks like %s (from %s) but nobody can confirm it here. Say so with --ip %s (or the right address)", found, source, found)
		}
		return netip.Addr{}, errors.New("this server's public address could not be found. Give it with --ip A.B.C.D (your provider's console shows it)")
	}
	for try := 0; try < 3; try++ {
		var ans string
		if found.IsValid() {
			ans = e.ask(fmt.Sprintf("This server's public address looks like %s (from %s). Press Enter to use it, or type the right address: ", found, source))
			if ans == "" || isYes(ans) {
				ans = found.String()
			}
		} else {
			ans = e.ask("This server's public address was not found on the server. Type it (your provider's console shows it): ")
		}
		a, err := netip.ParseAddr(ans)
		if err != nil {
			e.say("%q is not an IP address.\n", ans)
			found = netip.Addr{}
			continue
		}
		if err := validPublicIP(a); err != nil {
			e.say("%v\n", err)
			found = netip.Addr{}
			continue
		}
		return a.Unmap(), nil
	}
	return netip.Addr{}, errors.New("no usable public address given")
}

// checkDomain makes sure the name points at this server and nowhere else.
func (e publicEnv) checkDomain(domain string, known0 []netip.Addr, lookup func() bool) error {
	ips, err := e.LookupIP(domain)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("%s does not resolve to any address yet. Create an A record for it that points to this server's public address, wait a few minutes, and try again", domain)
	}
	known := map[netip.Addr]bool{}
	var local []netip.Addr
	for _, a := range e.LocalAddrs() {
		known[a.Unmap()] = true
		if publicRoutable(a.Unmap()) {
			local = append(local, a.Unmap())
		}
	}
	for _, a := range known0 {
		known[a.Unmap()] = true
	}
	var wrong, private []string
	var discovered []netip.Addr
	discoveryDone := false
	for _, ip := range ips {
		ip = ip.Unmap()
		if !publicRoutable(ip) {
			private = append(private, ip.String())
			continue
		}
		if known[ip] {
			continue
		}
		if !discoveryDone {
			discoveryDone = true
			if e.Metadata != nil {
				if a, err := e.Metadata(); err == nil && a.IsValid() {
					discovered = append(discovered, a.Unmap())
				}
			}
			if len(discovered) == 0 && e.PublicIP != nil && lookup() {
				if a, err := e.PublicIP(); err == nil && a.IsValid() {
					discovered = append(discovered, a.Unmap())
				}
			}
		}
		matched := false
		for _, d := range discovered {
			matched = matched || d == ip
		}
		if !matched {
			wrong = append(wrong, ip.String())
		}
	}
	if len(private) > 0 {
		return fmt.Errorf("%s points to %s, which is not a public address: Let's Encrypt could never reach it. Point the name at this server's public address", domain, strings.Join(private, ", "))
	}
	if len(wrong) > 0 {
		have := "none found"
		if len(local) > 0 {
			var s []string
			for _, a := range local {
				s = append(s, a.String())
			}
			have = strings.Join(s, ", ")
		}
		seen := ""
		if len(discovered) > 0 {
			seen = fmt.Sprintf("; seen from the internet as %s", discovered[0])
		}
		return fmt.Errorf("%s points to %s, which is not an address of this server (its public addresses: %s%s). Fix the DNS record and wait for it to spread, or, if this server's address is right but not visible here (a cloud with a private interface address), pass it with --ip ADDRESS", domain, strings.Join(wrong, ", "), have, seen)
	}
	return nil
}

// publicRoutable reports whether an address could be reached from the internet.
func publicRoutable(a netip.Addr) bool {
	if a.Is4() {
		return isPublicV4(a)
	}
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLinkLocalUnicast() && !a.Is4In6()
}

// installCert checks the pair and copies it to the folder the panel reads: root:josjis 0750, the
// key 0640 root:josjis. The panel loads a changed pair by itself.
func (e publicEnv) installCert(chain, key []byte, identifier string) error {
	if _, err := pubcert.CheckPair(chain, key, identifier); err != nil {
		return err
	}
	if err := e.Run("install", "-d", "-m", "0750", "-o", "root", "-g", svcUser, tlsDir); err != nil {
		return fmt.Errorf("creating %s: %w", tlsDir, err)
	}
	// The key first, so a reader never finds a new certificate beside the old key for long.
	if err := writeAtomic(e.path(tlsKeyPath), key, 0o640); err != nil {
		return err
	}
	if err := e.Run("chown", "root:"+svcUser, tlsKeyPath); err != nil {
		return err
	}
	if err := writeAtomic(e.path(tlsCertPath), chain, 0o644); err != nil {
		return err
	}
	return e.Run("chown", "root:"+svcUser, tlsCertPath)
}

// acmeFirewall checks the host firewall lets the certificate authority reach port 80, now and at
// every renewal. What is on port 80 is dealt with by issueCert (publicweb.go).
func (e publicEnv) acmeFirewall() error {
	if fwOn, fwOpen := e.FirewallInfo(); fwOn && !fwOpen[80] {
		return errors.New("the firewall of this server is on and does not open port 80 to everyone. Let's Encrypt checks the address through port 80, now and at every renewal. Open it (Firewall page: allow tcp 80)")
	}
	return nil
}

func selfSignedNotice(id, fp string) string {
	return fmt.Sprintf(`
SELF-SIGNED CERTIFICATE for %s
  SHA-256 fingerprint: %s
What this means: the connection to the panel is still encrypted, but no certificate authority
vouches that the address is really yours, so your browser will show a warning ("Your connection
is not private", "unknown issuer"). That is expected. Compare the fingerprint in the browser's
certificate details with the one above before you accept; if they match, you are talking to this
server. Anyone who can sit between you and the server could present another certificate, so do
not click through if the fingerprint differs. Get a trusted certificate later by running this
command again once port 80 is open.
`, id, fp)
}

// getCertificate returns the certificate for the identifier and how it was made.
func (e publicEnv) getCertificate(id string, o publicOpts) (kind string, chain, key []byte, err error) {
	self := func() (string, []byte, []byte, error) {
		c, k, fp, err := pubcert.SelfSigned(id, e.now())
		if err != nil {
			return "", nil, nil, err
		}
		e.say("%s", selfSignedNotice(id, fp))
		return "self-signed", c, k, nil
	}
	if o.SelfSigned {
		kind, chain, key, err = self()
		return
	}
	perr := e.acmeFirewall()
	if perr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), issueTimeout)
		defer cancel()
		var res *pubcert.Result
		pol := stopPolicy{Allow: o.AllowStopWebServer, Ask: e.Interactive && e.Ask != nil}
		if res, perr = e.issueCert(ctx, id, o.Email, pol); perr == nil {
			return "letsencrypt", res.ChainPEM, res.KeyPEM, nil
		}
	}
	if o.NoFallback {
		return "", nil, nil, fmt.Errorf("%v\nNothing was changed", perr)
	}
	e.say("\nA trusted certificate could not be obtained:\n  %v\n", perr)
	use := o.FallbackSelfSigned
	if !use {
		use = isYes(e.ask("Use a self-signed certificate instead? Your browser will warn about it (the fingerprint is shown). [y/N] "))
	}
	if !use {
		return "", nil, nil, fmt.Errorf("%v\nNo certificate was obtained and nothing was changed. Fix the problem and run this again, or add --fallback-self-signed to accept a self-signed certificate", perr)
	}
	return self()
}

// enablePublic makes the panel reachable over HTTPS, at the server's public IP address or, with a
// domain, at that name. It can be run again: whatever is already right is left as it is, and the
// panel is restarted only if something changed.
func enablePublic(e publicEnv, o publicOpts) error {
	_, err := enableCore(e, o)
	return err
}

func enableCore(e publicEnv, o publicOpts) (publicResult, error) {
	var zero publicResult
	if e.IsUID != 0 {
		return zero, errors.New("public mode must be set up as root (sudo)")
	}
	if o.Domain != "" {
		if err := validDomain(o.Domain); err != nil {
			return zero, usageError(err.Error())
		}
	}
	if o.Email != "" && !emailRe.MatchString(o.Email) {
		return zero, usageError(fmt.Sprintf("%q is not an email address", o.Email))
	}
	st := e.readState()
	cfg, _ := e.readPanelEnv()
	if o.OnlyIfPublic && (!cfg.isPublic() || (st.Mode != "ip" && st.Mode != "domain")) {
		return zero, errors.New("the panel is private: this only changes the name of a panel that is already public. Turn the public mode on from the server (sudo josjis public enable)")
	}
	port := e.currentPort()
	if port < 1024 {
		return zero, fmt.Errorf("the panel port %d is not usable", port)
	}
	active := e.panelActive()

	if o.RequireAdmin || active {
		n, err := e.Admins()
		if err != nil {
			return zero, fmt.Errorf("could not check for an administrator: %w", err)
		}
		if n == 0 {
			return zero, errors.New("there is no administrator yet, and the panel has no web page to create one: run\n  sudo -u josjis josjis init-admin --data /var/lib/josjis\nfirst, then run this again. Nobody should be able to reach a panel that has no account")
		}
	}

	asked, said := false, false
	lookup := func() bool {
		if !asked {
			asked = true
			said = o.AllowLookup || isYes(e.ask("Ask checkip.amazonaws.com (one HTTPS request, it sees only this server's address) which address this server has? [y/N] "))
		}
		return said
	}

	mode, id := "ip", ""
	var ip netip.Addr
	if o.Domain != "" {
		mode, id = "domain", o.Domain
		if o.SkipDNS {
			e.say("WARNING: --skip-dns-check: the name %s was NOT checked against this server. If it does not point here, Let's Encrypt will refuse (and count a failed attempt against its limits) or, worse, you will publish the panel under a name that leads elsewhere.\n\n", o.Domain)
		} else if err := e.checkDomain(o.Domain, append(append([]netip.Addr{}, o.IPs...), parseAddr(st.IP)...), lookup); err != nil {
			return zero, err
		}
		if len(o.IPs) == 1 {
			ip = o.IPs[0].Unmap()
		} else if st.IP != "" {
			ip = parseAddr(st.IP)[0]
		}
	} else {
		var err error
		if ip, err = e.resolveIP(o, st, lookup); err != nil {
			return zero, err
		}
		id = ip.String()
	}

	// A certificate that is right and not due is kept.
	kind := ""
	var chain, key []byte
	if b, err := os.ReadFile(e.path(tlsCertPath)); err == nil && st.Name == id && (st.Mode == mode) {
		if info, err := pubcert.Parse(b); err == nil && !pubcert.NeedsRenewal(info, e.now()) && info.SelfSigned == (st.Cert == "self-signed") && (o.SelfSigned == info.SelfSigned) {
			if _, cerr := pubcert.CheckPair(b, mustRead(e.path(tlsKeyPath)), id); cerr == nil {
				kind = st.Cert
				e.say("A certificate for %s already exists (valid until %s); it is reused.\n", id, info.NotAfter.UTC().Format("2006-01-02 15:04 UTC"))
			}
		}
	}
	if kind == "" {
		var err error
		if kind, chain, key, err = e.getCertificate(id, o); err != nil {
			return zero, err
		}
		if err := e.installCert(chain, key, id); err != nil {
			return zero, err
		}
	}

	// Another way of reaching the panel (WireGuard, Tailscale) is switched off cleanly first.
	if _, err := e.leaveNetworkModes("public"); err != nil {
		return zero, err
	}
	changed, err := e.ensureUnitAndEnv(port, id)
	if err != nil {
		return zero, err
	}
	next := publicState{Mode: mode, Name: id, Cert: kind, Email: o.Email, Renewal: st.Renewal, AllowStopWebserver: o.AllowStopWebServer}
	if mode == "domain" {
		next.Name = o.Domain
	}
	if ip.IsValid() {
		next.IP = ip.String()
	} else {
		next.IP = st.IP
	}
	if next.Email == "" {
		next.Email = st.Email
	}
	if kind != st.Cert || st.Name != next.Name || st.Mode != next.Mode {
		next.Renewal = nil
		changed = true
	}
	if err := e.writeState(next); err != nil {
		return zero, err
	}
	if err := e.Run("systemctl", "enable", "--now", renewTimer); err != nil {
		e.say("WARNING: the renewal timer could not be enabled (%v): the certificate will not renew by itself. Run: sudo systemctl enable --now %s\n", err, renewTimer)
	}

	fw, ferr := e.Firewall(port, true)
	fwLine := ""
	switch {
	case ferr != nil:
		fwLine = fmt.Sprintf("WARNING: the host firewall could not be updated: %v\n    Open tcp %d by hand.", ferr, port)
	case fw == "off":
		fwLine = "The host firewall of this project is off: nothing to open here."
	case fw == "added":
		fwLine = fmt.Sprintf("Opened tcp %d in the host firewall (only that port).", port)
	default:
		fwLine = fmt.Sprintf("tcp %d is already open in the host firewall.", port)
	}

	restarted := false
	if active && changed && !o.NoRestart {
		if err := e.Run("systemctl", "restart", "josjis-panel"); err != nil {
			return zero, fmt.Errorf("the settings are written but the panel did not restart: %w (look at: journalctl -u josjis-panel)", err)
		}
		restarted = true
	}
	url := "https://" + net.JoinHostPort(id, strconv.Itoa(port))
	if !o.Quiet {
		e.banner(url, port, kind, fwLine, active, restarted, mode == "domain", o.Email == "")
	}
	return publicResult{Changed: changed, Mode: mode, Name: next.Name, URL: url, Cert: kind}, nil
}

func mustRead(p string) []byte { b, _ := os.ReadFile(p); return b }

func parseAddr(s string) []netip.Addr {
	if a, err := netip.ParseAddr(s); err == nil {
		return []netip.Addr{a}
	}
	return nil
}

// ensureUnitAndEnv makes sure the units are current (the panel unit reads $JOSJIS_EXTRA, the
// renewal timer exists) and writes the environment file for the host; an empty host goes back to
// loopback. It reports whether anything was different.
func (e publicEnv) ensureUnitAndEnv(port int, host string) (bool, error) {
	changed := false
	if host != "" && (!unitAllowsExtra(e.path(filepath.Join(unitsDir, panelUnit))) || !fileExists(e.path(filepath.Join(unitsDir, "josjis-cert-renew.timer")))) {
		se := setupEnv{Root: e.Root, IsUID: e.IsUID, UnitsOnly: true, Out: e.Out, Run: e.Run}
		if err := refreshUnits(se); err != nil {
			return false, fmt.Errorf("updating the systemd units: %w", err)
		}
		changed = true
	}
	cur, _ := e.readPanelEnv()
	next := cur
	if host != "" {
		next.Listen = fmt.Sprintf("0.0.0.0:%d", port)
		next.Extra = publicExtra(host, port)
	} else {
		next.Listen = fmt.Sprintf("127.0.0.1:%d", port)
		next.Extra = ""
	}
	if next.render() != cur.render() {
		if err := writeAtomic(e.path(panelEnv), []byte(next.render()), 0o644); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// unitAllowsExtra reports whether the installed panel unit passes $JOSJIS_EXTRA to the panel.
// It must be the unbraced form: systemd splits $VAR into words and drops it when it is unset.
func unitAllowsExtra(file string) bool {
	b, err := os.ReadFile(file)
	return err == nil && strings.Contains(string(b), " $JOSJIS_EXTRA")
}

func (e publicEnv) banner(url string, port int, kind, fwLine string, active, restarted, domain, noEmail bool) {
	e.say(`
=====================================================================
  THE PANEL IS NOW PUBLIC:  %[1]s
=====================================================================
What is exposed: the panel's sign-in page and API, to the whole internet, on port %[2]d (HTTPS
only). The control of this server is behind that login.

  * Two-factor authentication is mandatory: every account needs its authenticator code.
    Add a passkey too (Settings, see docs/passkeys.md) and use a long, unique password.
  * Keep the panel updated (Settings, Updates): it is now on the internet.
  * Wrong passwords are limited and locks are per source address; see docs/security.md,
    "Public exposure".
  * %[3]s
  * Open tcp %[2]d and tcp 80 in your cloud provider's firewall too (Lightsail firewall, EC2
    security group): it is not part of this server and was not touched. Port 80 is used for a few
    seconds by the certificate renewal.
  * Command line on this server: JOSJIS_URL=%[1]s josjis status
  * Go back to private: sudo josjis public disable
  * See the state at any time: josjis public status
`, url, port, fwLine)
	switch {
	case kind == "self-signed":
		e.say("  * The certificate is SELF-SIGNED (see the fingerprint above): expect a browser warning.\n")
	case !domain:
		e.say("  * The certificate is for the IP address, issued by Let's Encrypt for about 6 days and renewed\n    automatically every day by %s (when less than 2 days remain). If a renewal fails the old\n    certificate stays until it expires; `josjis public status` says so.\n    By using it you accept Let's Encrypt's subscriber agreement.\n", renewTimer)
	default:
		e.say("  * The certificate is for the name, issued by Let's Encrypt and renewed automatically by %s\n    (when less than 30 days remain). By using it you accept Let's Encrypt's subscriber agreement.\n", renewTimer)
	}
	if noEmail && kind != "self-signed" {
		e.say("  * No email was given: Let's Encrypt will send no expiry or problem mails.\n")
	}
	switch {
	case restarted:
		e.say("\nThe panel was restarted with the new settings.\n")
	case active:
		e.say("\nThe panel is already set up this way; nothing was restarted.\n")
	default:
		e.say("\nThe panel is not running, so nothing is exposed yet. Start it when the administrator exists:\n  sudo -u josjis josjis init-admin --data /var/lib/josjis     (if you have not yet)\n  sudo systemctl enable --now josjis-agent josjis-panel\n")
	}
}

// disablePublic goes back to loopback. The certificate files stay; renewal stops.
func disablePublic(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	cur, ok := e.readPanelEnv()
	port := e.currentPort()
	if !ok || !cur.isPublic() {
		if ok && cur.Listen != "" && !strings.HasPrefix(cur.Listen, "127.") {
			e.say("The public mode is not on: the panel listens on %s, a private network (see: josjis access status). Nothing changed.\n", cur.Listen)
			return nil
		}
		e.say("The panel is already private (127.0.0.1:%d). Nothing changed.\n", port)
		_, _ = e.Firewall(port, false) // a rule left by an earlier public mode
		return nil
	}
	changed, err := e.ensureUnitAndEnv(port, "")
	if err != nil {
		return err
	}
	st := e.readState()
	st.Mode, st.Renewal = "private", nil
	if err := e.writeState(st); err != nil {
		return err
	}
	_ = e.Run("systemctl", "disable", "--now", renewTimer)
	fw, ferr := e.Firewall(port, false)
	fwLine := ""
	switch {
	case ferr != nil:
		fwLine = fmt.Sprintf("WARNING: could not close tcp %d in the host firewall: %v. Close it by hand.", port, ferr)
	case fw == "removed":
		fwLine = fmt.Sprintf("Closed tcp %d in the host firewall.", port)
	}
	if e.panelActive() && changed {
		if err := e.Run("systemctl", "restart", "josjis-panel"); err != nil {
			return fmt.Errorf("the settings are written but the panel did not restart: %w", err)
		}
		e.say("The panel was restarted.\n")
	}
	e.say("The panel is private again: it listens on 127.0.0.1:%d only. Reach it with:\n  ssh -L %[1]d:127.0.0.1:%[1]d USER@SERVER-IP   then   http://127.0.0.1:%[1]d\n", port)
	if fwLine != "" {
		e.say("%s\n", fwLine)
	}
	e.say("Close tcp %d in your cloud provider's firewall too. The certificate files stay in %s but are no longer renewed.\n", port, tlsDir)
	return nil
}

// renewPublic renews the certificate when it is due. Up to three tries; a failure keeps the old
// certificate and is recorded for `public status`.
func renewPublic(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	st := e.readState()
	if st.Mode != "ip" && st.Mode != "domain" {
		e.say("The public mode is off: nothing to renew.\n")
		return nil
	}
	e.recoverACME() // a temporary block an earlier, killed run left in a web server
	b, err := os.ReadFile(e.path(tlsCertPath))
	var info pubcert.Info
	if err == nil {
		info, err = pubcert.Parse(b)
	}
	if err == nil && !e.Force && !pubcert.NeedsRenewal(info, e.now()) {
		e.say("The certificate for %s is valid until %s: no renewal needed yet.\n", st.Name, info.NotAfter.UTC().Format("2006-01-02 15:04 UTC"))
		return nil
	}
	if err != nil {
		e.say("The current certificate cannot be read (%v); getting a new one.\n", err)
	}
	record := func(ok bool, msg string) {
		st.Renewal = &renewalRecord{Time: e.now(), OK: ok, Error: msg}
		_ = e.writeState(st)
	}
	var last error
	backoff := []time.Duration{0, 30 * time.Second, 2 * time.Minute}
	for i, wait := range backoff {
		if wait > 0 && e.Sleep != nil {
			e.Sleep(wait)
		}
		e.say("Renewal attempt %d of %d for %s...\n", i+1, len(backoff), st.Name)
		if st.Cert == "self-signed" {
			c, k, fp, serr := pubcert.SelfSigned(st.Name, e.now())
			if serr == nil {
				serr = e.installCert(c, k, st.Name)
			}
			if serr == nil {
				e.say("New self-signed certificate; its SHA-256 fingerprint is %s (it changed: the browser will ask again).\n", fp)
				record(true, "")
				return nil
			}
			last = serr
			continue
		}
		if last = e.acmeFirewall(); last == nil {
			ctx, cancel := context.WithTimeout(context.Background(), issueTimeout)
			var res *pubcert.Result
			// Unattended: a web server is stopped only if the owner agreed to that at enable time.
			res, last = e.issueCert(ctx, st.Name, st.Email, stopPolicy{Allow: st.AllowStopWebserver})
			cancel()
			if last == nil {
				if last = e.installCert(res.ChainPEM, res.KeyPEM, st.Name); last == nil {
					e.say("Renewed: valid until %s. The panel loads it by itself within a minute.\n", res.NotAfter.UTC().Format("2006-01-02 15:04 UTC"))
					record(true, "")
					return nil
				}
			}
		}
		e.say("Attempt %d failed: %v\n", i+1, last)
	}
	record(false, last.Error())
	left := "an unknown time"
	if info.NotAfter.After(e.now()) {
		left = fmt.Sprintf("until %s", info.NotAfter.UTC().Format("2006-01-02 15:04 UTC"))
	} else if !info.NotAfter.IsZero() {
		left = "(it has ALREADY EXPIRED)"
	}
	return fmt.Errorf("the certificate for %s could not be renewed: %v\nThe old certificate stays in use %s. Fix the problem (port 80 open, also in the cloud firewall; a web server on port 80 must be nginx, Apache or Caddy) and run: sudo josjis public renew", st.Name, last, left)
}

// addressStatus is the answer of `public status --json` and of GET /api/v1/panel/address.
type addressStatus struct {
	Mode        string           `json:"mode"` // private, ip or domain
	URL         string           `json:"url"`
	Name        string           `json:"name"`
	IP          string           `json:"ip"`
	Port        int              `json:"port"`
	Certificate certStatus       `json:"certificate"`
	Renewal     renewalStatus    `json:"renewal"`
	Candidate   *candidateStatus `json:"candidate,omitempty"`
}

type certStatus struct {
	Kind        string `json:"kind"` // letsencrypt, self-signed or none
	For         string `json:"for"`  // ip, name or ""
	ValidUntil  string `json:"valid_until"`
	DaysLeft    int    `json:"days_left"`
	HoursLeft   int    `json:"hours_left"`
	RenewalDue  bool   `json:"renewal_due"`
	Fingerprint string `json:"fingerprint_sha256"`
}

type renewalStatus struct {
	Result       string `json:"result"` // ok, failed or never
	LastAttempt  string `json:"last_attempt"`
	Error        string `json:"error"`
	TimerEnabled bool   `json:"timer_enabled"`
	Note         string `json:"note"`
}

type candidateStatus struct {
	Name         string `json:"name"`
	ResolvesHere bool   `json:"resolves_here"`
	Reason       string `json:"reason"`
}

func (e publicEnv) status(candidate string) addressStatus {
	port := e.currentPort()
	cfg, _ := e.readPanelEnv()
	st := e.readState()
	out := addressStatus{Mode: "private", Port: port, IP: st.IP, Certificate: certStatus{Kind: "none"}, Renewal: renewalStatus{Result: "never"}}
	if cfg.isPublic() && (st.Mode == "ip" || st.Mode == "domain") {
		out.Mode, out.Name, out.URL = st.Mode, st.Name, cfg.origin()
	} else if cfg.isPublic() {
		out.Mode, out.URL = "domain", cfg.origin() // set up by hand
	}
	if b, err := os.ReadFile(e.path(tlsCertPath)); err == nil {
		if info, err := pubcert.Parse(b); err == nil {
			c := &out.Certificate
			c.Kind = "letsencrypt"
			if info.SelfSigned {
				c.Kind = "self-signed"
			}
			c.For = "name"
			if info.IsIP() {
				c.For = "ip"
			}
			left := info.NotAfter.Sub(e.now())
			c.ValidUntil = info.NotAfter.UTC().Format(time.RFC3339)
			c.DaysLeft, c.HoursLeft = int(left.Hours()/24), int(left.Hours())
			c.RenewalDue = pubcert.NeedsRenewal(info, e.now())
			c.Fingerprint = info.Fingerprint
		}
	}
	if st.Renewal != nil {
		r := &out.Renewal
		r.LastAttempt, r.Error = st.Renewal.Time.UTC().Format(time.RFC3339), st.Renewal.Error
		r.Result = "failed"
		if st.Renewal.OK {
			r.Result = "ok"
		}
	}
	out.Renewal.TimerEnabled = e.Run("systemctl", "is-enabled", "--quiet", renewTimer) == nil
	if out.Renewal.Result == "failed" && out.Certificate.Kind != "none" {
		if out.Certificate.HoursLeft > 0 {
			out.Renewal.Note = fmt.Sprintf("The last renewal failed; the old certificate stays in use until %s.", out.Certificate.ValidUntil)
		} else {
			out.Renewal.Note = "The last renewal failed and the certificate HAS EXPIRED: browsers refuse the panel until a renewal works (sudo josjis public renew)."
		}
	}
	if candidate != "" {
		cs := &candidateStatus{Name: candidate}
		if err := validDomain(candidate); err != nil {
			cs.Reason = err.Error()
		} else if err := e.checkDomain(candidate, parseAddr(st.IP), func() bool { return false }); err != nil {
			cs.Reason = err.Error()
		} else {
			cs.ResolvesHere = true
		}
		out.Candidate = cs
	}
	return out
}

// statusPublic prints the state for a person.
func statusPublic(e publicEnv, candidate string) error {
	s := e.status(candidate)
	if s.Mode == "private" {
		e.say("Mode:    private (loopback only)\nListens: 127.0.0.1:%d\nTurn on the public mode: sudo josjis public enable   (docs/public-mode.md)\n", s.Port)
	} else {
		e.say("Mode:    PUBLIC (%s)\nURL:     %s\n", map[string]string{"ip": "IP address", "domain": "domain name"}[s.Mode], s.URL)
	}
	c := s.Certificate
	switch c.Kind {
	case "none":
		e.say("Certificate: none found\n")
	default:
		what := map[string]string{"letsencrypt": "Let's Encrypt", "self-signed": "SELF-SIGNED (browser warning; fingerprint " + c.Fingerprint + ")"}[c.Kind]
		e.say("Certificate: %s for the %s, valid until %s (%d days, %d hours)\n", what, c.For, c.ValidUntil, c.DaysLeft, c.HoursLeft)
		if c.HoursLeft <= 0 {
			e.say("             EXPIRED\n")
		} else if c.RenewalDue {
			e.say("             renewal is due: sudo josjis public renew\n")
		}
	}
	switch s.Renewal.Result {
	case "never":
		e.say("Last renewal: none yet\n")
	default:
		e.say("Last renewal: %s at %s %s\n", s.Renewal.Result, s.Renewal.LastAttempt, s.Renewal.Error)
	}
	if s.Renewal.Note != "" {
		e.say("             %s\n", s.Renewal.Note)
	}
	if s.Mode != "private" {
		if e.panelActive() {
			e.say("Panel:   running\n")
		} else {
			e.say("Panel:   not running\n")
		}
		on, open := e.FirewallInfo()
		switch {
		case !on:
			e.say("Firewall: the host firewall of this project is off\n")
		case open[s.Port] && open[80]:
			e.say("Firewall: tcp %d and tcp 80 are open\n", s.Port)
		default:
			e.say("Firewall: ON and tcp %d / tcp 80 are NOT both open (renewal needs port 80)\n", s.Port)
		}
		if s.Renewal.TimerEnabled {
			e.say("Renewal: %s is enabled\n", renewTimer)
		} else {
			e.say("Renewal: %s is NOT enabled: the certificate will not renew by itself\n", renewTimer)
		}
	}
	if s.Candidate != nil {
		if s.Candidate.ResolvesHere {
			e.say("Name %s points to this server.\n", s.Candidate.Name)
		} else {
			e.say("Name %s: %s\n", s.Candidate.Name, s.Candidate.Reason)
		}
	}
	return nil
}

type setNameResult struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Changed bool   `json:"changed"`
	Mode    string `json:"mode,omitempty"`
	Name    string `json:"name,omitempty"`
	URL     string `json:"url,omitempty"`
	Cert    string `json:"certificate,omitempty"`
}

// setName changes the name of a panel that is already public: to a domain, or back to the IP
// address. It never turns a private panel public, never restarts the panel (the caller does,
// after its answer is sent), and changes nothing if the certificate cannot be had.
func setName(e publicEnv, name string, backToIP bool) setNameResult {
	e.Interactive = false
	e.Out = io.Discard
	o := publicOpts{Domain: name, OnlyIfPublic: true, NoRestart: true, Quiet: true, NoFallback: true}
	if backToIP {
		o.Domain = ""
		st := e.readState()
		a, err := netip.ParseAddr(st.IP)
		if err != nil {
			return setNameResult{Error: "this panel does not know the server's public address (it was set up by name). Run on the server: sudo josjis public enable --ip A.B.C.D"}
		}
		o.IPs = []netip.Addr{a}
		o.Email = st.Email
	} else {
		o.Email = e.readState().Email
	}
	o.AllowStopWebServer = e.readState().AllowStopWebserver // unattended: only what the owner recorded
	res, err := enableCore(e, o)
	if err != nil {
		return setNameResult{Error: err.Error()}
	}
	return setNameResult{OK: true, Changed: res.Changed, Mode: res.Mode, Name: res.Name, URL: res.URL, Cert: res.Cert}
}

// runPublic is `josjis public enable|disable|status|renew|set-name`.
func runPublic(args []string) error {
	if len(args) == 0 {
		return usageError("usage: josjis public enable [--ip A.B.C.D | --domain NAME] [--email ADDRESS] | disable | status [--json] | renew")
	}
	sub, rest := args[0], args[1:]
	e := realPublicEnv()
	switch sub {
	case "enable":
		o, err := parsePublicFlags("public enable", rest)
		if err != nil {
			return err
		}
		o.RequireAdmin = true
		return enablePublic(e, o)
	case "disable":
		return disablePublic(e)
	case "renew":
		fs := flag.NewFlagSet("public renew", flag.ContinueOnError)
		force := fs.Bool("force", false, "renew now even though the certificate is not due (Let's Encrypt limits duplicate orders to a few per week: use it only to test)")
		if err := fs.Parse(rest); err != nil {
			return usageError(err.Error())
		}
		e.Force = *force
		return renewPublic(e)
	case "status":
		fs := flag.NewFlagSet("public status", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the state as JSON")
		cand := fs.String("check-name", "", "also say whether this name points to this server")
		if err := fs.Parse(rest); err != nil {
			return usageError(err.Error())
		}
		if *asJSON {
			b, _ := json.Marshal(e.status(strings.ToLower(*cand)))
			fmt.Println(string(b))
			return nil
		}
		return statusPublic(e, strings.ToLower(*cand))
	case "set-name":
		// Run by the agent in a throwaway root unit: it has network access, the agent does not.
		fs := flag.NewFlagSet("public set-name", flag.ContinueOnError)
		name := fs.String("name", "", "the new domain name")
		back := fs.Bool("ip", false, "go back to the server's IP address")
		if err := fs.Parse(rest); err != nil {
			return usageError(err.Error())
		}
		if (*name == "") == !*back {
			return usageError("give --name NAME or --ip")
		}
		b, _ := json.Marshal(setName(e, strings.ToLower(*name), *back))
		fmt.Println(string(b))
		return nil
	}
	return usageError("unknown public command " + sub)
}

type ipList []netip.Addr

func (l *ipList) String() string { return fmt.Sprint([]netip.Addr(*l)) }
func (l *ipList) Set(v string) error {
	a, err := netip.ParseAddr(v)
	if err != nil {
		return err
	}
	*l = append(*l, a)
	return nil
}

type publicFlagSet struct {
	domain, email                                    *string
	skipDNS, lookup, selfSigned, fallback, allowStop *bool
	ips                                              *ipList
}

// registerPublicFlags registers the flags the public mode takes. Without --domain the panel is
// published at the server's public IP address.
func registerPublicFlags(fs *flag.FlagSet, withDomain bool) publicFlagSet {
	var f publicFlagSet
	f.domain = new(string)
	if withDomain {
		f.domain = fs.String("domain", "", "operators: publish at this name instead of the IP address (it must point to this server)")
	}
	f.email = fs.String("email", "", "contact address for Let's Encrypt's expiry mails (optional)")
	f.skipDNS = fs.Bool("skip-dns-check", false, "DANGEROUS: do not check that the name points to this server")
	f.lookup = fs.Bool("allow-ip-lookup", false, "without asking, let Josjis ask checkip.amazonaws.com for this server's public address when nothing else finds it")
	f.selfSigned = fs.Bool("self-signed", false, "use a self-signed certificate (browser warning, fingerprint shown) instead of Let's Encrypt")
	f.fallback = fs.Bool("fallback-self-signed", false, "if Let's Encrypt cannot be used, take a self-signed certificate without asking")
	f.allowStop = fs.Bool("allow-stop-webserver", false, "last resort when nginx, Apache or Caddy on port 80 cannot be worked next to: allow stopping it for the seconds of each Let's Encrypt check (also at renewals; the sites it serves are down meanwhile)")
	f.ips = &ipList{}
	fs.Var(f.ips, "ip", "this server's public address (default: detected and confirmed; required when nobody can be asked). With --domain: an address of this server not visible on its interfaces. Alias: --public-ip")
	fs.Var(f.ips, "public-ip", "same as --ip")
	return f
}

func (f publicFlagSet) opts() (publicOpts, error) {
	o := publicOpts{Domain: strings.ToLower(strings.TrimSpace(*f.domain)), Email: strings.TrimSpace(*f.email), SkipDNS: *f.skipDNS,
		AllowLookup: *f.lookup, AllowStopWebServer: *f.allowStop, SelfSigned: *f.selfSigned, FallbackSelfSigned: *f.fallback, IPs: *f.ips}
	return o, nil
}

func parsePublicFlags(name string, args []string) (publicOpts, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	f := registerPublicFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return publicOpts{}, usageError(err.Error())
	}
	if fs.NArg() > 0 {
		return publicOpts{}, usageError("unexpected argument " + fs.Arg(0))
	}
	return f.opts()
}

// realPublicEnv is the environment on a real server.
func realPublicEnv() publicEnv {
	runEnv := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
	e := publicEnv{
		IsUID: os.Geteuid(), Out: os.Stdout, Now: time.Now, Sleep: time.Sleep,
		Run: func(name string, a ...string) error {
			c := exec.Command(name, a...)
			c.Env = runEnv
			if name == "systemctl" && len(a) > 0 && (a[0] == "is-active" || a[0] == "is-enabled") {
				return c.Run()
			}
			c.Stdout, c.Stderr = os.Stderr, os.Stderr
			return c.Run()
		},
		Output: func(name string, a ...string) (string, error) {
			c := exec.Command(name, a...)
			c.Env = runEnv
			out, err := c.Output()
			return string(out), err
		},
		LookupIP: func(host string) ([]netip.Addr, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		LocalAddrs: interfaceAddrs,
		Metadata: func() (netip.Addr, error) {
			return metadataIP(&http.Client{Timeout: 2 * time.Second}, "http://169.254.169.254")
		},
		PublicIP: discoverPublicIP,
		Port80Free: func() error {
			l, err := net.Listen("tcp", ":80")
			if err != nil {
				return err
			}
			return l.Close()
		},
		Probe: probePort80,
		Issue: func(ctx context.Context, req pubcert.Request, cs pubcert.ChallengeServer) (*pubcert.Result, error) {
			cl, err := pubcert.NewClient(acmeKeyPath, pubcert.LetsEncryptDirectory)
			if err != nil {
				return nil, err
			}
			return pubcert.Issue(ctx, cl, cs, req)
		},
		Firewall: func(port int, add bool) (string, error) {
			return actions.FirewallPanelPort(context.Background(), realActionsEnv(), port, add)
		},
		FirewallInfo: func() (bool, map[int]bool) { return actions.FirewallPortInfo(realActionsEnv()) },
		Admins:       countAccounts,
		FirewallUDP: func(port int, add bool) (string, error) {
			return actions.FirewallWireGuardPort(context.Background(), realActionsEnv(), port, add)
		},
		LookPath: exec.LookPath,
		Capture: func(stdin, name string, a ...string) (string, error) {
			c := exec.Command(name, a...)
			c.Env = runEnv
			c.Stdin = strings.NewReader(stdin)
			out, err := c.CombinedOutput()
			return string(out), err
		},
		Outbound: outboundAddr,
		UDPFree: func(port int) error {
			l, err := net.ListenPacket("udp", fmt.Sprintf(":%d", port))
			if err != nil {
				return err
			}
			return l.Close()
		},
		Getenv: os.Getenv,
	}
	if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		tty.Close()
		e.Interactive = true
		e.Ask = ttyAsk
	}
	return e
}

// ttyAsk asks a question on the terminal itself, so it works when the installer is piped from curl.
func ttyAsk(q string) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer tty.Close()
	fmt.Fprint(tty, q)
	line, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func realActionsEnv() *actions.Env {
	return &actions.Env{Run: actions.SystemRunner{}, Files: actions.DefaultFS()}
}

// metadataIP asks the cloud metadata service (AWS style, also Lightsail) for the public IPv4
// address, with the IMDSv2 token flow. It is a link-local request that never leaves the server.
func metadataIP(c *http.Client, base string) (netip.Addr, error) {
	req, err := http.NewRequest(http.MethodPut, base+"/latest/api/token", nil)
	if err != nil {
		return netip.Addr{}, err
	}
	req.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	resp, err := c.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	tok, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || len(tok) == 0 {
		return netip.Addr{}, errors.New("no metadata service")
	}
	req, err = http.NewRequest(http.MethodGet, base+"/latest/meta-data/public-ipv4", nil)
	if err != nil {
		return netip.Addr{}, err
	}
	req.Header.Set("X-aws-ec2-metadata-token", strings.TrimSpace(string(tok)))
	resp, err = c.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil || resp.StatusCode != 200 {
		return netip.Addr{}, errors.New("the metadata service has no public address")
	}
	return netip.ParseAddr(strings.TrimSpace(string(b)))
}

// discoverPublicIP asks checkip.amazonaws.com which address this server is seen from. It is a
// plain HTTPS request without any data about this server, made only after an explicit yes.
func discoverPublicIP() (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://checkip.amazonaws.com", nil)
	if err != nil {
		return netip.Addr{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return netip.Addr{}, err
	}
	return netip.ParseAddr(strings.TrimSpace(string(b)))
}

// countAccounts counts the accounts in the panel's database. It runs the installed program as the
// service user, so root never creates database files the panel could not use afterwards.
func countAccounts() (int, error) {
	if _, err := os.Stat(filepath.Join(dataDir, "panel.db")); err != nil {
		return 0, nil // nothing was ever created
	}
	c := exec.Command("runuser", "-u", svcUser, "--", binPath, "count-users", "--data", dataDir)
	c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
	out, err := c.Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// runCountUsers prints how many accounts exist. Used by `public enable` through runuser.
func runCountUsers(args []string) error {
	fs := flag.NewFlagSet("count-users", flag.ContinueOnError)
	data := fs.String("data", dataDir, "data directory")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	dbPath := filepath.Join(*data, "panel.db")
	if err := mayOpenDatabase(dbPath); err != nil {
		return err
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	n, err := db.CountUsers(context.Background())
	if err != nil {
		return err
	}
	fmt.Println(n)
	return nil
}

// probePort80 asks this server's own port 80 for the challenge path, with the panel's name as the
// Host, the way the certificate authority will (but over the loopback address).
func probePort80(host, path string) (string, error) {
	addr := "127.0.0.1:80"
	if isIPv6(host) {
		addr = "[::1]:80"
	}
	c := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		return "", err
	}
	req.Host = hostToken(host)
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("it answered %s", resp.Status)
	}
	return string(b), nil
}
