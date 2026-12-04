package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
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
	"josjis/internal/store"
)

// The public mode is opt-in. The panel stays on loopback unless the owner runs
// `josjis public enable` (or `setup --public`), which gets a Let's Encrypt certificate for a
// domain of this server, makes the panel listen on all addresses on its own random port with TLS,
// and opens that one port in the host firewall if the project's firewall is on. See
// docs/public-mode.md.

const (
	tlsDir      = "/etc/josjis/tls"
	tlsCertPath = tlsDir + "/fullchain.pem"
	tlsKeyPath  = tlsDir + "/privkey.pem"
	leLive      = "/etc/letsencrypt/live"
	leHookPath  = "/etc/letsencrypt/renewal-hooks/deploy/josjis-panel"
	panelUnit   = "josjis-panel.service"
	dataDir     = "/var/lib/josjis"
	// A certificate with more than this left is reused, so a repeated run does not spend a
	// Let's Encrypt order (they are rate limited).
	reuseCertFor = 30 * 24 * time.Hour
)

// publicEnv holds everything the public mode touches, so tests can use a temporary directory and
// fakes for the system.
type publicEnv struct {
	Root  string
	IsUID int
	Out   io.Writer
	// Run runs a command and shows its output; Output returns what it printed.
	Run    func(name string, args ...string) error
	Output func(name string, args ...string) (string, error)
	// Has reports whether a command exists.
	Has func(name string) bool
	// LookupIP resolves a name through DNS.
	LookupIP func(host string) ([]netip.Addr, error)
	// LocalAddrs lists the addresses of the network interfaces.
	LocalAddrs func() []netip.Addr
	// PublicIP asks the internet for the address this server is seen from (a cloud server often
	// has only a private address on its interface). Called only when DNS and the interfaces do
	// not already agree.
	PublicIP func() (netip.Addr, error)
	// Port80Free returns nil if nothing listens on port 80.
	Port80Free func() error
	Now        func() time.Time
	// Firewall opens or closes the panel port in the project's firewall, if it is active.
	Firewall     func(port int, add bool) (string, error)
	FirewallInfo func() (bool, map[int]bool)
	// Admins counts the accounts in the panel's database.
	Admins func() (int, error)
}

func (e publicEnv) path(p string) string { return filepath.Join(e.Root, p) }

func (e publicEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// publicOpts are the options of `public enable`.
type publicOpts struct {
	Domain  string
	Email   string // empty: register without one
	SkipDNS bool
	// ExtraIPs are addresses the owner says belong to this server (--public-ip).
	ExtraIPs []netip.Addr
	// RequireAdmin refuses to go on when no account exists yet.
	RequireAdmin bool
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
		return errors.New("an IP address cannot be used here: use a name that points to it (for example 15-232-145-55.sslip.io for 15.232.145.55)")
	}
	return nil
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

func publicExtra(domain string, port int) string {
	return fmt.Sprintf("--allow-public --tls-cert %s --tls-key %s --public-origin https://%s:%d --allow-host %s:%d",
		tlsCertPath, tlsKeyPath, domain, port, domain, port)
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

// checkDomain makes sure the domain points at this server and nowhere else.
func (e publicEnv) checkDomain(domain string, o publicOpts) error {
	ips, err := e.LookupIP(domain)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("%s does not resolve to any address yet. Create an A record for it that points to this server's public address, wait a few minutes, and run this again (a name like 15-232-145-55.sslip.io needs no DNS setup: it resolves to the address in its label)", domain)
	}
	known := map[netip.Addr]bool{}
	var local []netip.Addr
	for _, a := range e.LocalAddrs() {
		known[a.Unmap()] = true
		if isPublicV4(a.Unmap()) || (a.Is6() && a.IsGlobalUnicast() && !a.IsPrivate() && !a.Is4In6()) {
			local = append(local, a.Unmap())
		}
	}
	for _, a := range o.ExtraIPs {
		known[a.Unmap()] = true
	}
	var wrong, private []string
	var discovered netip.Addr
	var discoveryDone bool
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
			if a, err := e.PublicIP(); err == nil {
				discovered = a.Unmap()
			}
		}
		if discovered.IsValid() && ip == discovered {
			continue
		}
		wrong = append(wrong, ip.String())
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
		if discovered.IsValid() {
			seen = fmt.Sprintf("; seen from the internet as %s", discovered)
		}
		return fmt.Errorf("%s points to %s, which is not an address of this server (its public addresses: %s%s). Fix the DNS record and wait for it to spread, or, if this server's address is correct but not visible here (a 1:1 NAT as on some clouds), pass it with --public-ip ADDRESS", domain, strings.Join(wrong, ", "), have, seen)
	}
	return nil
}

