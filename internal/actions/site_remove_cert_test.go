package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Found on a real server: a removed site kept its Let's Encrypt certificate,
// and certbot failed to renew it twice a day because the webroot was gone.

func removeSite(e *Env, domain string) (map[string]string, error) {
	b, _ := json.Marshal(map[string]string{"domain": domain})
	res, err := SiteRemove.Run(context.Background(), e, b)
	if err != nil {
		return nil, err
	}
	return res.(map[string]string), nil
}

func certbotCalls(r *wsRunner) []string {
	var out []string
	for _, c := range r.calls {
		if strings.Contains(c, certbotBin) {
			out = append(out, c)
		}
	}
	return out
}

// leSite puts a site with a Let's Encrypt certificate for names on disk.
func leSite(t *testing.T, fs *memFS, p pki, sites string, domain string, names ...string) {
	t.Helper()
	fs.files[sitesPath] = []byte(sites)
	full, _ := certPaths(domain)
	fs.files[full] = []byte(p.cert(names...))
	fs.files[leRenewalConf(domain)] = []byte("version = 2.11\n")
}

func TestRemovingASiteDeletesItsLetsEncryptCertificate(t *testing.T) {
	p := newPKI(t)
	e, fs, r := certEnv("nginx")
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static","tls":true,"aliases":["www.a.example.com"],"cert_names":["a.example.com","www.a.example.com"]},{"domain":"b.example.com","kind":"static"}]`,
		"a.example.com", "a.example.com", "www.a.example.com")
	res, err := removeSite(e, "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	cb := certbotCalls(r)
	if len(cb) != 1 || !strings.HasSuffix(cb[0], "/usr/bin/certbot delete --cert-name a.example.com --non-interactive") || !strings.HasPrefix(cb[0], systemdRun+" ") {
		t.Fatalf("certbot calls %q", cb)
	}
	if res["certificate"] != "deleted" || res["result"] != "removed" {
		t.Fatalf("result %v", res)
	}
	// The other site's certificate (it has none) is not touched, and removing it calls nothing.
	r.calls = nil
	res, err = removeSite(e, "b.example.com")
	if err != nil || len(certbotCalls(r)) != 0 || res["certificate"] != "" {
		t.Fatalf("b: %v %v %q", res, err, r.calls)
	}
}

func TestACertificateIsDeletedEvenWhenAnotherSiteUsesANameOnIt(t *testing.T) {
	p := newPKI(t)
	e, fs, r := certEnv("nginx")
	// a's certificate still lists shop.example.org, an alias a had before; it
	// is now an alias of b. b has a certificate of its own, so nothing uses a's
	// and it could never renew once a's web root is gone: it is deleted.
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static","tls":true},{"domain":"b.example.com","kind":"static","aliases":["shop.example.org"]}]`,
		"a.example.com", "a.example.com", "shop.example.org")
	res, err := removeSite(e, "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(certbotCalls(r)) != 1 || res["certificate"] != "deleted" {
		t.Fatalf("%v %q", res, r.calls)
	}
	// The main domain of a remaining site on the certificate does not keep it either.
	e, fs, r = certEnv("nginx")
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static","tls":true},{"domain":"c.example.com","kind":"static"}]`,
		"a.example.com", "a.example.com", "c.example.com")
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 1 || res["certificate"] != "deleted" {
		t.Fatalf("%v %v %q", res, err, r.calls)
	}
}

