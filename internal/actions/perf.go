package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

// The Performance tab of a site: php.ini settings from a closed list, the
// Nginx FastCGI page cache, and app presets that decide how requests reach the
// code. Nothing here takes free text: every value is one of a fixed list or a
// number in a range, and the renderers below check the value again, so even a
// hand-edited site list cannot put a line of its own into a config file.

// PHPIni holds the php.ini settings a site may change. Empty or zero means
// PHP's own default. Settings that weaken the sandbox (disable_functions,
// open_basedir, auto_prepend_file, allow_url_include, ...) are deliberately
// not here and can never be set.
//
// opcache.memory_consumption is not offered: it sizes one shared memory segment
// that the whole PHP-FPM master allocates once at start for every pool, so it
// is a server setting (PHP_INI_SYSTEM), and per pool it would be ignored.
type PHPIni struct {
	DisplayErrors   string `json:"display_errors,omitempty"`         // "on" or "off"
	ErrorReporting  string `json:"error_reporting,omitempty"`        // "production" or "all"
	MaxInputVars    int    `json:"max_input_vars,omitempty"`         // 1000 to 100000
	MaxInputTime    int    `json:"max_input_time,omitempty"`         // 10 to 600 seconds
	SessionLifetime int    `json:"session_gc_maxlifetime,omitempty"` // 300 to 604800 seconds
	Timezone        string `json:"date_timezone,omitempty"`          // one of phpTimezones
	OPcache         string `json:"opcache_enable,omitempty"`         // "on" or "off"
}

// errorReportingLevels are numbers, not E_* expressions: PHP-FPM hands pool
// values to PHP as plain strings, where a constant expression is not evaluated.
// production is E_ALL & ~E_DEPRECATED & ~E_STRICT, all is E_ALL.
var errorReportingLevels = map[string]string{"production": "22527", "all": "32767"}

func onOff(v string) bool { return v == "on" || v == "off" }

func (p PHPIni) validate() error {
	if p.DisplayErrors != "" && !onOff(p.DisplayErrors) {
		return invalid("display_errors must be on or off")
	}
	if p.ErrorReporting != "" && errorReportingLevels[p.ErrorReporting] == "" {
		return invalid("error_reporting must be production or all")
	}
	if p.MaxInputVars != 0 && (p.MaxInputVars < 1000 || p.MaxInputVars > 100000) {
		return invalid("max_input_vars must be 1000 to 100000")
	}
	if p.MaxInputTime != 0 && (p.MaxInputTime < 10 || p.MaxInputTime > 600) {
		return invalid("max_input_time must be 10 to 600 seconds")
	}
	if p.SessionLifetime != 0 && (p.SessionLifetime < 300 || p.SessionLifetime > 604800) {
		return invalid("session.gc_maxlifetime must be 300 to 604800 seconds")
	}
	if p.Timezone != "" && !knownTimezone(p.Timezone) {
		return invalid("unknown time zone")
	}
	if p.OPcache != "" && !onOff(p.OPcache) {
		return invalid("opcache.enable must be on or off")
	}
	return nil
}

// lines renders the settings as pool directives. Each value is checked again
// here, so only listed values and in-range numbers are ever written.
func (p PHPIni) lines() string {
	if p.validate() != nil {
		return ""
	}
	var b strings.Builder
	if p.DisplayErrors != "" {
		fmt.Fprintf(&b, "php_admin_flag[display_errors] = %s\n", p.DisplayErrors)
	}
	if v := errorReportingLevels[p.ErrorReporting]; v != "" {
		fmt.Fprintf(&b, "php_admin_value[error_reporting] = %s\n", v)
	}
	if p.MaxInputVars != 0 {
		fmt.Fprintf(&b, "php_admin_value[max_input_vars] = %d\n", p.MaxInputVars)
	}
	if p.MaxInputTime != 0 {
		fmt.Fprintf(&b, "php_admin_value[max_input_time] = %d\n", p.MaxInputTime)
	}
	if p.SessionLifetime != 0 {
		fmt.Fprintf(&b, "php_admin_value[session.gc_maxlifetime] = %d\n", p.SessionLifetime)
	}
	if p.Timezone != "" {
		fmt.Fprintf(&b, "php_admin_value[date.timezone] = %s\n", p.Timezone)
	}
	if p.OPcache != "" {
		fmt.Fprintf(&b, "php_admin_flag[opcache.enable] = %s\n", p.OPcache)
	}
	return b.String()
}

