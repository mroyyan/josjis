package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"josjis/internal/pubcert"
)

// Tests of the public mode next to a web server on port 80 (publicweb.go). The web servers are
// fakes: files under the fake root, commands recorded. What a real nginx, Apache or Caddy does
// with these files is checked on a real server (docs/public-mode.md).

const (
	ssNginx  = "LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:((\"nginx\",pid=812,fd=6),(\"nginx\",pid=811,fd=6))\n"
	ssApache = "LISTEN 0 511 *:80 *:* users:((\"apache2\",pid=812,fd=4))\n"
	ssCaddy  = "LISTEN 0 4096 *:80 *:* users:((\"caddy\",pid=812,fd=7))\n"
	nginxIP  = "/etc/nginx/conf.d/zz-josjis-acme-15-232-145-55.conf"
	apacheIP = "/etc/apache2/sites-enabled/zz-josjis-acme-15-232-145-55.conf"
)

func (h *fakeHost) busy(ss string) {
	h.port80 = errors.New("address already in use")
	h.ssOut = ss
}

// nginxDump is what `nginx -T` prints: the files in the order nginx includes them (conf.d, then
// sites-enabled), each after its "# configuration file" line.
func (h *fakeHost) nginxDump() string {
	var b strings.Builder
	for _, dir := range []string{"/etc/nginx/conf.d", "/etc/nginx/sites-enabled"} {
		ents, _ := os.ReadDir(filepath.Join(h.root, dir))
		sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
		for _, en := range ents {
			if en.IsDir() || strings.HasPrefix(en.Name(), ".") || (dir == "/etc/nginx/conf.d" && !strings.HasSuffix(en.Name(), ".conf")) {
				continue
			}
			fmt.Fprintf(&b, "# configuration file %s/%s:\n%s\n", dir, en.Name(), h.read(dir+"/"+en.Name()))
		}
	}
	return b.String()
}

var (
	vhostRe  = regexp.MustCompile(`(?m)^\s*<VirtualHost [^:>]+:80>`)
	srvNameR = regexp.MustCompile(`(?m)^\s*ServerName (\S+)`)
	srvAlias = regexp.MustCompile(`(?m)^\s*ServerAlias (\S+)`)
)

// apacheS is a small `apache2ctl -S`: the port 80 virtual hosts in file order; the first is the
// default server.
func (h *fakeHost) apacheS() string {
	dir := "/etc/apache2/sites-enabled"
	ents, _ := os.ReadDir(filepath.Join(h.root, dir))
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	var hosts strings.Builder
	first := true
	for _, en := range ents {
		if !strings.HasSuffix(en.Name(), ".conf") {
			continue
		}
		txt := h.read(dir + "/" + en.Name())
		if !vhostRe.MatchString(txt) {
			continue
		}
		m := srvNameR.FindStringSubmatch(txt)
		name := "unnamed"
		if m != nil {
			name = m[1]
		}
		if first {
			fmt.Fprintf(&hosts, "         default server %s (%s/%s:1)\n", name, dir, en.Name())
			first = false
		}
		fmt.Fprintf(&hosts, "         port 80 namevhost %s (%s/%s:1)\n", name, dir, en.Name())
		for _, a := range srvAlias.FindAllStringSubmatch(txt, -1) {
			fmt.Fprintf(&hosts, "                 alias %s\n", a[1])
		}
	}
	if hosts.Len() == 0 {
		return "VirtualHost configuration:\n"
	}
	return "VirtualHost configuration:\n*:80                   is a NameVirtualHost\n" + hosts.String()
}

func (h *fakeHost) useNginx(files map[string]string) {
	h.busy(ssNginx)
	h.write("/etc/nginx/nginx.conf", "")
	for p, c := range files {
		h.write(p, c)
	}
	h.outFn = func(name string, args []string) (string, bool) {
		if name == "nginx" && len(args) == 1 && args[0] == "-T" {
			return h.nginxDump(), true
		}
		return "", false
	}
}

func (h *fakeHost) useApache(files map[string]string) {
	h.busy(ssApache)
	h.write("/etc/apache2/mods-enabled/proxy.load", "")
	h.write("/etc/apache2/mods-enabled/proxy_http.load", "")
	for p, c := range files {
		h.write(p, c)
	}
	h.outFn = func(name string, args []string) (string, bool) {
		if name == "apache2ctl" && len(args) == 1 && args[0] == "-S" {
			return h.apacheS(), true
		}
		return "", false
	}
}

func (h *fakeHost) useCaddy(caddyfile string) {
	h.busy(ssCaddy)
	if caddyfile != "" {
		h.write("/etc/caddy/Caddyfile", caddyfile)
	}
}

// blockText is the temporary block as it stands in the fake web server now ("" if none).
func (h *fakeHost) blockText() string {
	for _, dir := range []string{"/etc/nginx/conf.d", "/etc/apache2/sites-enabled"} {
		m, _ := filepath.Glob(filepath.Join(h.root, dir, "*josjis-acme-*.conf"))
		if len(m) > 0 {
			b, _ := os.ReadFile(m[0])
			return string(b)
		}
	}
	cf := h.read("/etc/caddy/Caddyfile")
	if i := strings.Index(cf, acmeBegin); i >= 0 {
		return cf[i:]
	}
	return ""
}

var portRe = regexp.MustCompile(`127\.0\.0\.1:(\d+)`)

