package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type wsRunner struct {
	dpkg   string
	calls  []string
	failOn string
}

func (r *wsRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func wsEnv(server, dpkg string) (*Env, *memFS, *wsRunner) {
	fs, r := newMemFS(), &wsRunner{dpkg: dpkg}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.WebServer = server
	return e, fs, r
}

func addSite(t *testing.T, e *Env, body string) error {
	t.Helper()
	_, err := SiteAdd.Run(context.Background(), e, json.RawMessage(body))
	return err
}

func TestNginxSitesAreWrittenOnePerFileCheckedAndReloaded(t *testing.T) {
	e, fs, r := wsEnv("nginx", "")
	if err := addSite(t, e, `{"domain":"blog.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-blog.example.com.conf"])
	for _, want := range []string{"server_name blog.example.com;", "root /var/www/blog.example.com/current;", "listen 80;", `location ~ /\.(?!well-known)`, "deny all;"} {
		if !strings.Contains(conf, want) {
			t.Errorf("nginx config lacks %q\n%s", want, conf)
		}
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "/usr/sbin/nginx -t") || !strings.HasSuffix(strings.TrimSpace(joined), "systemctl reload -- nginx.service") {
		t.Fatalf("calls:\n%s", joined)
	}
	if strings.Index(joined, "nginx -t") > strings.Index(joined, "reload") {
		t.Fatal("reloaded before checking")
	}
}

func TestNginxPHPSiteBlocksExecutionInUploadsAndUsesWWWData(t *testing.T) {
	conf := RenderNginxSite(Site{Domain: "blog.example.com", Kind: "php"})
	for _, want := range []string{
		"root /var/www/blog.example.com/public;", "index index.php index.html;",
		`location ~* ^/wp-content/uploads/.*\.(php|phtml|phar)$ {`, `location ~* ^/tmp/.*\.(php|phtml|phar)$ {`,
		"fastcgi_pass unix:/run/php/" + siteUser("blog.example.com") + ".sock;", "try_files $uri $uri/ /index.php?$args;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("lacks %q\n%s", want, conf)
		}
	}
	// The uploads rule must come before the generic PHP handler, or it would never match.
	if strings.Index(conf, "wp-content/uploads") > strings.Index(conf, `location ~ \.php$`) {
		t.Fatal("the uploads rule comes after the PHP handler")
	}
	e, fs, _ := wsEnv("nginx", "php-fpm ii  2\n")
	fs.dirs["/etc/php/8.4/fpm/pool.d"] = true
	e.LookupUser = func(string) (int, int, error) { return 990, 989, nil }
	if err := addSite(t, e, `{"domain":"blog.example.com","kind":"php"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"]), "listen.owner = www-data") {
		t.Fatal("the PHP socket must belong to the web server's user")
	}
}

func TestApacheSiteIgnoresHtaccessAndBlocksUploadsExecution(t *testing.T) {
	conf := RenderApacheSite(Site{Domain: "blog.example.com", Kind: "php"})
	for _, want := range []string{
		"<VirtualHost *:80>", "ServerName blog.example.com", "AllowOverride None", "Options -Indexes",
		`<LocationMatch "^/wp-content/uploads/.*\.(php|phtml|phar)$">`, "Require all denied",
		`SetHandler "proxy:unix:/run/php/` + siteUser("blog.example.com") + `.sock|fcgi://localhost"`, "FallbackResource /index.php",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("lacks %q\n%s", want, conf)
		}
	}
	proxy := RenderApacheSite(Site{Domain: "api.example.com", Kind: "app", Port: 3000})
	if !strings.Contains(proxy, "ProxyPass / http://127.0.0.1:3000/") {
		t.Errorf("proxy:\n%s", proxy)
	}
}

func TestApacheEnablesItsModulesOnceThenChecksAndReloads(t *testing.T) {
	e, fs, r := wsEnv("apache", "")
	if err := addSite(t, e, `{"domain":"blog.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{"/usr/sbin/a2enmod -q proxy proxy_http proxy_fcgi proxy_balancer lbmethod_byrequests lbmethod_bybusyness slotmem_shm rewrite headers ssl socache_shmcb", "systemctl restart -- apache2.service", "apache2ctl configtest", "systemctl reload -- apache2.service"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q\n%s", want, joined)
		}
	}
	if _, ok := fs.files["/etc/apache2/sites-enabled/josjis-blog.example.com.conf"]; !ok {
		t.Fatal("virtual host not written")
	}
	// Once the modules are on, they are not enabled again.
	for _, m := range apacheModules {
		fs.files["/etc/apache2/mods-enabled/"+m+".load"] = []byte("x")
	}
	r.calls = nil
	if err := addSite(t, e, `{"domain":"two.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(r.calls, "\n"), "a2enmod") {
		t.Fatal("modules enabled twice")
	}
}

func TestARejectedConfigIsRolledBackOnBothServers(t *testing.T) {
	for _, c := range []struct{ server, dir, failOn, name string }{
		{"nginx", "/etc/nginx/conf.d", "nginx -t", "josjis-a.example.com.conf"},
		{"apache", "/etc/apache2/sites-enabled", "configtest", "josjis-a.example.com.conf"},
	} {
		e, fs, r := wsEnv(c.server, "")
		if c.server == "apache" {
			for _, m := range apacheModules {
				fs.files["/etc/apache2/mods-enabled/"+m+".load"] = []byte("x")
			}
		}
		if err := addSite(t, e, `{"domain":"a.example.com","kind":"static"}`); err != nil {
			t.Fatal(err)
		}
		good := string(fs.files[c.dir+"/"+c.name])
		r.failOn = c.failOn
		if err := addSite(t, e, `{"domain":"b.example.com","kind":"static"}`); err == nil {
			t.Fatalf("%s: expected failure", c.server)
		}
		if string(fs.files[c.dir+"/"+c.name]) != good {
			t.Errorf("%s: the working site was changed", c.server)
		}
		if _, ok := fs.files[c.dir+"/josjis-b.example.com.conf"]; ok {
			t.Errorf("%s: the rejected site's file was left behind", c.server)
		}
		if _, ok := fs.files[sitesPath]; ok && strings.Contains(string(fs.files[sitesPath]), "b.example.com") {
			t.Errorf("%s: the rejected site was recorded", c.server)
		}
	}
}

func TestRemovingASiteDeletesOnlyItsFile(t *testing.T) {
	e, fs, _ := wsEnv("nginx", "")
	fs.files["/etc/nginx/conf.d/default.conf"] = []byte("the user's own")
	_ = addSite(t, e, `{"domain":"a.example.com","kind":"static"}`)
	_ = addSite(t, e, `{"domain":"b.example.com","kind":"static"}`)
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"a.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/nginx/conf.d/josjis-a.example.com.conf"]; ok {
		t.Fatal("the removed site's file is still there")
	}
	if _, ok := fs.files["/etc/nginx/conf.d/josjis-b.example.com.conf"]; !ok {
		t.Fatal("another site's file was removed")
	}
	if string(fs.files["/etc/nginx/conf.d/default.conf"]) != "the user's own" {
		t.Fatal("a file JosJis did not write was touched")
	}
}

func TestTLSRendersRedirectAndCertificatePaths(t *testing.T) {
	n := RenderNginxSite(Site{Domain: "blog.example.com", Kind: "static", TLS: true})
	for _, want := range []string{"listen 443 ssl;", "ssl_certificate /etc/letsencrypt/live/blog.example.com/fullchain.pem;", "ssl_certificate_key /etc/letsencrypt/live/blog.example.com/privkey.pem;", "return 301 https://$host$request_uri;", "TLSv1.2 TLSv1.3"} {
		if !strings.Contains(n, want) {
			t.Errorf("nginx tls lacks %q", want)
		}
	}
	a := RenderApacheSite(Site{Domain: "blog.example.com", Kind: "static", TLS: true})
	for _, want := range []string{"<VirtualHost *:443>", "SSLEngine on", "SSLCertificateFile /etc/letsencrypt/live/blog.example.com/fullchain.pem", "RewriteRule ^ https://%{HTTP_HOST}%{REQUEST_URI} [R=301,L]", "-all +TLSv1.2 +TLSv1.3"} {
		if !strings.Contains(a, want) {
			t.Errorf("apache tls lacks %q", want)
		}
	}
}

func TestTLSIssueNeedsConsentEmailCertbotAndAnotherServerThanCaddy(t *testing.T) {
	setup := func(server string) (*Env, *memFS, *wsRunner) {
		e, fs, r := wsEnv(server, "certbot ii  2.11\n")
		fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"static"}]`)
		return e, fs, r
	}
	call := func(e *Env, body string) error {
		_, err := TLSIssue.Run(context.Background(), e, json.RawMessage(body))
		return err
	}
	e, _, r := setup("nginx")
	for _, bad := range []string{
		`{"domain":"blog.example.com","email":"me@example.com","agree":false}`, `{"domain":"blog.example.com","email":"not an email","agree":true}`,
		`{"domain":"blog.example.com","email":"a@b.c; rm -rf /","agree":true}`, `{"domain":"nosuch.example.com","email":"me@example.com","agree":true}`,
		`{"domain":"../x","email":"me@example.com","agree":true}`, `{"domain":"blog.example.com","email":"me@example.com","agree":true,"extra":1}`,
	} {
		if err := call(e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("certbot ran for invalid input: %v", r.calls)
	}
	ec, _, _ := setup("caddy")
	if err := call(ec, `{"domain":"blog.example.com","email":"me@example.com","agree":true}`); err == nil || !strings.Contains(err.Error(), "Caddy") {
		t.Fatalf("caddy: %v", err)
	}
	// Certbot must be installed.
	en, fsn, _ := wsEnv("nginx", "")
	fsn.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"static"}]`)
	if err := call(en, `{"domain":"blog.example.com","email":"me@example.com","agree":true}`); err == nil || !strings.Contains(err.Error(), "certbot") {
		t.Fatalf("no certbot: %v", err)
	}
}

func TestTLSIssueRunsCertbotThenSwitchesTheSiteToHTTPS(t *testing.T) {
	e, fs, r := wsEnv("nginx", "certbot ii  2.11\n")
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"static"}]`)
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == dpkgQuery {
			return []byte(r.dpkg), nil
		}
		c := bin + " " + strings.Join(args, " ")
		r.calls = append(r.calls, c)
		if strings.Contains(c, "certbot") {
			fs.files["/etc/letsencrypt/live/blog.example.com/fullchain.pem"] = []byte("cert")
		}
		return nil, nil
	})
	if _, err := TLSIssue.Run(context.Background(), e, json.RawMessage(`{"domain":"blog.example.com","email":"me@example.com","agree":true}`)); err != nil {
		t.Fatal(err)
	}
	cb := r.calls[0]
	for _, want := range []string{"/usr/bin/certbot certonly --webroot -w /var/www/blog.example.com/acme -d blog.example.com --cert-name blog.example.com --expand --non-interactive --agree-tos -m me@example.com", "--deploy-hook /usr/bin/systemctl reload nginx.service"} {
		if !strings.Contains(cb, want) {
			t.Errorf("certbot argv lacks %q\n%s", want, cb)
		}
	}
	if !strings.Contains(string(fs.files["/etc/nginx/conf.d/josjis-blog.example.com.conf"]), "listen 443 ssl;") {
		t.Fatal("the site was not switched to HTTPS")
	}
	if !strings.Contains(string(fs.files[sitesPath]), `"tls":true`) {
		t.Fatal("the site list does not record HTTPS")
	}
}

func TestChoosingAWebServer(t *testing.T) {
	e, fs, _ := wsEnv("", "caddy ii  2\nnginx ii  1\n")
	e.WebServer = ""
	if _, err := activeServer(context.Background(), e); err == nil {
		t.Fatal("two installed servers and no choice should be refused")
	}
	if _, err := WebServerSet.Run(context.Background(), e, json.RawMessage(`{"id":"nginx"}`)); err != nil {
		t.Fatal(err)
	}
	ws, err := activeServer(context.Background(), e)
	if err != nil || ws.ID() != "nginx" {
		t.Fatalf("%v %v", ws, err)
	}
	if _, err := WebServerSet.Run(context.Background(), e, json.RawMessage(`{"id":"apache"}`)); err == nil {
		t.Fatal("chose a server that is not installed")
	}
	fs.files[sitesPath] = []byte(`[{"domain":"a.example.com","kind":"static"}]`)
	if _, err := WebServerSet.Run(context.Background(), e, json.RawMessage(`{"id":"caddy"}`)); err == nil {
		t.Fatal("switched servers while sites exist")
	}
	for _, bad := range []string{`{"id":"../../x"}`, `{"id":""}`, `{"id":"nginx","extra":1}`} {
		if _, err := WebServerSet.Run(context.Background(), e, json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// With none installed, sites cannot be added.
	e2, _, _ := wsEnv("", "")
	e2.WebServer = ""
	if err := addSite(t, e2, `{"domain":"a.example.com","kind":"static"}`); err == nil || !strings.Contains(err.Error(), "web server") {
		t.Fatalf("err %v", err)
	}
}

func TestSwitchingWebServerStopsTheOthersAndStartsTheChosenOne(t *testing.T) {
	r := &fakeRunner{out: "nginx ii  1\ncaddy ii  1\napache2 ii  1\n"}
	e := env(r)
	fs := newMemFS()
	e.Files = fs
	if _, err := WebServerSet.Run(context.Background(), e, json.RawMessage(`{"id":"nginx"}`)); err != nil {
		t.Fatal(err)
	}
	var calls []string
	for _, c := range r.calls {
		calls = append(calls, strings.Join(c, " "))
	}
	all := strings.Join(calls, "\n")
	for _, want := range []string{"systemd-run --quiet --pipe --wait --collect /usr/bin/systemctl disable --now -- caddy.service", "systemd-run --quiet --pipe --wait --collect /usr/bin/systemctl disable --now -- apache2.service", "systemd-run --quiet --pipe --wait --collect /usr/bin/systemctl enable --now -- nginx.service"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	// Found on Ubuntu 24.04: called from the agent's sandbox, systemctl fails on
	// units that have a SysV script because /etc/rc*.d is read-only there.
	for _, c := range r.calls {
		if len(c) > 0 && c[0] == systemctl && (c[1] == "disable" || c[1] == "enable") {
			t.Errorf("systemctl %s runs inside the agent's sandbox: %v", c[1], c)
		}
	}
	if strings.Contains(all, "disable --now -- nginx.service") {
		t.Error("the chosen server was stopped")
	}
}