func TestCertificateRemovalNeverFailsTheSiteRemoval(t *testing.T) {
	p := newPKI(t)
	const sites = `[{"domain":"a.example.com","kind":"static","tls":true}]`
	// Certbot is not installed.
	e, fs, r := certEnv("nginx")
	r.dpkg = ""
	leSite(t, fs, p, sites, "a.example.com", "a.example.com")
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 0 || !strings.Contains(res["certificate"], "certbot is not installed") {
		t.Fatalf("no certbot: %v %v", res, err)
	}
	// certbot fails (the certificate is already gone, say).
	e, fs, r = certEnv("nginx")
	r.failOn = "certbot delete"
	leSite(t, fs, p, sites, "a.example.com", "a.example.com")
	res, err := removeSite(e, "a.example.com")
	if err != nil || len(certbotCalls(r)) != 1 || !strings.Contains(res["certificate"], "certbot delete --cert-name a.example.com") {
		t.Fatalf("failed certbot: %v %v", res, err)
	}
	if list, _ := loadSites(e); len(list) != 0 {
		t.Fatal("the site was not removed")
	}
	// No certificate on disk: nothing is run and nothing is said.
	e, fs, r = certEnv("nginx")
	fs.files[sitesPath] = []byte(sites)
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 0 || res["certificate"] != "" {
		t.Fatalf("no certificate: %v %v", res, err)
	}
	// Only the renewal file is left (the live folder was removed by hand): it is deleted.
	e, fs, r = certEnv("nginx")
	fs.files[sitesPath] = []byte(`[{"domain":"a.example.com","kind":"static","tls":true,"cert_names":["a.example.com"]}]`)
	fs.files[leRenewalConf("a.example.com")] = []byte("x")
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 1 || res["certificate"] != "deleted" {
		t.Fatalf("renewal only: %v %v", res, err)
	}
}

func TestACertificateNotIssuedForTheSiteIsKept(t *testing.T) {
	p := newPKI(t)
	// The site never had HTTPS through Josjis: a certificate of that name was made by hand.
	e, fs, r := certEnv("nginx")
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static"}]`, "a.example.com", "a.example.com")
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 0 || !strings.Contains(res["certificate"], "not issued through Josjis") {
		t.Fatalf("by hand: %v %v", res, err)
	}
	// The certificate under that name does not cover the domain.
	e, fs, r = certEnv("nginx")
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static","tls":true}]`, "a.example.com", "other.example.net")
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 0 || !strings.Contains(res["certificate"], "does not cover") {
		t.Fatalf("other names: %v %v", res, err)
	}
	// A file that is not a certificate.
	e, fs, r = certEnv("nginx")
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static","tls":true}]`, "a.example.com", "a.example.com")
	full, _ := certPaths("a.example.com")
	fs.files[full] = []byte("junk")
	if res, err := removeSite(e, "a.example.com"); err != nil || len(certbotCalls(r)) != 0 || !strings.Contains(res["certificate"], "could not be read") {
		t.Fatalf("junk: %v %v", res, err)
	}
}

func TestHostileDomainsNeverReachCertbot(t *testing.T) {
	p := newPKI(t)
	e, fs, r := certEnv("nginx")
	leSite(t, fs, p, `[{"domain":"a.example.com","kind":"static","tls":true}]`, "a.example.com", "a.example.com")
	for _, bad := range []string{
		"a.example.com --cert-name b.example.com", "--cert-name=a.example.com", "-a.example.com", "../../etc/a.example.com",
		"a.example.com/../b", "A.EXAMPLE.COM", "a.example.com\n", "a.example.com;rm -rf /", "*.example.com", "a.example.com\x00", "", "localhost",
	} {
		if _, err := removeSite(e, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if len(certbotCalls(r)) != 0 {
		t.Fatalf("certbot ran: %q", r.calls)
	}
	// A hostile name that got into the site list by other means is not used either.
	for _, bad := range []string{"--all", "a.example.com --cert-name b", "../a.example.com"} {
		full, _ := certPaths(bad)
		fs.files[full] = []byte(p.cert("a.example.com"))
		fs.files[leRenewalConf(bad)] = []byte("x")
		if note := removeLECert(context.Background(), e, Site{Domain: bad, TLS: true}, nil); note != "" {
			t.Errorf("%q: %s", bad, note)
		}
	}
	if len(certbotCalls(r)) != 0 {
		t.Fatalf("certbot ran: %q", r.calls)
	}
}