// fakeWebServerAnswer is what a web server with the block would answer: the challenge path goes to
// the private listener, but only for the name of the block.
func (h *fakeHost) fakeWebServerAnswer(host, path string) (string, error) {
	blk := h.blockText()
	if blk == "" {
		return "", errors.New("no block: 404")
	}
	if !strings.Contains(blk, hostToken(host)) {
		return "", errors.New("the block is for another name: 404")
	}
	if !strings.HasPrefix(path, acmeURLPath) {
		return "", errors.New("404")
	}
	m := portRe.FindStringSubmatch(blk)
	if m == nil {
		return "", errors.New("the block names no listener")
	}
	resp, err := http.Get("http://127.0.0.1:" + m[1] + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("answered %d", resp.StatusCode)
	}
	return string(b), nil
}

func (h *fakeHost) idx(prefix string) int {
	for i, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func (h *fakeHost) count(prefix string) int { return len(h.called(prefix)) }

func (h *fakeHost) untouched(t *testing.T, what ...string) {
	t.Helper()
	for _, c := range h.calls {
		if strings.Contains(c, " restart") || strings.Contains(c, " stop") {
			t.Fatalf("a service was restarted or stopped: %s", c)
		}
	}
	for _, w := range what {
		if h.idx(w) >= 0 {
			t.Fatalf("%q was called: %v", w, h.calls)
		}
	}
}

// ---------------------------------------------------------------- who is on port 80

func TestPort80OwnerIsRecognised(t *testing.T) {
	for _, c := range []struct{ ss, want string }{
		{ssNginx, "nginx"}, {ssApache, "apache"}, {ssCaddy, "caddy"},
		{"LISTEN 0 511 *:80 *:* users:((\"httpd\",pid=1,fd=4))\n", "apache"},
		{"LISTEN 0 511 *:80 *:* users:((\"haproxy\",pid=1,fd=4))\n", "unknown"},
		{"LISTEN 0 511 *:80 *:* users:((\"docker-proxy\",pid=1,fd=4))\n", "unknown"},
		{ssNginx + ssCaddy, "unknown"},
		{ssNginx + "LISTEN 0 1 *:80 *:* users:((\"python3\",pid=9,fd=3))\n", "unknown"},
		{"LISTEN 0 511 *:80 *:*\n", "unknown"}, // no process information (not root)
		{"", "unknown"},
	} {
		h, e := newFakeHost(t)
		h.busy(c.ss)
		if got, _ := e.port80Owner(); got != c.want {
			t.Errorf("%q: %s, want %s", c.ss, got, c.want)
		}
	}
	_, e := newFakeHost(t)
	if got, _ := e.port80Owner(); got != "none" {
		t.Errorf("free port: %s", got)
	}
}

func TestNothingOnPort80UsesTheStandaloneListener(t *testing.T) {
	h, e, o := ipHost(t)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if h.standalone != 1 || h.state().Cert != "letsencrypt" || h.count("systemctl reload") != 0 {
		t.Fatalf("standalone %d, %+v, %v", h.standalone, h.state(), h.calls)
	}
	if h.idx("nginx") >= 0 || h.idx("caddy") >= 0 || h.idx("apache") >= 0 {
		t.Fatalf("a web server was touched: %v", h.calls)
	}
}

func TestUnknownWebServerIsNotTouched(t *testing.T) {
	h, e, o := ipHost(t)
	h.busy("LISTEN 0 511 *:80 *:* users:((\"haproxy\",pid=1,fd=4))\n")
	h.write("/etc/nginx/conf.d/a.conf", "x")
	err := enablePublic(e, o)
	if err == nil || !strings.Contains(err.Error(), "does not manage") || !strings.Contains(err.Error(), "haproxy") || len(h.issued) != 0 {
		t.Fatalf("err %v issued %v", err, h.issued)
	}
	h.untouched(t, "systemctl reload", "nginx", "caddy", "standalone")
	if h.read("/etc/nginx/conf.d/a.conf") != "x" {
		t.Error("a file was changed")
	}
}

// ---------------------------------------------------------------- nginx

const nginxWant = `# Josjis: temporary block for the Let's Encrypt check. Josjis removes it right after the check.
# It matches only the name below on port 80 and passes only the challenge path to a private listener.
server {
	listen 80;
	server_name 15.232.145.55;
	access_log off;
	location ^~ /.well-known/acme-challenge/ {
		proxy_pass http://127.0.0.1:PORT;
	}
	location / {
		return 404;
	}
}
`

// captureBlock records, while the check is running, the block and what the private listener does.
func captureBlock(t *testing.T, h *fakeHost, got *string) {
	h.duringIssue = func(cs pubcert.ChallengeServer) {
		pc, ok := cs.(*proxyChallenge)
		if !ok {
			t.Errorf("not the proxy challenge: %T", cs)
			return
		}
		bound := pc.inner.Bound()
		if !strings.HasPrefix(bound, "127.0.0.1:") {
			t.Errorf("the private listener is on %s, not on 127.0.0.1", bound)
		}
		*got = strings.ReplaceAll(h.blockText(), "127.0.0.1:"+strings.TrimPrefix(bound, "127.0.0.1:"), "127.0.0.1:PORT")
		if m := portRe.FindStringSubmatch(h.blockText()); m == nil || m[1] != strings.TrimPrefix(bound, "127.0.0.1:") {
			t.Errorf("the block does not point to the listener (%s): %s", bound, h.blockText())
		}
		// It answers only GET of the challenge path.
		base := "http://" + bound
		for _, c := range []struct {
			method, path string
			code         int
		}{
			{"GET", "/.well-known/acme-challenge/tok123", 200},
			{"GET", "/", 404}, {"GET", "/.well-known/acme-challenge/other", 404}, {"GET", "/.well-known/acme-challenge/", 404},
			{"POST", "/.well-known/acme-challenge/tok123", 404}, {"GET", "/admin", 404},
		} {
			req, _ := http.NewRequest(c.method, base+c.path, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("%s %s: %v", c.method, c.path, err)
				continue
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != c.code || (c.code == 200 && string(b) != "tok123.thumb") || (c.code != 200 && strings.Contains(string(b), "thumb")) {
				t.Errorf("%s %s: %d %q", c.method, c.path, resp.StatusCode, b)
			}
		}
	}
}

func TestNginxOnPort80IsNotStoppedAndGetsATemporaryBlock(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(map[string]string{
		"/etc/nginx/conf.d/josjis-site-a.conf": "server {\n\tlisten 80;\n\tlisten [::]:80;\n\tserver_name a.example.com;\n}\n",
	})
	var got string
	captureBlock(t, h, &got)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if want := strings.ReplaceAll(nginxWant, "PORT", "PORT"); got != want {
		t.Fatalf("block:\n%s\nwant\n%s", got, want)
	}
	if h.state().Cert != "letsencrypt" || h.standalone != 0 {
		t.Fatalf("%+v standalone %d", h.state(), h.standalone)
	}
	// Tested before the reload, reloaded (not restarted), the probe passed, and everything is back.
	tst, dump, rel, probe := h.idx("nginx -t"), h.idx("nginx -T"), h.idx("systemctl reload nginx.service"), h.idx("probe 15.232.145.55/.well-known/acme-challenge/tok123")
	if !(tst >= 0 && tst < dump && dump < rel && rel < probe) {
		t.Fatalf("order wrong (test %d, dump %d, reload %d, probe %d): %v", tst, dump, rel, probe, h.calls)
	}
	if h.count("systemctl reload nginx.service") != 2 {
		t.Fatalf("reloads: %v", h.called("systemctl"))
	}
	h.untouched(t)
	if h.blockText() != "" || fileExists(h.root+nginxIP) {
		t.Fatal("the block is still there")
	}
	if h.read("/etc/nginx/conf.d/josjis-site-a.conf") == "<missing>" {
		t.Fatal("another file was removed")
	}
}

func TestNginxBlockForADomainAndForAnIPv6Address(t *testing.T) {
	if got, want := nginxBlock("panel.example.com", "1234"), strings.Replace(strings.Replace(nginxWant, "listen 80;\n", "listen 80;\n\tlisten [::]:80;\n", 1), "15.232.145.55", "panel.example.com", 1); strings.ReplaceAll(got, "1234", "PORT") != want {
		t.Errorf("domain block:\n%s", got)
	}
	got := nginxBlock("2001:db8::1", "1234")
	if !strings.Contains(got, "listen [::]:80;") || strings.Contains(got, "listen 80;") || !strings.Contains(got, `server_name "[2001:db8::1]";`) {
		t.Errorf("ipv6 block:\n%s", got)
	}
	a := apacheBlock("2001:db8::1", "1234")
	if !strings.Contains(a, "ServerName [2001:db8::1]\n") {
		t.Errorf("apache ipv6:\n%s", a)
	}
}

func TestNginxTestFailsBeforeTheReloadAndNothingStays(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	err := enablePublic(e, o)
	if err == nil || !strings.Contains(err.Error(), "rejected the configuration") || !strings.Contains(err.Error(), "--allow-stop-webserver") {
		t.Fatalf("err: %v", err)
	}
	if h.count("systemctl reload") != 0 || fileExists(h.root+nginxIP) || h.blockText() != "" || len(h.asked) != 0 {
		t.Fatalf("reloads %d, %v", h.count("systemctl reload"), h.calls)
	}
	h.untouched(t)
	if len(h.issued) != 0 && h.standalone != 0 {
		t.Fatal("went on")
	}
}

func TestNginxReloadFailureTakesTheBlockOutAndReloadsAgain(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.runFail = map[string]error{"systemctl reload nginx.service": errors.New("reload failed")}
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil || h.state().Cert != "self-signed" {
		t.Fatalf("%v %+v", err, h.state())
	}
	if h.count("systemctl reload nginx.service") != 2 || fileExists(h.root+nginxIP) {
		t.Fatalf("%v", h.calls)
	}
	h.untouched(t)
}

func TestNginxProbeFailureFallsBack(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.probeErr = errors.New("it answered 404 Not Found")
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "does not pass the challenge") || h.count("systemctl reload nginx.service") != 2 || fileExists(h.root+nginxIP) || len(h.issued) != 1 {
		t.Fatalf("%s\n%v", h.out, h.calls)
	}
	h.untouched(t)
}

// nginx reloads asynchronously: a probe right after the reload may still reach the old workers.
func TestProbeWaitsForTheReloadToTakeEffect(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.probeFailFirst = 3
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.out.String(), "does not pass the challenge") || len(h.issued) != 1 || len(h.sleeps) < 3 {
		t.Fatalf("%s\n%v %v", h.out, h.calls, h.sleeps)
	}
	if fileExists(h.root + nginxIP) {
		t.Error("the block was left")
	}
}