// ---------------------------------------------------------------- presets

type presetInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Help  string `json:"help"`
}

var phpPresets = []presetInfo{
	{"plain", "Plain PHP", "Files are served as they are; a request for something that does not exist goes to index.php. Any .php file can run."},
	{"wordpress", "WordPress", "The same as plain PHP: pretty links go to index.php."},
	{"laravel", "Laravel", "The web root is the public/ folder of the app (public/public on disk), so .env and the code are never reachable. Only index.php runs; every other request that is not a file goes to it."},
	{"front-controller", "Front controller", "Every request that is not a file goes to index.php, and no other .php file can run (Symfony, Slim, most frameworks)."},
	{"nextcloud", "Nextcloud", "Nextcloud's own rules: only its entry points run (index.php, remote.php for WebDAV and the sync clients, and a few more), its code, configuration and data folders are never served, and the CalDAV and CardDAV addresses are found."},
}

var staticPresets = []presetInfo{
	{"plain", "Plain files", "Files are served as they are; a missing file is a 404."},
	{"spa", "Single-page app", "A missing path is answered with /index.html, so the app's own router can handle it (React, Vue, Svelte builds)."},
}

func presetsFor(kind string) []presetInfo {
	switch kind {
	case "php":
		return phpPresets
	case "static":
		return staticPresets
	}
	return nil
}

func presetKnown(kind, id string) bool {
	for _, p := range presetsFor(kind) {
		if p.ID == id {
			return true
		}
	}
	return false
}

// frontController tells whether only index.php may run.
func (s Site) frontController() bool {
	return s.Kind == "php" && (s.Preset == "laravel" || s.Preset == "front-controller")
}

// phpDocRoot is the folder the web server serves a PHP site from. Laravel's
// web root is the public/ folder of the app, which lives in the site's public/.
//
// A site in release mode is served from its live release by name, never
// through the current link: the first request after a switch then has paths
// PHP's realpath cache and OPcache have never seen (phprelease.go). The values
// are checked again here, so a hand-edited site list cannot point the web
// server anywhere else.
func phpDocRoot(s Site) string {
	if dir, ok := s.releaseDocRoot(); ok {
		return dir
	}
	if s.Kind == "php" && s.Preset == "laravel" {
		return webRoot + "/" + s.Domain + "/public/public"
	}
	return webRoot + "/" + s.Domain + "/public"
}

func (s Site) spa() bool { return s.Kind == "static" && s.Preset == "spa" }

// ---------------------------------------------------------------- page cache

// cacheTTLs are the lifetimes a cached page may have, in seconds.
var cacheTTLs = []int{60, 300, 600, 1800, 3600, 21600, 86400}

const defaultCacheTTL = 600

func cacheTTLKnown(n int) bool {
	for _, x := range cacheTTLs {
		if x == n {
			return true
		}
	}
	return false
}

func (s Site) cacheTTL() int {
	if cacheTTLKnown(s.CacheTTL) {
		return s.CacheTTL
	}
	return defaultCacheTTL
}

// nginxCacheBase is where page caches live: one folder per site, owned by the
// web server's user. The agent's unit creates the base (CacheDirectory=).
var nginxCacheBase = "/var/cache/nginx/josjis"

func cacheDir(domain string) string { return nginxCacheBase + "/" + domain }

// cacheZone is the name of a site's cache zone, derived from the domain only.
func cacheZone(domain string) string {
	h := sha256.Sum256([]byte(domain))
	return "jjc_" + hex.EncodeToString(h[:6])
}

func (s Site) cached() bool { return s.Kind == "php" && s.PageCache && !s.Isolated }

const cacheZonesFile = siteFilePfx + "cache-zones.conf"