// publicRoutable reports whether an address could be reached from the internet.
func publicRoutable(a netip.Addr) bool {
	if a.Is4() {
		return isPublicV4(a)
	}
	return a.IsGlobalUnicast() && !a.IsPrivate() && !a.IsLinkLocalUnicast()
}

// certExpiry reads the end of validity of the first certificate in a PEM file.
func certExpiry(pemBytes []byte) (time.Time, error) {
	for {
		var blk *pem.Block
		blk, pemBytes = pem.Decode(pemBytes)
		if blk == nil {
			return time.Time{}, errors.New("no certificate found")
		}
		if blk.Type == "CERTIFICATE" {
			c, err := x509.ParseCertificate(blk.Bytes)
			if err != nil {
				return time.Time{}, err
			}
			return c.NotAfter, nil
		}
	}
}

func hookScript(domain string) string {
	return fmt.Sprintf(`#!/bin/sh
# Installed by "josjis public enable". After certbot renews the certificate of %[1]s it copies the
# certificate and key where the panel reads them (the panel loads them again by itself within a
# minute) and does nothing else. For any other certificate on this server it exits at once.
set -eu
[ "${RENEWED_LINEAGE:-}" = "%[2]s/%[1]s" ] || exit 0
install -d -m 0750 -o root -g josjis %[3]s
install -m 0640 -o root -g josjis "$RENEWED_LINEAGE/privkey.pem" %[3]s/privkey.pem.new
install -m 0644 -o root -g josjis "$RENEWED_LINEAGE/fullchain.pem" %[3]s/fullchain.pem.new
mv -f %[3]s/privkey.pem.new %[3]s/privkey.pem
mv -f %[3]s/fullchain.pem.new %[3]s/fullchain.pem
`, domain, leLive, tlsDir)
}

// installCert copies the certificate and key of the domain from certbot's folder to the one the
// panel reads: the folder root:josjis 0750, the key 0640 root:josjis. The pair is checked first.
func (e publicEnv) installCert(domain string) (time.Time, error) {
	src := filepath.Join(leLive, domain)
	chain, err := os.ReadFile(e.path(filepath.Join(src, "fullchain.pem")))
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the certificate: %w", err)
	}
	key, err := os.ReadFile(e.path(filepath.Join(src, "privkey.pem")))
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the key: %w", err)
	}
	pair, err := tls.X509KeyPair(chain, key)
	if err != nil {
		return time.Time{}, fmt.Errorf("the certificate and key do not belong together: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return time.Time{}, err
	}
	if err := leaf.VerifyHostname(domain); err != nil {
		return time.Time{}, fmt.Errorf("the certificate does not cover %s: %w", domain, err)
	}
	if err := e.Run("install", "-d", "-m", "0750", "-o", "root", "-g", svcUser, tlsDir); err != nil {
		return time.Time{}, fmt.Errorf("creating %s: %w", tlsDir, err)
	}
	// The key first, so a reader never finds a new certificate beside the old key for long.
	if err := writeAtomic(e.path(tlsKeyPath), key, 0o640); err != nil {
		return time.Time{}, err
	}
	if err := e.Run("chown", "root:"+svcUser, tlsKeyPath); err != nil {
		return time.Time{}, err
	}
	if err := writeAtomic(e.path(tlsCertPath), chain, 0o644); err != nil {
		return time.Time{}, err
	}
	if err := e.Run("chown", "root:"+svcUser, tlsCertPath); err != nil {
		return time.Time{}, err
	}
	return leaf.NotAfter, nil
}

func (e publicEnv) say(format string, a ...any) { fmt.Fprintf(e.Out, format, a...) }

