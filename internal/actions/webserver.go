package actions

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
)

// A web server driver turns the list of sites into that server's own
// configuration, checks it, and reloads the server. The rest of the agent does
// not care which one is installed.
type webServer interface {
	ID() string
	// User is the account the server runs as; PHP sockets are given to it.
	User() string
	Apply(ctx context.Context, env *Env, sites []Site) error
}

const webServerChoice = "/var/lib/josjis-agent/webserver"

// serverPackages maps a web server id to its package.
var serverPackages = map[string]string{"caddy": "caddy", "nginx": "nginx", "apache": "apache2"}

func driverFor(id string) webServer {
	switch id {
	case "caddy":
		return caddyServer{}
	case "nginx":
		return nginxServer{}
	case "apache":
		return apacheServer{}
	}
	return nil
}

// installedServers lists the installed web servers, in a fixed order.
func installedServers(ctx context.Context, env *Env) []string {
	have := installedPackages(ctx, env)
	var out []string
	for _, id := range []string{"caddy", "nginx", "apache"} {
		if _, ok := have[serverPackages[id]]; ok {
			out = append(out, id)
		}
	}
	return out
}

// activeServer finds the web server sites are written for. A server chosen
// earlier wins if it is still installed; otherwise it must be the only one.
func activeServer(ctx context.Context, env *Env) (webServer, error) {
	if env.WebServer != "" { // forced by tests
		if d := driverFor(env.WebServer); d != nil {
			return d, nil
		}
	}
	inst := installedServers(ctx, env)
	if len(inst) == 0 {
		return nil, invalid("install a web server from Components first")
	}
	if b, err := env.Files.ReadFile(webServerChoice); err == nil {
		id := strings.TrimSpace(string(b))
		for _, i := range inst {
			if i == id {
				return driverFor(id), nil
			}
		}
	}
	if len(inst) > 1 {
		// Installing a second web server must not leave the panel without one: the
		// server that already serves the sites stays the chosen one.
		if id := serverWithSites(env, inst); id != "" {
			_ = env.Files.WriteAtomic(webServerChoice, []byte(id+"\n"), 0o600)
			return driverFor(id), nil
		}
		return nil, invalid("more than one web server is installed; choose which one the panel should use")
	}
	// Remember the only server, so a second one installed later cannot make the choice ambiguous.
	_ = env.Files.WriteAtomic(webServerChoice, []byte(inst[0]+"\n"), 0o600)
	return driverFor(inst[0]), nil
}

// serverWithSites finds the one installed web server that has sites written by
// the panel, or "" when none or more than one has.
func serverWithSites(env *Env, installed []string) string {
	found := ""
	for _, id := range installed {
		has := false
		switch id {
		case "nginx":
			has = dirHasPrefix(env, nginxDir, siteFilePfx)
		case "apache":
			has = dirHasPrefix(env, apacheDir, siteFilePfx)
		case "caddy":
			if b, err := env.Files.ReadFile(caddyfilePath); err == nil && bytes.HasPrefix(b, []byte(managedHeader)) {
				has = true
			}
		}
		if has {
			if found != "" {
				return ""
			}
			found = id
		}
	}
	return found
}