// RenderNginxCacheZones is the http-level part of the page cache: what is never
// cached, the status header, and one zone per site that has the cache on.
// Empty when no site uses it, so the file is then removed.
func RenderNginxCacheZones(sites []Site) string {
	var zones []Site
	for _, s := range sortedSites(sites) {
		if s.Kind == "php" && s.PageCache && validate.Domain(s.Domain) == nil {
			zones = append(zones, s)
		}
	}
	if len(zones) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n")
	b.WriteString("# Page cache of PHP sites: what is never cached, and one zone per site.\n")
	// Only GET and HEAD are cached.
	b.WriteString("map $request_method $jjcache_skip_method {\n\tdefault 1;\n\tGET 0;\n\tHEAD 0;\n}\n")
	// Logged-in WordPress users, commenters, password-protected posts and carts.
	b.WriteString("map $http_cookie $jjcache_skip_cookie {\n\tdefault 0;\n\t\"~*(wordpress_logged_in_|wordpress_sec_|wp-postpass_|comment_author_|woocommerce_items_in_cart|woocommerce_cart_hash|wp_woocommerce_session_|wordpress_no_cache)\" 1;\n}\n")
	// Admin, login and API paths, and query strings that look like them.
	// Apps that are not WordPress sign in with cookies of their own, which are not known
	// here: a site on the Laravel or front-controller preset skips the cache for any request that has a cookie.
	b.WriteString("map $http_cookie $jjcache_skip_anycookie {\n\tdefault 1;\n\t\"\" 0;\n}\n")
	b.WriteString("map $request_uri $jjcache_skip_uri_raw {\n\tdefault 0;\n\t\"~*(/wp-admin|/wp-login\\.php|/xmlrpc\\.php|/wp-json/|/wp-cron\\.php|/admin|/login|/logout|/register|/cart|/checkout|/my-account|/feed)\" 1;\n\t\"~*[?&](preview|login|logout|admin|action|nonce|_wpnonce|token|key|redirect_to|add-to-cart|wc-ajax|nocache)=\" 1;\n}\n")
	// The same paths, matched against the decoded and normalized $uri, so /%61dmin cannot slip past.
	b.WriteString("map $uri $jjcache_skip_uri_dec {\n\tdefault 0;\n\t\"~*(/wp-admin|/wp-login\\.php|/xmlrpc\\.php|/wp-json/|/wp-cron\\.php|/admin|/login|/logout|/register|/cart|/checkout|/my-account|/feed)\" 1;\n}\n")
	b.WriteString("map \"$jjcache_skip_uri_raw$jjcache_skip_uri_dec\" $jjcache_skip_uri {\n\tdefault 1;\n\t\"00\" 0;\n}\n")
	// A request with credentials is never answered from or stored in the cache.
	b.WriteString("map $http_authorization $jjcache_skip_auth {\n\tdefault 1;\n\t\"\" 0;\n}\n")
	b.WriteString("map $upstream_cache_status $jjcache_status {\n\tdefault MISS;\n\t\"\" \"\";\n\tHIT HIT;\n\tSTALE HIT;\n\tUPDATING HIT;\n\tREVALIDATED HIT;\n\tBYPASS BYPASS;\n}\n")
	for _, s := range zones {
		fmt.Fprintf(&b, "fastcgi_cache_path %s levels=1:2 keys_zone=%s:2m max_size=256m inactive=1h use_temp_path=off;\n", cacheDir(s.Domain), cacheZone(s.Domain))
	}
	return b.String()
}

// nginxCacheHeader goes at server level, so it does not hide the headers other
// locations add. It is empty for responses that did not go through PHP.
func nginxCacheHeader(s Site) string {
	if !s.cached() {
		return ""
	}
	return "\tadd_header X-Josjis-Cache $jjcache_status always;\n"
}