// enablePublic makes the panel reachable at https://DOMAIN:PORT. It can be run again: whatever is
// already in place is left as it is, and the panel is restarted only if something changed.
func enablePublic(e publicEnv, o publicOpts) error {
	if e.IsUID != 0 {
		return errors.New("public mode must be set up as root (sudo)")
	}
	if err := validDomain(o.Domain); err != nil {
		return usageError(err.Error())
	}
	if o.Email != "" && !emailRe.MatchString(o.Email) {
		return usageError(fmt.Sprintf("%q is not an email address", o.Email))
	}
	port := e.currentPort()
	if port < 1024 {
		return fmt.Errorf("the panel port %d is not usable", port)
	}
	active := e.panelActive()

	if o.RequireAdmin || active {
		n, err := e.Admins()
		if err != nil {
			return fmt.Errorf("could not check for an administrator: %w", err)
		}
		if n == 0 {
			return errors.New("there is no administrator yet, and the panel has no web page to create one: run\n  sudo -u josjis josjis init-admin --data /var/lib/josjis\nfirst, then run this again. Nobody should be able to reach a panel that has no account")
		}
	}

	if o.SkipDNS {
		e.say("WARNING: --skip-dns-check: the name %s was NOT checked against this server. If it does not point here, Let's Encrypt will refuse (and count a failed attempt against its limits) or, worse, you will publish the panel under a name that leads elsewhere.\n\n", o.Domain)
	} else if err := e.checkDomain(o.Domain, o); err != nil {
		return err
	}

	fwOn, fwOpen := e.FirewallInfo()
	certPath := e.path(filepath.Join(leLive, o.Domain, "fullchain.pem"))
	reuse := false
	if b, err := os.ReadFile(certPath); err == nil {
		if exp, err := certExpiry(b); err == nil && exp.Sub(e.now()) > reuseCertFor {
			reuse = true
			e.say("A certificate for %s already exists (valid until %s); it is reused.\n", o.Domain, exp.UTC().Format("2006-01-02"))
		}
	}
	if fwOn && !fwOpen[80] {
		msg := "the firewall of this server is on and does not open port 80 to everyone. Let's Encrypt needs port 80 to check the name, now and at every renewal (about every 60 days). Open it (Firewall page: allow tcp 80) and run this again"
		if !reuse {
			return errors.New(msg)
		}
		e.say("WARNING: %s; until then the next renewal will fail.\n", msg)
	}

	if !e.Has("certbot") {
		if !e.Has("apt-get") {
			return errors.New("certbot is not installed and this system has no apt-get: install certbot from your distribution and run this again")
		}
		e.say("Installing certbot from the distribution (apt)...\n")
		if err := e.Run("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "update", "-q"); err != nil {
			return fmt.Errorf("apt-get update: %w", err)
		}
		if err := e.Run("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "-q", "certbot"); err != nil {
			return fmt.Errorf("installing certbot: %w", err)
		}
	}
	if err := writeAtomic(e.path(leHookPath), []byte(hookScript(o.Domain)), 0o755); err != nil {
		return err
	}

	if !reuse {
		if err := e.Port80Free(); err != nil {
			who := ""
			if out, oerr := e.Output("ss", "-H", "-ltnp", "sport = :80"); oerr == nil && strings.TrimSpace(out) != "" {
				who = "\n  " + strings.TrimSpace(strings.Split(out, "\n")[0])
			}
			return fmt.Errorf("port 80 is in use (%v)%s\nLet's Encrypt checks the name through port 80 and the certificate is obtained with certbot's own temporary web server, so port 80 must be free. Nothing was changed and no other service was touched. Stop what listens there for a minute (for example sudo systemctl stop nginx), run this again, and start it again afterwards. Renewals need port 80 free too, about every 60 days", err, who)
		}
		args := []string{"certonly", "--standalone", "--preferred-challenges", "http", "--non-interactive", "--agree-tos",
			"--cert-name", o.Domain, "-d", o.Domain}
		if o.Email != "" {
			args = append(args, "--email", o.Email)
		} else {
			args = append(args, "--register-unsafely-without-email")
			e.say("No email address given: you will get no expiry or problem mails from Let's Encrypt. Renewal is automatic (certbot's timer); check it with: josjis public status\n")
		}
		e.say("Asking Let's Encrypt for a certificate for %s...\n", o.Domain)
		if err := e.Run("certbot", args...); err != nil {
			return fmt.Errorf("certbot failed (%w); nothing about the panel was changed. Read its message above", err)
		}
	}
	expiry, err := e.installCert(o.Domain)
	if err != nil {
		return err
	}

	changed, err := e.ensureUnitAndEnv(port, o.Domain)
	if err != nil {
		return err
	}

	fw, err := e.Firewall(port, true)
	fwLine := ""
	switch {
	case err != nil:
		fwLine = fmt.Sprintf("WARNING: the host firewall could not be updated: %v\n  Open tcp %d by hand.", err, port)
	case fw == "off":
		fwLine = "The host firewall of this project is off: nothing to open here."
	case fw == "added":
		fwLine = fmt.Sprintf("Opened tcp %d in the host firewall (only that port).", port)
	default:
		fwLine = fmt.Sprintf("tcp %d is already open in the host firewall.", port)
	}

	restarted := false
	if active && changed {
		if err := e.Run("systemctl", "restart", "josjis-panel"); err != nil {
			return fmt.Errorf("the settings are written but the panel did not restart: %w (look at: journalctl -u josjis-panel)", err)
		}
		restarted = true
	}
	e.banner(o.Domain, port, expiry, fwLine, active, restarted, o.Email == "")
	return nil
}

