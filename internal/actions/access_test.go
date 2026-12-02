package actions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

const testPassword = "correct horse battery"

func accessEnv(t *testing.T, server string) (*Env, *memFS, *wsRunner) {
	t.Helper()
	old := accessBcryptCost
	accessBcryptCost = bcrypt.MinCost
	t.Cleanup(func() { accessBcryptCost = old })
	e, fs, r := wsEnv(server, "")
	e.LookupUser = func(name string) (int, int, error) {
		if name == "www-data" {
			return 33, 33, nil
		}
		return 1001, 1001, nil
	}
	return e, fs, r
}

func accessCall(e *Env, body string) (map[string]any, error) {
	res, err := SiteAccessSet.Run(context.Background(), e, json.RawMessage(body))
	if err != nil {
		return nil, err
	}
	return res.(map[string]any), nil
}

func mustHash(t *testing.T) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func mustContain(t *testing.T, server, conf string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(conf, w) {
			t.Errorf("%s config lacks %q\n%s", server, w, conf)
		}
	}
}

func mustNotContain(t *testing.T, server, conf string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(conf, w) {
			t.Errorf("%s config has %q\n%s", server, w, conf)
		}
	}
}

// ---------------------------------------------------------------- rendering

func TestAccessPasswordIsRenderedForEveryWebServer(t *testing.T) {
	h := mustHash(t)
	v := upstreamName("example.com")
	whole := Site{Domain: "example.com", Kind: "static", Access: &SiteAccess{Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: h}}}}}
	n := RenderNginxSite(whole)
	mustContain(t, "nginx", n,
		"map $uri $"+v+"_auth {\n\t~^/\\.well-known/acme-challenge/ off;\n\tdefault \"Restricted\";\n}\n",
		"\tauth_basic $"+v+"_auth;\n\tauth_basic_user_file /etc/nginx/josjis-auth/example.com.htpasswd;\n")
	// The map is in the http context, before the first server block.
	if strings.Index(n, "map $uri") > strings.Index(n, "server {") {
		t.Errorf("map after a server block:\n%s", n)
	}
	a := RenderApacheSite(whole)
	mustContain(t, "apache", a, "\t<LocationMatch \"^/(?!\\.well-known/acme-challenge/)\">\n\t\tAuthMerging And\n\t\tAuthType Basic\n\t\tAuthName \"Restricted\"\n\t\tAuthBasicProvider file\n\t\tAuthUserFile /etc/apache2/josjis-auth/example.com.htpasswd\n\t\tRequire valid-user\n\t</LocationMatch>\n")
	c := RenderCaddyfile([]Site{whole})
	mustContain(t, "caddy", c, "\t@jj_auth {\n\t\tnot path /.well-known/acme-challenge/*\n\t}\n\tbasicauth @jj_auth {\n\t\talice "+base64.StdEncoding.EncodeToString([]byte(h))+"\n\t}\n")
	mustNotContain(t, "caddy", c, h) // only the base64 form

	path := whole
	path.Access = &SiteAccess{Auth: &AccessAuth{Path: "/wp-admin", Users: whole.Access.Auth.Users}}
	mustContain(t, "nginx", RenderNginxSite(path), "\t~^/\\.well-known/acme-challenge/ off;\n\t~^/wp-admin(/|$) \"Restricted\";\n\tdefault off;\n")
	mustContain(t, "apache", RenderApacheSite(path), "<LocationMatch \"^/wp-admin(/|$)\">")
	mustContain(t, "caddy", RenderCaddyfile([]Site{path}), "\t@jj_auth {\n\t\tnot path /.well-known/acme-challenge/*\n\t\tpath /wp-admin /wp-admin/*\n\t}\n")
	dotted := whole
	dotted.Access = &SiteAccess{Auth: &AccessAuth{Path: "/a.b/c~d_e-f", Users: whole.Access.Auth.Users}}
	mustContain(t, "nginx", RenderNginxSite(dotted), `~^/a\.b/c~d_e-f(/|$) "Restricted";`)
}

func TestAccessCertificateChallengeStaysReachableOnNginx(t *testing.T) {
	s := Site{Domain: "example.com", Kind: "php", TLS: true, CertNames: []string{"example.com"}, Access: &SiteAccess{
		Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: mustHash(t)}}}, IP: &AccessIP{Mode: "allow", List: []string{"10.0.0.0/8"}}, RateLimit: 5}}
	n := RenderNginxSite(s)
	v := upstreamName("example.com")
	// Every scope map sends the challenge path to "no rule".
	for _, m := range []string{"_auth", "_ips", "_rlk"} {
		if !strings.Contains(n, "$"+v+m+" {\n\t~^/\\.well-known/acme-challenge/ ") {
			t.Errorf("%s map does not exempt the challenge first:\n%s", m, n)
		}
	}
	// The port-80 server that answers the challenge has no rules at all.
	plain := n[strings.Index(n, "server {\n\tlisten 80;"):]
	plain = plain[:strings.Index(plain, "}\n}\n")]
	mustNotContain(t, "nginx :80", plain, "auth_basic", "limit_req", "_ipd")
}