// nginxCacheLocation goes inside the location that passes requests to PHP.
func nginxCacheLocation(s Site) string {
	if !s.cached() {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\t\tfastcgi_cache %s;\n", cacheZone(s.Domain))
	b.WriteString("\t\tfastcgi_cache_key $scheme$request_method$host$request_uri;\n")
	fmt.Fprintf(&b, "\t\tfastcgi_cache_valid 200 301 302 %ds;\n", s.cacheTTL())
	b.WriteString("\t\tfastcgi_cache_use_stale error timeout updating http_500 http_503;\n\t\tfastcgi_cache_background_update on;\n\t\tfastcgi_cache_lock on;\n")
	cookie := "$jjcache_skip_cookie"
	if s.frontController() {
		cookie = "$jjcache_skip_anycookie"
	}
	fmt.Fprintf(&b, "\t\tfastcgi_cache_bypass $jjcache_skip_method %s $jjcache_skip_uri $jjcache_skip_auth;\n", cookie)
	fmt.Fprintf(&b, "\t\tfastcgi_no_cache $jjcache_skip_method %s $jjcache_skip_uri $jjcache_skip_auth;\n", cookie)
	return b.String()
}

// ---------------------------------------------------------------- rendering per web server

// nginxPHPBody is the PHP part of a site's server block.
func nginxPHPBody(s Site) string {
	if r, ok := s.appRules(); ok {
		return nginxAppBody(s, r) // apppresets.go
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\troot %s;\n\tindex index.php index.html;\n", phpDocRoot(s))
	if _, ok := s.releaseDocRoot(); ok {
		// The agent's links in a release (public/storage) belong to the site's
		// user, as does what they point at in data/; a link the site's code
		// planted to a file it does not own is not followed.
		b.WriteString("\tdisable_symlinks if_not_owner;\n")
	}
	// nginx refuses bodies over 1 MB and gives up on a slow PHP after 60 s unless told otherwise.
	if s.PHPUpload > 0 {
		fmt.Fprintf(&b, "\tclient_max_body_size %dm;\n", s.PHPUpload+1)
	}
	b.WriteString(nginxCacheHeader(s))
	for _, d := range phpNoExecDirs {
		fmt.Fprintf(&b, "\tlocation ~* ^/%s/.*\\.(php|phtml|phar)$ {\n\t\tdeny all;\n\t}\n", d)
	}
	if s.frontController() {
		b.WriteString("\tlocation / {\n\t\ttry_files $uri /index.php$is_args$args;\n\t}\n")
		fmt.Fprintf(&b, "\tlocation ~ ^/index\\.php(/|$) {\n\t\tfastcgi_split_path_info ^(.+\\.php)(/.*)$;\n\t\tinclude fastcgi_params;\n\t\tfastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\n\t\tfastcgi_param PATH_INFO $fastcgi_path_info;\n\t\tfastcgi_pass unix:%s;\n%s%s\t}\n", phpSocket(s), nginxPHPTimeout(s), nginxCacheLocation(s))
		b.WriteString("\tlocation ~ \\.(php|phtml|phar)$ {\n\t\treturn 404;\n\t}\n")
		return b.String()
	}
	b.WriteString("\tlocation / {\n\t\ttry_files $uri $uri/ /index.php?$args;\n\t}\n")
	fmt.Fprintf(&b, "\tlocation ~ \\.php$ {\n\t\tinclude fastcgi_params;\n\t\tfastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\n\t\tfastcgi_pass unix:%s;\n%s%s\t}\n", phpSocket(s), nginxPHPTimeout(s), nginxCacheLocation(s))
	return b.String()
}

// nginxStaticBody serves the release a static site points at.
func nginxStaticBody(s Site) string {
	fallback := "=404"
	if s.spa() {
		fallback = "/index.html"
	}
	return fmt.Sprintf("\troot %s/%s/current;\n\tindex index.html index.htm;\n\tlocation / {\n\t\ttry_files $uri $uri/ %s;\n\t}\n", webRoot, s.Domain, fallback)
}

// apachePHPBody is the PHP part of a site's virtual host.
func apachePHPBody(s Site) string {
	if r, ok := s.appRules(); ok {
		return apacheAppBody(s, r) // apppresets.go
	}
	var b strings.Builder
	dir := phpDocRoot(s)
	fmt.Fprintf(&b, "\tDocumentRoot %s\n\tDirectoryIndex index.php index.html\n", dir)
	fmt.Fprintf(&b, "\t<Directory %s>\n\t\tOptions -Indexes +SymLinksIfOwnerMatch\n\t\tAllowOverride None\n\t\tRequire all granted\n\t\tFallbackResource /index.php\n\t</Directory>\n", dir)
	for _, d := range phpNoExecDirs {
		fmt.Fprintf(&b, "\t<LocationMatch \"^/%s/.*\\.(php|phtml|phar)$\">\n\t\tRequire all denied\n\t</LocationMatch>\n", d)
	}
	if s.frontController() {
		// No .php file runs, except /index.php itself (Location sections are
		// merged after Files sections, so this one wins for that one URL).
		b.WriteString("\t<FilesMatch \"\\.(php|phtml|phar)$\">\n\t\tRequire all denied\n\t</FilesMatch>\n")
		fmt.Fprintf(&b, "\t<Location \"/index.php\">\n\t\tRequire all granted\n\t\tSetHandler \"proxy:unix:%s|fcgi://localhost\"\n\t</Location>\n", phpSocket(s))
		return b.String()
	}
	fmt.Fprintf(&b, "\t<FilesMatch \"\\.php$\">\n\t\tSetHandler \"proxy:unix:%s|fcgi://localhost\"\n\t</FilesMatch>\n", phpSocket(s))
	return b.String()
}

func apacheStaticBody(s Site) string {
	dir := webRoot + "/" + s.Domain + "/current"
	fallback := ""
	if s.spa() {
		fallback = "\t\tFallbackResource /index.html\n"
	}
	return fmt.Sprintf("\tDocumentRoot %s\n\t<Directory %s>\n\t\tOptions -Indexes +SymLinksIfOwnerMatch\n\t\tAllowOverride None\n\t\tRequire all granted\n%s\t</Directory>\n", dir, dir, fallback)
}

// caddyPHPBody comes after the no-exec and dotfile rules.
func caddyPHPBody(s Site) string {
	if r, ok := s.appRules(); ok {
		return caddyAppBody(s, r) // apppresets.go
	}
	if s.frontController() {
		return fmt.Sprintf("\t@phpother {\n\t\tpath *.php *.phtml *.phar\n\t\tnot path /index.php\n\t}\n\trespond @phpother 404\n\troot * %s\n\tphp_fastcgi unix/%s {\n\t\ttry_files {path} index.php\n\t}\n\tfile_server\n", phpDocRoot(s), phpSocket(s))
	}
	return fmt.Sprintf("\troot * %s\n\tphp_fastcgi unix/%s\n\tfile_server\n", phpDocRoot(s), phpSocket(s))
}

func caddyStaticBody(s Site) string {
	if s.spa() {
		return fmt.Sprintf("\troot * %s/%s/current\n\ttry_files {path} /index.html\n\tfile_server\n", webRoot, s.Domain)
	}
	return fmt.Sprintf("\troot * %s/%s/current\n\tfile_server\n", webRoot, s.Domain)
}

// ---------------------------------------------------------------- validation

// validatePerf checks the fields of the Performance tab.
func (s Site) validatePerf() error {
	if s.PHPIni != (PHPIni{}) {
		if s.Kind != "php" {
			return invalid("only a PHP site has PHP settings")
		}
		if err := s.PHPIni.validate(); err != nil {
			return err
		}
	}
	if s.PageCache || s.CacheTTL != 0 {
		if s.Kind != "php" {
			return invalid("only a PHP site has a page cache")
		}
		if s.CacheTTL != 0 && !cacheTTLKnown(s.CacheTTL) {
			return invalid("unknown cache lifetime")
		}
	}
	if s.Preset != "" && !presetKnown(s.Kind, s.Preset) {
		return invalid("unknown preset for this kind of site")
	}
	if _, app := s.appRules(); app && s.PageCache {
		// Every page of such an app belongs to a signed-in user; it caches for itself.
		return invalid("the page cache is not for the %s preset; turn the page cache off first", s.Preset)
	}
	if s.RedisCache && s.Kind != "php" {
		return invalid("only a WordPress site has an object cache")
	}
	if s.RedisInstance && !s.RedisCache {
		return invalid("a Redis instance belongs to a site with the object cache on")
	}
	return nil
}

// ---------------------------------------------------------------- changing a site

// changeSite applies one change to a site: it validates the result, rewrites
// the PHP pool when asked, applies the web server, and saves. A failure at any
// step puts back what was there before.
func changeSite(ctx context.Context, env *Env, domain string, rewritePHP bool, mutate func(*Site) error, prepare func(Site, webServer) error) (Site, error) {
	if validate.Domain(domain) != nil {
		return Site{}, invalid("the domain is not valid")
	}
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	idx := -1
	for i, s := range list {
		if s.Domain == domain {
			idx = i
		}
	}
	if idx < 0 {
		return Site{}, invalid("no such site")
	}
	old := list[idx]
	next := old
	if err := mutate(&next); err != nil {
		return Site{}, err
	}
	if err := next.validate(); err != nil {
		return Site{}, err
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return Site{}, err
	}
	if prepare != nil {
		if err := prepare(next, ws); err != nil {
			return Site{}, err
		}
	}
	php := rewritePHP && next.Kind == "php"
	undoPHP := func() {
		if php {
			_ = configurePHP(ctx, env, old, ws)
		}
	}
	if php {
		if err := configurePHP(ctx, env, next, ws); err != nil {
			undoPHP()
			return Site{}, err
		}
	}
	list[idx] = next
	if err := ws.Apply(ctx, env, list); err != nil {
		undoPHP()
		return Site{}, err
	}
	if err := saveSites(env, list); err != nil {
		list[idx] = old
		_ = ws.Apply(ctx, env, list)
		undoPHP()
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
	}
	return next, nil
}

// findSite reads one site from the list.
func perfFindSite(env *Env, domain string) (Site, []Site, error) {
	if validate.Domain(domain) != nil {
		return Site{}, nil, invalid("the domain is not valid")
	}
	sitesMu.Lock()
	list, err := loadSites(env)
	sitesMu.Unlock()
	if err != nil {
		return Site{}, nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain {
			return s, list, nil
		}
	}
	return Site{}, nil, invalid("no such site")
}

func domainTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
	}
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// ---------------------------------------------------------------- actions

// SitePerf returns what the Performance tab shows.
var SitePerf = &Def{
	Name: "site.perf", MinRole: RoleOperator, Timeout: 20 * time.Second, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		s, _, err := perfFindSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		server := ""
		if ws, err := activeServer(ctx, env); err == nil {
			server = ws.ID()
		}
		_, redis := installedPackages(ctx, env)["redis-server"]
		wordpress := s.Kind == "php" && env.Files.Exists(webRoot+"/"+s.Domain+"/public/wp-config.php")
		presets := presetsFor(s.Kind)
		if presets == nil {
			presets = []presetInfo{}
		}
		cacheUsed := false
		if s.Kind == "php" {
			if names, err := env.Files.ReadDir(cacheDir(s.Domain)); err == nil {
				cacheUsed = len(names) > 0
			}
		}
		return map[string]any{
			"domain": s.Domain, "kind": s.Kind, "webserver": server,
			"preset": s.Preset, "presets": presets,
			"php_ini": s.PHPIni, "timezones": phpTimezones,
			"page_cache": s.PageCache, "cache_ttl": s.cacheTTL(), "cache_ttls": cacheTTLs,
			"cache_available": s.Kind == "php" && server == "nginx", "cache_used": cacheUsed,
			"redis_cache": s.RedisCache, "redis_instance": s.RedisInstance, "redis_installed": redis, "redis_access": redisStatus(env), "wordpress": wordpress,
			"readonly_code": env.Files.Exists(webRoot + "/" + s.Domain + "/public/" + readOnlyMarker),
		}, nil
	},
}