func TestNginxServerOfTheSameNameIsAClash(t *testing.T) {
	for _, existing := range []string{
		"server {\n\tlisten 80;\n\tserver_name 15.232.145.55 other.example.com;\n}\n",
		"server {\n\tlisten 0.0.0.0:80 default_server;\n\tserver_name _ 15.232.145.55;\n}\n",
	} {
		h, e, o := ipHost(t)
		h.useNginx(map[string]string{"/etc/nginx/conf.d/josjis-site-x.conf": existing})
		o.FallbackSelfSigned = true
		if err := enablePublic(e, o); err != nil {
			t.Fatal(err)
		}
		if h.count("systemctl reload") != 0 || fileExists(h.root+nginxIP) || !strings.Contains(h.out.String(), "already answers to 15.232.145.55") {
			t.Fatalf("%s\n%v", h.out, h.calls)
		}
		if h.read("/etc/nginx/conf.d/josjis-site-x.conf") != existing {
			t.Error("the other server was changed")
		}
		h.untouched(t)
	}
	// A server of the same name on another port is no clash.
	h, e, o := ipHost(t)
	h.useNginx(map[string]string{"/etc/nginx/conf.d/josjis-site-x.conf": "server {\n\tlisten 443 ssl;\n\tserver_name 15.232.145.55;\n}\n"})
	if err := enablePublic(e, o); err != nil || h.state().Cert != "letsencrypt" {
		t.Fatalf("%v", err)
	}
}