func dirHasPrefix(env *Env, dir, prefix string) bool {
	names, _ := env.Files.ReadDir(dir)
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- Caddy

type caddyServer struct{}

func (caddyServer) ID() string   { return "caddy" }
func (caddyServer) User() string { return "caddy" }

func (caddyServer) Apply(ctx context.Context, env *Env, sites []Site) error {
	text := RenderCaddyfile(sites)
	if err := env.Files.WriteAtomic(caddyCandidate, []byte(text), 0o644); err != nil {
		return err
	}
	defer env.Files.Remove(caddyCandidate)
	if err := caddyValidate(ctx, env, caddyCandidate); err != nil {
		return &Error{Code: CodeFailed, Message: "Caddy rejected the generated configuration"}
	}
	old, oldErr := env.Files.ReadFile(caddyfilePath)
	if oldErr == nil && !bytes.HasPrefix(old, []byte(managedHeader)) && !env.Files.Exists(caddyBackup) {
		// First time we take over: keep the original once.
		if err := env.Files.WriteAtomic(caddyBackup, old, 0o644); err != nil {
			return err
		}
	}
	if err := env.Files.WriteAtomic(caddyfilePath, []byte(text), 0o644); err != nil {
		return err
	}
	if _, err := env.Run.Run(ctx, systemctl, "reload", "--", serviceUnits["caddy"]); err != nil {
		if oldErr == nil {
			_ = env.Files.WriteAtomic(caddyfilePath, old, 0o644)
			_, _ = env.Run.Run(ctx, systemctl, "reload", "--", serviceUnits["caddy"])
		}
		return &Error{Code: CodeFailed, Message: "Caddy could not reload; the previous configuration was restored"}
	}
	return nil
}

// ---------------------------------------------------------------- per-site files (Nginx, Apache)

const (
	nginxDir    = "/etc/nginx/conf.d"
	apacheDir   = "/etc/apache2/sites-enabled"
	siteFilePfx = "josjis-"
)

// certPaths are the files of a site's Let's Encrypt certificate.
func certPaths(domain string) (full, key string) {
	return "/etc/letsencrypt/live/" + domain + "/fullchain.pem", "/etc/letsencrypt/live/" + domain + "/privkey.pem"
}

// customCertPaths are the files of a certificate uploaded for a site.
func customCertPaths(domain string) (full, key string) {
	return customCertDir + "/" + domain + "/fullchain.pem", customCertDir + "/" + domain + "/privkey.pem"
}

// certFiles are the files the web server is given for a site: an uploaded
// certificate when there is one, Let's Encrypt's otherwise.
func (s Site) certFiles() (full, key string) {
	if s.CertSource == "custom" {
		return customCertPaths(s.Domain)
	}
	return certPaths(s.Domain)
}

// caddyTLS is the tls line of a Caddy site block. Caddy gets its own
// certificates unless one was uploaded.
func caddyTLS(s Site) string {
	if s.CertSource != "custom" {
		return ""
	}
	full, key := customCertPaths(s.Domain)
	return "\ttls " + full + " " + key + "\n"
}

// applyFiles writes one file per site into dir, removes files of sites that
// are gone, runs check, and reloads. If the check or the reload fails, every
// file is put back as it was.
func applyFiles(ctx context.Context, env *Env, dir, ext, service, label string, sites []Site, render func(Site) string, extra map[string]string, check func() error) error {
	want := map[string]string{}
	for _, s := range sites {
		want[siteFilePfx+s.Domain+ext] = render(s)
	}
	// Files that are not one site's (Nginx's http-level cache zones); their
	// names have no dot before the extension, so no domain can clash.
	for n, text := range extra {
		want[n] = text
	}
	names, _ := env.Files.ReadDir(dir)
	old := map[string][]byte{}
	for _, n := range names {
		if strings.HasPrefix(n, siteFilePfx) && strings.HasSuffix(n, ext) {
			if b, err := env.Files.ReadFile(dir + "/" + n); err == nil {
				old[n] = b
			}
		}
	}
	restore := func() {
		for n := range want {
			if b, ok := old[n]; ok {
				_ = env.Files.WriteAtomic(dir+"/"+n, b, 0o644)
			} else {
				_ = env.Files.Remove(dir + "/" + n)
			}
		}
		for n, b := range old {
			if _, ok := want[n]; !ok {
				_ = env.Files.WriteAtomic(dir+"/"+n, b, 0o644)
			}
		}
	}
	for n, text := range want {
		if err := env.Files.WriteAtomic(dir+"/"+n, []byte(text), 0o644); err != nil {
			restore()
			return err
		}
	}
	for n := range old {
		if _, ok := want[n]; !ok {
			_ = env.Files.Remove(dir + "/" + n)
		}
	}
	if err := check(); err != nil {
		restore()
		return &Error{Code: CodeFailed, Message: label + " rejected the generated configuration"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "reload", "--", service); err != nil {
		restore()
		_, _ = env.Run.Run(ctx, systemctl, "reload", "--", service)
		return &Error{Code: CodeFailed, Message: label + " could not reload; the previous configuration was restored"}
	}
	return nil
}

func sortedSites(sites []Site) []Site {
	l := append([]Site(nil), sites...)
	sort.Slice(l, func(i, j int) bool { return l[i].Domain < l[j].Domain })
	return l
}

// ---------------------------------------------------------------- Nginx

type nginxServer struct{}

func (nginxServer) ID() string   { return "nginx" }
func (nginxServer) User() string { return "www-data" }

const nginxBin = "/usr/sbin/nginx"

func (nginxServer) Apply(ctx context.Context, env *Env, sites []Site) error {
	check := func() error {
		_, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect",
			"--property=PrivateTmp=yes", "--property=NoNewPrivileges=yes", "--property=TimeoutStartSec=30", nginxBin, "-t")
		return err
	}
	restore, err := syncAuthFiles(env, nginxAuthDir, "www-data", sites)
	if err != nil {
		return err
	}
	extra := map[string]string{}
	if z := RenderNginxCacheZones(sites); z != "" {
		extra[cacheZonesFile] = z
	}
	if err := applyFiles(ctx, env, nginxDir, ".conf", serviceUnits["nginx"], "Nginx", sites, RenderNginxSite, extra, check); err != nil {
		restore()
		return err
	}
	return nil
}

// RenderNginxSite writes one site as an Nginx server block. Only validated
// fields are used.
func RenderNginxSite(s Site) string {
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n")
	b.WriteString(nginxAccessHTTP(s))
	b.WriteString(nginxFilterHTTP(s)) // filter.go
	if s.Kind == "balance" {
		fmt.Fprintf(&b, "upstream %s {\n", upstreamName(s.Domain))
		if s.LB == "least_conn" {
			b.WriteString("\tleast_conn;\n")
		}
		for i, u := range s.Upstreams {
			opt := "max_fails=2 fail_timeout=30s"
			if w := s.weight(i); w != 1 {
				opt += fmt.Sprintf(" weight=%d", w)
			}
			if s.LB == "failover" && i > 0 {
				opt += " backup"
			}
			fmt.Fprintf(&b, "\tserver %s %s;\n", u, opt)
		}
		b.WriteString("}\n")
	}
	root := webRoot + "/" + s.Domain
	acme := root + "/acme"
	body := func() {
		if s.Isolated || s.Maintenance {
			b.WriteString("\tdefault_type text/plain;\n\treturn 503 \"This site is offline for maintenance.\\n\";\n")
			return
		}
		// The filter comes first: it answers in the server rewrite phase, before
		// the access rules, the password and the page cache.
		b.WriteString(nginxFilterServer(s))
		b.WriteString(nginxAccessServer(s))
		b.WriteString("\tlocation ^~ /.well-known/acme-challenge/ {\n\t\troot " + acme + ";\n\t}\n")
		b.WriteString("\tlocation ~ /\\.(?!well-known) {\n\t\tdeny all;\n\t}\n")
		switch s.Kind {
		case "balance":
			fmt.Fprintf(&b, "\tlocation / {\n\t\tproxy_pass http://%s;\n\t\tproxy_next_upstream error timeout http_502 http_503 http_504;\n\t\tproxy_next_upstream_tries 3;\n\t\tproxy_connect_timeout 3s;\n\t\tproxy_set_header Host $host;\n\t\tproxy_set_header X-Real-IP $remote_addr;\n\t\tproxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n\t\tproxy_set_header X-Forwarded-Proto $scheme;\n\t}\n", upstreamName(s.Domain))
		case "proxy", "app":
			fmt.Fprintf(&b, "\tlocation / {\n\t\tproxy_pass http://127.0.0.1:%d;\n\t\tproxy_set_header Host $host;\n\t\tproxy_set_header X-Real-IP $remote_addr;\n\t\tproxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n\t\tproxy_set_header X-Forwarded-Proto $scheme;\n\t}\n", s.Port)
		case "php":
			b.WriteString(nginxPHPBody(s)) // perf.go: preset and page cache
		default:
			b.WriteString(nginxStaticBody(s))
		}
	}
	scheme := "http"
	if s.TLS {
		scheme = "https"
	}
	names, rnames := hostGroups(s)
	if len(rnames.plain) > 0 {
		// Names that have no certificate yet, and every redirect host, send visitors to the main domain.
		fmt.Fprintf(&b, "server {\n\tlisten 80;\n\tlisten [::]:80;\n\tserver_name %s;\n\tlocation ^~ /.well-known/acme-challenge/ {\n\t\troot %s;\n\t}\n\tlocation / {\n\t\treturn 301 %s://%s$request_uri;\n\t}\n}\n", strings.Join(rnames.plain, " "), acme, scheme, s.Domain)
	}
	if s.TLS {
		full, key := s.certFiles()
		fmt.Fprintf(&b, "server {\n\tlisten 80;\n\tlisten [::]:80;\n\tserver_name %s;\n\tlocation ^~ /.well-known/acme-challenge/ {\n\t\troot %s;\n\t}\n\tlocation / {\n\t\treturn 301 https://$host$request_uri;\n\t}\n}\n", strings.Join(names, " "), acme)
		if len(rnames.tls) > 0 {
			fmt.Fprintf(&b, "server {\n\tlisten 443 ssl;\n\tlisten [::]:443 ssl;\n\thttp2 on;\n\tserver_name %s;\n\tssl_certificate %s;\n\tssl_certificate_key %s;\n\tssl_protocols TLSv1.2 TLSv1.3;\n\treturn 301 https://%s$request_uri;\n}\n", strings.Join(rnames.tls, " "), full, key, s.Domain)
		}
		fmt.Fprintf(&b, "server {\n\tlisten 443 ssl;\n\tlisten [::]:443 ssl;\n\thttp2 on;\n\tserver_name %s;\n\tssl_certificate %s;\n\tssl_certificate_key %s;\n\tssl_protocols TLSv1.2 TLSv1.3;\n", strings.Join(names, " "), full, key)
		b.WriteString(nginxLogs(s))
		body()
		b.WriteString("}\n")
		return b.String()
	}
	fmt.Fprintf(&b, "server {\n\tlisten 80;\n\tlisten [::]:80;\n\tserver_name %s;\n", strings.Join(names, " "))
	b.WriteString(nginxLogs(s))
	body()
	b.WriteString("}\n")
	return b.String()
}

// redirectNames splits the redirect hosts: the ones that have a certificate
// (answered on HTTPS too) and the ones that are answered on plain HTTP only.
type redirectNames struct{ tls, plain []string }

// hostGroups returns the names that serve the site (the main domain and the
// aliases that have a certificate) and where the other names go. An alias
// without a certificate behaves like a redirect until the certificate is renewed.
func hostGroups(s Site) (serve []string, redirect redirectNames) {
	serve = []string{s.Domain}
	for _, a := range s.Aliases {
		if s.covered(a) {
			serve = append(serve, a)
		} else {
			redirect.plain = append(redirect.plain, a)
		}
	}
	for _, r := range s.Redirects {
		if s.TLS && s.covered(r) {
			redirect.tls = append(redirect.tls, r)
		}
		redirect.plain = append(redirect.plain, r)
	}
	return serve, redirect
}

// ---------------------------------------------------------------- Apache

type apacheServer struct{}

func (apacheServer) ID() string   { return "apache" }
func (apacheServer) User() string { return "www-data" }

const (
	apacheCtl = "/usr/sbin/apache2ctl"
	a2enmod   = "/usr/sbin/a2enmod"
)

var apacheModules = []string{"proxy", "proxy_http", "proxy_fcgi", "proxy_balancer", "lbmethod_byrequests", "lbmethod_bybusyness", "slotmem_shm", "rewrite", "headers", "ssl", "socache_shmcb"}

func (apacheServer) Apply(ctx context.Context, env *Env, sites []Site) error {
	var missing []string
	for _, m := range apacheModules {
		if !env.Files.Exists("/etc/apache2/mods-enabled/" + m + ".load") {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		args := append([]string{"--quiet", "--pipe", "--wait", "--collect", a2enmod, "-q"}, missing...)
		if _, err := env.Run.Run(ctx, systemdRun, args...); err != nil {
			return &Error{Code: CodeFailed, Message: "Apache modules could not be enabled"}
		}
		if _, err := env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits["apache"]); err != nil {
			return &Error{Code: CodeFailed, Message: "Apache could not restart with its new modules"}
		}
	}
	check := func() error {
		_, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect",
			"--property=PrivateTmp=yes", "--property=NoNewPrivileges=yes", "--property=TimeoutStartSec=30", apacheCtl, "configtest")
		return err
	}
	restore, err := syncAuthFiles(env, apacheAuthDir, "www-data", sites)
	if err != nil {
		return err
	}
	if err := applyFiles(ctx, env, apacheDir, ".conf", serviceUnits["apache"], "Apache", sites, RenderApacheSite, nil, check); err != nil {
		restore()
		return err
	}
	return nil
}

