# Request filter ("WAF-lite"): design as built

The roadmap asks for "a WAF preset (a small set of rules in front of PHP)". What is built is a **request filter**: a small, closed set of rule groups that Josjis writes itself into the configuration of Nginx, Apache or Caddy. It is not a web application firewall in the ModSecurity sense, and the panel does not call it one. User-facing documentation is in [access.md](access.md#request-filter); the code is `internal/actions/filter.go`.

## Why not ModSecurity (still true)

| Option | Where it comes from | Why not |
|---|---|---|
| ModSecurity with the OWASP Core Rule Set | Debian/Ubuntu packages: `libapache2-mod-security2` (Apache) and `modsecurity-crs`; for Nginx `libnginx-mod-http-modsecurity` (not in every supported release) | Apache and Nginx only (no Caddy module in the distributions). The CRS at paranoia level 1 still blocks real WordPress admin requests (the block editor, some plugins' AJAX), so it needs per-site exclusions, which are exactly the free-text configuration Josjis refuses. Memory: about 30–60 MB per Nginx worker with the CRS loaded, too much for the 512 MB target. |
| Coraza (Caddy) | A Caddy plugin; not in the distribution's `caddy` package | A third-party Caddy binary, against the rule that components come from the distribution. |
| CrowdSec AppSec | Needs CrowdSec 1.5.4+ from CrowdSec's own repository; the distributions ship 1.4.x | Third-party repository; no AppSec bouncers in the distributions. |

A design (kept for reference; decided not to build on 2026-12-03) for offering ModSecurity with the CRS as an opt-in next to this filter, with what the distributions ship at the end of 2026 (and two corrections to the table above: the Nginx connector is in Debian 12 and 13 `main`, and the per-worker memory figure has no source), is in [modsecurity-design.md](modsecurity-design.md). Not built.

The earlier version of this note rejected a homemade list as "a false promise". The built filter answers that objection by being small, honest about what it is, and tested: every group is a fixed, documented list of patterns; the groups that guess (SQL injection, cross-site scripting) are labelled heuristic, are never on by default, and the panel says they can refuse real visitors; and every pattern is run against an attack corpus and a corpus of legitimate WordPress, REST and search traffic with zero false positives required.

## Shape

- `Site.Filter` (`{"mode":"block"|"log","groups":[...]}`, nil is off) is a sibling of `Site.Access`, not a field inside it. `site.access` replaces the whole access policy on every call; a field inside it would be wiped by an access change made by a client that does not know the filter. `site.access` and `site.access.get` are unchanged.
- Actions: `site.filter.get` (viewer) and `site.filter` (admin, sensitive: fresh second factor). Routes `GET`/`PUT /api/v1/sites/{domain}/filter`. The client sends a mode and group ids; ids are checked against the table, kept in the table's order, and refused if unknown, repeated, or not available for the site's kind. No pattern, rule id or other text is ever accepted.
- Groups absent from the request mean the conservative default set: `traversal`, `scanners-paths`, `methods`, `bad-bodies`, as far as the site's kind can use them. `methods` is left out of the default for the Laravel and front-controller presets and is not offered for proxy, app and balance sites (their APIs need PUT/PATCH/DELETE). `sqli`, `xss` and `wordpress` are opt-in.
- Answer: 403. The certificate challenge path `/.well-known/acme-challenge/` is exempt from every rule on every server. An offline (isolated) site gets nothing.

## The groups

Each group is a list of rules; a rule is one or two conditions (both must hold). A condition looks at one of: the raw request target (`raw`, not decoded), the decoded and normalized path (`path`), the raw query string (`query`), the method, or the Cookie header.

| Group | Default | Rules |
|---|---|---|
| `traversal` | yes | `..` followed by `/` or `\`, plain or %-encoded once or twice; overlong UTF-8 dots and slashes; `%00` |
| `sqli` (heuristic) | no | UNION [ALL] SELECT followed by null, a number, `*`, `@@`, `0x` or a function call; `information_schema`; `sleep(n)`/`benchmark(n,`/`pg_sleep(n)`; a quote, OR/AND, a value and a comparison; a quote, `;` and a statement; `extractvalue(`/`updatexml(`/`load_file(`; INTO OUTFILE/DUMPFILE |
| `xss` (heuristic) | no | `<script`, `<iframe`, `<object`, `<embed`, `<svg`, `<math`, `<base` (plain, %-encoded, double-encoded); `javascript:`/`vbscript:`/`livescript:`/`data:text/html`; an event handler (`onerror=` ...) after a space, slash or quote; `document.cookie` |
| `scanners-paths` | yes | `/.env`, `/.git`, `/.svn` and other secret dotfiles anywhere; copies of `wp-config.php`; `/phpmyadmin`, `/pma`, `/adminer` and other database tools at the top; `/vendor/phpunit/` and `eval-stdin.php`; PHP sites: `/wp-content/debug.log`, backups and archives at the top (`.sql .bak .old .orig .save .swp .swo .zip .rar .7z .tar .tgz .tar.gz .sql.gz`, names ending in `~`), project files at the top (`composer.json/.lock`, `package.json`, `yarn.lock`, `docker-compose.yml`, `Dockerfile`, `web.config`, `phpinfo.php`, `info.php`) |
| `wordpress` | no | `/?author=N` on the home page only (the admin's `?author=` filter is untouched); `/wp-json/wp/v2/users` and `?rest_route=/wp/v2/users` without a `wordpress_logged_in_` cookie (a speed bump: anyone can send a cookie with that name, and WordPress then answers as usual); `wp-admin/includes/`, top-level `wp-includes/*.php`, `wp-includes/js/tinymce/langs/*.php`, `wp-includes/theme-compat/` (WordPress's own hardening list; `wp-tinymce.php` keeps working); plugin/theme `readme`/`changelog`/`license` files, `/readme.html`, `/license.txt`; `/xmlrpc.php` (Jetpack and the mobile apps need it) |
| `methods` | yes (PHP and static) | anything but `GET`, `HEAD`, `POST`, `OPTIONS` (exact, upper case). WordPress sends PUT/DELETE as POST with `X-HTTP-Method-Override`, so the block editor keeps working |
| `bad-bodies` | yes | a request target over 4096 bytes (on Apache the request line, about 15 bytes more); more than 256 query parameters |

Path rules marked "at the top" are anchored at the start of the path; on a PHP site they also match under `/index.php/` (PATH_INFO), like the access rules.

## Patterns

Defined once in Go. They are written in the common subset of PCRE (Nginx, Apache) and RE2 (Caddy): no look-around, no back-references, and no quantifier inside a quantifier unless the rule explains why it cannot backtrack (the only one is `^(?:[^&]*&){256}`, where every round ends at an `&` the inner class excludes). Matching is case-insensitive except for methods. Query patterns see the query as sent, so a space can be `+`, `%20`, a tab, a newline or an SQL comment.

The tests (`internal/actions/filter_test.go`):

- compile every pattern with RE2, check that no character a configuration parser would read differently can appear (no space, `"`, `;`, `#`, backslash escapes Nginx rewrites, leading `! < > = -` that Apache reads as operators);
- refuse nested quantifiers structurally (via `regexp/syntax`);
- run every pattern through PCRE (GNU `grep -P`) and RE2 over the whole corpus and require the same answer, and over long hostile inputs (60 KB of repeated separators, quotes, dots ...) with a time limit;
- require every attack in the corpus to be refused, every rule to be exercised by an attack, and none of about 100 legitimate requests (WordPress admin and admin-ajax, the REST API with and without login, login redirects, cron, searches containing "select", "union", "sleep (8 hours)", apostrophes, image URLs with `~`, `sitemap.xml.gz`, 200 query parameters ...) to be refused, on every kind of site and preset;
- render every group for every server and check the exact directives, the ordering against the cache, password, address rules, presets, canonical redirect, aliases and TLS server blocks, log mode, the offline site, and rollback when the web server rejects the result;
- start a real Apache (when `/usr/sbin/apache2` is installed; skipped otherwise) with the rendered virtual hosts for the WordPress, Laravel (with a password), front-controller and static presets, each next to a twin without the filter, and send the whole corpus with curl: attacks get 403 (or the same 400/404 Apache itself gives the twin for a path above the root or an encoded slash), legitimate requests get the same answer as the twin, the challenge path answers 200, and the filter log has the right lines. `nginx -t` and `caddy adapt` run on rendered files when those binaries are present.

## Rendering

- **Nginx.** At http level: one `map` per condition (`$request_uri`, `$uri`, `$args`, `$request_method`, `$http_cookie`), one per two-condition rule, a map for the challenge path, the verdict map and a `log_format`. In the main server block, first: `set` copies the verdict and the list of matched rules (so the log sees the request as it arrived, before `try_files` changes `$uri`), `access_log <site>.filter.log ... if=$verdict`, and in block mode `if ($verdict) { return 403; }`. This runs in the server rewrite phase, before location selection, before the address rules, rate limit and password (preaccess and access phases) and before the page cache (content phase): a refused request is never served from or stored in the cache. Log mode is offered on Nginx: the same, without the `if`.
- **Apache.** At the top of the virtual host: per rule, `RewriteCond %{REQUEST_URI} !^/\.well-known/acme-challenge/`, its conditions (`%{THE_REQUEST}`, `%{REQUEST_URI}`, `%{QUERY_STRING}`, `%{REQUEST_METHOD}`, `%{HTTP_COOKIE}`) and `RewriteRule ^ - [F,NS,E=JJ_FILTER:<group>:<rule>]`. mod_rewrite answers at the translate-name step, before any `<Location>`/`<Files>` access check is merged, so the presets' `<Location "/index.php"> Require all granted` cannot undo it (checked on a real Apache). `NS` keeps the rules out of sub-requests: `FallbackResource /index.php` looks up `/index.php` with the original query string, and without `NS` the admin's `/wp-admin/edit.php?author=1` fallback would hit the author rule. A `CustomLog ... env=JJ_FILTER` writes matches to the site's filter log. Log mode: `[NS,E=JJ_FILTER:%{ENV:JJ_FILTER}<group>:<rule>;]`, which lists every matched rule.
- **Caddy.** Per rule a named matcher (`not path /.well-known/acme-challenge/*`, `path_regexp` or `vars_regexp` on `{http.request.orig_uri}`, `{http.request.uri.query}`, `{http.request.method}`, `{http.request.header.Cookie}`) and `respond @m 403`. Caddy orders directives itself: `respond` runs after `basicauth`, so on a site with a password a filtered request without the password is answered 401, with it 403; Caddy has no page cache, so nothing is cached either way. Caddy has no log-only mode here (it cannot log a match without changing the request); the panel offers off and block, the API refuses `log`, and a site left in log mode by an earlier web server gets nothing on Caddy (said in the API's `notes`). **Not verified on a real Caddy**: no Caddy binary was available when this was built; `caddy adapt` runs in the tests where Caddy is installed.

Logs: `/var/log/nginx/josjis-<domain>.filter.log` and `/var/log/apache2/josjis-<domain>.filter.log`, rotated by the distributions' own logrotate rules for those folders.

## Limits

- A rule list catches the obvious and the automated. It does not understand the application; encodings it does not list, or an injection in a POST body or a header, pass. It is a filter in front of the code, not a substitute for updating it.
- POST bodies are not inspected on any server.
- Matching runs on the address the web server sees (`bad-bodies` counts `&`, so `a&&b` is three parameters).
- No per-rule exceptions: a group is on or off.