func TestNginxBlockMustNotBecomeTheDefaultServer(t *testing.T) {
	site := "server {\n\tlisten 80;\n\tserver_name a.example.com;\n}\n"
	// sites-enabled comes after conf.d, so the block would be the first server of port 80 there.
	h, e, o := ipHost(t)
	h.useNginx(map[string]string{"/etc/nginx/sites-enabled/other": site})
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if h.count("systemctl reload") != 0 || fileExists(h.root+nginxIP) || !strings.Contains(h.out.String(), "default server") {
		t.Fatalf("%s\n%v", h.out, h.calls)
	}
	// An explicit default_server elsewhere makes it harmless.
	h2, e2, o2 := ipHost(t)
	h2.useNginx(map[string]string{"/etc/nginx/sites-enabled/default": "server {\n\tlisten 80 default_server;\n\tlisten [::]:80 default_server;\n\tserver_name _;\n}\n" + site})
	if err := enablePublic(e2, o2); err != nil || h2.state().Cert != "letsencrypt" || h2.count("systemctl reload nginx.service") != 2 {
		t.Fatalf("%v %v", err, h2.calls)
	}
	// Servers in conf.d come before the block (zz-), so it is not the first.
	h3, e3, o3 := ipHost(t)
	h3.useNginx(map[string]string{"/etc/nginx/conf.d/josjis-site-a.conf": site})
	if err := enablePublic(e3, o3); err != nil || h3.state().Cert != "letsencrypt" {
		t.Fatalf("%v", err)
	}
}

func TestNginxDumpParser(t *testing.T) {
	dump := `# configuration file /etc/nginx/nginx.conf:
user www-data;
http {
# configuration file /etc/nginx/conf.d/a.conf:
    map $x $y { default 1; }
    server {
        listen 80;
        listen [::]:80 default_server;
        server_name "A.example.com" b.example.com;   # comment; server_name evil;
        location / { return 301 https://$host$request_uri; }
    }
    server { listen 443 ssl; server_name a.example.com; location / { listen 80; } }
}
`
	got := parseNginxServers(dump)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	a := got[0]
	if a.file != "/etc/nginx/conf.d/a.conf" || strings.Join(a.names, ",") != "a.example.com,b.example.com" || strings.Join(a.listens, "|") != "80|[::]:80 default_server" {
		t.Errorf("%+v", a)
	}
	if on, def := a.onPort80(); !on || !def {
		t.Error("port 80 default not seen")
	}
	if on, _ := got[1].onPort80(); on || len(got[1].listens) != 1 {
		t.Errorf("a listen inside a location counted: %+v", got[1])
	}
}

// ---------------------------------------------------------------- Apache

const apacheWant = `# Josjis: temporary block for the Let's Encrypt check. Josjis removes it right after the check.
# It matches only the name below on port 80 and passes only the challenge path to a private listener.
<VirtualHost *:80>
	ServerName 15.232.145.55
	ProxyRequests Off
	RedirectMatch 404 "^(?!/\.well-known/acme-challenge/)"
	ProxyPass "/.well-known/acme-challenge/" "http://127.0.0.1:PORT/.well-known/acme-challenge/"
</VirtualHost>
`

const apacheSite = "<VirtualHost *:80>\n\tServerName a.example.com\n\tServerAlias www.a.example.com\n</VirtualHost>\n"

func TestApacheOnPort80IsNotStoppedAndGetsATemporaryBlock(t *testing.T) {
	h, e, o := ipHost(t)
	h.useApache(map[string]string{"/etc/apache2/sites-enabled/000-default.conf": apacheSite})
	var got string
	captureBlock(t, h, &got)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if got != apacheWant {
		t.Fatalf("block:\n%s\nwant\n%s", got, apacheWant)
	}
	tst, dump, rel := h.idx("apache2ctl configtest"), h.idx("apache2ctl -S"), h.idx("systemctl reload apache2.service")
	if !(tst >= 0 && tst < dump && dump < rel) || h.count("systemctl reload apache2.service") != 2 {
		t.Fatalf("%v", h.calls)
	}
	h.untouched(t, "a2enmod", "systemd-run")
	if h.blockText() != "" || fileExists(h.root+apacheIP) || h.standalone != 0 || h.state().Cert != "letsencrypt" {
		t.Fatalf("%v %+v", h.calls, h.state())
	}
	if h.read("/etc/apache2/sites-enabled/000-default.conf") != apacheSite {
		t.Error("the other site changed")
	}
}

