package actions

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// A Cloudflare API token lets certbot prove a domain through DNS, which is the
// only way to get a wildcard certificate (*.example.com) from Let's Encrypt.
//
// The token is kept in certbot's own credentials format in a file that only
// root can read (0600, in the agent's 0700 state folder). Certbot reads it from
// there when a certificate is issued and again at each automatic renewal; it
// is never shown, returned, logged, audited or put on a command line.

const (
	cfCredPath = "/var/lib/josjis-agent/cloudflare.ini"
	cfPackage  = "python3-certbot-dns-cloudflare"
	// How long certbot waits for the TXT record to reach Cloudflare's servers.
	cfPropagation = "30"
)

// cfTokenRe is the shape of a Cloudflare API token; nothing else can reach the file.
var cfTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,80}$`)

func init() {
	RegisterDefs(DNSCloudflareSet, DNSCloudflareClear)
	permissionDocs["dns.cloudflare.set"] = permissionInfo{EffectChange, "Saves a Cloudflare API token for wildcard certificates, readable by root only; it is never shown again."}
	permissionDocs["dns.cloudflare.clear"] = permissionInfo{EffectChange, "Deletes the stored Cloudflare API token."}
}

func cfTarget(json.RawMessage) string { return "cloudflare" }

// DNSCloudflareSet stores the Cloudflare API token.
var DNSCloudflareSet = &Def{
	Name: "dns.cloudflare.set", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Second, Target: cfTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Token string `json:"token"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !cfTokenRe.MatchString(p.Token) {
			return nil, invalid("that does not look like a Cloudflare API token (20 to 80 letters, digits, - and _)")
		}
		body := "# Cloudflare API token for certbot, written by Josjis. Readable by root only.\ndns_cloudflare_api_token = " + p.Token + "\n"
		if err := env.Files.MkdirAll("/var/lib/josjis-agent", 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the token could not be saved"}
		}
		if err := env.Files.WriteAtomic(cfCredPath, []byte(body), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the token could not be saved"}
		}
		return map[string]bool{"configured": true}, nil
	},
}

// DNSCloudflareClear forgets the Cloudflare API token.
var DNSCloudflareClear = &Def{
	Name: "dns.cloudflare.clear", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Second, Target: cfTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		_ = env.Files.Remove(cfCredPath)
		// Wildcard certificates cannot be renewed without it.
		sitesMu.Lock()
		list, _ := loadSites(env)
		sitesMu.Unlock()
		var affected []string
		for _, s := range list {
			if s.CertSource == "" {
				for _, n := range s.CertNames {
					if strings.HasPrefix(n, "*.") {
						affected = append(affected, s.Domain)
						break
					}
				}
			}
		}
		return map[string]any{"configured": false, "wildcard_sites": affected}, nil
	},
}

// dnsCertNames are the names a wildcard certificate is requested for: the
// domain, *.domain, and any alias or redirect name the wildcard does not cover.
func dnsCertNames(s Site) []string {
	names := []string{s.Domain, "*." + s.Domain}
	for _, h := range s.certHosts()[1:] {
		if !certCovers(names, h) && !contains(names, h) {
			names = append(names, h)
		}
	}
	return names
}

// certbotDNSArgs is the command line of a DNS-validated certificate. It carries
// the path of the credentials file, never the token.
func certbotDNSArgs(s Site, email, reload string) []string {
	args := []string{"--quiet", "--pipe", "--wait", "--collect", "--property=TimeoutStartSec=300",
		certbotBin, "certonly", "--dns-cloudflare", "--dns-cloudflare-credentials", cfCredPath,
		"--dns-cloudflare-propagation-seconds", cfPropagation}
	for _, h := range dnsCertNames(s) {
		args = append(args, "-d", h)
	}
	return append(args, "--cert-name", s.Domain, "--expand", "--non-interactive", "--agree-tos",
		"-m", email, "--no-eff-email", "--deploy-hook", "/usr/bin/systemctl reload "+reload)
}
