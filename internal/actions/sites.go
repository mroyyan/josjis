package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

const (
	caddyBin       = "/usr/bin/caddy"
	caddyfilePath  = "/etc/caddy/Caddyfile"
	caddyBackup    = "/etc/caddy/Caddyfile.josjis-backup"
	caddyCandidate = "/etc/caddy/Caddyfile.josjis-new"
	sitesPath      = "/var/lib/josjis-agent/sites.json"
	webRoot        = "/var/www"
	maxSites       = 100
	managedHeader  = "# Managed by JosJis. Changes made here are overwritten.\n"
)

// Site is one website served by Caddy.
type Site struct {
	Domain string `json:"domain"`
	Kind   string `json:"kind"`           // "static" or "proxy"
	Port   int    `json:"port,omitempty"` // proxy or app port on 127.0.0.1
	// Runtime and Entry describe an app: "go" runs the file app in the release,
	// "node" runs Entry with Node.
	// Isolation is "pool" (a pool in the shared PHP-FPM, the default) or
	// "service" (its own sandboxed PHP-FPM service that cannot see other sites).
	Isolation string `json:"isolation,omitempty"`
	// AllowExec lets PHP run shell commands; off by default.
	AllowExec bool `json:"allow_exec,omitempty"`
	// PHPVersion is the PHP version of a PHP site; empty means the default one.
	PHPVersion string `json:"php_version,omitempty"`
	// PHPMemory (MB), PHPUpload (MB, the largest file that can be uploaded) and
	// PHPTime (seconds a request may run) override PHP's own defaults; 0 keeps them.
	PHPMemory int `json:"php_memory,omitempty"`
	PHPUpload int `json:"php_upload,omitempty"`
	PHPTime   int `json:"php_time,omitempty"`
	// Egress limits what the site's code may reach on the network: "" or
	// "smtp" blocks outgoing mail, "strict" allows only web and DNS, "off" nothing.
	Egress string `json:"egress,omitempty"`
	// ReadOnlyCode makes a WordPress site's code read-only for the site itself.
	ReadOnlyCode bool `json:"readonly_code,omitempty"`
	// Isolated takes the site offline and cuts its network, after an incident.
	Isolated bool `json:"isolated,omitempty"`
	// WPCron runs WordPress's scheduled tasks from a systemd timer instead of on page loads.
	WPCron  bool   `json:"wpcron,omitempty"`
	TLS     bool   `json:"tls,omitempty"` // Nginx and Apache: HTTPS from Let's Encrypt is set up
	Runtime string `json:"runtime,omitempty"`
	Entry   string `json:"entry,omitempty"`
	// Upstreams, LB and HealthPath describe a "balance" site: the servers that
	// share its traffic, how, and the path used to check that they are alive.
	Upstreams  []string `json:"upstreams,omitempty"`
	LB         string   `json:"lb,omitempty"`
	HealthPath string   `json:"health_path,omitempty"`
	// Weights is how much of the traffic each server takes, in the order of
	// Upstreams (1 to 100). Empty means an even share. Nginx and Apache only.
	Weights []int `json:"weights,omitempty"`
	// Aliases are more host names that serve this same site. Redirects are host
	// names that send visitors to the main domain with a permanent redirect
	// (www to the bare domain, an old domain to the new one).
	Aliases   []string `json:"aliases,omitempty"`
	Redirects []string `json:"redirects,omitempty"`
	// CertNames are the names the Let's Encrypt certificate of a site on Nginx
	// or Apache covers; other names are sent to the main domain until it is renewed.
	CertNames []string `json:"cert_names,omitempty"`
	// CertSource is where the certificate comes from: "" for Let's Encrypt (or
	// Caddy's own on Caddy), "custom" for one uploaded to /etc/josjis-certs.
	CertSource string `json:"cert_source,omitempty"`
	// Access is the site's access control and hardening (access.go).
	Access *SiteAccess `json:"access,omitempty"`
	// Filter is the site's request filter (filter.go); nil is off.
	Filter *SiteFilter `json:"filter,omitempty"`
	// The Performance tab (perf.go): php.ini settings from a closed list, the
	// Nginx page cache, the WordPress object cache in Redis, and the app preset.
	PHPIni     PHPIni `json:"php_ini,omitzero"`
	PageCache  bool   `json:"page_cache,omitempty"`
	CacheTTL   int    `json:"cache_ttl,omitempty"`
	RedisCache bool   `json:"redis_cache,omitempty"`
	// RedisInstance: the object cache runs in a Redis server of its own
	// (redis_instance.go) instead of the shared one. Only with RedisCache.
	RedisInstance bool   `json:"redis_instance,omitempty"`
	Preset        string `json:"preset,omitempty"`
	// Product is the application the site runs, for the panel to show the right
	// logo: one of the siteProducts. Only the code sets it (an install of WordPress
	// or a one-click app, release mode with the laravel preset); no request body
	// can. A product this build does not know, in an old file, is kept as it is.
	Product string `json:"product,omitempty"`
	// StagingOf names the live site this WordPress site is a staging copy of,
	// recorded by wp.clone (staging) or wp.link. Only a recorded pair can be
	// pushed to live (wp.push); removing either site forgets the pair.
	StagingOf string `json:"staging_of,omitempty"`
	// StageDB and StageLiveOnly are kept on a staging site of a static, PHP or
	// app pair (stage.go): the database pair and the environment variables that
	// belong to staging and are never pushed. LastPush is kept on the LIVE site:
	// what the last push changed, so it can be undone (stagepush.go).
	StageDB       *StageDB  `json:"stage_db,omitempty"`
	StageLiveOnly []string  `json:"stage_live_only,omitempty"`
	LastPush      *LastPush `json:"last_push,omitempty"`
	// Maintenance serves the web server's 503 page instead of the site while a
	// push changes it. It is set and cleared by the push itself.
	Maintenance bool `json:"maintenance,omitempty"`
	// Release mode of a PHP site (phprelease.go, docs/php-deploy-design.md):
	// its code comes from deploys into root-owned releases/<id>/, Release is
	// the live one (the web server names it directly), WebDir is the folder
	// of a release the web server serves ("" the release itself, or
	// "public"), and Links are the persistent paths every new release links
	// into the site's data/ folder. HealthPath (shared with balanced sites)
	// is what the check after a switch asks for.
	Releases bool     `json:"releases,omitempty"`
	Release  string   `json:"release,omitempty"`
	WebDir   string   `json:"web_dir,omitempty"`
	Links    []string `json:"links,omitempty"`
	// AutoActivate is the opt-in that lets a build from CI go live with no
	// person present (artifactauto.go). Only artifact.auto.set (administrator,
	// fresh second factor, typed domain) and the failure brake write it; no
	// request body of site.add, site.options or any other action can carry it.
	AutoActivate *AutoActivate `json:"auto_activate,omitempty"`
}