func TestApacheNeedsTheProxyModulesAndDoesNotEnableThem(t *testing.T) {
	for _, m := range []string{"proxy", "proxy_http"} {
		h, e, o := ipHost(t)
		h.useApache(map[string]string{"/etc/apache2/sites-enabled/000-default.conf": apacheSite})
		if err := os.Remove(filepath.Join(h.root, "/etc/apache2/mods-enabled/"+m+".load")); err != nil {
			t.Fatal(err)
		}
		o.FallbackSelfSigned = true
		if err := enablePublic(e, o); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(h.out.String(), "module "+m) || h.count("systemctl reload") != 0 || fileExists(h.root+apacheIP) {
			t.Fatalf("%s\n%v", h.out, h.calls)
		}
		h.untouched(t, "a2enmod")
	}
}

func TestApacheClashAndDefaultServerFallBack(t *testing.T) {
	cases := map[string]map[string]string{
		"already answers to": {"/etc/apache2/sites-enabled/000-default.conf": "<VirtualHost *:80>\n\tServerName 15.232.145.55\n</VirtualHost>\n"},
		"alias":              {"/etc/apache2/sites-enabled/000-default.conf": "<VirtualHost *:80>\n\tServerName a.example.com\n\tServerAlias 15.232.145.55\n</VirtualHost>\n"},
		// no other virtual host on port 80: the block would answer everything
		"default virtual host": {},
	}
	for want, files := range cases {
		h, e, o := ipHost(t)
		h.useApache(files)
		o.FallbackSelfSigned = true
		if err := enablePublic(e, o); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(h.out.String(), want) || h.count("systemctl reload") != 0 || fileExists(h.root+apacheIP) {
			t.Fatalf("%s: %s\n%v", want, h.out, h.calls)
		}
		h.untouched(t)
	}
}

func TestApacheTestFailureAndReloadFailureLeaveNothing(t *testing.T) {
	h, e, o := ipHost(t)
	h.useApache(map[string]string{"/etc/apache2/sites-enabled/000-default.conf": apacheSite})
	h.runFail = map[string]error{"apache2ctl configtest": errors.New("exit status 1")}
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil || h.count("systemctl reload") != 0 || fileExists(h.root+apacheIP) {
		t.Fatalf("%v %v", err, h.calls)
	}
	h2, e2, o2 := ipHost(t)
	h2.useApache(map[string]string{"/etc/apache2/sites-enabled/000-default.conf": apacheSite})
	h2.runFail = map[string]error{"systemctl reload": errors.New("failed")}
	o2.FallbackSelfSigned = true
	if err := enablePublic(e2, o2); err != nil || h2.count("systemctl reload apache2.service") != 2 || fileExists(h2.root+apacheIP) {
		t.Fatalf("%v %v", err, h2.calls)
	}
	h2.untouched(t)
}

// ---------------------------------------------------------------- Caddy

const caddyOrig = "# Managed by JosJis. Changes made here are overwritten.\n\na.example.com {\n\trespond \"hi\"\n}\n"

const caddyBlockWant = `# JOSJIS-ACME-BEGIN (temporary: Josjis removes this block after the Let's Encrypt check; safe to delete)
http://15.232.145.55 {
	handle /.well-known/acme-challenge/* {
		reverse_proxy 127.0.0.1:PORT
	}
	handle {
		respond 404
	}
}
# JOSJIS-ACME-END
`

func TestCaddyOnPort80IsNotStoppedAndGetsATemporaryBlock(t *testing.T) {
	h, e, o := ipHost(t)
	h.useCaddy(caddyOrig)
	var got, during string
	captureBlock(t, h, &got)
	inner := h.duringIssue
	h.duringIssue = func(cs pubcert.ChallengeServer) { inner(cs); during = h.read("/etc/caddy/Caddyfile") }
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if got != caddyBlockWant {
		t.Fatalf("block:\n%s\nwant\n%s", got, caddyBlockWant)
	}
	if !strings.HasPrefix(during, caddyOrig+"\n"+acmeBegin) {
		t.Fatalf("the Caddyfile during the check:\n%s", during)
	}
	val, rel := h.idx("caddy validate --adapter caddyfile --config /etc/caddy/Caddyfile.josjis-acme-new"), h.idx("systemctl reload caddy.service")
	if !(val >= 0 && val < rel) || h.count("systemctl reload caddy.service") != 2 {
		t.Fatalf("%v", h.calls)
	}
	if h.read("/etc/caddy/Caddyfile") != caddyOrig || fileExists(h.root+caddyCandidate) || h.standalone != 0 || h.state().Cert != "letsencrypt" {
		t.Fatalf("Caddyfile:\n%q\n%v", h.read("/etc/caddy/Caddyfile"), h.calls)
	}
	h.untouched(t)
}