// RenderApacheSite writes one site as an Apache virtual host. .htaccess files
// are ignored (AllowOverride None), so a hacked site cannot change its own
// server rules.
func RenderApacheSite(s Site) string {
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n")
	if s.Kind == "balance" {
		method := map[string]string{"round_robin": "byrequests", "least_conn": "bybusyness", "failover": "byrequests"}[s.LB]
		fmt.Fprintf(&b, "<Proxy \"balancer://%s\">\n", upstreamName(s.Domain))
		for i, u := range s.Upstreams {
			opt := "retry=30"
			if w := s.weight(i); w != 1 {
				opt += fmt.Sprintf(" loadfactor=%d", w)
			}
			if s.LB == "failover" && i > 0 {
				opt += " status=+H"
			}
			fmt.Fprintf(&b, "\tBalancerMember \"http://%s\" %s\n", u, opt)
		}
		fmt.Fprintf(&b, "\tProxySet lbmethod=%s\n</Proxy>\n", method)
	}
	root := webRoot + "/" + s.Domain
	acme := root + "/acme"
	inner := func() {
		if s.Isolated || s.Maintenance {
			b.WriteString("\tErrorDocument 503 \"This site is offline for maintenance.\"\n\tRewriteEngine On\n\tRewriteRule ^ - [R=503,L]\n")
			return
		}
		// The filter's RewriteRules answer before any <Location> is merged (filter.go).
		b.WriteString(apacheFilter(s))
		fmt.Fprintf(&b, "\tAlias /.well-known/acme-challenge/ %s/.well-known/acme-challenge/\n\t<Directory %s/.well-known/acme-challenge/>\n\t\tRequire all granted\n\t</Directory>\n", acme, acme)
		b.WriteString("\t<FilesMatch \"^\\.\">\n\t\tRequire all denied\n\t</FilesMatch>\n")
		switch s.Kind {
		case "balance":
			fmt.Fprintf(&b, "\tProxyPreserveHost On\n\tProxyPass /.well-known/acme-challenge/ !\n\tProxyPass / balancer://%s/\n\tProxyPassReverse / balancer://%s/\n", upstreamName(s.Domain), upstreamName(s.Domain))
		case "proxy", "app":
			fmt.Fprintf(&b, "\tProxyPreserveHost On\n\tProxyPass /.well-known/acme-challenge/ !\n\tProxyPass / http://127.0.0.1:%d/\n\tProxyPassReverse / http://127.0.0.1:%d/\n", s.Port, s.Port)
		case "php":
			b.WriteString(apachePHPBody(s)) // perf.go: preset
		default:
			b.WriteString(apacheStaticBody(s))
		}
		// Written after the body: Apache merges <Location> sections in the order they
		// appear, and a preset's <Location "/index.php"> (Require all granted) would
		// otherwise replace the password and address rules for that URL.
		b.WriteString(apacheAccess(s))
	}
	scheme := "http"
	if s.TLS {
		scheme = "https"
	}
	names, rnames := hostGroups(s)
	alias := func(list []string) string {
		if len(list) == 0 {
			return ""
		}
		return "\tServerAlias " + strings.Join(list, " ") + "\n"
	}
	acmeBlock := fmt.Sprintf("\tAlias /.well-known/acme-challenge/ %s/.well-known/acme-challenge/\n\t<Directory %s/.well-known/acme-challenge/>\n\t\tRequire all granted\n\t</Directory>\n", acme, acme)
	if len(rnames.plain) > 0 {
		fmt.Fprintf(&b, "<VirtualHost *:80>\n\tServerName %s\n%s%s\tRewriteEngine On\n\tRewriteCond %%{REQUEST_URI} !^/\\.well-known/acme-challenge/\n\tRewriteRule ^ %s://%s%%{REQUEST_URI} [R=301,L]\n</VirtualHost>\n", rnames.plain[0], alias(rnames.plain[1:]), acmeBlock, scheme, s.Domain)
	}
	if s.TLS {
		full, key := s.certFiles()
		fmt.Fprintf(&b, "<VirtualHost *:80>\n\tServerName %s\n%s%s\tRewriteEngine On\n\tRewriteCond %%{REQUEST_URI} !^/\\.well-known/acme-challenge/\n\tRewriteRule ^ https://%%{HTTP_HOST}%%{REQUEST_URI} [R=301,L]\n</VirtualHost>\n", s.Domain, alias(names[1:]), acmeBlock)
		if len(rnames.tls) > 0 {
			fmt.Fprintf(&b, "<VirtualHost *:443>\n\tServerName %s\n%s\tSSLEngine on\n\tSSLCertificateFile %s\n\tSSLCertificateKeyFile %s\n\tSSLProtocol -all +TLSv1.2 +TLSv1.3\n\tRewriteEngine On\n\tRewriteRule ^ https://%s%%{REQUEST_URI} [R=301,L]\n</VirtualHost>\n", rnames.tls[0], alias(rnames.tls[1:]), full, key, s.Domain)
		}
		fmt.Fprintf(&b, "<VirtualHost *:443>\n\tServerName %s\n%s\tSSLEngine on\n\tSSLCertificateFile %s\n\tSSLCertificateKeyFile %s\n\tSSLProtocol -all +TLSv1.2 +TLSv1.3\n", s.Domain, alias(names[1:]), full, key)
		b.WriteString(apacheLogs(s))
		inner()
		b.WriteString("</VirtualHost>\n")
		return b.String()
	}
	fmt.Fprintf(&b, "<VirtualHost *:80>\n\tServerName %s\n%s", s.Domain, alias(names[1:]))
	b.WriteString(apacheLogs(s))
	inner()
	b.WriteString("</VirtualHost>\n")
	return b.String()
}

