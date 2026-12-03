package actions

import (
	"fmt"
	"strings"
)

// Web server rules for PHP apps that need more than "everything goes to
// index.php" (the Nextcloud preset). Every rule is a constant here: a site
// only chooses the preset by id, never a path, a pattern or a header. The
// patterns use the common subset of PCRE (Nginx, Apache) and RE2 (Caddy): no
// look-around, no back-references (checked by a test).

// phpAppRules is one app preset.
type phpAppRules struct {
	// Scripts are the PHP files that may run, as a pattern of URL paths
	// without the leading slash and the ".php" (alternatives joined by |).
	// Every other .php file is answered with 404 and never reaches PHP.
	Scripts string
	// Deny is answered with 404 before anything else (case-insensitive).
	Deny string
	// Redirects are exact paths sent elsewhere on the same site with a 301.
	Redirects [][2]string
	// WellKnown sends the rest of /.well-known/ (except certificate
	// challenges and the redirects) to index.php.
	WellKnown bool
	// BodyMB is the request size limit when the site has none of its own.
	BodyMB int
	// Headers are response headers the app's own checks expect from the web
	// server (constants; the Access tab adds the configurable ones).
	Headers [][2]string
}

var phpAppPresets = map[string]phpAppRules{
	// From Nextcloud's own Nginx and .htaccess rules (admin manual,
	// "Nginx configuration"), reduced to what Josjis serves: no pretty URLs
	// (links keep /index.php/...), so no rewrite of unknown paths is needed.
	"nextcloud": {
		Scripts: `index|remote|public|cron|status|core/ajax/update|ocs/v[12]|ocs-provider/index|updater/index`,
		Deny:    `^/(build|tests|config|lib|3rdparty|templates|data)(/|$)|^/(autotest|occ|issue|indie|db_|console)`,
		Redirects: [][2]string{
			{"/.well-known/carddav", "/remote.php/dav/"},
			{"/.well-known/caldav", "/remote.php/dav/"},
		},
		WellKnown: true,
		BodyMB:    512,
		// Nextcloud's "Security & setup warnings" asks for these two; the
		// Access tab has no switch for them (checked on a real server, 2026-12-03).
		Headers: [][2]string{{"X-Robots-Tag", "noindex, nofollow"}, {"X-Permitted-Cross-Domain-Policies", "none"}},
	},
}

func (s Site) appRules() (phpAppRules, bool) {
	if s.Kind != "php" {
		return phpAppRules{}, false
	}
	r, ok := phpAppPresets[s.Preset]
	return r, ok
}

func (r phpAppRules) scriptRe() string {
	return `^/(` + r.Scripts + `)\.php(/|$)`
}

// nginxAppBody is the PHP part of the server block for an app preset.
func nginxAppBody(s Site, r phpAppRules) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\troot %s;\n\tindex index.php index.html;\n", phpDocRoot(s))
	body := r.BodyMB
	if s.PHPUpload > 0 {
		body = s.PHPUpload + 1
	}
	fmt.Fprintf(&b, "\tclient_max_body_size %dm;\n", body)
	for _, h := range r.Headers {
		fmt.Fprintf(&b, "\tadd_header %s \"%s\" always;\n", h[0], h[1])
	}
	for _, d := range r.Redirects {
		fmt.Fprintf(&b, "\tlocation = %s {\n\t\treturn 301 %s;\n\t}\n", d[0], d[1])
	}
	if r.WellKnown {
		b.WriteString("\tlocation ^~ /.well-known/ {\n\t\treturn 301 /index.php$request_uri;\n\t}\n")
	}
	// Regular expression locations are tried in this order; the first match wins.
	fmt.Fprintf(&b, "\tlocation ~* %s {\n\t\treturn 404;\n\t}\n", r.Deny)
	for _, d := range phpNoExecDirs {
		fmt.Fprintf(&b, "\tlocation ~* ^/%s/.*\\.(php|phtml|phar)$ {\n\t\tdeny all;\n\t}\n", d)
	}
	fmt.Fprintf(&b, "\tlocation ~ %s {\n\t\tfastcgi_split_path_info ^(.+?\\.php)(/.*)$;\n\t\tset $jj_path_info $fastcgi_path_info;\n\t\ttry_files $fastcgi_script_name =404;\n\t\tinclude fastcgi_params;\n\t\tfastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\n\t\tfastcgi_param PATH_INFO $jj_path_info;\n\t\tfastcgi_param modHeadersAvailable true;\n\t\tfastcgi_request_buffering off;\n\t\tfastcgi_max_temp_file_size 0;\n\t\tfastcgi_pass unix:%s;\n%s\t}\n", r.scriptRe(), phpSocket(s), nginxPHPTimeout(s))
	b.WriteString("\tlocation ~* \\.(php|phtml|phar)(/|$) {\n\t\treturn 404;\n\t}\n")
	// JavaScript modules and WebAssembly need their own types, which older
	// mime.types files lack.
	b.WriteString("\tlocation ~* \\.(mjs|wasm)$ {\n\t\ttypes {\n\t\t\ttext/javascript mjs;\n\t\t\tapplication/wasm wasm;\n\t\t}\n\t\ttry_files $uri /index.php$request_uri;\n\t}\n")
	// $uri/ lets a folder's index.php answer (/ocs-provider/, /updater/), as in
	// Nextcloud's own Nginx rules; without it Nextcloud's setup check reports
	// that /ocs-provider/ does not resolve (real server, 2026-12-03).
	b.WriteString("\tlocation / {\n\t\ttry_files $uri $uri/ /index.php$request_uri;\n\t}\n")
	return b.String()
}