func TestAccessIPRulesAreRenderedForEveryWebServer(t *testing.T) {
	v := upstreamName("example.com")
	allow := Site{Domain: "example.com", Kind: "proxy", Port: 3000, Access: &SiteAccess{IP: &AccessIP{Mode: "allow", List: []string{"203.0.113.0/24", "2001:db8::/32", "198.51.100.7"}}}}
	n := RenderNginxSite(allow)
	mustContain(t, "nginx", n,
		"geo $"+v+"_ipl {\n\tdefault 0;\n\t203.0.113.0/24 1;\n\t2001:db8::/32 1;\n\t198.51.100.7 1;\n}\n",
		"map \"$"+v+"_ips$"+v+"_ipl\" $"+v+"_ipd {\n\tdefault 0;\n\t10 1;\n}\n",
		"\tif ($"+v+"_ipd) {\n\t\treturn 403;\n\t}\n")
	mustContain(t, "apache", RenderApacheSite(allow), "\t\t<RequireAll>\n\t\t\tRequire ip 203.0.113.0/24 2001:db8::/32 198.51.100.7\n\t\t</RequireAll>\n")
	mustContain(t, "caddy", RenderCaddyfile([]Site{allow}), "\t@jj_ip {\n\t\tnot path /.well-known/acme-challenge/*\n\t\tnot remote_ip 203.0.113.0/24 2001:db8::/32 198.51.100.7\n\t}\n\trespond @jj_ip 403\n")

	deny := allow
	deny.Access = &SiteAccess{IP: &AccessIP{Path: "/admin", Mode: "deny", List: []string{"192.0.2.1"}}}
	mustContain(t, "nginx", RenderNginxSite(deny), "\t11 1;\n", "\t~^/admin(/|$) 1;\n\tdefault 0;\n")
	mustContain(t, "apache", RenderApacheSite(deny), "<LocationMatch \"^/admin(/|$)\">", "\t\t\tRequire all granted\n\t\t\tRequire not ip 192.0.2.1\n")
	mustContain(t, "caddy", RenderCaddyfile([]Site{deny}), "\t\tpath /admin /admin/*\n\t\tremote_ip 192.0.2.1\n")
}

func TestAccessPasswordAndAddressesAreBothRequired(t *testing.T) {
	s := Site{Domain: "example.com", Kind: "php", Access: &SiteAccess{
		Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: mustHash(t)}}}, IP: &AccessIP{Mode: "allow", List: []string{"10.0.0.1"}}}}
	n := RenderNginxSite(s)
	// No "satisfy any": the address check refuses first, then the password is asked.
	mustNotContain(t, "nginx", n, "satisfy")
	if strings.Index(n, "_ipd) {") > strings.Index(n, "auth_basic $") {
		t.Error("the address rule must come first")
	}
	a := RenderApacheSite(s)
	// Two sections, each merged with And: both apply, and neither replaces the dotfile or uploads rules.
	if strings.Count(a, "AuthMerging And") != 2 {
		t.Errorf("apache:\n%s", a)
	}
	mustNotContain(t, "apache", a, "RequireAny", "Satisfy Any")
}

func TestAccessRateLimitAndBotsAreRendered(t *testing.T) {
	v := upstreamName("example.com")
	s := Site{Domain: "example.com", Kind: "app", Port: 3000, Access: &SiteAccess{RateLimit: 7, BlockBots: true}}
	n := RenderNginxSite(s)
	mustContain(t, "nginx", n,
		"map $uri $"+v+"_rlk {\n\t~^/\\.well-known/acme-challenge/ \"\";\n\tdefault $binary_remote_addr;\n}\n",
		"limit_req_zone $"+v+"_rlk zone="+v+"_rl:1m rate=7r/s;\n",
		"\tlimit_req zone="+v+"_rl burst=20 nodelay;\n\tlimit_req_status 429;\n",
		"\tif ($http_user_agent ~* \"(sqlmap|nikto|masscan|zgrab|nmap|nuclei|dirbuster|gobuster|wfuzz|acunetix|netsparker|havij)\") {\n\t\treturn 403;\n\t}\n")
	if strings.Index(n, "limit_req_zone") > strings.Index(n, "server {") {
		t.Error("the zone must be in the http context")
	}
	mustContain(t, "apache", RenderApacheSite(s), "\tRewriteEngine On\n\tRewriteCond %{HTTP_USER_AGENT} (sqlmap|nikto|", ") [NC]\n\tRewriteRule ^ - [F]\n")
	mustNotContain(t, "apache", RenderApacheSite(s), "ratelimit", "limit_req")
	c := RenderCaddyfile([]Site{s})
	mustContain(t, "caddy", c, "\t@jj_badbot header_regexp User-Agent (?i)(sqlmap|nikto|", "\trespond @jj_badbot 403\n")
	mustNotContain(t, "caddy", c, "rate")
}

