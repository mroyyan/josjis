package actions

import (
	"context"
	"strings"
	"testing"
)

func hostsCall(e *Env, body string) (any, error) {
	return SiteHosts.Run(context.Background(), e, []byte(body))
}

func TestAliasesAndRedirectsAreRenderedForEveryWebServer(t *testing.T) {
	s := Site{Domain: "example.com", Kind: "static", Aliases: []string{"shop.example.com"}, Redirects: []string{"www.example.com", "old.example.org"}}
	nginx := RenderNginxSite(s)
	for _, want := range []string{"server_name example.com shop.example.com;", "server_name www.example.com old.example.org;", "return 301 http://example.com$request_uri;"} {
		if !strings.Contains(nginx, want) {
			t.Errorf("nginx lacks %q\n%s", want, nginx)
		}
	}
	apache := RenderApacheSite(s)
	for _, want := range []string{"ServerName example.com\n\tServerAlias shop.example.com", "ServerName www.example.com\n\tServerAlias old.example.org", "RewriteRule ^ http://example.com%{REQUEST_URI} [R=301,L]"} {
		if !strings.Contains(apache, want) {
			t.Errorf("apache lacks %q\n%s", want, apache)
		}
	}
	caddy := RenderCaddyfile([]Site{s})
	for _, want := range []string{"example.com, shop.example.com {", "www.example.com, old.example.org {\n\tredir https://example.com{uri} permanent"} {
		if !strings.Contains(caddy, want) {
			t.Errorf("caddy lacks %q\n%s", want, caddy)
		}
	}
}

func TestOnlyNamesWithACertificateAreServedOverHTTPS(t *testing.T) {
	s := Site{Domain: "example.com", Kind: "static", TLS: true, CertNames: []string{"example.com", "www.example.com"},
		Aliases: []string{"shop.example.com"}, Redirects: []string{"www.example.com"}}
	c := RenderNginxSite(s)
	// shop has no certificate yet: it only redirects, over HTTP, to the main domain.
	if strings.Contains(c, "server_name example.com shop.example.com") {
		t.Errorf("an alias without a certificate is served on HTTPS:\n%s", c)
	}
	if !strings.Contains(c, "server_name shop.example.com www.example.com;") || !strings.Contains(c, "return 301 https://example.com$request_uri;") {
		t.Errorf("fallback redirect missing:\n%s", c)
	}
	// www has one: it also gets a TLS block that redirects.
	if !strings.Contains(c, "listen 443 ssl;\n\tlisten [::]:443 ssl;\n\thttp2 on;\n\tserver_name www.example.com;") {
		t.Errorf("no HTTPS redirect for www:\n%s", c)
	}
	s.CertNames = s.certHosts()
	c = RenderNginxSite(s)
	if !strings.Contains(c, "server_name example.com shop.example.com;") {
		t.Errorf("a covered alias is not served:\n%s", c)
	}
}

func TestSiteHostsValidatesAndNeverTakesAnotherSitesName(t *testing.T) {
	e, fs, r := wsEnv("nginx", "")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if err := addSite(t, e, `{"domain":"other.example.net","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["shop.example.com"],"redirects":["www.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
	if !strings.Contains(conf, "server_name example.com shop.example.com;") || !strings.Contains(conf, "server_name www.example.com;") {
		t.Fatalf("config:\n%s", conf)
	}
	bad := []string{
		`{"domain":"example.com","aliases":["other.example.net"]}`,             // another site's domain
		`{"domain":"example.com","aliases":["example.com"]}`,                   // its own
		`{"domain":"example.com","aliases":["a.example.com","a.example.com"]}`, // twice
		`{"domain":"example.com","redirects":["a b.example.com"]}`,
		`{"domain":"example.com","redirects":["a.example.com;\nreturn 200"]}`,
		`{"domain":"example.com","redirects":["*.example.com"]}`,
		`{"domain":"example.com","redirects":["10.0.0.1"]}`,
		`{"domain":"example.com","redirects":["{evil}.example.com"]}`,
		`{"domain":"example.com","aliases":["a1.example.com","a2.example.com","a3.example.com","a4.example.com","a5.example.com","a6.example.com"],"redirects":["b1.example.com","b2.example.com","b3.example.com","b4.example.com","b5.example.com"]}`,
		`{"domain":"nosuch.example.com","aliases":["x.example.com"]}`,
		`{"domain":"example.com","aliases":[],"x":1}`,
	}
	for _, b := range bad {
		if _, err := hostsCall(e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	// A new site cannot take a name that is an alias or redirect of another.
	if err := addSite(t, e, `{"domain":"shop.example.com","kind":"static"}`); err == nil {
		t.Error("a site was created on an alias of another site")
	}
	// A rejected change leaves the configuration as it was.
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["new.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	r.failOn = "nginx -t"
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["broken.example.com"]}`); err == nil {
		t.Fatal("a change was accepted although nginx rejected it")
	}
	list, _ := loadSites(e)
	for _, s := range list {
		if s.Domain == "example.com" && (len(s.Aliases) != 1 || s.Aliases[0] != "new.example.com") {
			t.Errorf("the saved aliases are %v", s.Aliases)
		}
	}
	if !SiteHosts.Sensitive || SiteHosts.MinRole != RoleAdmin {
		t.Error("role or second factor")
	}
}

func TestACertificateCoversTheAliasesToo(t *testing.T) {
	e, fs, r := wsEnv("nginx", "certbot ii  2\n")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := hostsCall(e, `{"domain":"example.com","aliases":["shop.example.com"],"redirects":["www.example.com"]}`); err != nil {
		t.Fatal(err)
	}
	fs.files["/etc/letsencrypt/live/example.com/fullchain.pem"] = []byte("x")
	if _, err := TLSIssue.Run(context.Background(), e, []byte(`{"domain":"example.com","email":"me@example.com","agree":true}`)); err != nil {
		t.Fatal(err)
	}
	call := ""
	for _, c := range r.calls {
		if strings.Contains(c, "certonly") {
			call = c
		}
	}
	for _, want := range []string{"-d example.com -d shop.example.com -d www.example.com", "--cert-name example.com", "--expand"} {
		if !strings.Contains(call, want) {
			t.Errorf("certbot call lacks %q: %s", want, call)
		}
	}
	list, _ := loadSites(e)
	if len(list[0].CertNames) != 3 {
		t.Errorf("cert names %v", list[0].CertNames)
	}
	// Dropping a name takes it out of the covered list as well.
	res, err := hostsCall(e, `{"domain":"example.com","aliases":[],"redirects":["www.example.com"]}`)
	if err != nil {
		t.Fatal(err)
	}
	list, _ = loadSites(e)
	if len(list[0].CertNames) != 2 {
		t.Errorf("cert names after dropping %v", list[0].CertNames)
	}
	_ = res
	// Adding one reports that the certificate has to be renewed.
	res, err = hostsCall(e, `{"domain":"example.com","aliases":["new.example.com"],"redirects":["www.example.com"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]any); len(m["needs_certificate"].([]string)) != 1 {
		t.Errorf("needs_certificate %v", m["needs_certificate"])
	}
}