const maxHosts = 10

// validateHosts checks the aliases and redirect hosts of one site.
func (s Site) validateHosts() error {
	if err := s.validateAccessHosts(); err != nil {
		return err
	}
	if len(s.Aliases)+len(s.Redirects) == 0 {
		return nil
	}
	if s.Kind == "" || len(s.Aliases)+len(s.Redirects) > maxHosts {
		return invalid("a site can have at most %d extra host names", maxHosts)
	}
	seen := map[string]bool{s.Domain: true}
	for _, h := range append(append([]string(nil), s.Aliases...), s.Redirects...) {
		if validate.Domain(h) != nil {
			return invalid("%q is not a valid host name", h)
		}
		if seen[h] {
			return invalid("%s is listed twice or is the site's own domain", h)
		}
		seen[h] = true
	}
	return nil
}

// hostOwner finds the site that already answers for host, other than except.
func hostOwner(list []Site, host, except string) string {
	for _, s := range list {
		if s.Domain == except {
			continue
		}
		if s.Domain == host {
			return s.Domain
		}
		for _, h := range append(append([]string(nil), s.Aliases...), s.Redirects...) {
			if h == host {
				return s.Domain
			}
		}
	}
	return ""
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// covered says whether a host name has a certificate (always true without HTTPS,
// and on Caddy, which gets certificates by itself). A wildcard name in the
// certificate covers one label under it.
func (s Site) covered(h string) bool { return !s.TLS || certCovers(s.CertNames, h) }

// certCovers says whether a list of certificate names covers host h, the way a
// browser checks it: exactly, or by a wildcard for the leftmost label only.
func certCovers(names []string, h string) bool {
	if contains(names, h) {
		return true
	}
	if i := strings.IndexByte(h, '.'); i > 0 && strings.Contains(h[i+1:], ".") {
		return contains(names, "*"+h[i:])
	}
	return false
}

// certHosts are the names a certificate for this site should cover.
func (s Site) certHosts() []string {
	return append(append([]string{s.Domain}, s.Aliases...), s.Redirects...)
}

// sitesMu serializes changes to the site list and the Caddyfile.
var sitesMu sync.Mutex

func (s Site) validate() error {
	if err := validate.Domain(s.Domain); err != nil {
		return invalid("the domain is not valid")
	}
	if s.Kind != "app" && (s.Runtime != "" || s.Entry != "") {
		return invalid("only an app has a runtime")
	}
	if s.Isolation != "" && s.Isolation != "pool" && s.Isolation != "service" {
		return invalid("the isolation must be pool or service")
	}
	if s.Isolation == "service" && s.Kind != "php" {
		return invalid("only a PHP site has a private PHP service")
	}
	if s.AllowExec && s.Kind != "php" {
		return invalid("only a PHP site has PHP functions to allow")
	}
	if err := s.validateHosts(); err != nil {
		return err
	}
	if s.CertSource != "" && s.CertSource != "custom" {
		return invalid("unknown certificate source")
	}
	if err := s.validateAccess(); err != nil {
		return err
	}
	if err := s.validateFilter(); err != nil {
		return err
	}
	if err := s.validatePerf(); err != nil {
		return err
	}
	if err := s.validateStage(); err != nil {
		return err
	}
	if s.PHPVersion != "" {
		if s.Kind != "php" {
			return invalid("only a PHP site has a PHP version")
		}
		known := false
		for _, v := range phpVersions {
			known = known || v == s.PHPVersion
		}
		if !known {
			return invalid("unknown PHP version")
		}
	}
	if s.PHPMemory != 0 || s.PHPUpload != 0 || s.PHPTime != 0 {
		if s.Kind != "php" {
			return invalid("only a PHP site has PHP limits")
		}
		if s.PHPMemory != 0 && (s.PHPMemory < 32 || s.PHPMemory > 2048) {
			return invalid("the memory limit must be 32 to 2048 MB")
		}
		if s.PHPUpload != 0 && (s.PHPUpload < 1 || s.PHPUpload > 1024) {
			return invalid("the upload limit must be 1 to 1024 MB")
		}
		if s.PHPTime != 0 && (s.PHPTime < 5 || s.PHPTime > 600) {
			return invalid("the time limit must be 5 to 600 seconds")
		}
	}
	if s.Egress != "" && s.Egress != "smtp" && s.Egress != "strict" && s.Egress != "off" {
		return invalid("the network limit must be smtp, strict or off")
	}
	if s.Egress != "" && s.Kind != "php" && s.Kind != "app" {
		return invalid("network limits are for PHP sites and apps")
	}
	if s.Kind != "balance" && (len(s.Upstreams) != 0 || s.LB != "" || (s.HealthPath != "" && !s.Releases) || len(s.Weights) != 0) {
		return invalid("only a balanced site has servers to share traffic")
	}
	if err := s.validateReleases(); err != nil {
		return err
	}
	switch s.Kind {
	case "balance":
		if s.Port != 0 {
			return invalid("a balanced site has servers, not a port")
		}
		return s.validateBalance()
	case "static", "php":
		if s.Port != 0 {
			return invalid("a %s site has no port", s.Kind)
		}
	case "proxy", "app":
		if err := validate.UnprivilegedPort(s.Port); err != nil {
			return invalid("the port must be between 1024 and 65535")
		}
		if s.Port == 2019 {
			return invalid("that port is reserved")
		}
		if s.Kind == "app" {
			return s.validateApp()
		}
		if s.Runtime != "" || s.Entry != "" {
			return invalid("only an app has a runtime")
		}
	default:
		return invalid("the kind must be static, php, proxy, app or balance")
	}
	return nil
}

var (
	upstreamHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	healthPathRe   = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,100}$`)
)

// validateBalance checks the servers behind a balanced site. Each is an IPv4
// address or a host name with a port; nothing else can reach a config file.
func (s Site) validateBalance() error {
	if len(s.Upstreams) < 2 || len(s.Upstreams) > 8 {
		return invalid("a balanced site needs between 2 and 8 servers")
	}
	seen := map[string]bool{}
	for _, u := range s.Upstreams {
		host, port, err := net.SplitHostPort(u)
		if err != nil || !upstreamHostRe.MatchString(host) || strings.Contains(host, "..") {
			return invalid("each server must look like host:port")
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return invalid("a server port is not valid")
		}
		if ip, err := netip.ParseAddr(host); err == nil && !ip.Is4() {
			return invalid("use an IPv4 address or a host name")
		}
		if seen[u] {
			return invalid("a server is listed twice")
		}
		seen[u] = true
	}
	if s.LB != "round_robin" && s.LB != "least_conn" && s.LB != "failover" {
		return invalid("share traffic by round_robin, least_conn or failover")
	}
	if s.HealthPath != "" && !healthPathRe.MatchString(s.HealthPath) {
		return invalid("the health check path is not valid")
	}
	if len(s.Weights) != 0 {
		if s.LB == "failover" {
			return invalid("weights share traffic; failover sends it all to the first server")
		}
		if len(s.Weights) != len(s.Upstreams) {
			return invalid("give one weight for each server")
		}
		for _, w := range s.Weights {
			if w < 1 || w > 100 {
				return invalid("a weight must be between 1 and 100")
			}
		}
	}
	return nil
}

// weight is the share of server i (1 when none were given).
func (s Site) weight(i int) int {
	if i < len(s.Weights) {
		return s.Weights[i]
	}
	return 1
}

// weighted tells whether any server has a share other than an even one.
func (s Site) weighted() bool {
	for _, w := range s.Weights {
		if w != 1 {
			return true
		}
	}
	return false
}

func (s Site) healthPath() string {
	if s.HealthPath == "" {
		return "/"
	}
	return s.HealthPath
}

// upstreamName is the name of the Nginx upstream or Apache balancer of a site.
func upstreamName(domain string) string {
	h := sha256.Sum256([]byte(domain))
	return "jj_" + hex.EncodeToString(h[:6])
}

// caddyBalance writes the Caddy reverse_proxy block of a balanced site.
func caddyBalance(s Site) string {
	policy := map[string]string{"round_robin": "round_robin", "least_conn": "least_conn", "failover": "first"}[s.LB]
	var b strings.Builder
	fmt.Fprintf(&b, "\treverse_proxy %s {\n", strings.Join(s.Upstreams, " "))
	fmt.Fprintf(&b, "\t\tlb_policy %s\n\t\tlb_try_duration 5s\n\t\tlb_try_interval 250ms\n", policy)
	fmt.Fprintf(&b, "\t\thealth_uri %s\n\t\thealth_interval 10s\n\t\thealth_timeout 3s\n", s.healthPath())
	b.WriteString("\t\tfail_duration 30s\n\t}\n")
	return b.String()
}

// caddyDotfileRule refuses files and folders whose name starts with a dot,
// except /.well-known (certificate challenges). Caddy's regular expressions
// have no look-ahead, so the exception is a separate matcher.
const caddyDotfileRule = "\t@dotfile {\n\t\tpath_regexp (^|/)\\.\n\t\tnot path /.well-known/*\n\t}\n\trespond @dotfile 403\n"

// RenderCaddyfile produces the whole Caddyfile from validated sites. Every
// value interpolated here has already passed strict validation; nothing from a
// client is written as free text.
func RenderCaddyfile(sites []Site) string {
	list := append([]Site(nil), sites...)
	sort.Slice(list, func(i, j int) bool { return list[i].Domain < list[j].Domain })
	var b strings.Builder
	b.WriteString(managedHeader)
	for _, s := range list {
		fmt.Fprintf(&b, "\n%s {\n", strings.Join(append([]string{s.Domain}, s.Aliases...), ", "))
		b.WriteString(caddyTLS(s))
		if s.Isolated || s.Maintenance {
			b.WriteString("\trespond \"This site is offline for maintenance.\" 503\n}\n")
			caddyRedirects(&b, s)
			continue
		}
		b.WriteString("\tencode zstd gzip\n")
		b.WriteString(caddyFilter(s)) // filter.go
		b.WriteString(caddyAccess(s))
		fmt.Fprintf(&b, "\tlog {\n\t\toutput file %s {\n\t\t\troll_size 10MiB\n\t\t\troll_keep 3\n\t\t}\n\t}\n", accessLogPath("caddy", s.Domain))
		switch s.Kind {
		case "proxy", "app":
			fmt.Fprintf(&b, "\treverse_proxy 127.0.0.1:%d\n", s.Port)
		case "balance":
			b.WriteString(caddyBalance(s))
		case "php":
			// PHP never runs from uploads, caches or temp folders, and dotfiles are never served.
			fmt.Fprintf(&b, "\t@noexec path_regexp ^/(%s)/.*\\.(php|phtml|phar)$\n\trespond @noexec 403\n", strings.Join(phpNoExecDirs, "|"))
			b.WriteString(caddyDotfileRule)
			b.WriteString(caddyPHPBody(s)) // perf.go: preset
		default:
			b.WriteString(caddyDotfileRule)
			b.WriteString(caddyStaticBody(s))
		}
		b.WriteString("}\n")
		caddyRedirects(&b, s)
	}
	return b.String()
}

func caddyRedirects(b *strings.Builder, s Site) {
	if len(s.Redirects) > 0 {
		fmt.Fprintf(b, "\n%s {\n%s\tredir https://%s{uri} permanent\n}\n", strings.Join(s.Redirects, ", "), caddyTLS(s), s.Domain)
	}
}

// The values of Site.Product.
const (
	productWordPress = "wordpress"
	productLaravel   = "laravel"
	productSymfony   = "symfony"
	productNextcloud = "nextcloud"
	productJoomla    = "joomla"
	productN8n       = "n8n"
)

// siteProducts is the closed set of Site.Product values.
var siteProducts = []string{productWordPress, productLaravel, productSymfony, productNextcloud, productJoomla, productN8n}

// setSiteProduct records (or, with an empty product, forgets) the application a
// site runs. It changes the record only: the web server's files do not depend on it.
func setSiteProduct(env *Env, domain, product string) error {
	if product != "" && !contains(siteProducts, product) {
		return errors.New("unknown product")
	}
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].Domain == domain {
			list[i].Product = product
			return saveSites(env, list)
		}
	}
	return errors.New("no such site")
}

func loadSites(env *Env) ([]Site, error) {
	b, err := env.Files.ReadFile(sitesPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var s []Site
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return s, nil
}

func saveSites(env *Env, s []Site) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(sitesPath, b, 0o600)
}

// applySites writes a candidate Caddyfile, has Caddy check it, swaps it in and
// reloads. If the reload fails the previous file is put back.
func applySites(ctx context.Context, env *Env, sites []Site) error {
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	return ws.Apply(ctx, env, sites)
}

type siteParams struct {
	Domain    string `json:"domain"`
	Kind      string `json:"kind"`
	Port      int    `json:"port"`
	Runtime   string `json:"runtime"`
	Entry     string `json:"entry"`
	Isolation string `json:"isolation"`
	AllowExec bool   `json:"allow_exec"`
	Egress    string `json:"egress"`
	// PHPVersion: empty keeps the site's version, "default" returns to the default one.
	PHPVersion string `json:"php_version"`
	// Limits: absent keeps the site's value, 0 goes back to PHP's default.
	PHPMemory *int `json:"php_memory"`
	PHPUpload *int `json:"php_upload"`
	PHPTime   *int `json:"php_time"`

	Upstreams  []string `json:"upstreams"`
	LB         string   `json:"lb"`
	HealthPath string   `json:"health_path"`
	Weights    []int    `json:"weights"`
}

func siteTarget(raw json.RawMessage) string {
	var p siteParams
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// SiteList returns the configured sites.
var SiteList = &Def{
	Name:    "site.list",
	MinRole: RoleViewer,
	Timeout: 10 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		s, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		if s == nil {
			s = []Site{}
		}
		// Password hashes never leave the agent.
		for i := range s {
			s[i] = s[i].redacted()
		}
		server := ""
		if ws, err := activeServer(ctx, env); err == nil {
			server = ws.ID()
		}
		return map[string]any{"sites": s, "webserver": server}, nil
	},
}

// SiteAdd adds a website and reloads Caddy.
var SiteAdd = &Def{
	Name:      "site.add",
	MinRole:   RoleAdmin,
	Sensitive: true,
	Timeout:   60 * time.Second,
	Target:    siteTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p siteParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		site := Site{Domain: p.Domain, Kind: p.Kind, Port: p.Port, Runtime: p.Runtime, Entry: p.Entry, Isolation: p.Isolation, AllowExec: p.AllowExec, PHPVersion: p.PHPVersion, Egress: p.Egress, Upstreams: p.Upstreams, LB: p.LB, HealthPath: p.HealthPath, Weights: p.Weights}
		if err := site.validate(); err != nil {
			return nil, err
		}
		if site.PHPVersion != "" && !phpInstalled(env, site.PHPVersion) {
			return nil, invalid("PHP %s is not installed. Install it from Components first", site.PHPVersion)
		}
		if site.weighted() {
			if ws, err := activeServer(ctx, env); err == nil && ws.ID() == "caddy" {
				return nil, invalid("weights need Nginx or Apache; Caddy shares traffic evenly")
			}
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		cur, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		for _, s := range cur {
			if s.Domain == site.Domain {
				return nil, invalid("that domain already exists")
			}
		}
		if owner := hostOwner(cur, site.Domain, ""); owner != "" {
			return nil, invalid("that name is already an alias or redirect of %s", owner)
		}
		if len(cur) >= maxSites {
			return nil, invalid("too many sites")
		}
		if site.Kind == "static" {
			base := webRoot + "/" + site.Domain
			first := base + "/releases/initial"
			if err := env.Files.MkdirAll(first, 0o755); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the site folder could not be created"}
			}
			if idx := first + "/index.html"; !env.Files.Exists(idx) {
				page := "<!doctype html><meta charset=utf-8><title>" + site.Domain + "</title><p>This site is ready.</p>\n"
				if err := env.Files.WriteAtomic(idx, []byte(page), 0o644); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the site folder could not be written"}
				}
			}
			if _, err := env.Files.Readlink(base + "/current"); err != nil {
				if err := env.Files.Symlink("releases/initial", base+"/current"); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the site folder could not be linked"}
				}
			}
		}
		if site.Kind == "php" {
			if err := preparePHPSite(ctx, env, site); err != nil {
				return nil, err
			}
		}
		if site.Kind == "app" {
			for _, o := range cur {
				if o.Port == site.Port && (o.Kind == "proxy" || o.Kind == "app") {
					return nil, invalid("that port is already used by %s", o.Domain)
				}
			}
			if err := prepareAppSite(ctx, env, site); err != nil {
				return nil, err
			}
		}
		next := append(cur, site)
		if err := applySites(ctx, env, next); err != nil {
			if site.Kind == "php" {
				removePHP(ctx, env, site)
			}
			if site.Kind == "app" {
				removeAppUnit(ctx, env, site.Domain)
			}
			return nil, err
		}
		if err := saveSites(env, next); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		enforced, _ := applyEgress(ctx, env, next)
		return map[string]any{"domain": site.Domain, "result": "added", "egress_enforced": enforced}, nil
	},
}

// siteRemoveTarget names the site, and says so when its files go too.
func siteRemoveTarget(raw json.RawMessage) string {
	t := siteTarget(raw)
	var p struct {
		DeleteFiles bool `json:"delete_files"`
	}
	if t != "invalid" && json.Unmarshal(raw, &p) == nil && p.DeleteFiles {
		return t + " (and its files)"
	}
	return t
}

// SiteRemove removes a website from the configuration. Its files are kept,
// unless delete_files asks for them to be deleted too (site_purge.go).
var SiteRemove = &Def{
	Name:      "site.remove",
	MinRole:   RoleAdmin,
	Sensitive: true,
	// Deleting a large site's files takes a while.
	Timeout: 5 * time.Minute,
	Target:  siteRemoveTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain      string `json:"domain"`
			DeleteFiles bool   `json:"delete_files"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := validate.Domain(p.Domain); err != nil {
			return nil, invalid("the domain is not valid")
		}
		sitesMu.Lock()
		defer sitesMu.Unlock()
		cur, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		next := make([]Site, 0, len(cur))
		found := false
		for _, s := range cur {
			if s.Domain == p.Domain {
				found = true
				continue
			}
			// A new site with the removed one's name must not inherit its staging pair.
			if s.StagingOf == p.Domain {
				s.StagingOf, s.StageDB, s.StageLiveOnly = "", nil, nil
			}
			// The live site's last push (and the journal of an unfinished one)
			// stays when its staging copy goes: it holds the way back (the
			// backups, the previous files and environment), not the copy.
			next = append(next, s)
		}
		if !found {
			return nil, invalid("no such site")
		}
		if err := applySites(ctx, env, next); err != nil {
			return nil, err
		}
		for _, s := range cur {
			if s.Domain == p.Domain && s.Kind == "php" {
				removePHP(ctx, env, s)
			}
			if s.Domain == p.Domain && s.Kind == "app" {
				removeAppUnit(ctx, env, p.Domain)
			}
		}
		removeProcs(ctx, env, p.Domain)
		// Its Redis user and object cache keys go with it.
		redisForgetSite(ctx, env, p.Domain)
		redisInstanceForget(ctx, env, p.Domain) // and its own Redis instance
		removeSFTP(ctx, env, p.Domain)          // its SFTP accounts, users and folder mounts go too
		forgetSiteState(ctx, env, p.Domain)     // auto-deploy, deploy key, scheduled tasks, saved push environment
		if err := saveSites(env, next); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		// An uploaded private key is not kept for a site that is gone.
		_ = env.Files.RemoveAll(customCertDir + "/" + p.Domain)
		_, _ = applyEgress(ctx, env, next)
		res := map[string]string{"domain": p.Domain, "result": "removed"}
		// Nor is its Let's Encrypt certificate, which certbot would fail to renew.
		for _, s := range cur {
			if s.Domain == p.Domain {
				if note := removeLECert(ctx, env, s, next); note != "" {
					res["certificate"] = note
				}
			}
		}
		if !p.DeleteFiles {
			return res, nil
		}
		// The site is gone from the list and nothing of it runs any more;
		// sitesMu is still held, so no site can take its name meanwhile.
		out := map[string]any{"files": purgeSite(ctx, env, p.Domain, next),
			"not_deleted": "backups and databases are never deleted with a site"}
		for k, v := range res {
			out[k] = v
		}
		return out, nil
	},
}

// caddyValidate has Caddy check a configuration in a throwaway sandboxed
// unit. Validation loads Caddy's modules, which may write to a data folder
// (the local CA for .localhost names, for instance); that folder is private to
// the unit and thrown away, so nothing of Caddy's real state is touched.
func caddyValidate(ctx context.Context, env *Env, path string) error {
	_, err := env.Run.Run(ctx, systemdRun,
		"--quiet", "--pipe", "--wait", "--collect",
		"--setenv=XDG_DATA_HOME=/tmp/caddy-data", "--setenv=XDG_CONFIG_HOME=/tmp/caddy-config",
		"--property=PrivateTmp=yes", "--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=NoNewPrivileges=yes", "--property=PrivateDevices=yes", "--property=TimeoutStartSec=30",
		"--property=RestrictAddressFamilies=AF_UNIX",
		caddyBin, "validate", "--adapter", "caddyfile", "--config", path)
	return err
}