type phpIniParams struct {
	Domain string `json:"domain"`
	// Absent keeps the value; "default" (or 0) goes back to PHP's own default.
	DisplayErrors   *string `json:"display_errors"`
	ErrorReporting  *string `json:"error_reporting"`
	MaxInputVars    *int    `json:"max_input_vars"`
	MaxInputTime    *int    `json:"max_input_time"`
	SessionLifetime *int    `json:"session_gc_maxlifetime"`
	Timezone        *string `json:"date_timezone"`
	OPcache         *string `json:"opcache_enable"`
}

func (p phpIniParams) apply(cur PHPIni) PHPIni {
	str := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
			if *v == "default" {
				*dst = ""
			}
		}
	}
	num := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	str(&cur.DisplayErrors, p.DisplayErrors)
	str(&cur.ErrorReporting, p.ErrorReporting)
	num(&cur.MaxInputVars, p.MaxInputVars)
	num(&cur.MaxInputTime, p.MaxInputTime)
	num(&cur.SessionLifetime, p.SessionLifetime)
	str(&cur.Timezone, p.Timezone)
	str(&cur.OPcache, p.OPcache)
	return cur
}

// SitePHPIni changes a PHP site's php.ini settings from the closed list.
var SitePHPIni = &Def{
	Name: "site.phpini", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p phpIniParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		s, err := changeSite(ctx, env, p.Domain, true, func(s *Site) error {
			if s.Kind != "php" {
				return invalid("only a PHP site has PHP settings")
			}
			next := p.apply(s.PHPIni)
			if err := next.validate(); err != nil {
				return err
			}
			s.PHPIni = next
			return nil
		}, nil)
		if err != nil {
			return nil, err
		}
		return map[string]any{"domain": s.Domain, "php_ini": s.PHPIni, "result": "updated"}, nil
	},
}

