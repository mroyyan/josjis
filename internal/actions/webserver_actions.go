package actions

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"josjis/internal/validate"
)

const certbotBin = "/usr/bin/certbot"

var emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,24}$`)

// WebServerStatus says which web servers are installed and which one sites use.
var WebServerStatus = &Def{
	Name: "webserver.status", MinRole: RoleViewer, Timeout: 15 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		inst := installedServers(ctx, env)
		if inst == nil {
			inst = []string{}
		}
		active := ""
		if ws, err := activeServer(ctx, env); err == nil {
			active = ws.ID()
		}
		sitesMu.Lock()
		list, _ := loadSites(env)
		sitesMu.Unlock()
		return map[string]any{"installed": inst, "active": active, "can_choose": len(list) == 0}, nil
	},
}

type wsParams struct {
	ID string `json:"id"`
}

// WebServerSet picks which installed web server the panel writes sites for. It
// can only change while there are no sites, because a site's files and PHP
// sockets are set up for one server.
var WebServerSet = &Def{
	Name: "webserver.set", MinRole: RoleAdmin, Sensitive: true, Timeout: 15 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p wsParams
		if json.Unmarshal(raw, &p) != nil || serverPackages[p.ID] == "" {
			return "invalid"
		}
		return p.ID
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p wsParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if serverPackages[p.ID] == "" {
			return nil, invalid("unknown web server")
		}
		ok := false
		for _, i := range installedServers(ctx, env) {
			if i == p.ID {
				ok = true
			}
		}
		if !ok {
			return nil, invalid("install it from Components first")
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		if list, _ := loadSites(env); len(list) > 0 {
			return nil, invalid("remove all websites before switching web server")
		}
		if err := env.Files.WriteAtomic(webServerChoice, []byte(p.ID+"\n"), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the choice could not be saved"}
		}
		// Two web servers cannot both own port 80, and the distribution starts
		// each one as soon as it is installed. Stop the others, then start this one.
		// Run in a throwaway unit: for services that still have a SysV script
		// (nginx, apache2) systemctl calls update-rc.d, which needs /etc/rc*.d,
		// and the agent's own sandbox keeps that read-only.
		for _, other := range installedServers(ctx, env) {
			if other != p.ID {
				_, _ = env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", systemctl, "disable", "--now", "--", serviceUnits[other])
			}
		}
		if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", systemctl, "enable", "--now", "--", serviceUnits[p.ID]); err != nil {
			return map[string]any{"active": p.ID, "warning": "the web server could not be started; check that its port is free"}, nil
		}
		return map[string]string{"active": p.ID}, nil
	},
}

type tlsParams struct {
	Domain string `json:"domain"`
	Email  string `json:"email"`
	Agree  bool   `json:"agree"`
	// Method is "http" (the default: a file under /.well-known on port 80) or
	// "dns-cloudflare" (a DNS record through Cloudflare, which also gets *.domain).
	Method string `json:"method"`
}

func tlsTarget(raw json.RawMessage) string {
	var p tlsParams
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// TLSIssue gets a Let's Encrypt certificate for a site on Nginx or Apache.
// Caddy does this by itself. The caller must state that they accept the Let's
// Encrypt subscriber agreement and give the contact address.
var TLSIssue = &Def{
	Name: "tls.issue", MinRole: RoleAdmin, Sensitive: true, Timeout: 6 * time.Minute, Target: tlsTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p tlsParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if !emailRe.MatchString(p.Email) || len(p.Email) > 100 {
			return nil, invalid("a valid contact email is required")
		}
		if !p.Agree {
			return nil, invalid("you must accept the Let's Encrypt subscriber agreement")
		}
		if p.Method != "" && p.Method != "http" && p.Method != "dns-cloudflare" {
			return nil, invalid("the method must be http or dns-cloudflare")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		if ws.ID() == "caddy" {
			return nil, invalid("Caddy gets and renews certificates by itself")
		}
		pkgs := installedPackages(ctx, env)
		if _, ok := pkgs["certbot"]; !ok {
			return nil, invalid("install certbot from Components first")
		}
		if p.Method == "dns-cloudflare" {
			if _, ok := pkgs[cfPackage]; !ok {
				return nil, invalid("install Certbot DNS for Cloudflare from Components first")
			}
			if !env.Files.Exists(cfCredPath) {
				return nil, invalid("save a Cloudflare API token on the Certificates page first")
			}
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		idx := -1
		for i, s := range list {
			if s.Domain == p.Domain {
				idx = i
			}
		}
		if idx < 0 {
			return nil, invalid("no such site")
		}
		acme := webRoot + "/" + p.Domain + "/acme"
		if err := env.Files.MkdirAll(acme, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the challenge folder could not be created"}
		}
		// The challenge is answered over plain HTTP, so the site must already be live.
		// One certificate covers the domain, its aliases and its redirect hosts. Asking again
		// with more names extends it.
		reload := serviceUnits[map[string]string{"nginx": "nginx", "apache": "apache"}[ws.ID()]]
		names := list[idx].certHosts()
		args := []string{"--quiet", "--pipe", "--wait", "--collect", "--property=TimeoutStartSec=300", certbotBin, "certonly", "--webroot", "-w", acme}
		for _, h := range names {
			args = append(args, "-d", h)
		}
		args = append(args, "--cert-name", p.Domain, "--expand", "--non-interactive", "--agree-tos",
			"-m", p.Email, "--no-eff-email", "--deploy-hook", "/usr/bin/systemctl reload "+reload)
		failMsg := "the certificate could not be issued; check that the domain and every alias point at this server and port 80 is open"
		if p.Method == "dns-cloudflare" {
			names = dnsCertNames(list[idx])
			args = certbotDNSArgs(list[idx], p.Email, reload)
			failMsg = "the certificate could not be issued; check that the Cloudflare token may edit DNS of every zone involved (Zone: DNS: Edit) and that the names are in Cloudflare"
		}
		if _, err := env.Run.Run(ctx, systemdRun, args...); err != nil {
			return nil, &Error{Code: CodeFailed, Message: failMsg}
		}
		full, _ := certPaths(p.Domain)
		if !env.Files.Exists(full) {
			return nil, &Error{Code: CodeFailed, Message: "the certificate was not found after issuing"}
		}
		old := list[idx]
		list[idx].TLS = true
		list[idx].CertNames = names
		// Getting a Let's Encrypt certificate also switches away from an uploaded one.
		list[idx].CertSource = ""
		if err := ws.Apply(ctx, env, list); err != nil {
			list[idx] = old
			_ = ws.Apply(ctx, env, list)
			return nil, err
		}
		if err := saveSites(env, list); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		if old.CertSource == "custom" {
			_ = env.Files.RemoveAll(customCertDir + "/" + p.Domain)
		}
		return map[string]string{"domain": p.Domain, "result": "https enabled"}, nil
	},
}

type hostsParams struct {
	Domain    string   `json:"domain"`
	Aliases   []string `json:"aliases"`
	Redirects []string `json:"redirects"`
}

// SiteHosts sets the extra host names of a site: aliases that serve the same
// site, and hosts that redirect to the main domain.
var SiteHosts = &Def{
	Name: "site.hosts", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: tlsTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p hostsParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		idx := -1
		for i, s := range list {
			if s.Domain == p.Domain {
				idx = i
			}
		}
		if idx < 0 {
			return nil, invalid("no such site")
		}
		old := list[idx]
		next := old
		next.Aliases, next.Redirects = p.Aliases, p.Redirects
		if err := next.validateHosts(); err != nil {
			return nil, err
		}
		for _, h := range append(append([]string(nil), next.Aliases...), next.Redirects...) {
			if owner := hostOwner(list, h, p.Domain); owner != "" {
				return nil, invalid("%s is already used by %s", h, owner)
			}
		}
		// A name that was dropped no longer needs to be in the certificate list;
		// wildcards stay, they cover names that may be added later.
		var kept []string
		for _, n := range next.CertNames {
			if n == next.Domain || contains(next.Aliases, n) || contains(next.Redirects, n) || strings.HasPrefix(n, "*.") {
				kept = append(kept, n)
			}
		}
		next.CertNames = kept
		// An uploaded certificate cannot be renewed with more names: every name must be in it already.
		if next.CertSource == "custom" {
			full, _ := customCertPaths(next.Domain)
			b, err := readCertFile(env, full)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the uploaded certificate could not be read"}
			}
			chain, err := parseCertChain(b)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the uploaded certificate could not be read"}
			}
			for _, h := range next.certHosts() {
				if chain[0].VerifyHostname(h) != nil {
					return nil, invalid("the uploaded certificate does not cover %s; upload one that does, or switch the site back to Let's Encrypt", h)
				}
			}
			next.CertNames = certNamesFor(next, chain[0])
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		list[idx] = next
		if err := ws.Apply(ctx, env, list); err != nil {
			list[idx] = old
			_ = ws.Apply(ctx, env, list)
			return nil, err
		}
		if err := saveSites(env, list); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		var uncovered []string
		if next.TLS && ws.ID() != "caddy" {
			for _, h := range next.certHosts() {
				if !next.covered(h) {
					uncovered = append(uncovered, h)
				}
			}
		}
		return map[string]any{"domain": p.Domain, "aliases": next.Aliases, "redirects": next.Redirects, "needs_certificate": uncovered}, nil
	},
}

// leRenewalConf is certbot's renewal file of a certificate named after a domain.
func leRenewalConf(domain string) string {
	return "/etc/letsencrypt/renewal/" + domain + ".conf"
}

// removeLECert deletes the Let's Encrypt certificate that tls.issue got for a
// removed site, with its renewal file, so certbot does not keep trying to
// renew it (the webroot is gone, so every renewal fails). It never fails the
// removal: it says what it did, or why the certificate was kept.
//
// The certificate is the site's when tls.issue made it: it is named after the
// site's domain (--cert-name), the site has HTTPS recorded, and the
// certificate lists that domain. It is kept when certbot is not installed or
// cannot delete it. A name on it that another site now uses does not keep it.
func removeLECert(ctx context.Context, env *Env, removed Site, remaining []Site) string {
	d := removed.Domain
	if validate.Domain(d) != nil {
		return ""
	}
	full, _ := certPaths(d)
	if !env.Files.Exists(leRenewalConf(d)) && !env.Files.Exists(full) {
		return "" // certbot has no certificate of this name
	}
	if !removed.TLS && len(removed.CertNames) == 0 {
		return "kept: the Let's Encrypt certificate " + d + " was not issued through Josjis"
	}
	names := removed.CertNames
	if b, err := readCertFile(env, full); err == nil {
		chain, err := parseCertChain(b)
		if err != nil {
			return "kept: the Let's Encrypt certificate " + d + " could not be read"
		}
		names = nil
		for _, n := range chain[0].DNSNames {
			names = append(names, strings.ToLower(n))
		}
		if !contains(names, d) {
			return "kept: the Let's Encrypt certificate " + d + " does not cover " + d
		}
	}
	// Another site that now uses one of the names on this certificate (an old
	// alias that moved) has a certificate of its own, named after its own
	// domain: nothing else uses this one, so it goes (kept, it could never renew,
	// because its web root is gone).
	if _, ok := installedPackages(ctx, env)["certbot"]; !ok {
		return "kept: certbot is not installed, so the certificate " + d + " was left as it is"
	}
	// certbot delete removes the live, archive and renewal files of that one name.
	if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", "--property=TimeoutStartSec=120",
		certbotBin, "delete", "--cert-name", d, "--non-interactive"); err != nil {
		return "kept: certbot could not delete the certificate " + d + "; run certbot delete --cert-name " + d
	}
	return "deleted"
}
