package actions

// Access control and hardening of one site (the Access tab): password
// protection, IP rules, a request rate limit, a fixed list of scanners to
// block, security headers from fixed choices, a canonical host and hotlink
// protection for images. Everything here is chosen from fixed lists or checked
// against strict patterns before it can reach a configuration file; passwords
// are hashed with bcrypt by the agent and never stored, returned or logged.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"josjis/internal/validate"
)

// SiteAccess is the access policy of one site. The zero value changes nothing.
type SiteAccess struct {
	Auth *AccessAuth `json:"auth,omitempty"`
	IP   *AccessIP   `json:"ip,omitempty"`
	// RateLimit is requests per second per client address (1-100); 0 is off. Nginx only.
	RateLimit int `json:"rate_limit,omitempty"`
	// BlockBots refuses a fixed list of scanner user agents (badBots).
	BlockBots bool `json:"block_bots,omitempty"`
	// HSTS is "", "6m" or "1y"; HSTSSubdomains adds includeSubDomains.
	HSTS           string `json:"hsts,omitempty"`
	HSTSSubdomains bool   `json:"hsts_subdomains,omitempty"`
	// FrameOptions is "", "SAMEORIGIN" or "DENY".
	FrameOptions string `json:"frame_options,omitempty"`
	NoSniff      bool   `json:"nosniff,omitempty"`
	// ReferrerPolicy is "" or one of referrerPolicies.
	ReferrerPolicy string `json:"referrer_policy,omitempty"`
	// CSP is "" or the name of one of cspPresets; never free text.
	CSP string `json:"csp,omitempty"`
	// Canonical is "", "www" or "bare": the form of the domain visitors are sent to.
	Canonical string `json:"canonical,omitempty"`
	// Hotlink refuses images to pages of other sites (an empty Referer is allowed).
	Hotlink bool `json:"hotlink,omitempty"`
	// NoIndex asks search engines to leave the site out (X-Robots-Tag). It is set
	// on a staging copy (stage.go) and kept when the Access tab saves the policy.
	NoIndex bool `json:"noindex,omitempty"`
}

// AccessAuth protects the whole site (Path "") or one path prefix with HTTP basic auth.
type AccessAuth struct {
	Path  string       `json:"path,omitempty"`
	Users []AccessUser `json:"users"`
}

// AccessUser is one user of the password protection. Hash is a bcrypt hash made
// by the agent; it is never sent to the panel.
type AccessUser struct {
	Name string `json:"name"`
	Hash string `json:"hash,omitempty"`
}

// AccessIP allows only (Mode "allow") or refuses (Mode "deny") the listed
// addresses for the whole site (Path "") or one path prefix.
type AccessIP struct {
	Path string   `json:"path,omitempty"`
	Mode string   `json:"mode"`
	List []string `json:"list"`
}

const (
	maxAccessUsers  = 10
	maxAccessIPs    = 30
	minPasswordLen  = 12
	maxPasswordLen  = 72 // bcrypt reads at most 72 bytes; longer would silently be cut
	accessBurst     = 20 // requests a client may send at once above the rate
	accessRealm     = "Restricted"
	nginxAuthDir    = "/etc/nginx/josjis-auth"
	apacheAuthDir   = "/etc/apache2/josjis-auth"
	acmePathPattern = `^/\.well-known/acme-challenge/`
)

// accessBcryptCost is the bcrypt cost of new hashes (tests lower it). The web
// server checks the hash again on EVERY request of a protected site (basic
// authentication has no session), so the cost is a trade: 12 took about 330 ms
// of CPU per request on a small server, which made a page with a few assets
// slow and a flood of wrong passwords expensive. 9 takes about 40 ms; with the
// 12 character minimum a stolen hash is still out of reach.
var accessBcryptCost = 9