func TestCaddyKeepsChangesMadeMeanwhileAndFallsBackOnProblems(t *testing.T) {
	h, e, o := ipHost(t)
	h.useCaddy(caddyOrig)
	h.duringIssue = func(cs pubcert.ChallengeServer) {
		// something else rewrites the file while the check runs (a site is added): its change stays
		cur := h.read("/etc/caddy/Caddyfile")
		h.write("/etc/caddy/Caddyfile", strings.Replace(cur, "respond \"hi\"", "respond \"hello\"", 1))
	}
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if got := h.read("/etc/caddy/Caddyfile"); got != strings.Replace(caddyOrig, "hi", "hello", 1) {
		t.Fatalf("%q", got)
	}
	// validation fails: the Caddyfile is untouched, nothing reloaded
	h2, e2, o2 := ipHost(t)
	h2.useCaddy(caddyOrig)
	h2.runFail = map[string]error{"caddy validate": errors.New("exit status 1")}
	o2.FallbackSelfSigned = true
	if err := enablePublic(e2, o2); err != nil || h2.read("/etc/caddy/Caddyfile") != caddyOrig || h2.count("systemctl reload") != 0 || fileExists(h2.root+caddyCandidate) {
		t.Fatalf("%v %v", err, h2.calls)
	}
	// reload fails: the block is taken out and Caddy reloaded again
	h3, e3, o3 := ipHost(t)
	h3.useCaddy(caddyOrig)
	h3.runFail = map[string]error{"systemctl reload": errors.New("failed")}
	o3.FallbackSelfSigned = true
	if err := enablePublic(e3, o3); err != nil || h3.read("/etc/caddy/Caddyfile") != caddyOrig || h3.count("systemctl reload caddy.service") != 2 {
		t.Fatalf("%v %v", err, h3.calls)
	}
	// no Caddyfile (a JSON configuration)
	h4, e4, o4 := ipHost(t)
	h4.useCaddy("")
	o4.FallbackSelfSigned = true
	if err := enablePublic(e4, o4); err != nil || h4.count("systemctl reload") != 0 || !strings.Contains(h4.out.String(), "Caddyfile cannot be read") {
		t.Fatalf("%v\n%s", err, h4.out)
	}
	for _, h := range []*fakeHost{h2, h3, h4} {
		h.untouched(t)
	}
}