func TestAccessHeadersAreRendered(t *testing.T) {
	a := &SiteAccess{HSTS: "1y", HSTSSubdomains: true, FrameOptions: "DENY", NoSniff: true, ReferrerPolicy: "strict-origin-when-cross-origin", CSP: "strict"}
	s := Site{Domain: "example.com", Kind: "static", TLS: true, CertNames: []string{"example.com"}, Access: a}
	csp := cspPresets["strict"]
	n := RenderNginxSite(s)
	mustContain(t, "nginx", n,
		"\tadd_header Strict-Transport-Security \"max-age=31536000; includeSubDomains\" always;\n",
		"\tadd_header X-Frame-Options \"DENY\" always;\n",
		"\tadd_header X-Content-Type-Options \"nosniff\" always;\n",
		"\tadd_header Referrer-Policy \"strict-origin-when-cross-origin\" always;\n",
		"\tadd_header Content-Security-Policy \""+csp+"\" always;\n")
	// Only in the HTTPS server, never on the port-80 redirect.
	if strings.Count(n, "Strict-Transport-Security") != 1 || strings.Index(n, "Strict-Transport-Security") < strings.Index(n, "listen 443 ssl") {
		t.Errorf("HSTS placement:\n%s", n)
	}
	ap := RenderApacheSite(s)
	mustContain(t, "apache", ap, "\tHeader always set Strict-Transport-Security \"max-age=31536000; includeSubDomains\"\n", "\tHeader always set X-Frame-Options \"DENY\"\n",
		"\tHeader always set X-Content-Type-Options \"nosniff\"\n", "\tHeader always set Content-Security-Policy \""+csp+"\"\n")
	if strings.Index(ap, "Strict-Transport-Security") < strings.Index(ap, "<VirtualHost *:443>") {
		t.Error("apache HSTS outside the HTTPS host")
	}
	c := RenderCaddyfile([]Site{s})
	mustContain(t, "caddy", c, "\theader {\n\t\tStrict-Transport-Security \"max-age=31536000; includeSubDomains\"\n\t\tX-Frame-Options \"DENY\"\n\t\tX-Content-Type-Options \"nosniff\"\n\t\tReferrer-Policy \"strict-origin-when-cross-origin\"\n\t\tContent-Security-Policy \""+csp+"\"\n\t}\n")
	// Without HTTPS on Nginx/Apache no HSTS is sent, even if stored.
	s.TLS = false
	s.Access = &SiteAccess{HSTS: "6m", FrameOptions: "SAMEORIGIN"}
	mustNotContain(t, "nginx", RenderNginxSite(s), "Strict-Transport-Security")
	mustNotContain(t, "apache", RenderApacheSite(s), "Strict-Transport-Security")
	mustContain(t, "caddy", RenderCaddyfile([]Site{s}), "Strict-Transport-Security \"max-age=15768000\"")
	for name, v := range cspPresets {
		if strings.ContainsAny(v, "\"\n{}\\") {
			t.Errorf("preset %s cannot be written safely", name)
		}
	}
}

func TestAccessCanonicalAndHotlinkAreRendered(t *testing.T) {
	v := upstreamName("example.com")
	// The www form is an alias with a certificate: the bare domain redirects to it.
	s := Site{Domain: "example.com", Kind: "static", TLS: true, Aliases: []string{"www.example.com", "shop.example.com"},
		CertNames: []string{"example.com", "www.example.com", "shop.example.com"}, Access: &SiteAccess{Canonical: "www", Hotlink: true}}
	n := RenderNginxSite(s)
	mustContain(t, "nginx", n,
		"map \"$host$uri\" $"+v+"_canon {\n\tdefault 0;\n\t~^example\\.com/\\.well-known/acme-challenge/ 0;\n\t~^example\\.com/ 1;\n}\n",
		"\tif ($"+v+"_canon) {\n\t\treturn 301 https://www.example.com$request_uri;\n\t}\n",
		"map $uri $"+v+"_img {\n\tdefault 0;\n\t~*\\.(png|jpe?g|gif|webp|avif|svg|bmp|ico)$ 1;\n}\n",
		"map \"$"+v+"_img:$invalid_referer\" $"+v+"_hotlink {\n\tdefault 0;\n\t1:1 1;\n}\n",
		"\tvalid_referers none blocked example.com www.example.com shop.example.com;\n\tif ($"+v+"_hotlink) {\n\t\treturn 403;\n\t}\n")
	a := RenderApacheSite(s)
	mustContain(t, "apache", a,
		"\tRewriteCond %{HTTP_HOST} ^example\\.com(:[0-9]+)?$ [NC]\n\tRewriteCond %{REQUEST_URI} !^/\\.well-known/acme-challenge/\n\tRewriteRule ^ https://www.example.com%{REQUEST_URI} [R=301,L]\n",
		"\tRewriteCond %{HTTP_REFERER} !^$\n\tRewriteCond %{HTTP_REFERER} !^https?://(example\\.com|www\\.example\\.com|shop\\.example\\.com)(:[0-9]+)?(/|$) [NC]\n\tRewriteRule \\.(png|jpe?g|gif|webp|avif|svg|bmp|ico)$ - [F,NC]\n")
	if strings.Count(a[strings.Index(a, "<VirtualHost *:443>"):], "RewriteEngine On") != 1 {
		t.Errorf("RewriteEngine repeated:\n%s", a)
	}
	c := RenderCaddyfile([]Site{s})
	mustContain(t, "caddy", c,
		"\t@jj_canon {\n\t\thost example.com\n\t\tnot path /.well-known/acme-challenge/*\n\t}\n\tredir @jj_canon https://www.example.com{uri} permanent\n",
		"\t@jj_hotlink {\n\t\tpath_regexp (?i)\\.(png|jpe?g|gif|webp|avif|svg|bmp|ico)$\n\t\theader Referer *\n\t\tnot header_regexp Referer ^https?://(example\\.com|www\\.example\\.com|shop\\.example\\.com)(:[0-9]+)?(/|$)\n\t}\n\trespond @jj_hotlink 403\n")

	// The alias has no certificate yet: it redirects to the domain, so the domain
	// must not redirect to it (that would loop).
	s.CertNames = []string{"example.com"}
	mustNotContain(t, "nginx", RenderNginxSite(s), "_canon")
	mustNotContain(t, "apache", RenderApacheSite(s), "RewriteCond %{HTTP_HOST}")
	// The domain is already the canonical form: the other form is a plain redirect name.
	bare := Site{Domain: "example.com", Kind: "static", Redirects: []string{"www.example.com"}, Access: &SiteAccess{Canonical: "bare"}}
	mustNotContain(t, "nginx", RenderNginxSite(bare), "_canon")
	mustContain(t, "nginx", RenderNginxSite(bare), "server_name www.example.com;", "return 301 http://example.com$request_uri;")
}