var (
	accessPathRe = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,100}$`)
	accessUserRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	bcryptHashRe = regexp.MustCompile(`^\$2[aby]\$(0[4-9]|[12][0-9]|3[01])\$[./A-Za-z0-9]{53}$`)
)

// badBots are user agents of common scanners and attack tools. Matching is a
// case-insensitive substring; the list is fixed so nothing from a client
// reaches the regular expression.
var badBots = []string{"sqlmap", "nikto", "masscan", "zgrab", "nmap", "nuclei", "dirbuster", "gobuster", "wfuzz", "acunetix", "netsparker", "havij"}

// cspPresets are the only Content-Security-Policy values a site can have.
var cspPresets = map[string]string{
	// Only this site's own scripts, styles, images and frames; no plugins.
	"strict": "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'",
	// Allows inline code and HTTPS resources (most CMS themes need it) but no plugins and no framing by others.
	"relaxed": "default-src 'self' https: data: 'unsafe-inline' 'unsafe-eval'; object-src 'none'; base-uri 'self'; frame-ancestors 'self'",
	// Only asks the browser to load plain-HTTP resources over HTTPS.
	"upgrade": "upgrade-insecure-requests",
}

var referrerPolicies = []string{"no-referrer", "no-referrer-when-downgrade", "origin", "origin-when-cross-origin", "same-origin", "strict-origin", "strict-origin-when-cross-origin"}

var hstsAges = map[string]int{"6m": 15768000, "1y": 31536000}

const imageExt = `\.(png|jpe?g|gif|webp|avif|svg|bmp|ico)$`

// empty reports whether the policy changes nothing.
func (a *SiteAccess) empty() bool { return a == nil || a.equalZero() }

func (a *SiteAccess) equalZero() bool {
	return a.Auth == nil && a.IP == nil && a.RateLimit == 0 && !a.BlockBots && a.HSTS == "" && !a.HSTSSubdomains &&
		a.FrameOptions == "" && !a.NoSniff && a.ReferrerPolicy == "" && a.CSP == "" && a.Canonical == "" && !a.Hotlink && !a.NoIndex
}

// cleanAccessPath checks a path prefix and returns it without a trailing slash;
// "" and "/" mean the whole site.
func cleanAccessPath(p string) (string, error) {
	if p == "" || p == "/" {
		return "", nil
	}
	if !accessPathRe.MatchString(p) || strings.Contains(p, "//") {
		return "", invalid("the path must start with / and use only letters, digits and . _ ~ - /")
	}
	p = strings.TrimSuffix(p, "/")
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", invalid("the path cannot contain .. or a part that starts with a dot")
		}
	}
	return p, nil
}

// canonicalIP parses an address or a CIDR block and returns its canonical form.
func canonicalIP(s string) (string, error) {
	if len(s) > 50 {
		return "", invalid("an address is not valid")
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() {
			return "", invalid("an address is not valid")
		}
		return p.Masked().String(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" || a.Is4In6() {
		return "", invalid("an address is not valid")
	}
	return a.String(), nil
}

// wwwForms returns the bare and the www form of a domain.
func wwwForms(domain string) (bare, www string) {
	if b, ok := strings.CutPrefix(domain, "www."); ok {
		return b, domain
	}
	return domain, "www." + domain
}

// canonicalTarget is the host visitors are sent to, or "" when off.
func (s Site) canonicalTarget() string {
	if s.Access == nil || s.Access.Canonical == "" {
		return ""
	}
	bare, www := wwwForms(s.Domain)
	if s.Access.Canonical == "www" {
		return www
	}
	return bare
}

// canonicalOther is the form of the domain that is sent to the canonical one.
func (s Site) canonicalOther() string {
	bare, www := wwwForms(s.Domain)
	if s.canonicalTarget() == www {
		return bare
	}
	return www
}

// validateAccess checks everything in the policy. It runs for every site.
func (s Site) validateAccess() error {
	a := s.Access
	if a == nil {
		return nil
	}
	if a.Auth != nil {
		if p, err := cleanAccessPath(a.Auth.Path); err != nil || p != a.Auth.Path {
			return invalid("the protected path is not valid")
		}
		if len(a.Auth.Users) == 0 || len(a.Auth.Users) > maxAccessUsers {
			return invalid("password protection needs between 1 and %d users", maxAccessUsers)
		}
		seen := map[string]bool{}
		for _, u := range a.Auth.Users {
			if !accessUserRe.MatchString(u.Name) {
				return invalid("a user name is not valid")
			}
			if seen[u.Name] {
				return invalid("a user is listed twice")
			}
			seen[u.Name] = true
			if !bcryptHashRe.MatchString(u.Hash) {
				return invalid("a stored password hash is not valid")
			}
		}
	}
	if a.IP != nil {
		if p, err := cleanAccessPath(a.IP.Path); err != nil || p != a.IP.Path {
			return invalid("the path of the address rule is not valid")
		}
		if a.IP.Mode != "allow" && a.IP.Mode != "deny" {
			return invalid("the address rule must be allow or deny")
		}
		if len(a.IP.List) == 0 || len(a.IP.List) > maxAccessIPs {
			return invalid("an address rule needs between 1 and %d addresses", maxAccessIPs)
		}
		seen := map[string]bool{}
		for _, ip := range a.IP.List {
			c, err := canonicalIP(ip)
			if err != nil || c != ip {
				return invalid("an address is not valid")
			}
			if seen[c] {
				return invalid("an address is listed twice")
			}
			seen[c] = true
		}
	}
	if a.RateLimit < 0 || a.RateLimit > 100 {
		return invalid("the rate limit must be 1 to 100 requests per second, or off")
	}
	if _, ok := hstsAges[a.HSTS]; a.HSTS != "" && !ok {
		return invalid("HSTS must be off, 6m or 1y")
	}
	if a.HSTSSubdomains && a.HSTS == "" {
		return invalid("includeSubDomains needs HSTS")
	}
	if a.FrameOptions != "" && a.FrameOptions != "SAMEORIGIN" && a.FrameOptions != "DENY" {
		return invalid("X-Frame-Options must be off, SAMEORIGIN or DENY")
	}
	if a.ReferrerPolicy != "" && !contains(referrerPolicies, a.ReferrerPolicy) {
		return invalid("unknown Referrer-Policy")
	}
	if _, ok := cspPresets[a.CSP]; a.CSP != "" && !ok {
		return invalid("unknown Content-Security-Policy preset")
	}
	if a.Canonical != "" {
		if a.Canonical != "www" && a.Canonical != "bare" {
			return invalid("the canonical host must be www or bare")
		}
		bare, www := wwwForms(s.Domain)
		if validate.Domain(bare) != nil || validate.Domain(www) != nil || strings.Count(bare, ".") < 1 {
			return invalid("this domain has no www form")
		}
	}
	return nil
}

// validateAccessHosts checks that the names the canonical host needs are still
// there: the other form must redirect to the domain, or the canonical form must
// be an alias. It runs whenever the host names change.
func (s Site) validateAccessHosts() error {
	t := s.canonicalTarget()
	if t == "" {
		return nil
	}
	other := s.canonicalOther()
	if t == s.Domain {
		if !contains(s.Redirects, other) {
			return invalid("%s must stay a redirect name while the canonical host is set; turn it off on the Access tab first", other)
		}
		return nil
	}
	if !contains(s.Aliases, t) {
		return invalid("%s must stay an alias while the canonical host is set; turn it off on the Access tab first", t)
	}
	return nil
}

// redacted is a copy of the site without password hashes, for anything that
// leaves the agent.
func (s Site) redacted() Site {
	if s.Access == nil {
		return s
	}
	a := *s.Access
	if a.Auth != nil {
		auth := AccessAuth{Path: a.Auth.Path}
		for _, u := range a.Auth.Users {
			auth.Users = append(auth.Users, AccessUser{Name: u.Name})
		}
		a.Auth = &auth
	}
	if a.IP != nil {
		ip := *a.IP
		ip.List = append([]string(nil), a.IP.List...)
		a.IP = &ip
	}
	s.Access = &a
	return s
}

// ---------------------------------------------------------------- rendering

// accessActive is the policy to render: none for an offline site.
func (s Site) accessActive() *SiteAccess {
	if s.Isolated || s.Access.empty() {
		return nil
	}
	return s.Access
}

// pathRegex is a regular expression for a path prefix: the path itself and
// everything below it. Only '.' needs escaping in the allowed characters.
func pathRegex(p string) string { return "^" + strings.ReplaceAll(p, ".", `\.`) + "(/|$)" }

// sitePathRegex is pathRegex for a site: on a PHP site a front controller also
// answers /index.php/<path> (the framework routes by PATH_INFO), so that form
// of the address is covered too.
func sitePathRegex(s Site, p string) string {
	if s.Kind == "php" {
		return `^(/index\.php)?` + strings.ReplaceAll(p, ".", `\.`) + "(/|$)"
	}
	return pathRegex(p)
}

func hostRegex(h string) string { return strings.ReplaceAll(h, ".", `\.`) }

func badBotsRegex() string { return "(" + strings.Join(badBots, "|") + ")" }

func (a *SiteAccess) hstsValue() string {
	v := fmt.Sprintf("max-age=%d", hstsAges[a.HSTS])
	if a.HSTSSubdomains {
		v += "; includeSubDomains"
	}
	return v
}

// headers lists the response headers of the policy (HSTS only with HTTPS).
func (a *SiteAccess) headers(https bool) [][2]string {
	var h [][2]string
	if a.HSTS != "" && https {
		h = append(h, [2]string{"Strict-Transport-Security", a.hstsValue()})
	}
	if a.FrameOptions != "" {
		h = append(h, [2]string{"X-Frame-Options", a.FrameOptions})
	}
	if a.NoSniff {
		h = append(h, [2]string{"X-Content-Type-Options", "nosniff"})
	}
	if a.ReferrerPolicy != "" {
		h = append(h, [2]string{"Referrer-Policy", a.ReferrerPolicy})
	}
	if a.CSP != "" {
		h = append(h, [2]string{"Content-Security-Policy", cspPresets[a.CSP]})
	}
	if a.NoIndex {
		h = append(h, [2]string{"X-Robots-Tag", "noindex, nofollow"})
	}
	return h
}

// refererHosts are the names whose pages may show the site's images.
func (s Site) refererHosts() []string { return append([]string{s.Domain}, s.Aliases...) }

// canonicalRedirect says where requests for the domain go, if anywhere. When the
// canonical form is an alias that has no certificate yet, nothing is redirected:
// that alias itself still redirects to the domain, and the two would loop.
func (s Site) canonicalRedirect() (host, scheme string, ok bool) {
	t := s.canonicalTarget()
	if t == "" || t == s.Domain || !contains(s.Aliases, t) || !s.covered(t) {
		return "", "", false
	}
	if s.TLS {
		return t, "https", true
	}
	return t, "http", true
}

func varPrefix(domain string) string { return upstreamName(domain) }

// nginxAccessHTTP writes the http-level part (maps, geo, the rate limit zone).
// The per-site file is included in the http block, beside the server blocks.
func nginxAccessHTTP(s Site) string {
	a := s.accessActive()
	if a == nil {
		return ""
	}
	v := varPrefix(s.Domain)
	var b strings.Builder
	scopeMap := func(name, path, in, out string) {
		fmt.Fprintf(&b, "map $uri $%s_%s {\n\t~%s %s;\n", v, name, acmePathPattern, out)
		if path == "" {
			fmt.Fprintf(&b, "\tdefault %s;\n}\n", in)
			return
		}
		fmt.Fprintf(&b, "\t~%s %s;\n\tdefault %s;\n}\n", sitePathRegex(s, path), in, out)
	}
	if a.Auth != nil {
		scopeMap("auth", a.Auth.Path, `"`+accessRealm+`"`, "off")
	}
	if a.IP != nil {
		scopeMap("ips", a.IP.Path, "1", "0")
		fmt.Fprintf(&b, "geo $%s_ipl {\n\tdefault 0;\n", v)
		for _, ip := range a.IP.List {
			fmt.Fprintf(&b, "\t%s 1;\n", ip)
		}
		b.WriteString("}\n")
		// In scope and listed (deny) or in scope and not listed (allow) is refused.
		refuse := "11"
		if a.IP.Mode == "allow" {
			refuse = "10"
		}
		fmt.Fprintf(&b, "map \"$%s_ips$%s_ipl\" $%s_ipd {\n\tdefault 0;\n\t%s 1;\n}\n", v, v, v, refuse)
	}
	if a.RateLimit > 0 {
		// Requests with an empty key are not counted: certificate challenges never are.
		fmt.Fprintf(&b, "map $uri $%s_rlk {\n\t~%s \"\";\n\tdefault $binary_remote_addr;\n}\n", v, acmePathPattern)
		fmt.Fprintf(&b, "limit_req_zone $%s_rlk zone=%s_rl:1m rate=%dr/s;\n", v, v, a.RateLimit)
	}
	if _, _, ok := s.canonicalRedirect(); ok {
		fmt.Fprintf(&b, "map \"$host$uri\" $%s_canon {\n\tdefault 0;\n\t~^%s/\\.well-known/acme-challenge/ 0;\n\t~^%s/ 1;\n}\n", v, hostRegex(s.Domain), hostRegex(s.Domain))
	}
	if a.Hotlink {
		fmt.Fprintf(&b, "map $uri $%s_img {\n\tdefault 0;\n\t~*%s 1;\n}\n", v, imageExt)
		fmt.Fprintf(&b, "map \"$%s_img:$invalid_referer\" $%s_hotlink {\n\tdefault 0;\n\t1:1 1;\n}\n", v, v)
	}
	return b.String()
}

// nginxAccessServer writes the directives of the main server block. The
// certificate challenge path is exempt from every rule.
func nginxAccessServer(s Site) string {
	a := s.accessActive()
	if a == nil {
		return ""
	}
	v := varPrefix(s.Domain)
	var b strings.Builder
	if host, scheme, ok := s.canonicalRedirect(); ok {
		fmt.Fprintf(&b, "\tif ($%s_canon) {\n\t\treturn 301 %s://%s$request_uri;\n\t}\n", v, scheme, host)
	}
	if a.BlockBots {
		fmt.Fprintf(&b, "\tif ($http_user_agent ~* \"%s\") {\n\t\treturn 403;\n\t}\n", badBotsRegex())
	}
	if a.IP != nil {
		fmt.Fprintf(&b, "\tif ($%s_ipd) {\n\t\treturn 403;\n\t}\n", v)
	}
	if a.Hotlink {
		fmt.Fprintf(&b, "\tvalid_referers none blocked %s;\n\tif ($%s_hotlink) {\n\t\treturn 403;\n\t}\n", strings.Join(s.refererHosts(), " "), v)
	}
	if a.RateLimit > 0 {
		fmt.Fprintf(&b, "\tlimit_req zone=%s_rl burst=%d nodelay;\n\tlimit_req_status 429;\n", v, accessBurst)
	}
	if a.Auth != nil {
		fmt.Fprintf(&b, "\tauth_basic $%s_auth;\n\tauth_basic_user_file %s;\n", v, authFile(nginxAuthDir, s.Domain))
	}
	for _, h := range a.headers(s.TLS) {
		fmt.Fprintf(&b, "\tadd_header %s \"%s\" always;\n", h[0], h[1])
	}
	return b.String()
}

// apacheAccess writes the directives of the main virtual host. The sections
// use AuthMerging And, so they add to the rules already there (dotfiles and
// PHP in uploads stay refused) instead of replacing them, and the password and
// the address rule are both required where both apply.
func apacheAccess(s Site) string {
	a := s.accessActive()
	if a == nil {
		return ""
	}
	var b strings.Builder
	for _, h := range a.headers(s.TLS) {
		fmt.Fprintf(&b, "\tHeader always set %s \"%s\"\n", h[0], h[1])
	}
	rewrite := false
	on := func() {
		if !rewrite {
			b.WriteString("\tRewriteEngine On\n")
			rewrite = true
		}
	}
	if host, scheme, ok := s.canonicalRedirect(); ok {
		on()
		fmt.Fprintf(&b, "\tRewriteCond %%{HTTP_HOST} ^%s(:[0-9]+)?$ [NC]\n\tRewriteCond %%{REQUEST_URI} !%s\n\tRewriteRule ^ %s://%s%%{REQUEST_URI} [R=301,L]\n", hostRegex(s.Domain), acmePathPattern, scheme, host)
	}
	if a.BlockBots {
		on()
		fmt.Fprintf(&b, "\tRewriteCond %%{HTTP_USER_AGENT} %s [NC]\n\tRewriteRule ^ - [F]\n", badBotsRegex())
	}
	if a.Hotlink {
		on()
		hosts := make([]string, 0, len(s.refererHosts()))
		for _, h := range s.refererHosts() {
			hosts = append(hosts, hostRegex(h))
		}
		fmt.Fprintf(&b, "\tRewriteCond %%{HTTP_REFERER} !^$\n\tRewriteCond %%{HTTP_REFERER} !^https?://(%s)(:[0-9]+)?(/|$) [NC]\n\tRewriteRule %s - [F,NC]\n", strings.Join(hosts, "|"), imageExt)
	}
	scope := func(path string) string {
		if path == "" {
			return `^/(?!\.well-known/acme-challenge/)`
		}
		return sitePathRegex(s, path)
	}
	if a.Auth != nil {
		fmt.Fprintf(&b, "\t<LocationMatch \"%s\">\n\t\tAuthMerging And\n\t\tAuthType Basic\n\t\tAuthName \"%s\"\n\t\tAuthBasicProvider file\n\t\tAuthUserFile %s\n\t\tRequire valid-user\n\t</LocationMatch>\n", scope(a.Auth.Path), accessRealm, authFile(apacheAuthDir, s.Domain))
	}
	if a.IP != nil {
		fmt.Fprintf(&b, "\t<LocationMatch \"%s\">\n\t\tAuthMerging And\n\t\t<RequireAll>\n", scope(a.IP.Path))
		if a.IP.Mode == "allow" {
			fmt.Fprintf(&b, "\t\t\tRequire ip %s\n", strings.Join(a.IP.List, " "))
		} else {
			fmt.Fprintf(&b, "\t\t\tRequire all granted\n\t\t\tRequire not ip %s\n", strings.Join(a.IP.List, " "))
		}
		b.WriteString("\t\t</RequireAll>\n\t</LocationMatch>\n")
	}
	return b.String()
}

// caddyAccess writes the directives of the site block. Caddy sorts directives
// itself: redir, then basicauth, then respond, then the handlers that serve.
func caddyAccess(s Site) string {
	a := s.accessActive()
	if a == nil {
		return ""
	}
	var b strings.Builder
	const acme = "\t\tnot path /.well-known/acme-challenge/*\n"
	pathLine := func(p string) string {
		if p == "" {
			return ""
		}
		if s.Kind == "php" { // a front controller also answers /index.php/<path>
			return fmt.Sprintf("\t\tpath %s %s/* /index.php%s /index.php%s/*\n", p, p, p, p)
		}
		return fmt.Sprintf("\t\tpath %s %s/*\n", p, p)
	}
	// Caddy serves HTTPS by itself, so HSTS is always sent when chosen.
	if h := a.headers(true); len(h) > 0 {
		b.WriteString("\theader {\n")
		for _, x := range h {
			fmt.Fprintf(&b, "\t\t%s \"%s\"\n", x[0], x[1])
		}
		b.WriteString("\t}\n")
	}
	if t := s.canonicalTarget(); t != "" && t != s.Domain && contains(s.Aliases, t) {
		fmt.Fprintf(&b, "\t@jj_canon {\n\t\thost %s\n%s\t}\n\tredir @jj_canon https://%s{uri} permanent\n", s.Domain, acme, t)
	}
	if a.Auth != nil {
		fmt.Fprintf(&b, "\t@jj_auth {\n%s%s\t}\n\tbasicauth @jj_auth {\n", acme, pathLine(a.Auth.Path))
		for _, u := range a.Auth.Users {
			// Base64 of the hash is accepted by every Caddy 2 release.
			fmt.Fprintf(&b, "\t\t%s %s\n", u.Name, base64.StdEncoding.EncodeToString([]byte(u.Hash)))
		}
		b.WriteString("\t}\n")
	}
	if a.BlockBots {
		fmt.Fprintf(&b, "\t@jj_badbot header_regexp User-Agent (?i)%s\n\trespond @jj_badbot 403\n", badBotsRegex())
	}
	if a.IP != nil {
		match := "remote_ip"
		if a.IP.Mode == "allow" {
			match = "not remote_ip"
		}
		fmt.Fprintf(&b, "\t@jj_ip {\n%s%s\t\t%s %s\n\t}\n\trespond @jj_ip 403\n", acme, pathLine(a.IP.Path), match, strings.Join(a.IP.List, " "))
	}
	if a.Hotlink {
		hosts := make([]string, 0, len(s.refererHosts()))
		for _, h := range s.refererHosts() {
			hosts = append(hosts, hostRegex(h))
		}
		fmt.Fprintf(&b, "\t@jj_hotlink {\n\t\tpath_regexp (?i)%s\n\t\theader Referer *\n\t\tnot header_regexp Referer ^https?://(%s)(:[0-9]+)?(/|$)\n\t}\n\trespond @jj_hotlink 403\n", imageExt, strings.Join(hosts, "|"))
	}
	return b.String()
}

// ---------------------------------------------------------------- password files (Nginx, Apache)

func authFile(dir, domain string) string { return dir + "/" + domain + ".htpasswd" }

// htpasswd writes the users in the format Nginx and Apache read. Both accept
// the $2y$ prefix of bcrypt, which is the same algorithm as Go's $2a$.
func htpasswd(users []AccessUser) []byte {
	var b strings.Builder
	for _, u := range users {
		h := u.Hash
		if strings.HasPrefix(h, "$2a$") || strings.HasPrefix(h, "$2b$") {
			h = "$2y$" + h[4:]
		}
		b.WriteString(u.Name + ":" + h + "\n")
	}
	return []byte(b.String())
}

// syncAuthFiles writes one password file per protected site into dir, readable
// by root and the web server's group only, and removes the files of sites that
// are no longer protected. The returned function puts everything back.
func syncAuthFiles(env *Env, dir, webUser string, sites []Site) (func(), error) {
	want := map[string][]byte{}
	for _, s := range sites {
		if s.Access != nil && s.Access.Auth != nil && validate.Domain(s.Domain) == nil {
			want[s.Domain+".htpasswd"] = htpasswd(s.Access.Auth.Users)
		}
	}
	old := map[string][]byte{}
	names, _ := env.Files.ReadDir(dir)
	for _, n := range names {
		if strings.HasSuffix(n, ".htpasswd") {
			if b, err := env.Files.ReadFile(dir + "/" + n); err == nil {
				old[n] = b
			}
		}
	}
	if len(want) == 0 && len(old) == 0 {
		return func() {}, nil
	}
	gid := 0
	if len(want) > 0 {
		_, g, err := lookupUser(env, webUser)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the web server's account was not found"}
		}
		gid = g
	}
	write := func(n string, b []byte) error {
		if err := env.Files.WriteAtomic(dir+"/"+n, b, 0o640); err != nil {
			return err
		}
		return env.Files.Chown(dir+"/"+n, 0, gid)
	}
	restore := func() {
		for n := range want {
			if b, ok := old[n]; ok {
				_ = write(n, b)
			} else {
				_ = env.Files.Remove(dir + "/" + n)
			}
		}
		for n, b := range old {
			if _, ok := want[n]; !ok {
				_ = write(n, b)
			}
		}
	}
	if len(want) > 0 {
		if err := env.Files.MkdirAll(dir, 0o750); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the password folder could not be created"}
		}
		if err := env.Files.Chown(dir, 0, gid); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the password folder could not be prepared"}
		}
	}
	for n, b := range want {
		if err := write(n, b); err != nil {
			restore()
			return nil, &Error{Code: CodeFailed, Message: "a password file could not be written"}
		}
	}
	for n := range old {
		if _, ok := want[n]; !ok {
			_ = env.Files.Remove(dir + "/" + n)
		}
	}
	return restore, nil
}

// ---------------------------------------------------------------- actions

type accessUserParams struct {
	Name string `json:"name"`
	// Password is given only for a user that is new or gets a new password.
	Password string `json:"password"`
}

type accessParams struct {
	Domain string `json:"domain"`
	Auth   *struct {
		Path  string             `json:"path"`
		Users []accessUserParams `json:"users"`
	} `json:"auth"`
	IP *struct {
		Path string   `json:"path"`
		Mode string   `json:"mode"`
		List []string `json:"list"`
	} `json:"ip"`
	RateLimit      int    `json:"rate_limit"`
	BlockBots      bool   `json:"block_bots"`
	HSTS           string `json:"hsts"`
	HSTSSubdomains bool   `json:"hsts_subdomains"`
	FrameOptions   string `json:"frame_options"`
	NoSniff        bool   `json:"nosniff"`
	ReferrerPolicy string `json:"referrer_policy"`
	CSP            string `json:"csp"`
	Canonical      string `json:"canonical"`
	Hotlink        bool   `json:"hotlink"`
}

func accessTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
	}
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// checkPassword refuses passwords bcrypt or HTTP basic auth cannot carry. The
// message never contains the password.
func checkPassword(p string) error {
	if len(p) < minPasswordLen || len(p) > maxPasswordLen || utf8.RuneCountInString(p) < minPasswordLen {
		return invalid("a password must be %d to %d bytes long", minPasswordLen, maxPasswordLen)
	}
	if !utf8.ValidString(p) || strings.ContainsRune(p, utf8.RuneError) {
		return invalid("a password is not valid text")
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return invalid("a password cannot contain control characters")
		}
	}
	return nil
}

// buildAccess turns the parameters into a policy, hashing new passwords and
// keeping the hashes of users whose password is not changed.
func buildAccess(p accessParams, old *SiteAccess) (*SiteAccess, error) {
	a := &SiteAccess{RateLimit: p.RateLimit, BlockBots: p.BlockBots, HSTS: p.HSTS, HSTSSubdomains: p.HSTSSubdomains,
		FrameOptions: p.FrameOptions, NoSniff: p.NoSniff, ReferrerPolicy: p.ReferrerPolicy, CSP: p.CSP, Canonical: p.Canonical, Hotlink: p.Hotlink}
	if old != nil {
		a.NoIndex = old.NoIndex // set by a staging copy; not a field of the Access tab
	}
	if p.Auth != nil && len(p.Auth.Users) > 0 {
		path, err := cleanAccessPath(p.Auth.Path)
		if err != nil {
			return nil, err
		}
		if len(p.Auth.Users) > maxAccessUsers {
			return nil, invalid("at most %d users", maxAccessUsers)
		}
		prev := map[string]string{}
		if old != nil && old.Auth != nil {
			for _, u := range old.Auth.Users {
				prev[u.Name] = u.Hash
			}
		}
		auth := &AccessAuth{Path: path}
		seen := map[string]bool{}
		for _, u := range p.Auth.Users {
			if !accessUserRe.MatchString(u.Name) {
				return nil, invalid("a user name must be 1 to 32 lower-case letters, digits, . _ or -, starting with a letter or digit")
			}
			if seen[u.Name] {
				return nil, invalid("the user %s is listed twice", u.Name)
			}
			seen[u.Name] = true
			if u.Password == "" {
				h, ok := prev[u.Name]
				if !ok {
					return nil, invalid("give a password for the new user %s", u.Name)
				}
				auth.Users = append(auth.Users, AccessUser{Name: u.Name, Hash: h})
				continue
			}
			if err := checkPassword(u.Password); err != nil {
				return nil, err
			}
			h, err := bcrypt.GenerateFromPassword([]byte(u.Password), accessBcryptCost)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the password could not be hashed"}
			}
			auth.Users = append(auth.Users, AccessUser{Name: u.Name, Hash: string(h)})
		}
		a.Auth = auth
	}
	if p.IP != nil && len(p.IP.List) > 0 {
		path, err := cleanAccessPath(p.IP.Path)
		if err != nil {
			return nil, err
		}
		if len(p.IP.List) > maxAccessIPs {
			return nil, invalid("at most %d addresses", maxAccessIPs)
		}
		ip := &AccessIP{Path: path, Mode: p.IP.Mode}
		seen := map[string]bool{}
		for _, x := range p.IP.List {
			c, err := canonicalIP(strings.TrimSpace(x))
			if err != nil {
				return nil, err
			}
			if seen[c] {
				return nil, invalid("%s is listed twice", c)
			}
			seen[c] = true
			ip.List = append(ip.List, c)
		}
		a.IP = ip
	}
	if a.equalZero() {
		return nil, nil
	}
	return a, nil
}

// accessView is what the panel sees: user names, never hashes.
func accessView(ws string, s Site) map[string]any {
	r := s.redacted()
	a := r.Access
	if a == nil {
		a = &SiteAccess{}
	}
	_, _, canonOK := s.canonicalRedirect()
	canonical := map[string]any{"target": s.canonicalTarget(), "active": s.canonicalTarget() != "" && (s.canonicalTarget() == s.Domain || canonOK || ws == "caddy")}
	bare, www := wwwForms(s.Domain)
	return map[string]any{
		"domain": s.Domain, "kind": s.Kind, "webserver": ws, "tls": s.TLS || ws == "caddy", "isolated": s.Isolated,
		"aliases": nonNil(s.Aliases), "redirects": nonNil(s.Redirects), "access": a, "canonical": canonical,
		"bare": bare, "www": www,
		"rate_limit_available": ws == "nginx", "bad_bots": badBots, "csp_presets": cspPresets, "referrer_policies": referrerPolicies,
	}
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// SiteAccessGet shows a site's access policy without password hashes.
var SiteAccessGet = &Def{
	Name: "site.access.get", MinRole: RoleViewer, Timeout: 15 * time.Second, Target: accessTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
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
		idx := findSite(list, p.Domain)
		if idx < 0 {
			return nil, invalid("no such site")
		}
		ws := ""
		if w, err := activeServer(ctx, env); err == nil {
			ws = w.ID()
		}
		return accessView(ws, list[idx]), nil
	},
}

// SiteAccessSet replaces a site's access policy. Every value is given each
// time; passwords only for users that are new or change theirs. If the web
// server rejects the result, the previous policy is put back.
var SiteAccessSet = &Def{
	Name: "site.access", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: accessTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p accessParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		if p.RateLimit != 0 && ws.ID() != "nginx" {
			return nil, invalid("a request rate limit is not available on %s; it needs Nginx", map[string]string{"caddy": "Caddy", "apache": "Apache"}[ws.ID()])
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		idx := findSite(list, p.Domain)
		if idx < 0 {
			return nil, invalid("no such site")
		}
		old := list[idx]
		next := old
		next.Aliases = append([]string(nil), old.Aliases...)
		next.Redirects = append([]string(nil), old.Redirects...)
		// Cheap checks first, so a bad request never costs a bcrypt hash.
		probe := p
		if probe.Auth != nil {
			probe.Auth = nil
		}
		if a, err := buildAccess(probe, nil); err != nil {
			return nil, err
		} else if err := (Site{Domain: next.Domain, Access: a}).validateAccess(); err != nil {
			return nil, err
		}
		if p.Auth != nil {
			for _, u := range p.Auth.Users {
				if !accessUserRe.MatchString(u.Name) {
					return nil, invalid("a user name must be 1 to 32 lower-case letters, digits, . _ or -, starting with a letter or digit")
				}
				if u.Password != "" {
					if err := checkPassword(u.Password); err != nil {
						return nil, err
					}
				}
			}
		}
		a, err := buildAccess(p, old.Access)
		if err != nil {
			return nil, err
		}
		next.Access = a
		if a != nil && a.HSTS != "" && ws.ID() != "caddy" && !old.TLS {
			return nil, invalid("HSTS needs HTTPS; turn on HTTPS for this site first")
		}
		// The canonical host uses the alias and redirect names: the other form
		// of the domain redirects to it, or the canonical form serves the site.
		if t := next.canonicalTarget(); t != "" {
			other := next.canonicalOther()
			need, list2, conflict := other, &next.Redirects, next.Aliases
			if t != next.Domain {
				need, list2, conflict = t, &next.Aliases, next.Redirects
			}
			if contains(conflict, need) {
				return nil, invalid("%s is already set up the other way on the Overview page; change it there first", need)
			}
			if !contains(*list2, need) {
				if owner := hostOwner(list, need, p.Domain); owner != "" {
					return nil, invalid("%s is already used by %s", need, owner)
				}
				*list2 = append(*list2, need)
			}
		}
		if err := next.validate(); err != nil {
			return nil, err
		}
		if err := next.validateHosts(); err != nil {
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
		out := accessView(ws.ID(), next)
		var uncovered []string
		if next.TLS && ws.ID() != "caddy" {
			for _, h := range next.certHosts() {
				if !contains(next.CertNames, h) {
					uncovered = append(uncovered, h)
				}
			}
		}
		out["needs_certificate"] = nonNil(uncovered)
		return out, nil
	},
}

func init() {
	RegisterDefs(SiteAccessGet, SiteAccessSet)
	permissionDocs["site.access.get"] = permissionInfo{EffectRead, "Shows a site's access rules: protected path and user names (never passwords or their hashes), address rules, rate limit, headers, canonical host and hotlink protection."}
	permissionDocs["site.access"] = permissionInfo{EffectChange, "Sets a site's access rules: password protection (passwords hashed with bcrypt by the agent), allowed or refused addresses, a request rate limit, blocking of known scanners, security headers from fixed choices, the canonical host and hotlink protection. The web server checks the result; a rejected change is undone."}
}