// apacheAppBody is the PHP part of the virtual host for an app preset. The
// refusals and redirects are mod_rewrite rules, which answer before any
// <Location> is merged, so no later section (a password, say) can undo them.
func apacheAppBody(s Site, r phpAppRules) string {
	var b strings.Builder
	dir := phpDocRoot(s)
	fmt.Fprintf(&b, "\tDocumentRoot %s\n\tDirectoryIndex index.php index.html\n", dir)
	fmt.Fprintf(&b, "\t<Directory %s>\n\t\tOptions -Indexes +SymLinksIfOwnerMatch\n\t\tAllowOverride None\n\t\tRequire all granted\n\t\tFallbackResource /index.php\n\t</Directory>\n", dir)
	body := r.BodyMB
	if s.PHPUpload > 0 {
		body = s.PHPUpload + 1
	}
	fmt.Fprintf(&b, "\tLimitRequestBody %d\n", int64(body)*1024*1024)
	b.WriteString("\tAddType text/javascript .mjs\n\tAddType application/wasm .wasm\n")
	for _, h := range r.Headers {
		fmt.Fprintf(&b, "\tHeader always set %s \"%s\"\n", h[0], h[1])
	}
	b.WriteString("\tRewriteEngine On\n")
	for _, d := range r.Redirects {
		fmt.Fprintf(&b, "\tRewriteRule ^%s$ %s [R=301,L]\n", strings.ReplaceAll(d[0], ".", "\\."), d[1])
	}
	if r.WellKnown {
		fmt.Fprintf(&b, "\tRewriteCond %%{REQUEST_URI} !%s\n\tRewriteRule ^/\\.well-known/ /index.php%%{REQUEST_URI} [R=301,L]\n", acmePathPattern)
	}
	fmt.Fprintf(&b, "\tRewriteRule %s - [NC,R=404,L]\n", r.Deny)
	for _, d := range phpNoExecDirs {
		fmt.Fprintf(&b, "\t<LocationMatch \"^/%s/.*\\.(php|phtml|phar)$\">\n\t\tRequire all denied\n\t</LocationMatch>\n", d)
	}
	// No .php file runs except the app's entry points (Location sections are
	// merged after Files sections, so these win for those URLs only).
	b.WriteString("\t<FilesMatch \"\\.(php|phtml|phar)$\">\n\t\tRequire all denied\n\t</FilesMatch>\n")
	fmt.Fprintf(&b, "\t<LocationMatch \"%s\">\n\t\tRequire all granted\n\t\tAcceptPathInfo On\n\t\tSetHandler \"proxy:unix:%s|fcgi://localhost\"\n\t</LocationMatch>\n", r.scriptRe(), phpSocket(s))
	return b.String()
}

// caddyAppBody comes after the no-exec and dotfile rules.
func caddyAppBody(s Site, r phpAppRules) string {
	var b strings.Builder
	for _, d := range r.Redirects {
		fmt.Fprintf(&b, "\tredir %s %s 301\n", d[0], d[1])
	}
	if r.WellKnown {
		b.WriteString("\t@jjwellknown {\n\t\tpath /.well-known/*\n\t\tnot path /.well-known/acme-challenge/*\n\t}\n\tredir @jjwellknown /index.php{uri} 301\n")
	}
	for _, h := range r.Headers {
		fmt.Fprintf(&b, "\theader %s \"%s\"\n", h[0], h[1])
	}
	fmt.Fprintf(&b, "\t@jjdeny path_regexp (?i)%s\n\trespond @jjdeny 404\n", r.Deny)
	fmt.Fprintf(&b, "\t@phpother {\n\t\tpath_regexp (?i)\\.(php|phtml|phar)(/|$)\n\t\tnot path_regexp %s\n\t}\n\trespond @phpother 404\n", r.scriptRe())
	body := r.BodyMB
	if s.PHPUpload > 0 {
		body = s.PHPUpload + 1
	}
	fmt.Fprintf(&b, "\trequest_body {\n\t\tmax_size %dMB\n\t}\n", body)
	fmt.Fprintf(&b, "\troot * %s\n\tphp_fastcgi unix/%s\n\tfile_server\n", phpDocRoot(s), phpSocket(s))
	return b.String()
}