func TestAccessIsNotRenderedForAnOfflineSite(t *testing.T) {
	s := Site{Domain: "example.com", Kind: "php", Isolated: true, Access: &SiteAccess{Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: mustHash(t)}}}, RateLimit: 5, BlockBots: true, NoSniff: true}}
	for name, conf := range map[string]string{"nginx": RenderNginxSite(s), "apache": RenderApacheSite(s), "caddy": RenderCaddyfile([]Site{s})} {
		mustNotContain(t, name, conf, "auth", "limit_req", "nosniff", "sqlmap", "jj_")
	}
}

func TestAccessWorksWithEveryKindOfSite(t *testing.T) {
	h := mustHash(t)
	full := &SiteAccess{Auth: &AccessAuth{Path: "/admin", Users: []AccessUser{{Name: "alice", Hash: h}}}, IP: &AccessIP{Mode: "deny", List: []string{"192.0.2.0/24"}},
		RateLimit: 10, BlockBots: true, FrameOptions: "SAMEORIGIN", NoSniff: true, ReferrerPolicy: "no-referrer", CSP: "upgrade", Hotlink: true}
	sites := []Site{
		{Domain: "static.example.com", Kind: "static"},
		{Domain: "php.example.com", Kind: "php", Isolation: "service", PHPUpload: 64},
		{Domain: "proxy.example.com", Kind: "proxy", Port: 3000},
		{Domain: "app.example.com", Kind: "app", Port: 3001, Runtime: "node", Entry: "server.js"},
		{Domain: "lb.example.com", Kind: "balance", Upstreams: []string{"10.0.0.1:80", "10.0.0.2:80"}, LB: "round_robin"},
	}
	for _, s := range sites {
		s.Access = full
		if err := s.validateAccess(); err != nil {
			t.Fatalf("%s: %v", s.Kind, err)
		}
		without := s
		without.Access = nil
		for name, pair := range map[string][2]string{
			"nginx":  {RenderNginxSite(s), RenderNginxSite(without)},
			"apache": {RenderApacheSite(s), RenderApacheSite(without)},
			"caddy":  {RenderCaddyfile([]Site{s}), RenderCaddyfile([]Site{without})},
		} {
			// The policy only adds: everything the site had before is still there.
			for _, line := range strings.Split(pair[1], "\n") {
				if !strings.Contains(pair[0], line) {
					t.Errorf("%s %s lost %q", name, s.Kind, line)
				}
			}
			if strings.Count(pair[0], "{") != strings.Count(pair[0], "}") {
				t.Errorf("%s %s: unbalanced braces", name, s.Kind)
			}
		}
	}
}

// ---------------------------------------------------------------- validation