// SitePreset chooses how requests reach a site's code.
var SitePreset = &Def{
	Name: "site.preset", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
			Preset string `json:"preset"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		s, err := changeSite(ctx, env, p.Domain, false, func(s *Site) error {
			if !presetKnown(s.Kind, p.Preset) {
				return invalid("unknown preset for this kind of site")
			}
			if s.Releases {
				return invalid("the preset of a site in release mode is set with its release settings (Deployments), before the first release")
			}
			s.Preset = p.Preset
			if p.Preset == "plain" {
				s.Preset = ""
			}
			return nil
		}, func(s Site, ws webServer) error {
			if s.Preset != "laravel" {
				return nil
			}
			return ensureLaravelRoot(env, s, ws)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"domain": s.Domain, "preset": s.Preset, "result": "updated"}, nil
	},
}

// ensureLaravelRoot creates public/public when it is missing, owned like the
// rest of the site's code, so the site answers until the app is deployed.
func ensureLaravelRoot(env *Env, s Site, ws webServer) error {
	dir := phpDocRoot(s)
	if env.Files.Exists(dir) {
		return nil
	}
	if _, err := env.Files.Readlink(webRoot + "/" + s.Domain + "/public"); err == nil {
		return invalid("the site's public folder is a link; Laravel's web root cannot be made in it")
	}
	uid, _, err := lookupUser(env, siteUser(s.Domain))
	if err != nil {
		return invalid("the site has no user yet")
	}
	_, webGID, err := lookupUser(env, ws.User())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	if err := env.Files.MkdirAll(dir, 0o750); err != nil {
		return &Error{Code: CodeFailed, Message: "the web root could not be created"}
	}
	if err := env.Files.Chown(dir, uid, webGID); err != nil {
		return &Error{Code: CodeFailed, Message: "the web root could not be prepared"}
	}
	return nil
}

// SiteCache turns the page cache of a PHP site on Nginx on or off.
var SiteCache = &Def{
	Name: "site.cache", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain  string `json:"domain"`
			Enabled bool   `json:"enabled"`
			TTL     int    `json:"ttl"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.TTL != 0 && !cacheTTLKnown(p.TTL) {
			return nil, invalid("unknown cache lifetime")
		}
		s, err := changeSite(ctx, env, p.Domain, false, func(s *Site) error {
			if s.Kind != "php" {
				return invalid("only a PHP site has a page cache")
			}
			s.PageCache = p.Enabled
			if p.TTL != 0 {
				s.CacheTTL = p.TTL
			}
			return nil
		}, func(s Site, ws webServer) error {
			if !s.PageCache {
				return nil
			}
			if ws.ID() != "nginx" {
				return invalid("the page cache is not available on this web server; it needs Nginx")
			}
			return ensureCacheDir(env, s.Domain, ws)
		})
		if err != nil {
			return nil, err
		}
		if !s.PageCache {
			_, _ = purgeCache(env, s.Domain) // nothing stale is left for next time
		}
		return map[string]any{"domain": s.Domain, "page_cache": s.PageCache, "cache_ttl": s.cacheTTL(), "result": "updated"}, nil
	},
}

