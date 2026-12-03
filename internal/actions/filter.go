package actions

// The request filter of a site ("WAF-lite"): a small, closed list of rule
// groups that Josjis renders itself for Nginx, Apache and Caddy. The admin
// only switches groups on or off and picks a mode; every pattern that reaches a
// configuration file is a constant from filterGroups below. The patterns are
// written in the common subset of PCRE (Nginx, Apache) and RE2 (Caddy, Go): no
// look-around, no back-references, no nested quantifiers that can match the
// same text in more than one way (see filter_test.go, which checks all three
// properties and runs every pattern against attack and legitimate corpora).
//
// Where it runs:
//   - Nginx: maps at http level and `if (...) { return 403; }` at the top of the
//     main server block, in the server rewrite phase: before locations, before
//     the address rules and the password (access phase) and before the page
//     cache (content phase), so a refused request is never served from or
//     stored in the cache.
//   - Apache: `RewriteCond`/`RewriteRule ^ - [F]` at the top of the virtual
//     host. mod_rewrite answers at the translate-name step, before any
//     <Location>/<Files> access check, so a later `Require all granted` (the
//     Laravel and front-controller presets' <Location "/index.php">) cannot
//     undo it.
//   - Caddy: one named matcher per rule with `respond @m 403`. Caddy orders
//     directives itself and runs basicauth before respond, so on a site with a
//     password a refused request without the password gets 401 first.
//
// The certificate challenge path /.well-known/acme-challenge/ is exempt from
// every rule on every server, and an offline (isolated) site gets nothing.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"josjis/internal/validate"
)

// SiteFilter is the request filter of a site. Nil is off.
type SiteFilter struct {
	// Mode is "block" (answer 403) or "log" (write the match to the site's
	// filter log and let the request through; Nginx and Apache only).
	Mode string `json:"mode"`
	// Groups are ids from filterGroups, in the table's order.
	Groups []string `json:"groups"`
}

// Where a condition looks. The servers see these as:
//
//	raw    the request target as sent, not decoded (Nginx $request_uri,
//	       Apache %{THE_REQUEST}, Caddy {http.request.orig_uri})
//	path   the decoded, normalized path without the query (Nginx $uri,
//	       Apache %{REQUEST_URI}, Caddy path_regexp)
//	query  the query string as sent (Nginx $args, Apache %{QUERY_STRING},
//	       Caddy {http.request.uri.query})
//	method the request method
//	cookie the Cookie header
const (
	ftRaw    = "raw"
	ftPath   = "path"
	ftQuery  = "query"
	ftMethod = "method"
	ftCookie = "cookie"
)

type filterCond struct {
	Target  string
	Pattern string
	// Not matches when the pattern does not.
	Not bool
	// Root anchors a path pattern at the start of the path; on a PHP site the
	// same path under /index.php/ (PATH_INFO) is covered too.
	Root bool
	// Case makes the match case-sensitive (methods); the rest ignore case.
	Case bool
}

type filterRule struct {
	ID   string
	What string // shown in the panel and the docs
	// PHPOnly rules are left out on sites that are not PHP.
	PHPOnly bool
	Conds   []filterCond
	// Nested explains why a pattern with a quantifier inside a quantifier
	// cannot backtrack badly; any other nesting fails the tests.
	Nested string
}

type filterGroup struct {
	ID    string
	Title string
	Help  string
	// Heuristic groups guess at attacks from words in the query; they can
	// refuse a legitimate request and are never on by default.
	Heuristic bool
	// Default groups are the conservative set turned on when no groups are given.
	Default bool
	// Kinds that can use the group; nil is every kind.
	Kinds []string
	Rules []filterRule
}