func TestAccessValidationRefusesHostileValues(t *testing.T) {
	h := mustHash(t)
	user := func(name, hash string) *SiteAccess {
		return &SiteAccess{Auth: &AccessAuth{Users: []AccessUser{{Name: name, Hash: hash}}}}
	}
	ip := func(mode, path string, list ...string) *SiteAccess {
		return &SiteAccess{IP: &AccessIP{Mode: mode, Path: path, List: list}}
	}
	authPath := func(p string) *SiteAccess {
		return &SiteAccess{Auth: &AccessAuth{Path: p, Users: []AccessUser{{Name: "alice", Hash: h}}}}
	}
	bad := map[string]*SiteAccess{
		"name newline":     user("alice\nbob", h),
		"name colon":       user("alice:x", h),
		"name upper":       user("Alice", h),
		"name brace":       user("a}", h),
		"name semicolon":   user("a;b", h),
		"name dollar":      user("$a", h),
		"name unicode":     user("ålice", h),
		"name long":        user(strings.Repeat("a", 33), h),
		"name empty":       user("", h),
		"name dot start":   user(".a", h),
		"hash plain":       user("alice", "secret"),
		"hash newline":     user("alice", h+"\nbob:x"),
		"hash md5":         user("alice", "$apr1$abcdefgh$abcdefghijklmnopqrstuv"),
		"hash brace":       user("alice", h[:len(h)-1]+"}"),
		"no users":         {Auth: &AccessAuth{}},
		"path traversal":   authPath("/../etc"),
		"path dotdot":      authPath("/a/.."),
		"path dotfile":     authPath("/.git"),
		"path acme":        authPath("/.well-known/acme-challenge"),
		"path relative":    authPath("admin"),
		"path space":       authPath("/a b"),
		"path quote":       authPath(`/a"b`),
		"path semicolon":   authPath("/a;b"),
		"path brace":       authPath("/a{b}"),
		"path dollar":      authPath("/a$b"),
		"path percent":     authPath("/a%2e"),
		"path newline":     authPath("/a\nb"),
		"path nul":         authPath("/a\x00b"),
		"path double":      authPath("/a//b"),
		"path unicode":     authPath("/ä"),
		"path long":        authPath("/" + strings.Repeat("a", 101)),
		"path regex":       authPath("/a(b)|c"),
		"path not clean":   authPath("/admin/"),
		"ip mode":          ip("permit", "", "10.0.0.1"),
		"ip empty":         ip("allow", ""),
		"ip junk":          ip("allow", "", "10.0.0.1; deny all"),
		"ip newline":       ip("allow", "", "10.0.0.1\n"),
		"ip host":          ip("allow", "", "example.com"),
		"ip zone":          ip("allow", "", "fe80::1%eth0"),
		"ip 4in6":          ip("allow", "", "::ffff:10.0.0.1"),
		"ip not canonical": ip("allow", "", "10.0.0.1/8"),
		"ip twice":         ip("deny", "", "10.0.0.1", "10.0.0.1"),
		"ip path":          ip("deny", "/a;b", "10.0.0.1"),
		"ip brace":         ip("deny", "", "{10.0.0.1}"),
		"rate high":        {RateLimit: 101},
		"rate negative":    {RateLimit: -1},
		"hsts value":       {HSTS: "2y"},
		"hsts injection":   {HSTS: "1y\"; evil"},
		"subdomains alone": {HSTSSubdomains: true},
		"frame":            {FrameOptions: "ALLOW-FROM https://evil"},
		"frame lower":      {FrameOptions: "deny"},
		"referrer":         {ReferrerPolicy: "unsafe-url\"; x"},
		"csp free text":    {CSP: "default-src *"},
		"canonical":        {Canonical: "both"},
	}
	for name, a := range bad {
		s := Site{Domain: "example.com", Kind: "static", Access: a}
		if err := s.validateAccess(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := (Site{Domain: "localhost", Kind: "static", Access: &SiteAccess{Canonical: "www"}}).validateAccess(); err == nil {
		t.Error("a single-label domain has no www form")
	}
	// Many users and addresses are capped.
	many := &SiteAccess{Auth: &AccessAuth{}}
	for i := 0; i < 11; i++ {
		many.Auth.Users = append(many.Auth.Users, AccessUser{Name: "u" + strings.Repeat("x", i), Hash: h})
	}
	if (Site{Domain: "example.com", Kind: "static", Access: many}).validateAccess() == nil {
		t.Error("11 users accepted")
	}
	ips := &SiteAccess{IP: &AccessIP{Mode: "allow"}}
	for i := 0; i < 31; i++ {
		ips.IP.List = append(ips.IP.List, "10.0.0."+string(rune('0'+i%10))+string(rune('0'+i/10)))
	}
	if (Site{Domain: "example.com", Kind: "static", Access: ips}).validateAccess() == nil {
		t.Error("31 addresses accepted")
	}
	good := []*SiteAccess{user("a.b_c-1", h), authPath("/wp-admin"), authPath("/a.b/c~d"), ip("allow", "", "10.0.0.0/8", "2001:db8::1", "2001:db8::/48"), {RateLimit: 100}, {HSTS: "6m", HSTSSubdomains: true}, {CSP: "relaxed"}, {ReferrerPolicy: "same-origin"}}
	for i, a := range good {
		if err := (Site{Domain: "example.com", Kind: "static", Access: a}).validateAccess(); err != nil {
			t.Errorf("good %d refused: %v", i, err)
		}
	}
}

// ---------------------------------------------------------------- the actions

func TestSiteAccessPasswordsAreHashedStoredAndNeverReturned(t *testing.T) {
	e, fs, _ := accessEnv(t, "nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	res, err := accessCall(e, `{"domain":"example.com","auth":{"path":"/admin/","users":[{"name":"alice","password":"`+testPassword+`"},{"name":"bob","password":"another long password"}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(res)
	if strings.Contains(string(out), testPassword) || strings.Contains(string(out), "$2") || strings.Contains(string(out), "hash") {
		t.Fatalf("the answer carries a password or hash: %s", out)
	}
	if !strings.Contains(string(out), `"users":[{"name":"alice"},{"name":"bob"}]`) || !strings.Contains(string(out), `"path":"/admin"`) {
		t.Errorf("answer %s", out)
	}
	file := "/etc/nginx/josjis-auth/example.com.htpasswd"
	pw := string(fs.files[file])
	lines := strings.Split(strings.TrimSpace(pw), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "alice:$2y$") || !strings.HasPrefix(lines[1], "bob:$2y$") || strings.Contains(pw, testPassword) {
		t.Fatalf("htpasswd:\n%s", pw)
	}
	if bcrypt.CompareHashAndPassword([]byte(strings.TrimPrefix(lines[0], "alice:")), []byte(testPassword)) != nil {
		t.Error("the stored hash does not match the password")
	}
	if fs.modes[file] != 0o640 || fs.owner[file] != [2]int{0, 33} || fs.owner["/etc/nginx/josjis-auth"] != [2]int{0, 33} {
		t.Errorf("mode %v owner %v dir %v", fs.modes[file], fs.owner[file], fs.owner["/etc/nginx/josjis-auth"])
	}
	saved := string(fs.files[sitesPath])
	if strings.Contains(saved, testPassword) || !strings.Contains(saved, `"hash":"$2a$`) {
		t.Errorf("saved %s", saved)
	}
	// site.list and site.access.get show names only.
	for _, d := range []*Def{SiteList, SiteAccessGet} {
		body := `{}`
		if d == SiteAccessGet {
			body = `{"domain":"example.com"}`
		}
		r, err := d.Run(context.Background(), e, json.RawMessage(body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "$2") || strings.Contains(string(b), "hash") || !strings.Contains(string(b), `"name":"alice"`) {
			t.Errorf("%s returns %s", d.Name, b)
		}
	}
	// The stored list itself still has the hashes after site.list (it redacts a copy).
	if list, _ := loadSites(e); list[0].Access.Auth.Users[0].Hash == "" {
		t.Error("site.list wiped the stored hash")
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
	mustContain(t, "nginx", conf, "auth_basic_user_file /etc/nginx/josjis-auth/example.com.htpasswd;", "~^/admin(/|$) \"Restricted\";")

	// Keeping a user without a password keeps the hash; bob is removed; carol is new.
	aliceHash := lines[0]
	if _, err := accessCall(e, `{"domain":"example.com","auth":{"users":[{"name":"alice"},{"name":"carol","password":"carols password!"}]}}`); err != nil {
		t.Fatal(err)
	}
	pw = string(fs.files[file])
	if !strings.HasPrefix(pw, aliceHash+"\n") || strings.Contains(pw, "bob:") || !strings.Contains(pw, "carol:$2y$") {
		t.Errorf("after change:\n%s", pw)
	}
	// Changing alice's password changes her hash.
	if _, err := accessCall(e, `{"domain":"example.com","auth":{"users":[{"name":"alice","password":"a brand new password"},{"name":"carol"}]}}`); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(string(fs.files[file]), aliceHash) {
		t.Error("the password was not changed")
	}
	// A user that does not exist needs a password.
	if _, err := accessCall(e, `{"domain":"example.com","auth":{"users":[{"name":"dave"}]}}`); err == nil {
		t.Error("a new user without a password was accepted")
	}
	// Removing protection removes the file and the directives.
	if _, err := accessCall(e, `{"domain":"example.com","auth":null}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[file]; ok {
		t.Error("the password file was kept")
	}
	mustNotContain(t, "nginx", string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"]), "auth_basic")
	if list, _ := loadSites(e); list[0].Access != nil {
		t.Errorf("an empty policy is stored: %+v", list[0].Access)
	}
}

func TestSiteAccessApacheWritesItsOwnPasswordFileAndCaddyInlines(t *testing.T) {
	e, fs, _ := accessEnv(t, "apache")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := accessCall(e, `{"domain":"example.com","auth":{"users":[{"name":"alice","password":"`+testPassword+`"}]}}`); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(fs.files["/etc/apache2/josjis-auth/example.com.htpasswd"]), "alice:$2y$") {
		t.Error("apache password file")
	}
	e, fs, _ = accessEnv(t, "caddy")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := accessCall(e, `{"domain":"example.com","auth":{"users":[{"name":"alice","password":"`+testPassword+`"}]}}`); err != nil {
		t.Fatal(err)
	}
	c := string(fs.files[caddyfilePath])
	mustContain(t, "caddy", c, "basicauth @jj_auth {\n\t\talice ")
	mustNotContain(t, "caddy", c, testPassword)
	for p := range fs.files {
		if strings.HasSuffix(p, ".htpasswd") {
			t.Errorf("caddy wrote %s", p)
		}
	}
}

func TestSiteAccessRefusesHostileRequests(t *testing.T) {
	e, fs, r := accessEnv(t, "nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if err := addSite(t, e, `{"domain":"other.example.net","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	pw := func(p string) string {
		b, _ := json.Marshal(p)
		return `{"domain":"example.com","auth":{"users":[{"name":"alice","password":` + string(b) + `}]}}`
	}
	bad := map[string]string{
		"unknown field":      `{"domain":"example.com","x":1}`,
		"unknown user field": `{"domain":"example.com","auth":{"users":[{"name":"alice","password":"` + testPassword + `","hash":"$2a$"}]}}`,
		"no domain":          `{}`,
		"bad domain":         `{"domain":"../etc"}`,
		"no such site":       `{"domain":"nosuch.example.com","nosniff":true}`,
		"short password":     pw("short"),
		"long password":      pw(strings.Repeat("a", 73)),
		"newline password":   pw("abcdefghijkl\nmnop"),
		"nul password":       pw("abcdefghijkl\x00mnop"),
		"tab password":       pw("abcdefghijkl\tmnop"),
		"invalid utf8":       `{"domain":"example.com","auth":{"users":[{"name":"alice","password":"abcdefghijkl\udc00x"}]}}`,
		"user injection":     `{"domain":"example.com","auth":{"users":[{"name":"alice:$2y$04$x\nroot","password":"` + testPassword + `"}]}}`,
		"user twice":         `{"domain":"example.com","auth":{"users":[{"name":"a","password":"` + testPassword + `"},{"name":"a","password":"` + testPassword + `"}]}}`,
		"path traversal":     `{"domain":"example.com","auth":{"path":"/../../etc","users":[{"name":"a","password":"` + testPassword + `"}]}}`,
		"path injection":     `{"domain":"example.com","auth":{"path":"/a;}\nserver{","users":[{"name":"a","password":"` + testPassword + `"}]}}`,
		"ip injection":       `{"domain":"example.com","ip":{"mode":"allow","list":["10.0.0.1 1;\n}"]}}`,
		"ip mode":            `{"domain":"example.com","ip":{"mode":"satisfy any","list":["10.0.0.1"]}}`,
		"rate":               `{"domain":"example.com","rate_limit":1000}`,
		"rate type":          `{"domain":"example.com","rate_limit":"5"}`,
		"hsts no https":      `{"domain":"example.com","hsts":"1y"}`,
		"csp text":           `{"domain":"example.com","csp":"script-src *"}`,
		"referrer":           `{"domain":"example.com","referrer_policy":"${jndi:x}"}`,
		"frame":              `{"domain":"example.com","frame_options":"SAMEORIGIN\"\nadd_header X"}`,
		"canonical":          `{"domain":"example.com","canonical":"other.example.net"}`,
		"too many users":     `{"domain":"example.com","auth":{"users":[` + strings.TrimSuffix(strings.Repeat(`{"name":"u","password":"`+testPassword+`"},`, 11), ",") + `]}}`,
	}
	before := snapshotFS(fs)
	calls := len(r.calls)
	for name, body := range bad {
		_, err := accessCall(e, body)
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		if strings.Contains(err.Error(), testPassword) || strings.Contains(err.Error(), "abcdefghijkl") {
			t.Errorf("%s: the error repeats the password: %v", name, err)
		}
	}
	if snapshotFS(fs) != before || len(r.calls) != calls {
		t.Error("a refused request changed something")
	}
	// The audit target is the domain alone.
	if got := SiteAccessSet.Target(json.RawMessage(pw(testPassword))); got != "example.com" {
		t.Errorf("target %q", got)
	}
	if !SiteAccessSet.Sensitive || SiteAccessSet.MinRole != RoleAdmin || SiteAccessGet.Sensitive || SiteAccessGet.MinRole != RoleViewer {
		t.Error("roles")
	}
}

func TestSiteAccessIsUndoneWhenTheWebServerRejectsIt(t *testing.T) {
	for _, server := range []string{"nginx", "apache"} {
		e, fs, r := accessEnv(t, server)
		if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
			t.Fatal(err)
		}
		if _, err := accessCall(e, `{"domain":"example.com","nosniff":true,"auth":{"users":[{"name":"alice","password":"`+testPassword+`"}]}}`); err != nil {
			t.Fatal(err)
		}
		dir := map[string]string{"nginx": "/etc/nginx", "apache": "/etc/apache2"}[server]
		file := dir + "/josjis-auth/example.com.htpasswd"
		conf := map[string]string{"nginx": "/etc/nginx/conf.d/josjis-example.com.conf", "apache": "/etc/apache2/sites-enabled/josjis-example.com.conf"}[server]
		pw, cf := string(fs.files[file]), string(fs.files[conf])
		r.failOn = map[string]string{"nginx": "nginx -t", "apache": "configtest"}[server]
		if _, err := accessCall(e, `{"domain":"example.com","block_bots":true,"auth":{"users":[{"name":"bob","password":"`+testPassword+`"}]}}`); err == nil {
			t.Fatalf("%s: accepted although the server rejected it", server)
		}
		if string(fs.files[file]) != pw || string(fs.files[conf]) != cf {
			t.Errorf("%s: not restored:\n%s\n%s", server, fs.files[file], fs.files[conf])
		}
		list, _ := loadSites(e)
		if list[0].Access == nil || list[0].Access.BlockBots || list[0].Access.Auth.Users[0].Name != "alice" {
			t.Errorf("%s: saved %+v", server, list[0].Access)
		}
		// Removing protection that is then rejected keeps the file.
		if _, err := accessCall(e, `{"domain":"example.com"}`); err == nil {
			t.Fatal("accepted")
		}
		if string(fs.files[file]) != pw {
			t.Errorf("%s: the password file was lost", server)
		}
	}
}

func TestSiteAccessRateLimitNeedsNginx(t *testing.T) {
	for server, ok := range map[string]bool{"nginx": true, "apache": false, "caddy": false} {
		e, _, _ := accessEnv(t, server)
		if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
			t.Fatal(err)
		}
		_, err := accessCall(e, `{"domain":"example.com","rate_limit":10}`)
		if (err == nil) != ok {
			t.Errorf("%s: %v", server, err)
		}
		if !ok && !strings.Contains(err.Error(), "not available on") {
			t.Errorf("%s: unclear error %v", server, err)
		}
		get, _ := SiteAccessGet.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`))
		if get.(map[string]any)["rate_limit_available"] != ok {
			t.Errorf("%s: availability", server)
		}
	}
}

func TestSiteAccessHSTSNeedsHTTPS(t *testing.T) {
	e, _, _ := accessEnv(t, "nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := accessCall(e, `{"domain":"example.com","hsts":"1y"}`); err == nil {
		t.Fatal("HSTS without HTTPS")
	}
	list, _ := loadSites(e)
	list[0].TLS, list[0].CertNames = true, []string{"example.com"}
	_ = saveSites(e, list)
	if _, err := accessCall(e, `{"domain":"example.com","hsts":"1y","hsts_subdomains":true}`); err != nil {
		t.Fatal(err)
	}
	// Caddy serves HTTPS by itself.
	e, _, _ = accessEnv(t, "caddy")
	_ = addSite(t, e, `{"domain":"example.com","kind":"static"}`)
	if _, err := accessCall(e, `{"domain":"example.com","hsts":"6m"}`); err != nil {
		t.Fatal(err)
	}
}

func TestSiteAccessCanonicalHostUsesTheNamesOfTheSite(t *testing.T) {
	e, fs, _ := accessEnv(t, "nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if err := addSite(t, e, `{"domain":"www.other.example","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	// Bare is the domain: www becomes a redirect name.
	if _, err := accessCall(e, `{"domain":"example.com","canonical":"bare"}`); err != nil {
		t.Fatal(err)
	}
	list, _ := loadSites(e)
	if len(list[0].Redirects) != 1 || list[0].Redirects[0] != "www.example.com" {
		t.Fatalf("redirects %v", list[0].Redirects)
	}
	mustContain(t, "nginx", string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"]), "server_name www.example.com;")
	// The redirect name cannot be removed while the canonical host needs it.
	if _, err := hostsCall(e, `{"domain":"example.com","redirects":[]}`); err == nil {
		t.Error("the redirect the canonical host needs was removed")
	}
	// Choosing www while www redirects to the domain is a conflict to resolve on Overview.
	if _, err := accessCall(e, `{"domain":"example.com","canonical":"www"}`); err == nil {
		t.Error("www accepted while it is a redirect name")
	}
	// Turning it off keeps the name; then www can become the canonical alias.
	if _, err := accessCall(e, `{"domain":"example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","redirects":[]}`); err != nil {
		t.Fatal(err)
	}
	res, err := accessCall(e, `{"domain":"example.com","canonical":"www"}`)
	if err != nil {
		t.Fatal(err)
	}
	list, _ = loadSites(e)
	if len(list[0].Aliases) != 1 || list[0].Aliases[0] != "www.example.com" {
		t.Fatalf("aliases %v", list[0].Aliases)
	}
	mustContain(t, "nginx", string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"]), "return 301 http://www.example.com$request_uri;")
	if res["canonical"].(map[string]any)["active"] != true {
		t.Errorf("canonical %v", res["canonical"])
	}
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":[]}`); err == nil {
		t.Error("the alias the canonical host needs was removed")
	}
	// The other form of a domain that belongs to another site is never taken.
	if _, err := accessCall(e, `{"domain":"www.other.example","canonical":"bare"}`); err != nil {
		t.Fatal(err) // other.example is free
	}
	if err := addSite(t, e, `{"domain":"third.example","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"third.example","aliases":["www.third.example"]}`); err != nil {
		t.Fatal(err)
	}
	if _, err := accessCall(e, `{"domain":"third.example","canonical":"bare"}`); err == nil {
		t.Error("www accepted as a redirect while it is an alias")
	}
}

func TestSiteAccessCanonicalWithHTTPSWaitsForTheCertificate(t *testing.T) {
	e, _, _ := accessEnv(t, "nginx")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	list, _ := loadSites(e)
	list[0].TLS, list[0].CertNames = true, []string{"example.com"}
	_ = saveSites(e, list)
	res, err := accessCall(e, `{"domain":"example.com","canonical":"www"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res["canonical"].(map[string]any)["active"] != false || len(res["needs_certificate"].([]string)) != 1 {
		t.Errorf("answer %v", res)
	}
}

func TestSiteAccessIPAddressesAreCanonicalised(t *testing.T) {
	e, fs, _ := accessEnv(t, "nginx")
	_ = addSite(t, e, `{"domain":"example.com","kind":"static"}`)
	if _, err := accessCall(e, `{"domain":"example.com","ip":{"path":"/","mode":"allow","list":[" 10.1.2.3/8 ","2001:DB8::1","2001:db8:0::/32"]}}`); err != nil {
		t.Fatal(err)
	}
	list, _ := loadSites(e)
	if got := strings.Join(list[0].Access.IP.List, ","); got != "10.0.0.0/8,2001:db8::1,2001:db8::/32" || list[0].Access.IP.Path != "" {
		t.Errorf("list %s path %q", got, list[0].Access.IP.Path)
	}
	mustContain(t, "nginx", string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"]), "\t10.0.0.0/8 1;\n\t2001:db8::1 1;\n")
	// An empty list removes the rule.
	if _, err := accessCall(e, `{"domain":"example.com","ip":{"mode":"allow","list":[]}}`); err != nil {
		t.Fatal(err)
	}
	if list, _ := loadSites(e); list[0].Access != nil {
		t.Error("kept")
	}
}

func TestSiteAccessSurvivesOtherChanges(t *testing.T) {
	e, fs, _ := accessEnv(t, "nginx")
	_ = addSite(t, e, `{"domain":"example.com","kind":"static"}`)
	_ = addSite(t, e, `{"domain":"b.example.com","kind":"static"}`)
	if _, err := accessCall(e, `{"domain":"example.com","auth":{"users":[{"name":"alice","password":"`+testPassword+`"}]}}`); err != nil {
		t.Fatal(err)
	}
	// Another site's change rewrites every file; the policy and its password file stay.
	if _, err := hostsCall(e, `{"domain":"b.example.com","aliases":["c.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"]), "auth_basic") || fs.files["/etc/nginx/josjis-auth/example.com.htpasswd"] == nil {
		t.Error("lost after another change")
	}
	// Removing the site removes its password file.
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/nginx/josjis-auth/example.com.htpasswd"]; ok {
		t.Error("the password file of a removed site was kept")
	}
}

// FuzzAccessValues checks that whatever a path or address looks like, what the
// validators let through can only contain characters that are safe in every
// web server's configuration.
func FuzzAccessValues(f *testing.F) {
	for _, s := range []string{"/admin", "/a.b/c~d", "/../x", "/a;b", "10.0.0.1", "10.0.0.0/8", "2001:db8::/32", "fe80::1%eth0", "::ffff:1.2.3.4", "/a\nb", "{x}"} {
		f.Add(s)
	}
	safePath := regexp.MustCompile(`^(/[A-Za-z0-9_~-][A-Za-z0-9._~-]*)*$`)
	safeIP := regexp.MustCompile(`^[0-9a-f.:/]+$`)
	f.Fuzz(func(t *testing.T, s string) {
		if p, err := cleanAccessPath(s); err == nil && !safePath.MatchString(p) {
			t.Fatalf("path %q let %q through", s, p)
		}
		if c, err := canonicalIP(s); err == nil && !safeIP.MatchString(c) {
			t.Fatalf("address %q let %q through", s, c)
		}
	})
}