// ensureCacheDir creates the site's cache folder for the web server's user.
func ensureCacheDir(env *Env, domain string, ws webServer) error {
	dir := cacheDir(domain)
	if _, err := env.Files.Readlink(dir); err == nil {
		return &Error{Code: CodeFailed, Message: "the cache folder is a link, which is never followed; remove it first"}
	}
	uid, gid, err := lookupUser(env, ws.User())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	if err := env.Files.MkdirAll(dir, 0o700); err != nil {
		return &Error{Code: CodeFailed, Message: "the cache folder could not be created"}
	}
	if err := env.Files.Chown(dir, uid, gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the cache folder could not be prepared"}
	}
	return nil
}

// purgeCache empties a site's cache folder. It goes through a handle that
// cannot leave the folder, removes links as links (never what they point at),
// and refuses a cache folder that is itself a link.
func purgeCache(env *Env, domain string) (int, error) {
	if validate.Domain(domain) != nil {
		return 0, invalid("the domain is not valid")
	}
	dir := cacheDir(domain)
	if _, err := env.Files.Readlink(dir); err == nil {
		return 0, &Error{Code: CodeFailed, Message: "the cache folder is a link, which is never followed"}
	}
	if !env.Files.Exists(dir) {
		return 0, nil
	}
	root, err := env.siteFiles().OpenRoot(dir)
	if err != nil {
		return 0, &Error{Code: CodeFailed, Message: "the cache folder could not be opened"}
	}
	defer root.Close()
	removed := 0
	for round := 0; round < 64; round++ {
		entries, more, err := root.List("", 4096)
		if err != nil {
			return removed, &Error{Code: CodeFailed, Message: "the cache folder could not be read"}
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name)
		}
		sort.Strings(names)
		for _, n := range names {
			if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\x00") {
				continue
			}
			if err := root.Remove(n, true); err != nil {
				return removed, &Error{Code: CodeFailed, Message: "the cache could not be emptied completely"}
			}
			removed++
		}
		if !more {
			break
		}
	}
	return removed, nil
}