func TestCaddyClashWithASiteOfTheSameName(t *testing.T) {
	for _, site := range []string{"15.232.145.55 {\n\trespond hi\n}\n", "http://15.232.145.55:80, b.example.com {\n\trespond hi\n}\n"} {
		h, e, o := ipHost(t)
		orig := caddyOrig + "\n" + site
		h.useCaddy(orig)
		o.FallbackSelfSigned = true
		if err := enablePublic(e, o); err != nil {
			t.Fatal(err)
		}
		if h.read("/etc/caddy/Caddyfile") != orig || h.count("systemctl reload") != 0 || !strings.Contains(h.out.String(), "already has a site for 15.232.145.55") {
			t.Fatalf("%s\n%v", h.out, h.calls)
		}
	}
	// the name inside a block (a respond text) or on a comment line is no clash
	if err := caddySafe("a.example.com {\n\trespond \"15.232.145.55\"\n}\n# 15.232.145.55 {\n", "15.232.145.55"); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- leftovers

func TestLeftoverBlocksAreRemovedAtTheNextRun(t *testing.T) {
	// nginx and Apache: a file of an earlier, killed run
	for _, c := range []struct {
		name, leftover string
		use            func(h *fakeHost)
		unit, test     string
	}{
		{"nginx", "/etc/nginx/conf.d/zz-josjis-acme-203-0-113-9.conf", func(h *fakeHost) { h.useNginx(nil) }, "nginx.service", "nginx -t"},
		{"apache", "/etc/apache2/sites-enabled/zz-josjis-acme-203-0-113-9.conf", func(h *fakeHost) {
			h.useApache(map[string]string{"/etc/apache2/sites-enabled/000-default.conf": apacheSite})
		}, "apache2.service", "apache2ctl configtest"},
	} {
		h, e, o := ipHost(t)
		c.use(h)
		h.write(c.leftover, "server { listen 80; server_name 203.0.113.9; }\n")
		if err := enablePublic(e, o); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if fileExists(h.root+c.leftover) || !strings.Contains(h.out.String(), "Removed a leftover") {
			t.Fatalf("%s: leftover still there\n%s", c.name, h.out)
		}
		// removed, tested, and reloaded before the new check begins
		if i, j := h.idx(c.test), h.idx("systemctl reload "+c.unit); !(i >= 0 && i < j) {
			t.Fatalf("%s: %v", c.name, h.calls)
		}
		h.untouched(t)
	}
	// Caddy: a marked block in the Caddyfile
	h, e, o := ipHost(t)
	h.useCaddy(caddyOrig + "\n" + caddyBlock("203.0.113.9", "4000"))
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if h.read("/etc/caddy/Caddyfile") != caddyOrig || !strings.Contains(h.out.String(), "Removed a leftover") {
		t.Fatalf("%q\n%s", h.read("/etc/caddy/Caddyfile"), h.out)
	}
}

func TestRenewalRemovesALeftoverEvenWhenNothingIsDue(t *testing.T) {
	h, e, o := ipHost(t)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	h.useNginx(nil)
	h.write("/etc/nginx/conf.d/zz-josjis-acme-15-232-145-55.conf", "server {}\n")
	h.issued, h.calls = nil, nil
	if err := renewPublic(e); err != nil || len(h.issued) != 0 {
		t.Fatalf("%v", err)
	}
	if fileExists(h.root+nginxIP) || h.count("systemctl reload nginx.service") != 1 {
		t.Fatalf("%v", h.calls)
	}
}

// Let's Encrypt may reuse an earlier validation: then no block is put in and the message says so, and
// when a validation does happen the message about the block is printed at that moment.
func TestBlockMessageOnlyWhenAChallengeIsPresented(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.reuseAuthz = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	out := h.out.String()
	if strings.Contains(out, "temporary block") || !strings.Contains(out, "No new validation was needed") || h.count("systemctl reload nginx.service") != 0 {
		t.Fatalf("reused validation: %s %v", out, h.calls)
	}
	h2, e2, o2 := ipHost(t)
	h2.useNginx(nil)
	if err := enablePublic(e2, o2); err != nil {
		t.Fatal(err)
	}
	out = h2.out.String()
	if !strings.Contains(out, "asks for a validation: Josjis adds a small temporary block") || strings.Contains(out, "No new validation") {
		t.Fatalf("real validation: %s", out)
	}
}

func TestNoBlockIsLeftWhenTheCertificateAuthorityFails(t *testing.T) {
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.issueErr = errors.New("the certificate authority could not verify the address")
	o.FallbackSelfSigned = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	if fileExists(h.root+nginxIP) || h.count("systemctl reload nginx.service") != 2 || h.standalone != 0 {
		t.Fatalf("%v", h.calls)
	}
	// a validation failure is not a reason to stop the web server
	h.untouched(t)
}

// ---------------------------------------------------------------- last resort: stop the web server

func stopOrder(t *testing.T, h *fakeHost, unit string) {
	t.Helper()
	stop, on, off, start := h.idx("systemctl stop "+unit), h.idx("standalone-listener on :80"), h.idx("standalone-listener closed"), h.idx("systemctl start "+unit)
	if !(stop >= 0 && stop < on && on < off && off < start) {
		t.Fatalf("stop %d, listener %d..%d, start %d: %v", stop, on, off, start, h.calls)
	}
}

func TestStoppingTheWebServerNeedsConsent(t *testing.T) {
	// not interactive, no flag: refused, with the way out, nothing stopped
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	err := enablePublic(e, o)
	if err == nil || !strings.Contains(err.Error(), "--allow-stop-webserver") || !strings.Contains(err.Error(), "down for that time") {
		t.Fatalf("err: %v", err)
	}
	h.untouched(t)
	if h.standalone != 0 || len(h.asked) != 0 || h.state().Mode != "" {
		t.Fatal("went on")
	}
	// interactive: a typed "yes" is needed; "y" is not enough
	h2, e2, o2 := ipHost(t)
	h2.useNginx(nil)
	h2.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	e2.Interactive = true
	h2.answers = []string{"y", "n"} // the second answer is for the self-signed question
	err = enablePublic(e2, o2)
	if err == nil || h2.idx("systemctl stop") >= 0 || len(h2.asked) < 1 || !strings.Contains(h2.asked[0], "Type yes") || !strings.Contains(h2.out.String(), "down for that time") {
		t.Fatalf("err %v asked %q\n%s", err, h2.asked, h2.out)
	}
	h3, e3, o3 := ipHost(t)
	h3.useNginx(nil)
	h3.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	e3.Interactive = true
	h3.answers = []string{"yes"}
	if err := enablePublic(e3, o3); err != nil {
		t.Fatal(err)
	}
	stopOrder(t, h3, "nginx.service")
	if h3.state().Cert != "letsencrypt" || h3.state().AllowStopWebserver {
		t.Fatalf("a typed yes is for this run only: %+v", h3.state())
	}
	if h3.read("/etc/nginx/conf.d/zz-josjis-acme-15-232-145-55.conf") != "<missing>" {
		t.Error("block left")
	}
	// with the flag: no question, and it is recorded
	h4, e4, o4 := ipHost(t)
	h4.useNginx(nil)
	h4.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	e4.Interactive = true
	o4.AllowStopWebServer = true
	if err := enablePublic(e4, o4); err != nil {
		t.Fatal(err)
	}
	stopOrder(t, h4, "nginx.service")
	if len(h4.asked) != 0 || !h4.state().AllowStopWebserver || h4.state().Cert != "letsencrypt" {
		t.Fatalf("%v %+v", h4.asked, h4.state())
	}
}

func TestTheWebServerIsStartedAgainWhateverHappened(t *testing.T) {
	for _, c := range []struct{ name, ss, unit string }{{"nginx", ssNginx, "nginx.service"}, {"apache", ssApache, "apache2.service"}, {"caddy", ssCaddy, "caddy.service"}} {
		h, e, o := ipHost(t)
		h.busy(c.ss)
		h.runFail = map[string]error{"nginx -t": errors.New("x"), "apache2ctl configtest": errors.New("x"), "caddy validate": errors.New("x")}
		h.write("/etc/caddy/Caddyfile", caddyOrig)
		h.write("/etc/apache2/mods-enabled/proxy.load", "")
		h.write("/etc/apache2/mods-enabled/proxy_http.load", "")
		h.write("/etc/nginx/nginx.conf", "")
		o.AllowStopWebServer = true
		o.FallbackSelfSigned = true
		h.issueErr = errors.New("the authority said no")
		if err := enablePublic(e, o); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		stopOrder(t, h, c.unit)
	}
	// start fails: said loudly
	h, e, o := ipHost(t)
	h.useNginx(nil)
	h.runFail = map[string]error{"nginx -t": errors.New("x"), "systemctl start nginx.service": errors.New("failed")}
	o.AllowStopWebServer = true
	if err := enablePublic(e, o); err == nil {
		// the certificate was obtained; the failed start is reported either way
		t.Log("enabled")
	}
	if !strings.Contains(h.out.String(), "did not start again") || !strings.Contains(h.out.String(), "sudo systemctl start nginx.service") {
		t.Fatalf("%s", h.out)
	}
}

// ---------------------------------------------------------------- renewal

func enabledThenNginxBroken(t *testing.T, allow bool) (*fakeHost, publicEnv) {
	h, e, o := ipHost(t)
	o.AllowStopWebServer = allow
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	h.useNginx(nil)
	h.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	h.now = testNow.Add(120 * time.Hour)
	e.Interactive = true // a terminal is there, but the renewal must not ask
	h.issued, h.calls, h.standalone = nil, nil, 0
	return h, e
}

func TestRenewalNeverStopsTheWebServerUnlessItWasRecorded(t *testing.T) {
	h, e := enabledThenNginxBroken(t, false)
	err := renewPublic(e)
	if err == nil {
		t.Fatal("renewed without a way")
	}
	h.untouched(t)
	if len(h.asked) != 0 || h.standalone != 0 {
		t.Fatalf("asked %v standalone %d", h.asked, h.standalone)
	}
	if r := h.state().Renewal; r == nil || r.OK || !strings.Contains(r.Error, "--allow-stop-webserver") {
		t.Errorf("renewal record %+v", r)
	}
	// recorded at enable time: it is used, once per attempt that needs it, and nothing is asked
	h2, e2 := enabledThenNginxBroken(t, true)
	if err := renewPublic(e2); err != nil {
		t.Fatal(err)
	}
	stopOrder(t, h2, "nginx.service")
	if len(h2.asked) != 0 || h2.count("systemctl stop") != 1 {
		t.Fatalf("asked %v, stops %v", h2.asked, h2.called("systemctl stop"))
	}
	if h2.state().Renewal == nil || !h2.state().Renewal.OK || !h2.state().AllowStopWebserver {
		t.Fatalf("%+v", h2.state())
	}
}

func TestRenewalUsesABlockWithoutAskingAnything(t *testing.T) {
	h, e, o := ipHost(t)
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	h.useNginx(nil)
	h.now = testNow.Add(120 * time.Hour)
	e.Interactive = true
	h.issued, h.calls = nil, nil
	if err := renewPublic(e); err != nil {
		t.Fatal(err)
	}
	if len(h.asked) != 0 || h.count("systemctl reload nginx.service") != 2 || len(h.issued) != 1 || fileExists(h.root+nginxIP) {
		t.Fatalf("%v", h.calls)
	}
	h.untouched(t)
}

func TestSetNameKeepsTheRecordedConsentButNeverAsks(t *testing.T) {
	h, e, o := ipHost(t)
	o.AllowStopWebServer = true
	if err := enablePublic(e, o); err != nil {
		t.Fatal(err)
	}
	h.useNginx(nil)
	h.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	e.Interactive = true
	h.calls = nil
	if res := setName(e, panelDomain, false); !res.OK {
		t.Fatalf("%+v", res)
	}
	stopOrder(t, h, "nginx.service")
	if !h.state().AllowStopWebserver || len(h.asked) != 0 {
		t.Fatalf("%+v %v", h.state(), h.asked)
	}
	// without the record the name is not changed
	h2, e2, o2 := ipHost(t)
	if err := enablePublic(e2, o2); err != nil {
		t.Fatal(err)
	}
	h2.useNginx(nil)
	h2.runFail = map[string]error{"nginx -t": errors.New("exit status 1")}
	if res := setName(e2, panelDomain, false); res.OK || !strings.Contains(res.Error, "--allow-stop-webserver") {
		t.Fatalf("%+v", res)
	}
	h2.untouched(t)
	if h2.state().Name != serverIP {
		t.Fatalf("%+v", h2.state())
	}
}

func TestStopFlagParsesAndBelongsToThePublicMode(t *testing.T) {
	o, err := parsePublicFlags("public enable", []string{"--ip", serverIP, "--allow-stop-webserver"})
	if err != nil || !o.AllowStopWebServer {
		t.Fatalf("%+v %v", o, err)
	}
	if o, _ := parsePublicFlags("public enable", []string{"--ip", serverIP}); o.AllowStopWebServer {
		t.Error("on by default")
	}
	if sa, err := parseSetupArgs([]string{"--access", "public", "--allow-stop-webserver"}); err != nil || !sa.Opts.AllowStopWebServer {
		t.Errorf("%+v %v", sa, err)
	}
	if _, err := parseSetupArgs([]string{"--allow-stop-webserver"}); err == nil {
		t.Error("accepted without --access public")
	}
}

// ---------------------------------------------------------------- the block matches only the panel's name

func TestTheBlockCarriesOnlyThePanelsNameAndRefusesOddNames(t *testing.T) {
	for _, id := range []string{serverIP, panelDomain, "2001:db8::1"} {
		for _, text := range []string{nginxBlock(id, "1"), apacheBlock(id, "1"), caddyBlock(id, "1")} {
			if strings.Contains(text, "default_server") || strings.Contains(text, "ServerAlias") || strings.Contains(text, "server_name _") || strings.Contains(text, "*.") || !strings.Contains(text, id) {
				t.Errorf("%s:\n%s", id, text)
			}
		}
	}
	for _, bad := range []string{"", "a b", "x;y", "x\n", "}", "a.b/../c", "*.example.com"} {
		if validACMEName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if !validACMEName(serverIP) || !validACMEName(panelDomain) || !validACMEName("2001:db8::1") {
		t.Error("good names refused")
	}
	// the fake web server answers only for the name of the block, and only the challenge path
	h, _ := newFakeHost(t)
	h.useNginx(nil)
	h.write(nginxIP, nginxBlock(serverIP, "1"))
	if _, err := h.fakeWebServerAnswer("203.0.113.7", acmeURLPath+"x"); err == nil {
		t.Error("another name answered")
	}
}

func TestApacheSafeAndStripACMEBlock(t *testing.T) {
	if got, ok := stripACMEBlock("a {\n}\n"); ok || got != "a {\n}\n" {
		t.Errorf("%q %v", got, ok)
	}
	// a block cut off (no end marker) is removed to the end
	if got, ok := stripACMEBlock("a {\n}\n\n" + acmeBegin + "\nhttp://x {\n"); !ok || got != "a {\n}\n" {
		t.Errorf("%q %v", got, ok)
	}
}