// ensureUnitAndEnv makes the panel unit read $JOSJIS_EXTRA and writes the environment file. It
// reports whether anything was different.
func (e publicEnv) ensureUnitAndEnv(port int, domain string) (bool, error) {
	changed := false
	if domain != "" {
		if !unitAllowsExtra(e.path(filepath.Join(unitsDir, panelUnit))) {
			se := setupEnv{Root: e.Root, IsUID: e.IsUID, UnitsOnly: true, Out: e.Out, Run: e.Run}
			if err := refreshUnits(se); err != nil {
				return false, fmt.Errorf("updating the systemd units: %w", err)
			}
			changed = true
		}
	}
	cur, _ := e.readPanelEnv()
	next := cur
	if domain != "" {
		next.Listen = fmt.Sprintf("0.0.0.0:%d", port)
		next.Extra = publicExtra(domain, port)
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

// unitAllowsExtra reports whether the installed panel unit passes $JOSJIS_EXTRA to the panel.
// It must be the unbraced form: systemd splits $VAR into words and drops it when it is unset.
func unitAllowsExtra(file string) bool {
	b, err := os.ReadFile(file)
	return err == nil && strings.Contains(string(b), " $JOSJIS_EXTRA")
}

func (e publicEnv) banner(domain string, port int, expiry time.Time, fwLine string, active, restarted, noEmail bool) {
	e.say(`
=====================================================================
  THE PANEL IS NOW PUBLIC:  https://%[1]s:%[2]d
=====================================================================
What is exposed: the panel's sign-in page and API, to the whole internet, on port %[2]d
(HTTPS only, certificate valid until %[3]s). The control of this server is behind that login.

  * Two-factor authentication is mandatory: every account needs its authenticator code.
    Add a passkey too (Settings, see docs/passkeys.md) and use a long, unique password.
  * Keep the panel updated (Settings, Updates): it is now on the internet.
  * Wrong passwords are limited and locks are per source address; see docs/security.md,
    "Public exposure".
  * %[4]s
  * Open tcp %[2]d in your cloud provider's firewall too (Lightsail firewall, EC2 security
    group): it is not part of this server and was not touched. Port 80 must also stay
    reachable for the certificate renewal.
  * Command line on this server: JOSJIS_URL=https://%[1]s:%[2]d josjis status
  * Go back to private: sudo josjis public disable   (the certificate stays)
  * See the state at any time: josjis public status
`, domain, port, expiry.UTC().Format("2006-01-02"), fwLine)
	if noEmail {
		e.say("  * No email was given: Let's Encrypt will send no expiry mails. Renewal is automatic;\n    check it with josjis public status.\n")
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

// disablePublic goes back to loopback. The certificate and the certbot renewal stay.
func disablePublic(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	cur, ok := e.readPanelEnv()
	port := e.currentPort()
	if !ok || !cur.isPublic() {
		e.say("The panel is already private (127.0.0.1:%d). Nothing changed.\n", port)
		// A rule left by an earlier public mode is still removed.
		_, _ = e.Firewall(port, false)
		return nil
	}
	changed, err := e.ensureUnitAndEnv(port, "")
	if err != nil {
		return err
	}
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
	e.say("Do not forget to close tcp %d in your cloud provider's firewall. The certificate stays in /etc/letsencrypt and certbot keeps renewing it; remove it with: sudo certbot delete --cert-name DOMAIN\n", port)
	return nil
}

// statusPublic prints the mode, the address and the certificate.
func statusPublic(e publicEnv) error {
	port := e.currentPort()
	cur, ok := e.readPanelEnv()
	if !ok || !cur.isPublic() {
		e.say("Mode:    private (loopback only)\nListens: 127.0.0.1:%d\nTurn on the public mode: sudo josjis public enable --domain panel.example.com   (docs/public-mode.md)\n", port)
		return nil
	}
	e.say("Mode:    PUBLIC\nListens: %s\nURL:     %s\n", cur.Listen, cur.origin())
	if b, err := os.ReadFile(e.path(tlsCertPath)); err != nil {
		e.say("Certificate: not found at %s\n", tlsCertPath)
	} else if exp, err := certExpiry(b); err != nil {
		e.say("Certificate: unreadable (%v)\n", err)
	} else {
		days := int(exp.Sub(e.now()).Hours() / 24)
		line := fmt.Sprintf("Certificate: valid until %s (%d days)", exp.UTC().Format("2006-01-02"), days)
		if days < 15 {
			line += "  -- RENEWAL IS OVERDUE: run sudo certbot renew and look at its message"
		}
		e.say("%s\n", line)
	}
	if e.panelActive() {
		e.say("Panel:   running\n")
	} else {
		e.say("Panel:   not running\n")
	}
	on, open := e.FirewallInfo()
	switch {
	case !on:
		e.say("Firewall: the host firewall of this project is off\n")
	case open[port]:
		e.say("Firewall: tcp %d is open\n", port)
	default:
		e.say("Firewall: ON and tcp %d is NOT open\n", port)
	}
	if e.Run("systemctl", "is-enabled", "--quiet", "certbot.timer") == nil {
		e.say("Renewal: certbot.timer is enabled\n")
	} else {
		e.say("Renewal: certbot.timer is NOT enabled: the certificate will not renew by itself\n")
	}
	return nil
}

// runPublic is `josjis public enable|disable|status`.
func runPublic(args []string) error {
	if len(args) == 0 {
		return usageError("usage: josjis public enable --domain NAME [--email ADDRESS] | disable | status")
	}
	sub, rest := args[0], args[1:]
	e := realPublicEnv()
	switch sub {
	case "enable":
		o, err := parsePublicFlags("public enable", rest)
		if err != nil {
			return err
		}
		if o.Domain == "" {
			return usageError("give the domain with --domain NAME")
		}
		o.RequireAdmin = true
		return enablePublic(e, o)
	case "disable":
		return disablePublic(e)
	case "status":
		return statusPublic(e)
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

// publicFlags registers the flags the public mode takes on a flag set.
func publicFlags(fs *flag.FlagSet) (domain, email *string, skip *bool, ips *ipList) {
	domain = fs.String("domain", "", "the name the panel will be reached at, for example panel.example.com (must point to this server)")
	email = fs.String("email", "", "address for Let's Encrypt's expiry mails (without it the account is registered without one)")
	skip = fs.Bool("skip-dns-check", false, "DANGEROUS: do not check that the name points to this server")
	ips = &ipList{}
	fs.Var(ips, "public-ip", "an address of this server that is not visible on its interfaces (a 1:1 NAT, as on some clouds); repeatable")
	return
}

func parsePublicFlags(name string, args []string) (publicOpts, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	domain, email, skip, ips := publicFlags(fs)
	if err := fs.Parse(args); err != nil {
		return publicOpts{}, usageError(err.Error())
	}
	if fs.NArg() > 0 {
		return publicOpts{}, usageError("unexpected argument " + fs.Arg(0))
	}
	return publicOpts{Domain: strings.ToLower(strings.TrimSpace(*domain)), Email: strings.TrimSpace(*email), SkipDNS: *skip, ExtraIPs: *ips}, nil
}

// realPublicEnv is the environment on a real server.
func realPublicEnv() publicEnv {
	runEnv := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
	return publicEnv{
		IsUID: os.Geteuid(), Out: os.Stdout,
		Run: func(name string, a ...string) error {
			c := exec.Command(name, a...)
			c.Env = runEnv
			if name == "systemctl" && len(a) > 0 && (a[0] == "is-active" || a[0] == "is-enabled") {
				return c.Run()
			}
			c.Stdout, c.Stderr = os.Stdout, os.Stderr
			return c.Run()
		},
		Output: func(name string, a ...string) (string, error) {
			c := exec.Command(name, a...)
			c.Env = runEnv
			out, err := c.Output()
			return string(out), err
		},
		Has: func(name string) bool {
			for _, d := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
				if st, err := os.Stat(filepath.Join(d, name)); err == nil && !st.IsDir() {
					return true
				}
			}
			return false
		},
		LookupIP: func(host string) ([]netip.Addr, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		LocalAddrs: interfaceAddrs,
		PublicIP:   discoverPublicIP,
		Port80Free: func() error {
			l, err := net.Listen("tcp", ":80")
			if err != nil {
				return err
			}
			return l.Close()
		},
		Firewall: func(port int, add bool) (string, error) {
			return actions.FirewallPanelPort(context.Background(), realActionsEnv(), port, add)
		},
		FirewallInfo: func() (bool, map[int]bool) { return actions.FirewallPortInfo(realActionsEnv()) },
		Admins:       countAccounts,
	}
}

func realActionsEnv() *actions.Env {
	return &actions.Env{Run: actions.SystemRunner{}, Files: actions.DefaultFS()}
}

// discoverPublicIP asks checkip.amazonaws.com which address this server is seen from. It is a
// plain HTTPS request without any data about this server, and only made when DNS and the
// interfaces do not already agree.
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