// SiteCachePurge empties a site's page cache.
var SiteCachePurge = &Def{
	Name: "site.cache.purge", MinRole: RoleAdmin, Sensitive: true, Timeout: 5 * time.Minute, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		s, _, err := perfFindSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if s.Kind != "php" {
			return nil, invalid("only a PHP site has a page cache")
		}
		n, err := purgeCache(env, s.Domain)
		if err != nil {
			return nil, err
		}
		return map[string]any{"domain": s.Domain, "removed": n, "result": "purged"}, nil
	},
}

func init() {
	RegisterDefs(SitePerf, SitePHPIni, SitePreset, SiteCache, SiteCachePurge)
	permissionDocs["site.perf"] = permissionInfo{EffectRead, "Reads a site's php.ini settings, page cache, object cache and preset, and whether Redis is installed."}
	permissionDocs["site.phpini"] = permissionInfo{EffectChange, "Sets a PHP site's php.ini settings from a fixed list (errors, input limits, session lifetime, time zone, OPcache) and reloads its PHP."}
	permissionDocs["site.preset"] = permissionInfo{EffectChange, "Chooses how requests reach a site's code (plain, WordPress, Laravel, front controller, single-page app) and rewrites its web server configuration."}
	permissionDocs["site.cache"] = permissionInfo{EffectChange, "Turns the Nginx page cache of a PHP site on or off and sets how long pages are kept."}
	permissionDocs["site.cache.purge"] = permissionInfo{EffectChange, "Empties a site's page cache folder, without following links."}
}