// phpNoExecDirs are folders where PHP never runs. Uploads, caches and temp
// folders are where a hacked plugin drops its webshell, and no legitimate site
// needs to execute code from them.
var phpNoExecDirs = []string{"wp-content/uploads", "wp-content/cache", "wp-content/upgrade", "tmp"}

func nginxPHPTimeout(s Site) string {
	if s.PHPTime > 0 {
		return fmt.Sprintf("\t\tfastcgi_read_timeout %ds;\n", s.PHPTime+5)
	}
	return ""
}

// Per-site log files, so each site's traffic can be told apart. The names are
// derived from the validated domain only.
func accessLogPath(server, domain string) string {
	switch server {
	case "nginx":
		return "/var/log/nginx/josjis-" + domain + ".access.log"
	case "apache":
		return "/var/log/apache2/josjis-" + domain + ".access.log"
	}
	return "/var/log/caddy/" + domain + ".access.log"
}

func errorLogPath(server, domain string) string {
	switch server {
	case "nginx":
		return "/var/log/nginx/josjis-" + domain + ".error.log"
	case "apache":
		return "/var/log/apache2/josjis-" + domain + ".error.log"
	}
	return ""
}

func nginxLogs(s Site) string {
	return "\taccess_log " + accessLogPath("nginx", s.Domain) + ";\n\terror_log " + errorLogPath("nginx", s.Domain) + ";\n"
}

func apacheLogs(s Site) string {
	return "\tCustomLog " + accessLogPath("apache", s.Domain) + " combined\n\tErrorLog " + errorLogPath("apache", s.Domain) + "\n"
}