// Building blocks of the query patterns, which see the query as sent: a space
// can be +, %20, a tab or newline, or an SQL comment.
const (
	fSep   = `(?:[+\s]|%(?:09|0a|0b|0c|0d|20|a0)|/\*|\*/|%2f%2a|%2a%2f)`
	fOpen  = `(?:\(|%28)`
	fQuote = `(?:'|%27)`
	fEq    = `(?:=|%3d)`
	fLt    = `(?:<|%3c|%253c)`
	fSlash = `(?:/|%2f)`
	fClose = `(?:\)|%29)`
	// fWordL: a word starts here: at the start, after a character that is not
	// a letter, or after a %xx escape (%0aunion).
	fWordL = `(?:^|[^a-z]|%[0-9a-f]{2})`
)

var filterGroups = []filterGroup{
	{
		ID: "traversal", Title: "Path traversal", Default: true,
		Help: "Refuses ../ and its encoded forms (..%2f, %2e%2e, overlong UTF-8), and null bytes, anywhere in the address.",
		Rules: []filterRule{
			{ID: "dotdot", What: "two dots followed by a slash or backslash, plain or %-encoded (once or twice)",
				Conds: []filterCond{{Target: ftRaw, Pattern: `(?:\.|%2e|%252e)(?:\.|%2e|%252e)(?:/|\x5c|%2f|%5c|%252f|%255c)`}}},
			{ID: "overlong", What: "overlong UTF-8 forms of . / and \\ (%c0%ae, %c0%af, %c1%9c, %e0%80%ae)",
				Conds: []filterCond{{Target: ftRaw, Pattern: `%c0%ae|%c0%af|%c1%9c|%c1%1c|%e0%80%ae`}}},
			{ID: "null", What: "a null byte (%00)",
				Conds: []filterCond{{Target: ftRaw, Pattern: `%00|%2500`}}},
		},
	},
	{
		ID: "sqli", Title: "SQL injection (heuristic)", Heuristic: true,
		Help: "Refuses query strings with typical SQL injection: UNION SELECT followed by a value, information_schema, sleep(n), benchmark(n), a quote followed by OR/AND and a comparison, a quote and ; before a statement, extractvalue/updatexml/load_file, INTO OUTFILE. A guess: a search for these exact phrases is refused too.",
		Rules: []filterRule{
			{ID: "union-select", What: "UNION [ALL] SELECT followed by null, a number, *, @@, 0x or a function call",
				Conds: []filterCond{{Target: ftQuery, Pattern: fWordL + `union` + fSep + `+(?:(?:all|distinct)` + fSep + `+)?select` + fSep + `+(?:null|0x|@@|-?[0-9]|\*|` + fOpen + `|(?:group_concat|concat|char|unhex|version|database|user|schema)` + fSep + `*` + fOpen + `|table_name|column_name)`}}},
			{ID: "information-schema", What: "information_schema",
				Conds: []filterCond{{Target: ftQuery, Pattern: `information_schema`}}},
			{ID: "sleep", What: "sleep(n), pg_sleep(n) or benchmark(n, ...): a number right after the parenthesis, then ) or a comma",
				Conds: []filterCond{{Target: ftQuery, Pattern: fWordL + `(?:sleep|benchmark|pg_sleep)` + fSep + `*` + fOpen + fSep + `*[0-9]+` + fSep + `*(?:` + fClose + `|,|%2c)`}}},
			{ID: "quote-or", What: "a quote, OR/AND/XOR/||/&&, a value and a comparison ('or'1'='1, ' or 1=1)",
				Conds: []filterCond{{Target: ftQuery, Pattern: fQuote + fSep + `*(?:or|and|xor|%7c%7c|%26%26)` + fSep + `+` + fQuote + `?[0-9a-z_]+` + fQuote + `?` + fSep + `*(?:=|%3d|<|%3c|>|%3e|like` + fSep + `)`}}},
			{ID: "quote-stacked", What: "a quote, a semicolon and a statement ('; drop ...)",
				Conds: []filterCond{{Target: ftQuery, Pattern: fQuote + fSep + `*(?:\x3b|%3b)` + fSep + `*(?:drop|delete|insert|update|select|shutdown|exec|declare|truncate|alter|create)` + fSep}}},
			{ID: "error-functions", What: "extractvalue(, updatexml(, load_file(",
				Conds: []filterCond{{Target: ftQuery, Pattern: fWordL + `(?:extractvalue|updatexml|load_file)` + fSep + `*` + fOpen}}},
			{ID: "into-outfile", What: "INTO OUTFILE / INTO DUMPFILE",
				Conds: []filterCond{{Target: ftQuery, Pattern: fWordL + `into` + fSep + `+(?:out|dump)file`}}},
		},
	},
	{
		ID: "xss", Title: "Cross-site scripting (heuristic)", Heuristic: true,
		Help: "Refuses query strings with <script, <iframe, <svg and similar tags, javascript: or vbscript: addresses, data:text/html, event handlers such as onerror= after a space or quote, and document.cookie. A guess: a search for these exact words is refused too.",
		Rules: []filterRule{
			{ID: "tags", What: "<script, <iframe, <object, <embed, <svg, <math, <base (plain or %-encoded)",
				Conds: []filterCond{{Target: ftQuery, Pattern: fLt + fSlash + `?(?:script|iframe|object|embed|svg|math|base)(?:[\s/>+]|%(?:09|0a|0c|0d|20|2f|3e|253e)|$)`}}},
			{ID: "scheme", What: "javascript:, vbscript:, livescript:, data:text/html",
				Conds: []filterCond{{Target: ftQuery, Pattern: `(?:java|vb|live)script(?::|%3a)|data(?::|%3a)text` + fSlash + `html`}}},
			{ID: "handler", What: "an event handler (onerror=, onload=, onmouseover= ...) after a space, slash or quote",
				Conds: []filterCond{{Target: ftQuery, Pattern: `(?:[\s/+'\x22]|%(?:09|0a|0c|0d|20|22|27|2f))on(?:error|load|mouse[a-z]{2,5}|focus|blur|click|dblclick|toggle|animationstart|transitionend|pageshow|begin|input|submit|change|key[a-z]{2,5}|wheel|pointer[a-z]{2,5})` + fSep + `*` + fEq}}},
			{ID: "cookie", What: "document.cookie",
				Conds: []filterCond{{Target: ftQuery, Pattern: `document(?:\.|%2e)cookie`}}},
		},
	},
	{
		ID: "scanners-paths", Title: "Scanner paths", Default: true,
		Help: "Refuses addresses vulnerability scanners try: secrets and version control (/.env, /.git ...), copies of wp-config.php, database tools, PHPUnit's eval-stdin, WordPress's debug.log, and on a PHP site backups, archives and project files at the top of the site.",
		Rules: []filterRule{
			{ID: "dotfiles", What: "/.env, /.git, /.svn, /.hg, /.bzr, /.aws, /.ssh, /.DS_Store, /.htpasswd, /.htaccess, /.bash_history, /.idea, /.vscode anywhere",
				Conds: []filterCond{{Target: ftPath, Pattern: `/\.(?:env|git|svn|hg|bzr|aws|ssh|ds_store|htpasswd|htaccess|bash_history|idea|vscode)`}}},
			{ID: "wp-config-copies", What: "copies of wp-config.php (wp-config.php.bak, wp-config.php~, wp-config.old ...)",
				Conds: []filterCond{{Target: ftPath, Pattern: `/wp-config(?:\.php[^/]|\.(?:bak|old|orig|save|txt|swp|zip|tar|gz)$)`}}},
			{ID: "db-tools", What: "/phpmyadmin, /pma, /myadmin, /mysqladmin, /sqladmin, /dbadmin, /adminer at the top of the site",
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/(?:phpmyadmin[0-9.-]*|pma|myadmin|mysqladmin|sqladmin|dbadmin|adminer)(?:/|$|\.php)`}}},
			{ID: "phpunit", What: "/vendor/phpunit/ and eval-stdin.php anywhere",
				Conds: []filterCond{{Target: ftPath, Pattern: `/vendor/phpunit/|/eval-stdin\.php`}}},
			{ID: "debug-log", What: "/wp-content/debug.log", PHPOnly: true,
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/wp-content/debug\.log$`}}},
			{ID: "root-backups", What: "backups and archives at the top of a PHP site (.sql .bak .old .orig .save .swp .swo .zip .rar .7z .tar .tgz .tar.gz .sql.gz, and names ending in ~)", PHPOnly: true,
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/[^/]*(?:\.(?:sql|bak|old|orig|save|swp|swo|zip|rar|7z|tar|tgz|tar\.gz|sql\.gz)|~)$`}}},
			{ID: "root-project-files", What: "composer.json/.lock, package.json, package-lock.json, yarn.lock, docker-compose.yml, Dockerfile, web.config, phpinfo.php, info.php at the top of a PHP site", PHPOnly: true,
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/(?:composer\.(?:json|lock)|package(?:-lock)?\.json|yarn\.lock|docker-compose\.ya?ml|dockerfile|web\.config|phpinfo\.php|info\.php)$`}}},
		},
	},
	{
		ID: "wordpress", Title: "WordPress", Kinds: []string{"php"},
		Help: "Refuses user enumeration (/?author=N, the REST users list and ?rest_route=/wp/v2/users without a login cookie), direct requests to files in wp-includes and wp-admin/includes that WordPress itself says to block, readme/changelog files of plugins and themes, /readme.html, /license.txt, and /xmlrpc.php (which Jetpack and the mobile apps need).",
		Rules: []filterRule{
			{ID: "author-enum", What: "/?author=N on the home page (the admin's ?author= filter is not touched)",
				Conds: []filterCond{{Target: ftPath, Pattern: `^(?:/index\.php)?/?$`}, {Target: ftQuery, Pattern: `(?:^|&)author=[0-9]`}}},
			{ID: "rest-users", What: "/wp-json/wp/v2/users without a wordpress_logged_in cookie",
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/wp-json/wp/v2/users`}, {Target: ftCookie, Not: true, Pattern: `wordpress_logged_in_`}}},
			{ID: "rest-route-users", What: "?rest_route=/wp/v2/users without a wordpress_logged_in cookie",
				Conds: []filterCond{{Target: ftQuery, Pattern: `(?:^|&)rest_route=` + fSlash + `wp` + fSlash + `v2` + fSlash + `users`}, {Target: ftCookie, Not: true, Pattern: `wordpress_logged_in_`}}},
			{ID: "includes", What: "wp-admin/includes/, wp-includes/*.php (top level), wp-includes/js/tinymce/langs/*.php, wp-includes/theme-compat/",
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/(?:wp-admin/includes/|wp-includes/(?:[^/]+\.php$|js/tinymce/langs/.+\.php|theme-compat/))`}}},
			{ID: "readmes", What: "readme/changelog/license .txt/.md/.html of plugins and themes, /readme.html, /license.txt",
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/(?:wp-content/(?:plugins|themes)/[^/]+/(?:readme|changelog|license)\.(?:txt|md|html)$|readme\.html$|license\.txt$)`}}},
			{ID: "xmlrpc", What: "/xmlrpc.php",
				Conds: []filterCond{{Target: ftPath, Root: true, Pattern: `/xmlrpc\.php$`}}},
		},
	},
	{
		ID: "methods", Title: "Request methods", Default: true, Kinds: []string{"php", "static"},
		Help: "Only GET, HEAD, POST and OPTIONS reach the site; TRACE, CONNECT, PUT, DELETE, PATCH and WebDAV methods are refused. WordPress sends PUT and DELETE as POST, so its editor keeps working; an API that needs PUT/PATCH/DELETE (Laravel, WebDAV) must leave this off.",
		Rules: []filterRule{
			{ID: "methods", What: "any method other than GET, HEAD, POST, OPTIONS (exact, upper case)",
				Conds: []filterCond{{Target: ftMethod, Not: true, Case: true, Pattern: `^(?:GET|HEAD|POST|OPTIONS)$`}}},
		},
	},
	{
		ID: "bad-bodies", Title: "Oversized requests", Default: true,
		Help: "Refuses request addresses longer than 4096 bytes and query strings with more than 256 parameters.",
		Rules: []filterRule{
			{ID: "long-uri", What: "a request address over 4096 bytes (on Apache the request line, about 15 bytes more)",
				Conds: []filterCond{{Target: ftRaw, Pattern: `^.{1000}.{1000}.{1000}.{1000}.{97}`}}},
			{ID: "many-params", What: "more than 256 query parameters",
				Nested: "every round of the group ends at an & that the inner class excludes, so it can match only one way",
				Conds:  []filterCond{{Target: ftQuery, Pattern: `^(?:[^&]*&){256}`}}},
		},
	},
}

func filterGroupByID(id string) *filterGroup {
	for i := range filterGroups {
		if filterGroups[i].ID == id {
			return &filterGroups[i]
		}
	}
	return nil
}

func (g *filterGroup) availableFor(kind string) bool {
	return g.Kinds == nil || contains(g.Kinds, kind)
}

// filterDefaults is the conservative set for a site: the default groups its
// kind can use. A Laravel or front-controller app often has an API with PUT,
// PATCH and DELETE, so the method rule is not part of its default.
func filterDefaults(s Site) []string {
	var out []string
	for _, g := range filterGroups {
		if !g.Default || !g.availableFor(s.Kind) {
			continue
		}
		if g.ID == "methods" && s.dynamicMethods() {
			continue
		}
		out = append(out, g.ID)
	}
	return out
}

// validateFilter checks the filter of a site (it runs for every site).
func (s Site) validateFilter() error {
	f := s.Filter
	if f == nil {
		return nil
	}
	if f.Mode != "log" && f.Mode != "block" {
		return invalid("the filter mode must be off, log or block")
	}
	if len(f.Groups) == 0 || len(f.Groups) > len(filterGroups) {
		return invalid("choose at least one filter group")
	}
	seen := map[string]bool{}
	for _, id := range f.Groups {
		g := filterGroupByID(id)
		if g == nil {
			return invalid("unknown filter group")
		}
		if seen[id] {
			return invalid("a filter group is listed twice")
		}
		seen[id] = true
		if !g.availableFor(s.Kind) {
			return invalid("the filter group %s is not available for this kind of site", g.ID)
		}
		if id == "methods" && s.Preset == "nextcloud" && s.Kind == "php" {
			// WebDAV (files, calendars, contacts) uses PROPFIND, MKCOL, MOVE, COPY, LOCK...
			return invalid("the request methods group would block Nextcloud's WebDAV; leave it out for this site")
		}
	}
	return nil
}

// dynamicMethods tells whether a site's app needs methods other than GET, HEAD,
// POST and OPTIONS (an API with PUT and DELETE, or WebDAV).
func (s Site) dynamicMethods() bool {
	return s.frontController() || (s.Kind == "php" && s.Preset == "nextcloud")
}

// ---------------------------------------------------------------- rendering

// filterActive is the filter to render on a server: none for an offline site,
// and none on Caddy in log mode, which Caddy cannot do.
func (s Site) filterActive(server string) *SiteFilter {
	if s.Isolated || s.Filter == nil || len(s.Filter.Groups) == 0 {
		return nil
	}
	if s.Filter.Mode == "log" && server == "caddy" {
		return nil
	}
	if s.Filter.Mode != "log" && s.Filter.Mode != "block" {
		return nil
	}
	return s.Filter
}

// filterRules are the rules of the filter's groups that apply to the site, in
// the table's order, each with its group id.
func (s Site) filterRules(f *SiteFilter) (groups []string, rules []filterRule) {
	for _, g := range filterGroups {
		if !contains(f.Groups, g.ID) || !g.availableFor(s.Kind) {
			continue
		}
		for _, r := range g.Rules {
			if r.PHPOnly && s.Kind != "php" {
				continue
			}
			groups = append(groups, g.ID)
			rules = append(rules, r)
		}
	}
	return groups, rules
}

// condPattern is the pattern of a condition for a site: a root path pattern is
// anchored, and on a PHP site also covers /index.php/<path>.
func condPattern(s Site, c filterCond) string {
	if c.Target == ftPath && c.Root {
		if s.Kind == "php" {
			return `^(?:/index\.php)?` + c.Pattern
		}
		return "^" + c.Pattern
	}
	return c.Pattern
}

func filterLogPath(server, domain string) string {
	switch server {
	case "nginx":
		return "/var/log/nginx/josjis-" + domain + ".filter.log"
	case "apache":
		return "/var/log/apache2/josjis-" + domain + ".filter.log"
	}
	return ""
}

var nginxFilterVars = map[string]string{ftRaw: "$request_uri", ftPath: "$uri", ftQuery: "$args", ftMethod: "$request_method", ftCookie: "$http_cookie"}

// nginxFilterHTTP writes the http-level maps: one per condition, one per rule
// with two conditions, and the site's verdict, which is "1" when a rule
// matched and the path is not the certificate challenge.
func nginxFilterHTTP(s Site) string {
	f := s.filterActive("nginx")
	if f == nil {
		return ""
	}
	v := varPrefix(s.Domain) + "_wf"
	groups, rules := s.filterRules(f)
	var b strings.Builder
	fmt.Fprintf(&b, "map $uri $%sx {\n\t~%s 1;\n\tdefault 0;\n}\n", v, acmePathPattern)
	cond := func(name string, c filterCond, hit string) {
		op := "~*"
		if c.Case {
			op = "~"
		}
		in, out := hit, `""`
		if c.Not {
			in, out = out, in
		}
		fmt.Fprintf(&b, "map %s $%s {\n\t\"%s%s\" %s;\n\tdefault %s;\n}\n", nginxFilterVars[c.Target], name, op, condPattern(s, c), in, out)
	}
	var all strings.Builder
	for i, r := range rules {
		name := fmt.Sprintf("%s%d", v, i)
		label := `"` + groups[i] + `:` + r.ID + ` "`
		if len(r.Conds) == 1 {
			cond(name, r.Conds[0], label)
		} else {
			src := ""
			for j, c := range r.Conds {
				cond(fmt.Sprintf("%s_%d", name, j), c, "1")
				src += fmt.Sprintf("$%s_%d", name, j)
			}
			fmt.Fprintf(&b, "map \"%s\" $%s {\n\t\"%s\" %s;\n\tdefault \"\";\n}\n", src, name, strings.Repeat("1", len(r.Conds)), label)
		}
		fmt.Fprintf(&all, "$%s", name)
	}
	fmt.Fprintf(&b, "map \"$%sx%s\" $%s {\n\t\"~^0.\" 1;\n\tdefault 0;\n}\n", v, all.String(), v)
	fmt.Fprintf(&b, "log_format %s '$remote_addr [$time_local] \"$request\" $status filter=$%sg';\n", v, v)
	return b.String()
}

// nginxFilterServer goes first in the main server block. The verdict is copied
// with set in the rewrite phase, so the log sees what the request was when it
// arrived (try_files changes $uri later).
func nginxFilterServer(s Site) string {
	f := s.filterActive("nginx")
	if f == nil {
		return ""
	}
	v := varPrefix(s.Domain) + "_wf"
	_, rules := s.filterRules(f)
	var hits strings.Builder
	for i := range rules {
		fmt.Fprintf(&hits, "$%s%d", v, i)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\tset $%sv $%s;\n\tset $%sg \"%s\";\n", v, v, v, hits.String())
	fmt.Fprintf(&b, "\taccess_log %s %s if=$%sv;\n", filterLogPath("nginx", s.Domain), v, v)
	if f.Mode == "block" {
		fmt.Fprintf(&b, "\tif ($%sv) {\n\t\treturn 403;\n\t}\n", v)
	}
	return b.String()
}

var apacheFilterVars = map[string]string{ftRaw: "%{THE_REQUEST}", ftPath: "%{REQUEST_URI}", ftQuery: "%{QUERY_STRING}", ftMethod: "%{REQUEST_METHOD}", ftCookie: "%{HTTP_COOKIE}"}

// apacheFilter goes first in the virtual host. Each rule is a RewriteRule with
// its conditions; [F] answers 403 at the translate-name step, before any
// <Location> access section is merged.
func apacheFilter(s Site) string {
	f := s.filterActive("apache")
	if f == nil {
		return ""
	}
	groups, rules := s.filterRules(f)
	var b strings.Builder
	fmt.Fprintf(&b, "\tCustomLog %s \"%%h %%t \\\"%%r\\\" %%>s filter=%%{JJ_FILTER}e\" env=JJ_FILTER\n\tRewriteEngine On\n", filterLogPath("apache", s.Domain))
	for i, r := range rules {
		fmt.Fprintf(&b, "\tRewriteCond %%{REQUEST_URI} !%s\n", acmePathPattern)
		for _, c := range r.Conds {
			neg, flag := "", " [NC]"
			if c.Not {
				neg = "!"
			}
			if c.Case {
				flag = ""
			}
			fmt.Fprintf(&b, "\tRewriteCond %s %s%s%s\n", apacheFilterVars[c.Target], neg, condPattern(s, c), flag)
		}
		label := groups[i] + ":" + r.ID
		if f.Mode == "block" {
			fmt.Fprintf(&b, "\tRewriteRule ^ - [F,NS,E=JJ_FILTER:%s]\n", label)
		} else {
			fmt.Fprintf(&b, "\tRewriteRule ^ - [NS,E=JJ_FILTER:%%{ENV:JJ_FILTER}%s;]\n", label)
		}
	}
	return b.String()
}

var caddyFilterVars = map[string]string{ftRaw: "{http.request.orig_uri}", ftQuery: "{http.request.uri.query}", ftMethod: "{http.request.method}", ftCookie: "{http.request.header.Cookie}"}

// caddyFilter writes one named matcher and respond per rule. Only block mode
// exists on Caddy.
func caddyFilter(s Site) string {
	f := s.filterActive("caddy")
	if f == nil {
		return ""
	}
	_, rules := s.filterRules(f)
	var b strings.Builder
	for i, r := range rules {
		fmt.Fprintf(&b, "\t@jj_filter_%d {\n\t\tnot path /.well-known/acme-challenge/*\n", i)
		for _, c := range r.Conds {
			neg, ci := "", "(?i)"
			if c.Not {
				neg = "not "
			}
			if c.Case {
				ci = ""
			}
			if c.Target == ftPath {
				fmt.Fprintf(&b, "\t\t%spath_regexp %s%s\n", neg, ci, condPattern(s, c))
			} else {
				fmt.Fprintf(&b, "\t\t%svars_regexp %s %s%s\n", neg, caddyFilterVars[c.Target], ci, condPattern(s, c))
			}
		}
		fmt.Fprintf(&b, "\t}\n\trespond @jj_filter_%d 403\n", i)
	}
	return b.String()
}

// ---------------------------------------------------------------- actions

// filterModes are the modes a server offers.
func filterModes(server string) []string {
	if server == "caddy" {
		return []string{"off", "block"}
	}
	return []string{"off", "log", "block"}
}

func filterView(server string, s Site) map[string]any {
	mode, groups := "off", []string{}
	if s.Filter != nil {
		mode, groups = s.Filter.Mode, append(groups, s.Filter.Groups...)
	}
	type ruleInfo struct {
		ID      string `json:"id"`
		What    string `json:"what"`
		PHPOnly bool   `json:"php_only,omitempty"`
	}
	type groupInfo struct {
		ID        string     `json:"id"`
		Title     string     `json:"title"`
		Help      string     `json:"help"`
		Heuristic bool       `json:"heuristic"`
		Default   bool       `json:"default"`
		Available bool       `json:"available"`
		Rules     []ruleInfo `json:"rules"`
	}
	defaults := filterDefaults(s)
	var list []groupInfo
	for _, g := range filterGroups {
		gi := groupInfo{ID: g.ID, Title: g.Title, Help: g.Help, Heuristic: g.Heuristic, Default: contains(defaults, g.ID), Available: g.availableFor(s.Kind)}
		for _, r := range g.Rules {
			gi.Rules = append(gi.Rules, ruleInfo{ID: r.ID, What: r.What, PHPOnly: r.PHPOnly})
		}
		list = append(list, gi)
	}
	var notes []string
	switch server {
	case "caddy":
		notes = append(notes, "Caddy has no log-only mode here: the filter is off or blocks.",
			"Caddy checks a site's password before the filter: a filtered request without the password is answered 401, with it 403.")
		if mode == "log" {
			notes = append(notes, "This site's filter is in log mode, which Caddy cannot do, so it is not applied.")
		}
	case "nginx", "apache":
		notes = append(notes, "Matches are written to "+filterLogPath(server, s.Domain)+" in both modes.")
	}
	if s.Isolated {
		notes = append(notes, "The site is offline; the filter applies again when it is back.")
	}
	logFile := filterLogPath(server, s.Domain)
	return map[string]any{
		"domain": s.Domain, "kind": s.Kind, "webserver": server, "isolated": s.Isolated,
		"mode": mode, "groups": groups, "active": s.filterActive(server) != nil,
		"modes": filterModes(server), "log_available": server == "nginx" || server == "apache", "log_file": logFile,
		"default_groups": defaults, "available_groups": list, "status": 403, "notes": nonNil(notes),
	}
}

// SiteFilterGet shows a site's request filter and the groups it can use.
var SiteFilterGet = &Def{
	Name: "site.filter.get", MinRole: RoleViewer, Timeout: 15 * time.Second, Target: domainTarget,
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
		return filterView(server, s), nil
	},
}

type filterParams struct {
	Domain string `json:"domain"`
	// Mode is off, log or block.
	Mode string `json:"mode"`
	// Groups absent (null) takes the conservative default set for the site.
	Groups *[]string `json:"groups"`
}

// SiteFilterSet sets a site's request filter. The web server checks the
// result; a change it rejects is undone.
var SiteFilterSet = &Def{
	Name: "site.filter", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p filterParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if p.Mode != "off" && p.Mode != "log" && p.Mode != "block" {
			return nil, invalid("the filter mode must be off, log or block")
		}
		if p.Groups != nil && len(*p.Groups) > len(filterGroups) {
			return nil, invalid("too many filter groups")
		}
		server := ""
		s, err := changeSite(ctx, env, p.Domain, false, func(s *Site) error {
			if p.Mode == "off" {
				s.Filter = nil
				return nil
			}
			var ids []string
			if p.Groups == nil {
				ids = filterDefaults(*s)
			} else {
				// Kept in the table's order, whatever order they came in.
				for _, g := range filterGroups {
					if contains(*p.Groups, g.ID) {
						ids = append(ids, g.ID)
					}
				}
				for _, id := range *p.Groups {
					if filterGroupByID(id) == nil {
						return invalid("unknown filter group")
					}
				}
				if len(ids) != len(*p.Groups) {
					return invalid("a filter group is listed twice")
				}
			}
			s.Filter = &SiteFilter{Mode: p.Mode, Groups: ids}
			return nil
		}, func(s Site, ws webServer) error {
			server = ws.ID()
			if s.Filter != nil && s.Filter.Mode == "log" && ws.ID() == "caddy" {
				return invalid("log-only mode is not available on Caddy; choose block or off")
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		out := filterView(server, s)
		out["result"] = "updated"
		return out, nil
	},
}

func init() {
	RegisterDefs(SiteFilterGet, SiteFilterSet)
	permissionDocs["site.filter.get"] = permissionInfo{EffectRead, "Shows a site's request filter: its mode, the rule groups that are on, and the fixed list of groups and rules it can use."}
	permissionDocs["site.filter"] = permissionInfo{EffectChange, "Sets a site's request filter: off, log only (Nginx and Apache) or block, with rule groups chosen from a fixed list (path traversal, SQL injection, cross-site scripting, scanner paths, WordPress, request methods, oversized requests). The web server checks the result; a rejected change is undone."}
}
