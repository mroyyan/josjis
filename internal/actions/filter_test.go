package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------- a model of the rendered rules

// fReq is one request as a web server sees it.
type fReq struct {
	method, target, cookie string
}

func (r fReq) String() string { return r.method + " " + r.target }

// filterTargetValue is what a condition looks at, the way Nginx sees it:
// the raw target, the decoded and normalized path, the raw query.
func filterTargetValue(r fReq, target string) string {
	p, q, _ := strings.Cut(r.target, "?")
	switch target {
	case ftRaw:
		return r.target
	case ftQuery:
		return q
	case ftMethod:
		return r.method
	case ftCookie:
		return r.cookie
	}
	dec, err := url.PathUnescape(p)
	if err != nil {
		dec = p
	}
	for strings.Contains(dec, "//") {
		dec = strings.ReplaceAll(dec, "//", "/")
	}
	clean := path.Clean(dec)
	if strings.HasSuffix(dec, "/") && clean != "/" {
		clean += "/"
	}
	return clean
}

var filterReCache = map[string]*regexp.Regexp{}

func filterRe(t testing.TB, pattern string, caseSensitive bool) *regexp.Regexp {
	key := fmt.Sprint(caseSensitive, pattern)
	if re, ok := filterReCache[key]; ok {
		return re
	}
	p := "(?i)" + pattern
	if caseSensitive {
		p = pattern
	}
	re, err := regexp.Compile(p)
	if err != nil {
		t.Fatalf("pattern %q does not compile: %v", pattern, err)
	}
	filterReCache[key] = re
	return re
}

// filterHits evaluates the rules of a site's filter against a request and
// returns the labels of the rules that match.
func filterHits(t testing.TB, s Site, r fReq) []string {
	f := s.filterActive("nginx")
	if f == nil {
		return nil
	}
	if regexp.MustCompile(acmePathPattern).MatchString(filterTargetValue(r, ftPath)) {
		return nil
	}
	groups, rules := s.filterRules(f)
	var hits []string
	for i, rule := range rules {
		all := true
		for _, c := range rule.Conds {
			m := filterRe(t, condPattern(s, c), c.Case).MatchString(filterTargetValue(r, c.Target))
			if m == c.Not {
				all = false
			}
		}
		if all {
			hits = append(hits, groups[i]+":"+rule.ID)
		}
	}
	return hits
}

func allFilterGroups() []string {
	var out []string
	for _, g := range filterGroups {
		out = append(out, g.ID)
	}
	return out
}

func filterSite(kind string, mode string, groups ...string) Site {
	return Site{Domain: "example.com", Kind: kind, Filter: &SiteFilter{Mode: mode, Groups: groups}}
}

// ---------------------------------------------------------------- corpora

const wpCookie = "wordpress_test_cookie=WP%20Cookie%20check; wordpress_logged_in_0123456789abcdef=admin%7C1717000000%7Cabc%7Cdef"

// filterAttacks are requests each group must refuse (on a PHP site).
var filterAttacks = map[string][]fReq{
	"traversal": {
		{"GET", "/../../etc/passwd", ""},
		{"GET", "/index.php?file=../../../etc/passwd", ""},
		{"GET", "/x?f=..%2f..%2fetc%2fpasswd", ""},
		{"GET", "/%2e%2e/%2e%2e/etc/passwd", ""},
		{"GET", "/x?p=%252e%252e%252fetc", ""},
		{"GET", `/x?p=..\windows\win.ini`, ""},
		{"GET", "/x?p=..%5Cwindows", ""},
		{"GET", "/x?f=%c0%ae%c0%ae/etc", ""},
		{"GET", "/index.php?file=shell.php%00.jpg", ""},
		{"GET", "/cgi-bin/.%2e/.%2e/bin/sh", ""},
		{"GET", "/static/%2E%2E%2Fconfig", ""},
	},
	"sqli": {
		{"GET", "/?id=1+UNION+SELECT+1,2,3", ""},
		{"GET", "/?id=1%20union%20all%20select%20null,null", ""},
		{"GET", "/?id=1/**/UNION/**/SELECT/**/concat(user,0x3a,password)", ""},
		{"GET", "/?id=-1+union+select+table_name+from+information_schema.tables", ""},
		{"GET", "/?q=1'+or+'1'='1", ""},
		{"GET", "/?user=admin'%20OR%201%3D1--", ""},
		{"GET", "/?id=1+and+sleep(5)", ""},
		{"GET", "/?id=1'%20AND%20SLEEP(5)--", ""},
		{"GET", "/?id=1+AND+benchmark(5000000,md5(1))", ""},
		{"GET", "/?id=1;select+*+from+information_schema.tables", ""},
		{"GET", "/?id=1';DROP+TABLE+users--", ""},
		{"GET", "/?id=1+and+extractvalue(1,concat(0x7e,version()))", ""},
		{"GET", "/?id=1+into+outfile+'/tmp/x'", ""},
		{"GET", "/?id=1%27%20or%20%27a%27%3D%27a", ""},
		{"GET", "/?id=1%0aunion%0aselect%0a@@version", ""},
	},
	"xss": {
		{"GET", "/?q=<script>alert(1)</script>", ""},
		{"GET", "/?q=%3Cscript%3Ealert(1)%3C/script%3E", ""},
		{"GET", "/?q=%253Cscript%253Ealert(1)", ""},
		{"GET", "/?next=javascript:alert(1)", ""},
		{"GET", "/?u=JaVaScRiPt%3Aalert(1)", ""},
		{"GET", "/?q=%22%3E%3Cimg%20src%3Dx%20onerror%3Dalert(1)%3E", ""},
		{"GET", "/?q=%22%3E%3Csvg/onload=alert(1)%3E", ""},
		{"GET", "/?q=x'+onmouseover='alert(1)", ""},
		{"GET", "/?c=document.cookie", ""},
		{"GET", "/?q=%3Ciframe%20src%3D//evil", ""},
		{"GET", "/?q=data:text/html;base64,PHNjcmlwdD4=", ""},
	},
	"scanners-paths": {
		{"GET", "/.env", ""},
		{"GET", "/.env.bak", ""},
		{"GET", "/.git/config", ""},
		{"GET", "/sub/.git/HEAD", ""},
		{"GET", "/.DS_Store", ""},
		{"GET", "/%2eenv", ""},
		{"GET", "/index.php/.env", ""},
		{"GET", "/wp-config.php.bak", ""},
		{"GET", "/wp-config.php~", ""},
		{"GET", "/wp-config.old", ""},
		{"GET", "/phpmyadmin/", ""},
		{"GET", "/phpMyAdmin/index.php", ""},
		{"GET", "/pma/", ""},
		{"GET", "/adminer.php", ""},
		{"GET", "/index.php/phpmyadmin/", ""},
		{"GET", "/vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php", ""},
		{"POST", "/lib/phpunit/Util/PHP/eval-stdin.php", ""},
		{"GET", "/wp-content/debug.log", ""},
		{"GET", "/backup.sql", ""},
		{"GET", "/site.tar.gz", ""},
		{"GET", "/www.zip", ""},
		{"GET", "/db.sql.gz", ""},
		{"GET", "/index.php~", ""},
		{"GET", "/index.php.swp", ""},
		{"GET", "/composer.json", ""},
		{"GET", "/phpinfo.php", ""},
	},
	"wordpress": {
		{"GET", "/?author=1", ""},
		{"GET", "/index.php?author=2", ""},
		{"GET", "/?p=1&author=3", ""},
		{"GET", "/wp-json/wp/v2/users", ""},
		{"GET", "/wp-json/wp/v2/users/1", ""},
		{"GET", "/index.php/wp-json/wp/v2/users", ""},
		{"GET", "/?rest_route=/wp/v2/users", ""},
		{"GET", "/?rest_route=%2Fwp%2Fv2%2Fusers%2F1", ""},
		{"GET", "/wp-includes/version.php", ""},
		{"GET", "/wp-admin/includes/file.php", ""},
		{"GET", "/wp-includes/theme-compat/header.php", ""},
		{"GET", "/wp-includes/js/tinymce/langs/wp-langs-en.php", ""},
		{"GET", "/wp-content/plugins/akismet/readme.txt", ""},
		{"GET", "/wp-content/themes/twentytwenty/readme.txt", ""},
		{"GET", "/readme.html", ""},
		{"GET", "/license.txt", ""},
		{"POST", "/xmlrpc.php", ""},
	},
	"methods": {
		{"PUT", "/", ""},
		{"DELETE", "/wp-json/wp/v2/posts/1", ""},
		{"TRACE", "/", ""},
		{"PATCH", "/", ""},
		{"PROPFIND", "/", ""},
		{"CONNECT", "/", ""},
		{"get", "/", ""},
	},
	"bad-bodies": {
		{"GET", "/?" + strings.Repeat("a", 4100), ""},
		{"GET", "/" + strings.Repeat("b", 4200), ""},
		{"GET", "/?" + strings.Repeat("a=1&", 260), ""},
	},
}

// filterLegit must pass with every group on, on a PHP (WordPress) site.
var filterLegit = []fReq{
	{"GET", "/", ""},
	{"HEAD", "/", ""},
	{"OPTIONS", "/wp-json/", ""},
	{"GET", "/wp-admin/", wpCookie},
	{"GET", "/wp-admin/admin-ajax.php?action=heartbeat", wpCookie},
	{"POST", "/wp-admin/admin-ajax.php", wpCookie},
	{"POST", "/wp-admin/admin-ajax.php?action=query-attachments&query%5Borderby%5D=date", wpCookie},
	{"GET", "/wp-admin/edit.php?author=1", wpCookie},
	{"GET", "/wp-admin/edit.php?post_type=page&author=3&paged=2", wpCookie},
	{"GET", "/wp-admin/post.php?post=12&action=edit", wpCookie},
	{"GET", "/wp-admin/edit.php?s=&post_status=all&post_type=post&_wpnonce=8a7b6c5d4e&_wp_http_referer=%2Fwp-admin%2Fedit.php&action=trash&m=0&cat=0&paged=1&post%5B%5D=12&post%5B%5D=13&action2=-1", wpCookie},
	{"GET", "/wp-admin/load-scripts.php?c=0&load%5Bchunk_0%5D=jquery-core,jquery-migrate,utils&ver=6.4.3", wpCookie},
	{"GET", "/wp-admin/options-general.php?settings-updated=true", wpCookie},
	{"POST", "/wp-admin/async-upload.php", wpCookie},
	{"GET", "/wp-json/wp/v2/posts?per_page=10&_embed", ""},
	{"GET", "/wp-json/wp/v2/users/me?context=edit&_locale=user", wpCookie},
	{"GET", "/wp-json/wp/v2/users?who=authors&per_page=100&_fields=id,name&_locale=user", wpCookie},
	{"POST", "/wp-json/wp/v2/posts/12?_locale=user", wpCookie},
	{"GET", "/wp-json/wp/v2/types?context=view", ""},
	{"GET", "/?rest_route=/wp/v2/posts", ""},
	{"GET", "/?rest_route=%2Fwp%2Fv2%2Fusers%2Fme", wpCookie},
	{"GET", "/wp-login.php?redirect_to=https%3A%2F%2Fexample.com%2Fwp-admin%2F&reauth=1", ""},
	{"GET", "/wp-login.php?action=logout&_wpnonce=abc123", wpCookie},
	{"POST", "/wp-login.php", "wordpress_test_cookie=WP%20Cookie%20check"},
	{"GET", "/wp-login.php?action=rp&key=AbC123xyz&login=alice", ""},
	{"GET", "/wp-cron.php?doing_wp_cron=1717171717.1234567890", ""},
	{"GET", "/wp-includes/js/jquery/jquery.min.js?ver=3.7.1", ""},
	{"GET", "/wp-includes/css/dashicons.min.css?ver=6.4.3", ""},
	{"GET", "/wp-includes/js/tinymce/wp-tinymce.php?ver=4960-20190918", wpCookie},
	{"GET", "/wp-content/plugins/akismet/_inc/akismet.js", ""},
	{"GET", "/wp-content/themes/twentytwentyfour/style.css?ver=1.0", ""},
	{"GET", "/wp-content/uploads/2024/05/photo~1.jpg", ""},
	{"GET", "/wp-content/uploads/2024/05/report.zip", ""},
	{"GET", "/~alice/pic.png", ""},
	{"GET", "/images/a~b.webp", ""},
	{"GET", "/sitemap.xml.gz", ""},
	{"GET", "/sitemap_index.xml", ""},
	{"GET", "/robots.txt", ""},
	{"GET", "/favicon.ico", ""},
	{"GET", "/.well-known/acme-challenge/AbC-123_xyz", ""},
	{"GET", "/.well-known/security.txt", ""},
	{"GET", "/?s=select+a+union+rep", ""},
	{"GET", "/?s=credit+union+select+savings", ""},
	{"GET", "/?s=union+select+committee", ""},
	{"GET", "/?s=how+to+select+from+a+union", ""},
	{"GET", "/?s=Select%20Union%20Jobs", ""},
	{"GET", "/?s=information+about+the+schema", ""},
	{"GET", "/?s=sleep+better", ""},
	{"GET", "/?s=sleep+(8+hours)", ""},
	{"GET", "/?s=sleep+%288+hours%29", ""},
	{"GET", "/?s=benchmark+results+2024", ""},
	{"GET", "/?s=it's+or+not", ""},
	{"GET", "/?s=rock'n'roll", ""},
	{"GET", "/?s=O'Brien+and+sons", ""},
	{"GET", "/?s=Jerry's+and+Tom's", ""},
	{"GET", "/?s=Jerry'+and+Tom", ""},
	{"GET", "/?s=%27hello%27", ""},
	{"GET", "/?s=what+to+drop;+update+soon", ""},
	{"GET", "/?s=into+the+file", ""},
	{"GET", "/?q=%3Cdiv%3E+and+%3Cb%3E", ""},
	{"GET", "/?s=javascript+tutorial", ""},
	{"GET", "/?s=online+courses", ""},
	{"GET", "/?s=onload+event", ""},
	{"GET", "/?callback=onLoad", ""},
	{"GET", "/?q=on%20sale", ""},
	{"GET", "/?s=the+document+cookie+policy", ""},
	{"GET", "/?s=scripts+for+svg", ""},
	{"GET", "/?q=wait...", ""},
	{"GET", "/?q=1..5", ""},
	{"GET", "/files/v1.2/notes.txt", ""},
	{"GET", "/?p=123&preview=true", ""},
	{"GET", "/category/news/page/2/", ""},
	{"GET", "/2024/05/hello-world/", ""},
	{"GET", "/author/alice/", ""},
	{"GET", "/?author_name=alice", ""},
	{"GET", "/?utm_source=newsletter&utm_medium=email&utm_campaign=may&fbclid=IwAR0abc-DEF_123", ""},
	{"GET", "/shop/?orderby=price&add-to-cart=42", ""},
	{"POST", "/?wc-ajax=update_order_review", "woocommerce_items_in_cart=1"},
	{"GET", "/checkout/order-received/123/?key=wc_order_AbC123", ""},
	{"GET", "/api/users?page=2&sort=-created_at&filter%5Bname%5D=a%27b", ""},
	{"GET", "/index.php/api/users", ""},
	{"GET", "/?q=%E2%9C%93+caf%C3%A9", ""},
	{"GET", "/?redirect=%2Fdashboard%3Ftab%3D1", ""},
	{"GET", "/?s=50%25+off", ""},
	{"GET", "/?s=email+me+at+a%40b.c", ""},
	{"GET", "/?" + strings.Repeat("a=1&", 200), ""},
	{"GET", "/?long=" + strings.Repeat("x", 3000), ""},
	{"GET", "/wp-config.php", ""},
	{"GET", "/wp-content/plugins/akismet/readme-dev.php", ""},
	{"GET", "/wp-content/plugins/myplugin/assets/readme.png", ""},
	{"GET", "/phpmyadmin-guide/", ""},
	{"GET", "/blog/environment/", ""},
	{"GET", "/docs/.well-known-things", ""},
	{"GET", "/gitlab/", ""},
}

// ---------------------------------------------------------------- the table itself

func TestFilterPatternsAreSafeForEveryServer(t *testing.T) {
	ids := map[string]bool{}
	for _, g := range filterGroups {
		if g.ID == "" || ids[g.ID] || !regexp.MustCompile(`^[a-z][a-z-]{1,30}$`).MatchString(g.ID) {
			t.Errorf("bad group id %q", g.ID)
		}
		ids[g.ID] = true
		if g.Default && g.Heuristic {
			t.Errorf("%s: a heuristic group cannot be on by default", g.ID)
		}
		if len(g.Rules) == 0 || g.Title == "" || g.Help == "" {
			t.Errorf("%s: undocumented", g.ID)
		}
		rids := map[string]bool{}
		for _, r := range g.Rules {
			if rids[r.ID] || !regexp.MustCompile(`^[a-z][a-z-]{1,30}$`).MatchString(r.ID) || r.What == "" {
				t.Errorf("%s: bad rule %q", g.ID, r.ID)
			}
			rids[r.ID] = true
			if len(r.Conds) == 0 || len(r.Conds) > 2 {
				t.Errorf("%s/%s: 1 or 2 conditions", g.ID, r.ID)
			}
			nested := false
			for _, c := range r.Conds {
				p := c.Pattern
				for _, s := range []Site{{Kind: "php"}, {Kind: "static"}} {
					filterRe(t, condPattern(s, c), c.Case)
				}
				// Nothing that a configuration parser would read differently.
				if strings.ContainsAny(p, " \t\r\n\"`;#") || strings.Contains(p, `\\`) || strings.Contains(p, `\t`) || strings.Contains(p, `\n`) || strings.Contains(p, `\r`) || strings.Contains(p, "${") || strings.Contains(p, "{$") || strings.Contains(p, "%{") {
					t.Errorf("%s/%s: unsafe character in %q", g.ID, r.ID, p)
				}
				// Apache reads a leading ! < > = - as an operator; a leading quote starts a quoted word.
				if strings.ContainsAny(p[:1], "!<>=-'") {
					t.Errorf("%s/%s: pattern starts with an operator: %q", g.ID, r.ID, p)
				}
				// Only the common subset of PCRE and RE2: no look-around, no back-references.
				for _, bad := range []string{"(?=", "(?!", "(?<", `\1`, `\2`, "(?P", "(?>", `\z`, `\Z`, `\G`} {
					if strings.Contains(p, bad) {
						t.Errorf("%s/%s: %q is not in both PCRE and RE2", g.ID, r.ID, bad)
					}
				}
				if c.Target != ftPath && c.Root {
					t.Errorf("%s/%s: Root only for paths", g.ID, r.ID)
				}
				if _, ok := nginxFilterVars[c.Target]; !ok {
					t.Errorf("%s/%s: unknown target %q", g.ID, r.ID, c.Target)
				}
				re, err := syntax.Parse(p, syntax.Perl)
				if err != nil {
					t.Fatal(err)
				}
				if hasNestedRepeat(re, false) {
					nested = true
				}
			}
			if nested && r.Nested == "" {
				t.Errorf("%s/%s: a quantifier inside a quantifier can backtrack badly; rewrite it or explain why it cannot", g.ID, r.ID)
			}
			if !nested && r.Nested != "" {
				t.Errorf("%s/%s: Nested is set but nothing is nested", g.ID, r.ID)
			}
		}
	}
	for _, want := range []string{"traversal", "sqli", "xss", "scanners-paths", "wordpress", "methods", "bad-bodies"} {
		if !ids[want] {
			t.Errorf("group %s is missing", want)
		}
	}
}

// hasNestedRepeat reports an iterating quantifier (*, +, {n,m} with m > 1)
// inside another one. ? does not iterate.
func hasNestedRepeat(re *syntax.Regexp, inside bool) bool {
	iter := false
	switch re.Op {
	case syntax.OpStar, syntax.OpPlus:
		iter = true
	case syntax.OpRepeat:
		iter = re.Max == -1 || re.Max > 1
	}
	if iter && inside {
		// A fixed count of a single character class is not a choice.
		if !(re.Op == syntax.OpRepeat && re.Min == re.Max && len(re.Sub) == 1 && (re.Sub[0].Op == syntax.OpAnyCharNotNL || re.Sub[0].Op == syntax.OpCharClass || re.Sub[0].Op == syntax.OpLiteral)) {
			return true
		}
	}
	for _, s := range re.Sub {
		if hasNestedRepeat(s, inside || iter) {
			return true
		}
	}
	return false
}

func TestFilterBlocksTheAttackCorpus(t *testing.T) {
	for group, reqs := range filterAttacks {
		s := filterSite("php", "block", group)
		for _, r := range reqs {
			hits := filterHits(t, s, r)
			if len(hits) == 0 {
				t.Errorf("%s: not refused: %s", group, r)
			}
		}
	}
	// Every rule is exercised by at least one attack.
	seen := map[string]bool{}
	all := filterSite("php", "block", allFilterGroups()...)
	for _, reqs := range filterAttacks {
		for _, r := range reqs {
			for _, h := range filterHits(t, all, r) {
				seen[h] = true
			}
		}
	}
	for _, g := range filterGroups {
		for _, r := range g.Rules {
			if !seen[g.ID+":"+r.ID] {
				t.Errorf("rule %s:%s is not tested by any attack", g.ID, r.ID)
			}
		}
	}
}

func TestFilterLetsTheLegitimateCorpusThrough(t *testing.T) {
	all := allFilterGroups()
	for _, s := range []Site{filterSite("php", "block", all...), {Domain: "example.com", Kind: "php", Preset: "laravel", Filter: &SiteFilter{Mode: "block", Groups: all}}} {
		for _, r := range filterLegit {
			if hits := filterHits(t, s, r); len(hits) > 0 {
				t.Errorf("false positive %v on %s (cookie %q)", hits, r, r.cookie)
			}
		}
	}
	// The groups that are not heuristic also let it through on every kind.
	for _, kind := range []string{"static", "proxy", "app", "balance"} {
		var groups []string
		for _, g := range filterGroups {
			if g.availableFor(kind) {
				groups = append(groups, g.ID)
			}
		}
		s := filterSite(kind, "block", groups...)
		for _, r := range filterLegit {
			if hits := filterHits(t, s, r); len(hits) > 0 {
				t.Errorf("%s: false positive %v on %s", kind, hits, r)
			}
		}
	}
}

func TestFilterPathRulesCoverPathInfoOnPHPSitesOnly(t *testing.T) {
	php := filterSite("php", "block", "scanners-paths", "wordpress")
	for _, target := range []string{"/index.php/phpmyadmin/", "/index.php/wp-content/debug.log", "/index.php/wp-includes/version.php", "/index.php/backup.sql", "/index.php/xmlrpc.php"} {
		if len(filterHits(t, php, fReq{"GET", target, ""})) == 0 {
			t.Errorf("not refused on a PHP site: %s", target)
		}
	}
	static := filterSite("static", "block", "scanners-paths")
	for _, target := range []string{"/backup.zip", "/composer.json", "/index.php/phpmyadmin/"} {
		if hits := filterHits(t, static, fReq{"GET", target, ""}); len(hits) > 0 {
			t.Errorf("static site: %s refused by %v", target, hits)
		}
	}
	if len(filterHits(t, static, fReq{"GET", "/phpmyadmin/", ""})) == 0 {
		t.Error("static site: /phpmyadmin/ not refused")
	}
}

func TestFilterNeverTouchesTheCertificateChallenge(t *testing.T) {
	s := filterSite("php", "block", allFilterGroups()...)
	for _, target := range []string{"/.well-known/acme-challenge/x..%2fy", "/.well-known/acme-challenge/abc?author=1", "/.well-known/acme-challenge/" + strings.Repeat("a", 5000)} {
		if hits := filterHits(t, s, fReq{"GET", target, ""}); len(hits) > 0 {
			t.Errorf("challenge refused: %s %v", target, hits)
		}
	}
	for _, server := range []string{"nginx", "apache", "caddy"} {
		conf := renderFor(server, s)
		want := map[string]string{"nginx": "map $uri $jj_", "apache": `RewriteCond %{REQUEST_URI} !^/\.well-known/acme-challenge/`, "caddy": "not path /.well-known/acme-challenge/*"}[server]
		if !strings.Contains(conf, want) {
			t.Errorf("%s: no exemption\n%s", server, conf)
		}
	}
	// Apache and Caddy: every rule carries the exemption.
	_, rules := s.filterRules(s.Filter)
	if n := strings.Count(renderFor("apache", s), `RewriteCond %{REQUEST_URI} !^/\.well-known/acme-challenge/`); n != len(rules) {
		t.Errorf("apache: %d exemptions for %d rules", n, len(rules))
	}
	if n := strings.Count(renderFor("caddy", s), "not path /.well-known/acme-challenge/*"); n != len(rules) {
		t.Errorf("caddy: %d exemptions for %d rules", n, len(rules))
	}
	nginx := renderFor("nginx", s)
	v := varPrefix(s.Domain) + "_wf"
	mustContain(t, "nginx", nginx, "map $uri $"+v+"x {\n\t~^/\\.well-known/acme-challenge/ 1;\n\tdefault 0;\n}", "\t\"~^0.\" 1;\n")
}

// ---------------------------------------------------------------- PCRE and RE2 agree, and do not backtrack badly

// grepP runs the pattern through PCRE (GNU grep -P) over lines and returns the
// numbers of the lines that match (from 1).
func grepP(t *testing.T, pattern string, caseSensitive bool, lines []string) (map[int]bool, time.Duration) {
	t.Helper()
	args := []string{"-P", "-n", "-a"}
	if !caseSensitive {
		args = append(args, "-i")
	}
	args = append(args, "-e", pattern)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "grep", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	took := time.Since(start)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
			t.Fatalf("grep -P %q: %v %s", pattern, err, errb.String())
		}
	}
	got := map[int]bool{}
	for _, l := range strings.Split(out.String(), "\n") {
		if n, _, ok := strings.Cut(l, ":"); ok {
			var i int
			fmt.Sscan(n, &i)
			got[i] = true
		}
	}
	return got, took
}

func havePCREGrep() bool {
	out, err := exec.Command("grep", "-P", "-c", "a(?:b|c)", "/dev/null").CombinedOutput()
	return err != nil && strings.TrimSpace(string(out)) == "0" || err == nil
}

func TestFilterPatternsMatchTheSameUnderPCRE(t *testing.T) {
	if testing.Short() || !havePCREGrep() {
		t.Skip("needs GNU grep with -P")
	}
	var reqs []fReq
	for _, l := range filterAttacks {
		reqs = append(reqs, l...)
	}
	reqs = append(reqs, filterLegit...)
	for _, kind := range []string{"php", "static"} {
		s := Site{Kind: kind}
		for _, g := range filterGroups {
			for _, r := range g.Rules {
				for _, c := range r.Conds {
					p := condPattern(s, c)
					var lines []string
					for _, q := range reqs {
						lines = append(lines, filterTargetValue(q, c.Target))
					}
					got, _ := grepP(t, p, c.Case, lines)
					re := filterRe(t, p, c.Case)
					for i, l := range lines {
						if re.MatchString(l) != got[i+1] {
							t.Errorf("%s/%s on %q: RE2 %v, PCRE %v", g.ID, r.ID, l, re.MatchString(l), got[i+1])
						}
					}
				}
			}
		}
	}
}

// filterHostile are long inputs built to make a backtracking engine work hard.
func filterHostile() []string {
	const n = 60000
	var out []string
	for _, unit := range []string{"a", "%20", "+", "/**/", "'", "%27", "&", ".", "%2e", "..", "<", "%3c", "on", "1", "a=1&", "/", "union+", "select+", "(", "%28", "~", "x/"} {
		body := strings.Repeat(unit, n/len(unit))
		out = append(out, body, "union"+body+"selec", "'"+body+"or", "sleep"+body, body+"!", "/"+body, "?"+body+"&")
	}
	return out
}

func TestFilterPatternsDoNotBacktrackBadly(t *testing.T) {
	lines := filterHostile()
	// Go's RE2 runs in linear time; this only guards against a slip. Under the race detector it is
	// ten times slower or more, so the time limit means nothing there.
	for _, g := range filterGroups {
		for _, r := range g.Rules {
			for _, c := range r.Conds {
				if raceOn {
					continue
				}
				re := filterRe(t, condPattern(Site{Kind: "php"}, c), c.Case)
				start := time.Now()
				for _, l := range lines {
					re.MatchString(l)
				}
				if d := time.Since(start); d > 2*time.Second {
					t.Errorf("%s/%s: RE2 took %v", g.ID, r.ID, d)
				}
			}
		}
	}
	if testing.Short() || !havePCREGrep() {
		t.Skip("PCRE part needs GNU grep with -P")
	}
	for _, g := range filterGroups {
		for _, r := range g.Rules {
			for _, c := range r.Conds {
				// grep fails (exit 2) when PCRE hits its backtracking limit.
				if _, took := grepP(t, condPattern(Site{Kind: "php"}, c), c.Case, lines); took > 5*time.Second {
					t.Errorf("%s/%s: PCRE took %v", g.ID, r.ID, took)
				}
			}
		}
	}
}

// ---------------------------------------------------------------- rendering

func renderFor(server string, s Site) string {
	switch server {
	case "nginx":
		return RenderNginxSite(s)
	case "apache":
		return RenderApacheSite(s)
	}
	return RenderCaddyfile([]Site{s})
}

// expectedFilterLines are the lines a rule's condition must produce on each server.
func expectedFilterLines(server string, s Site, c filterCond) string {
	p := condPattern(s, c)
	switch server {
	case "nginx":
		return "map " + nginxFilterVars[c.Target] + " $" + varPrefix(s.Domain) + "_wf"
	case "apache":
		neg, flag := "", " [NC]"
		if c.Not {
			neg = "!"
		}
		if c.Case {
			flag = ""
		}
		return "\tRewriteCond " + apacheFilterVars[c.Target] + " " + neg + p + flag + "\n"
	}
	neg, ci := "", "(?i)"
	if c.Not {
		neg = "not "
	}
	if c.Case {
		ci = ""
	}
	if c.Target == ftPath {
		return "\t\t" + neg + "path_regexp " + ci + p + "\n"
	}
	return "\t\t" + neg + "vars_regexp " + caddyFilterVars[c.Target] + " " + ci + p + "\n"
}

func TestFilterEveryGroupIsRenderedForEveryServer(t *testing.T) {
	for _, g := range filterGroups {
		kind := "php"
		for _, server := range []string{"nginx", "apache", "caddy"} {
			s := filterSite(kind, "block", g.ID)
			conf := renderFor(server, s)
			_, rules := s.filterRules(s.Filter)
			if len(rules) != len(g.Rules) {
				t.Fatalf("%s: %d rules rendered of %d", g.ID, len(rules), len(g.Rules))
			}
			for i, r := range rules {
				for _, c := range r.Conds {
					mustContain(t, server+" "+g.ID, conf, expectedFilterLines(server, s, c))
					if server == "nginx" {
						op := "~*"
						if c.Case {
							op = "~"
						}
						mustContain(t, server+" "+g.ID, conf, "\t\""+op+condPattern(s, c)+"\" ")
					}
				}
				switch server {
				case "nginx":
					mustContain(t, server, conf, fmt.Sprintf("\"%s:%s \";", g.ID, r.ID))
				case "apache":
					mustContain(t, server, conf, fmt.Sprintf("\tRewriteRule ^ - [F,NS,E=JJ_FILTER:%s:%s]\n", g.ID, r.ID))
				case "caddy":
					mustContain(t, server, conf, fmt.Sprintf("\t@jj_filter_%d {\n", i), fmt.Sprintf("\trespond @jj_filter_%d 403\n", i))
				}
			}
			switch server {
			case "nginx":
				v := varPrefix(s.Domain) + "_wf"
				mustContain(t, server, conf, "\tif ($"+v+"v) {\n\t\treturn 403;\n\t}\n", "\taccess_log /var/log/nginx/josjis-example.com.filter.log "+v+" if=$"+v+"v;\n", "log_format "+v+" ")
			case "apache":
				mustContain(t, server, conf, "\tCustomLog /var/log/apache2/josjis-example.com.filter.log \"%h %t \\\"%r\\\" %>s filter=%{JJ_FILTER}e\" env=JJ_FILTER\n")
			}
		}
	}
}

// The same group behaves the same: for every server the number of rules and
// their patterns are the same; only the syntax differs.
func TestFilterServersGetTheSamePatterns(t *testing.T) {
	s := filterSite("php", "block", allFilterGroups()...)
	_, rules := s.filterRules(s.Filter)
	for _, r := range rules {
		for _, c := range r.Conds {
			p := condPattern(s, c)
			for _, server := range []string{"nginx", "apache", "caddy"} {
				if !strings.Contains(renderFor(server, s), p) {
					t.Errorf("%s lacks %s", server, p)
				}
			}
		}
	}
	if n := strings.Count(renderFor("apache", s), "RewriteRule ^ - [F,NS,E=JJ_FILTER:"); n != len(rules) {
		t.Errorf("apache: %d rules for %d", n, len(rules))
	}
	if n := strings.Count(renderFor("caddy", s), "403\n"); n < len(rules) {
		t.Errorf("caddy: %d responds for %d", n, len(rules))
	}
}

func TestFilterExactDirectives(t *testing.T) {
	s := filterSite("php", "block", "traversal", "methods", "wordpress")
	v := varPrefix(s.Domain) + "_wf"
	nginx := renderFor("nginx", s)
	mustContain(t, "nginx", nginx,
		"map $request_uri $"+v+"0 {\n\t\"~*(?:\\.|%2e|%252e)(?:\\.|%2e|%252e)(?:/|\\x5c|%2f|%5c|%252f|%255c)\" \"traversal:dotdot \";\n\tdefault \"\";\n}\n",
		"map $request_method $"+v+"9 {\n\t\"~^(?:GET|HEAD|POST|OPTIONS)$\" \"\";\n\tdefault \"methods:methods \";\n}\n",
		// author enumeration: two conditions, both must hold
		"map $uri $"+v+"3_0 {\n\t\"~*^(?:/index\\.php)?/?$\" 1;\n\tdefault \"\";\n}\n",
		"map $args $"+v+"3_1 {\n\t\"~*(?:^|&)author=[0-9]\" 1;\n\tdefault \"\";\n}\n",
		"map \"$"+v+"3_0$"+v+"3_1\" $"+v+"3 {\n\t\"11\" \"wordpress:author-enum \";\n\tdefault \"\";\n}\n",
		// REST users: the cookie condition is negated
		"map $http_cookie $"+v+"4_1 {\n\t\"~*wordpress_logged_in_\" \"\";\n\tdefault 1;\n}\n",
	)
	apache := renderFor("apache", s)
	mustContain(t, "apache", apache,
		"\tRewriteCond %{REQUEST_URI} !^/\\.well-known/acme-challenge/\n\tRewriteCond %{THE_REQUEST} (?:\\.|%2e|%252e)(?:\\.|%2e|%252e)(?:/|\\x5c|%2f|%5c|%252f|%255c) [NC]\n\tRewriteRule ^ - [F,NS,E=JJ_FILTER:traversal:dotdot]\n",
		"\tRewriteCond %{REQUEST_METHOD} !^(?:GET|HEAD|POST|OPTIONS)$\n\tRewriteRule ^ - [F,NS,E=JJ_FILTER:methods:methods]\n",
		"\tRewriteCond %{REQUEST_URI} ^(?:/index\\.php)?/wp-json/wp/v2/users [NC]\n\tRewriteCond %{HTTP_COOKIE} !wordpress_logged_in_ [NC]\n\tRewriteRule ^ - [F,NS,E=JJ_FILTER:wordpress:rest-users]\n",
	)
	caddy := renderFor("caddy", s)
	mustContain(t, "caddy", caddy,
		"\t@jj_filter_0 {\n\t\tnot path /.well-known/acme-challenge/*\n\t\tvars_regexp {http.request.orig_uri} (?i)(?:\\.|%2e|%252e)(?:\\.|%2e|%252e)(?:/|\\x5c|%2f|%5c|%252f|%255c)\n\t}\n\trespond @jj_filter_0 403\n",
		"\t@jj_filter_9 {\n\t\tnot path /.well-known/acme-challenge/*\n\t\tnot vars_regexp {http.request.method} ^(?:GET|HEAD|POST|OPTIONS)$\n\t}\n\trespond @jj_filter_9 403\n",
		"\t\tpath_regexp (?i)^(?:/index\\.php)?/wp-json/wp/v2/users\n\t\tnot vars_regexp {http.request.header.Cookie} (?i)wordpress_logged_in_\n",
	)
}

func TestFilterLogMode(t *testing.T) {
	s := filterSite("php", "log", "traversal", "sqli")
	v := varPrefix(s.Domain) + "_wf"
	nginx := renderFor("nginx", s)
	mustContain(t, "nginx", nginx, "\tset $"+v+"v $"+v+";\n", "if=$"+v+"v;")
	mustNotContain(t, "nginx", nginx, "if ($"+v+"v)")
	apache := renderFor("apache", s)
	mustContain(t, "apache", apache, "\tRewriteRule ^ - [NS,E=JJ_FILTER:%{ENV:JJ_FILTER}traversal:dotdot;]\n", "env=JJ_FILTER")
	mustNotContain(t, "apache", apache, "[F,")
	// Caddy cannot log only: nothing is written rather than blocking.
	mustNotContain(t, "caddy", renderFor("caddy", s), "jj_filter")
}

func TestFilterIsNotRenderedForAnOfflineSiteOrWhenOff(t *testing.T) {
	s := filterSite("php", "block", allFilterGroups()...)
	s.Isolated = true
	for _, server := range []string{"nginx", "apache", "caddy"} {
		conf := renderFor(server, s)
		mustNotContain(t, server, conf, "_wf", "JJ_FILTER", "jj_filter")
		mustContain(t, server, conf, "offline for maintenance")
	}
	off := Site{Domain: "example.com", Kind: "php"}
	for _, server := range []string{"nginx", "apache", "caddy"} {
		mustNotContain(t, server, renderFor(server, off), "_wf", "JJ_FILTER", "jj_filter", "filter.log")
	}
}

// before asserts that a comes before b in conf.
func before(t *testing.T, server, conf, a, b string) {
	t.Helper()
	i, j := strings.Index(conf, a), strings.Index(conf, b)
	if i < 0 || j < 0 {
		t.Errorf("%s: %q (%d) or %q (%d) missing\n%s", server, a, i, b, j, conf)
		return
	}
	if i > j {
		t.Errorf("%s: %q must come before %q\n%s", server, a, b, conf)
	}
}

func TestFilterComesBeforeCacheAuthPresetsAndRedirects(t *testing.T) {
	h := mustHash(t)
	for _, preset := range []string{"", "wordpress", "laravel", "front-controller"} {
		s := Site{Domain: "example.com", Kind: "php", Preset: preset, PageCache: true, TLS: true, CertNames: []string{"example.com", "www.example.com", "old.example.com"},
			Aliases: []string{"www.example.com"}, Redirects: []string{"old.example.com"},
			Access: &SiteAccess{Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: h}}}, IP: &AccessIP{Mode: "deny", List: []string{"203.0.113.7"}}, RateLimit: 5, BlockBots: true, Canonical: "www", Hotlink: true, HSTS: "1y"},
			Filter: &SiteFilter{Mode: "block", Groups: []string{"traversal", "scanners-paths", "methods", "bad-bodies"}}}
		v := varPrefix(s.Domain) + "_wf"
		nginx := renderFor("nginx", s)
		filterIf := "\tif ($" + v + "v) {\n\t\treturn 403;\n\t}\n"
		mainBlock := nginx[strings.LastIndex(nginx, "server {"):]
		for _, later := range []string{"return 301 https://www.example.com", "limit_req zone", "auth_basic $", "if ($" + varPrefix(s.Domain) + "_ipd)", "location ", "fastcgi_cache " + cacheZone(s.Domain)} {
			before(t, "nginx "+preset, mainBlock, filterIf, later)
		}
		// Only in the main (HTTPS) server block: not in the port-80 redirect or the redirect names' blocks.
		if strings.Count(nginx, filterIf) != 1 {
			t.Errorf("nginx %s: the filter is in %d server blocks", preset, strings.Count(nginx, filterIf))
		}
		main := nginx[strings.LastIndex(nginx, "server {"):]
		mustContain(t, "nginx main block", main, filterIf, "server_name example.com www.example.com;")
		// maps at http level, before the first server block
		before(t, "nginx "+preset, nginx, "map \"$"+v+"x", "server {")

		apache := renderFor("apache", s)
		rule := "\tRewriteRule ^ - [F,NS,E=JJ_FILTER:traversal:dotdot]\n"
		for _, later := range []string{"AuthType Basic", "Require not ip", "RewriteRule ^ https://www.example.com", "<FilesMatch", "DocumentRoot", "<Directory /var/www/example.com/public"} {
			before(t, "apache "+preset, apache, rule, later)
		}
		if s.frontController() {
			before(t, "apache "+preset, apache, rule, "<Location \"/index.php\">\n\t\tRequire all granted")
		}
		if strings.Count(apache, rule) != 1 {
			t.Errorf("apache %s: the filter is in %d virtual hosts", preset, strings.Count(apache, rule))
		}
		mainA := apache[strings.LastIndex(apache, "<VirtualHost *:443>"):]
		mustContain(t, "apache main vhost", mainA, rule, "ServerName example.com")

		caddy := renderFor("caddy", s)
		before(t, "caddy "+preset, caddy, "respond @jj_filter_0 403", "php_fastcgi")
		before(t, "caddy "+preset, caddy, "respond @jj_filter_0 403", "basicauth @jj_auth")
		redirBlock := caddy[strings.Index(caddy, "\nold.example.com {"):]
		mustNotContain(t, "caddy redirect block", redirBlock, "jj_filter")
	}
}

// ---------------------------------------------------------------- actions

func filterEnv(t *testing.T, server string, sites ...Site) (*Env, *memFS, *wsRunner) {
	t.Helper()
	e, fs, r := accessEnv(t, server)
	if err := saveSites(e, sites); err != nil {
		t.Fatal(err)
	}
	return e, fs, r
}

func filterCall(e *Env, body string) (map[string]any, error) {
	res, err := SiteFilterSet.Run(context.Background(), e, json.RawMessage(body))
	if err != nil {
		return nil, err
	}
	return res.(map[string]any), nil
}

func TestSiteFilterDefinitions(t *testing.T) {
	if SiteFilterSet.MinRole != RoleAdmin || !SiteFilterSet.Sensitive || SiteFilterSet.Timeout > time.Hour {
		t.Error("site.filter must be admin, sensitive and bounded")
	}
	if SiteFilterGet.MinRole != RoleViewer || SiteFilterGet.Sensitive {
		t.Error("site.filter.get is a read")
	}
	for _, n := range []string{"site.filter", "site.filter.get"} {
		if _, ok := permissionDocs[n]; !ok {
			t.Errorf("%s has no permission docs", n)
		}
	}
	if SiteFilterSet.Target(json.RawMessage(`{"domain":"example.com"}`)) != "example.com" || SiteFilterSet.Target(json.RawMessage(`{"domain":"../x"}`)) != "invalid" {
		t.Error("target")
	}
}

func TestSiteFilterDefaultsAndRendering(t *testing.T) {
	sites := []Site{{Domain: "example.com", Kind: "php"}, {Domain: "app.example.com", Kind: "php", Preset: "laravel"}, {Domain: "api.example.com", Kind: "proxy", Port: 8080}, {Domain: "static.example.com", Kind: "static"}}
	want := map[string][]string{
		"example.com":        {"traversal", "scanners-paths", "methods", "bad-bodies"},
		"app.example.com":    {"traversal", "scanners-paths", "bad-bodies"},
		"api.example.com":    {"traversal", "scanners-paths", "bad-bodies"},
		"static.example.com": {"traversal", "scanners-paths", "methods", "bad-bodies"},
	}
	for _, server := range []string{"nginx", "apache", "caddy"} {
		e, fs, _ := filterEnv(t, server, sites...)
		for _, s := range sites {
			out, err := filterCall(e, `{"domain":"`+s.Domain+`","mode":"block"}`)
			if err != nil {
				t.Fatalf("%s %s: %v", server, s.Domain, err)
			}
			if fmt.Sprint(out["groups"]) != fmt.Sprint(want[s.Domain]) || out["mode"] != "block" || out["active"] != true {
				t.Errorf("%s %s: %v", server, s.Domain, out)
			}
		}
		list, _ := loadSites(e)
		for _, s := range list {
			if s.Filter == nil || fmt.Sprint(s.Filter.Groups) != fmt.Sprint(want[s.Domain]) {
				t.Errorf("%s: saved %+v", s.Domain, s.Filter)
			}
		}
		var conf string
		switch server {
		case "nginx":
			conf = string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
			mustContain(t, server, conf, "return 403;")
		case "apache":
			conf = string(fs.files["/etc/apache2/sites-enabled/josjis-example.com.conf"])
			mustContain(t, server, conf, "[F,NS,E=JJ_FILTER:traversal:dotdot]")
		case "caddy":
			conf = string(fs.files[caddyfilePath])
			mustContain(t, server, conf, "respond @jj_filter_0 403")
		}
		// Off removes it.
		if _, err := filterCall(e, `{"domain":"example.com","mode":"off"}`); err != nil {
			t.Fatal(err)
		}
		list, _ = loadSites(e)
		if list[0].Filter != nil {
			t.Errorf("%s: off kept %+v", server, list[0].Filter)
		}
	}
}

func TestSiteFilterGroupsAreNormalizedAndChecked(t *testing.T) {
	e, _, _ := filterEnv(t, "nginx", Site{Domain: "example.com", Kind: "php"}, Site{Domain: "api.example.com", Kind: "proxy", Port: 8080})
	out, err := filterCall(e, `{"domain":"example.com","mode":"log","groups":["wordpress","sqli","traversal"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(out["groups"]) != "[traversal sqli wordpress]" || out["mode"] != "log" {
		t.Errorf("%v", out)
	}
	for _, bad := range []string{
		`{"domain":"example.com","mode":"block","groups":[]}`,
		`{"domain":"example.com","mode":"block","groups":["traversal","traversal"]}`,
		`{"domain":"example.com","mode":"block","groups":["nope"]}`,
		`{"domain":"example.com","mode":"block","groups":["Traversal"]}`,
		`{"domain":"example.com","mode":"block","groups":["traversal\n}"]}`,
		`{"domain":"example.com","mode":"block","groups":["traversal","sqli","xss","scanners-paths","wordpress","methods","bad-bodies","traversal"]}`,
		`{"domain":"example.com","mode":"on"}`,
		`{"domain":"example.com","mode":""}`,
		`{"domain":"example.com","mode":"BLOCK"}`,
		`{"domain":"example.com","mode":"block","groups":"traversal"}`,
		`{"domain":"example.com","mode":"block","groups":[1]}`,
		`{"domain":"example.com","mode":"block","pattern":"(.*)"}`,
		`{"domain":"example.com","mode":"block","rules":["x"]}`,
		`{"domain":"../etc","mode":"block"}`,
		`{"domain":"nosuch.example.com","mode":"block"}`,
		`{"domain":"api.example.com","mode":"block","groups":["wordpress"]}`,
		`{"domain":"api.example.com","mode":"block","groups":["methods"]}`,
		`{"mode":"block"}`,
		`[]`,
		`{"domain":"example.com","mode":"block"} {"x":1}`,
	} {
		if _, err := filterCall(e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	list, _ := loadSites(e)
	if fmt.Sprint(list[0].Filter.Groups) != "[traversal sqli wordpress]" || list[1].Filter != nil {
		t.Errorf("a refused request changed the sites: %+v %+v", list[0].Filter, list[1].Filter)
	}
}

func TestSiteFilterValidationRefusesStoredGarbage(t *testing.T) {
	for _, f := range []*SiteFilter{
		{Mode: "block"},
		{Mode: "x", Groups: []string{"traversal"}},
		{Mode: "block", Groups: []string{"traversal", "traversal"}},
		{Mode: "block", Groups: []string{"evil\"; return 200;"}},
		{Mode: "block", Groups: []string{"wordpress"}}, // static site
	} {
		s := Site{Domain: "example.com", Kind: "static", Filter: f}
		if s.validate() == nil {
			t.Errorf("valid: %+v", f)
		}
	}
}

func TestSiteFilterLogModeIsRefusedOnCaddy(t *testing.T) {
	e, _, _ := filterEnv(t, "caddy", Site{Domain: "example.com", Kind: "php"})
	if _, err := filterCall(e, `{"domain":"example.com","mode":"log"}`); err == nil || !strings.Contains(err.Error(), "Caddy") {
		t.Errorf("log on caddy: %v", err)
	}
	res, err := SiteFilterGet.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	v := res.(map[string]any)
	if fmt.Sprint(v["modes"]) != "[off block]" || v["log_available"] != false || v["mode"] != "off" {
		t.Errorf("%v", v)
	}
	e2, _, _ := filterEnv(t, "apache", Site{Domain: "example.com", Kind: "php"})
	res, _ = SiteFilterGet.Run(context.Background(), e2, json.RawMessage(`{"domain":"example.com"}`))
	if v := res.(map[string]any); fmt.Sprint(v["modes"]) != "[off log block]" || v["log_file"] != "/var/log/apache2/josjis-example.com.filter.log" {
		t.Errorf("%v", v)
	}
}

func TestSiteFilterIsUndoneWhenTheWebServerRejectsIt(t *testing.T) {
	for _, server := range []string{"nginx", "apache", "caddy"} {
		e, fs, r := filterEnv(t, server, Site{Domain: "example.com", Kind: "php"})
		if _, err := filterCall(e, `{"domain":"example.com","mode":"block","groups":["traversal"]}`); err != nil {
			t.Fatal(err)
		}
		conf := map[string]string{"nginx": "/etc/nginx/conf.d/josjis-example.com.conf", "apache": "/etc/apache2/sites-enabled/josjis-example.com.conf", "caddy": caddyfilePath}[server]
		before := string(fs.files[conf])
		r.failOn = map[string]string{"nginx": "nginx -t", "apache": "configtest", "caddy": "validate"}[server]
		if _, err := filterCall(e, `{"domain":"example.com","mode":"block","groups":["traversal","sqli"]}`); err == nil {
			t.Fatalf("%s: accepted although the server rejected it", server)
		}
		if string(fs.files[conf]) != before {
			t.Errorf("%s: configuration not restored", server)
		}
		list, _ := loadSites(e)
		if fmt.Sprint(list[0].Filter.Groups) != "[traversal]" {
			t.Errorf("%s: saved %+v", server, list[0].Filter)
		}
		// A failed reload is undone too.
		r.failOn = "reload"
		if _, err := filterCall(e, `{"domain":"example.com","mode":"off"}`); err == nil {
			t.Fatalf("%s: accepted although the reload failed", server)
		}
		if list, _ := loadSites(e); list[0].Filter == nil {
			t.Errorf("%s: saved after a failed reload", server)
		}
	}
}

func TestSiteFilterAndAccessDoNotOverwriteEachOther(t *testing.T) {
	e, fs, _ := filterEnv(t, "nginx", Site{Domain: "example.com", Kind: "php"})
	if _, err := filterCall(e, `{"domain":"example.com","mode":"block"}`); err != nil {
		t.Fatal(err)
	}
	// The access action sends its whole policy and knows nothing of the filter.
	if _, err := accessCall(e, `{"domain":"example.com","block_bots":true,"auth":{"users":[{"name":"alice","password":"`+testPassword+`"}]}}`); err != nil {
		t.Fatal(err)
	}
	list, _ := loadSites(e)
	if list[0].Filter == nil || list[0].Access == nil || !list[0].Access.BlockBots {
		t.Fatalf("lost: %+v %+v", list[0].Filter, list[0].Access)
	}
	if _, err := filterCall(e, `{"domain":"example.com","mode":"block","groups":["traversal"]}`); err != nil {
		t.Fatal(err)
	}
	list, _ = loadSites(e)
	if list[0].Access == nil || list[0].Access.Auth == nil || list[0].Access.Auth.Users[0].Hash == "" {
		t.Fatalf("the filter change lost the access policy: %+v", list[0].Access)
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-example.com.conf"])
	before(t, "nginx", conf, "return 403;\n\t}\n", "auth_basic")
	// site.access.get is unchanged and has no filter in it.
	res, err := SiteAccessGet.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), "filter") || strings.Contains(string(b), "$2") {
		t.Errorf("site.access.get changed: %s", b)
	}
	// An old site list without the field still loads, and one with it round-trips.
	fs.files[sitesPath] = []byte(`[{"domain":"example.com","kind":"php","access":{"block_bots":true}}]`)
	list, err = loadSites(e)
	if err != nil || list[0].Filter != nil || !list[0].Access.BlockBots {
		t.Fatalf("%v %+v", err, list)
	}
	list[0].Filter = &SiteFilter{Mode: "log", Groups: []string{"xss"}}
	_ = saveSites(e, list)
	if !strings.Contains(string(fs.files[sitesPath]), `"filter":{"mode":"log","groups":["xss"]}`) {
		t.Errorf("%s", fs.files[sitesPath])
	}
}

func TestSiteFilterGetShowsTheTable(t *testing.T) {
	e, _, _ := filterEnv(t, "nginx", Site{Domain: "example.com", Kind: "proxy", Port: 8080, Filter: &SiteFilter{Mode: "block", Groups: []string{"xss"}}})
	res, err := SiteFilterGet.Run(context.Background(), e, json.RawMessage(`{"domain":"example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	var v struct {
		Mode   string   `json:"mode"`
		Groups []string `json:"groups"`
		List   []struct {
			ID        string `json:"id"`
			Available bool   `json:"available"`
			Heuristic bool   `json:"heuristic"`
			Rules     []struct {
				ID string `json:"id"`
			} `json:"rules"`
		} `json:"available_groups"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.Mode != "block" || fmt.Sprint(v.Groups) != "[xss]" || len(v.List) != len(filterGroups) {
		t.Fatalf("%s", b)
	}
	avail := map[string]bool{}
	for _, g := range v.List {
		avail[g.ID] = g.Available
		if len(g.Rules) == 0 {
			t.Errorf("%s has no rules listed", g.ID)
		}
	}
	if avail["wordpress"] || avail["methods"] || !avail["sqli"] {
		t.Errorf("availability for a proxy: %v", avail)
	}
	for _, bad := range []string{`{"domain":"example.com","x":1}`, `{"domain":"a b"}`, `{}`} {
		if _, err := SiteFilterGet.Run(context.Background(), e, json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// ---------------------------------------------------------------- a real Apache, when there is one

func TestFilterOnARealApache(t *testing.T) {
	bin := "/usr/sbin/apache2"
	if _, err := os.Stat(bin); err != nil || testing.Short() {
		t.Skip("needs /usr/sbin/apache2")
	}
	mods := "/usr/lib/apache2/modules"
	need := []string{"mpm_event", "authz_core", "authz_host", "authn_core", "authn_file", "auth_basic", "authz_user", "rewrite", "alias", "dir", "mime", "headers", "proxy", "proxy_fcgi", "proxy_http", "proxy_balancer", "slotmem_shm", "lbmethod_byrequests", "env"}
	for _, m := range need {
		if _, err := os.Stat(mods + "/mod_" + m + ".so"); err != nil {
			t.Skipf("module %s is missing", m)
		}
	}
	dir := t.TempDir()
	h := mustHash(t)
	all := allFilterGroups()
	var cases []Site
	for _, c := range []Site{
		{Domain: "laravel.test", Kind: "php", Preset: "laravel", Access: &SiteAccess{Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: h}}}}, Filter: &SiteFilter{Mode: "block", Groups: all}},
		{Domain: "wp.test", Kind: "php", Preset: "wordpress", Filter: &SiteFilter{Mode: "block", Groups: all}},
		{Domain: "front.test", Kind: "php", Preset: "front-controller", Filter: &SiteFilter{Mode: "block", Groups: all}},
		{Domain: "static.test", Kind: "static", Filter: &SiteFilter{Mode: "block", Groups: []string{"traversal", "sqli", "xss", "scanners-paths", "methods", "bad-bodies"}}},
		{Domain: "log.test", Kind: "static", Filter: &SiteFilter{Mode: "log", Groups: []string{"traversal", "scanners-paths", "sqli"}}},
	} {
		// Each site has a twin without the filter, to tell the filter's answers from the site's own.
		twin := c
		twin.Domain, twin.Filter = "plain-"+c.Domain, nil
		cases = append(cases, c, twin)
	}
	port := 18000 + os.Getpid()%2000
	var conf strings.Builder
	fmt.Fprintf(&conf, "ServerRoot %s\nPidFile %s/httpd.pid\nListen 127.0.0.1:%d\nErrorLog %s/error.log\nLogLevel warn\nServerName localhost\nMutex file:%s\nDefaultRuntimeDir %s\n", dir, dir, port, dir, dir, dir)
	for _, m := range need {
		fmt.Fprintf(&conf, "LoadModule %s_module %s/mod_%s.so\n", m, mods, m)
	}
	conf.WriteString("TypesConfig /dev/null\n")
	for _, c := range cases {
		www := dir + "/www"
		for _, d := range []string{"/" + c.Domain + "/public/public", "/" + c.Domain + "/current", "/" + c.Domain + "/acme/.well-known/acme-challenge"} {
			if err := os.MkdirAll(www+d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, f := range []string{"/current/index.html", "/current/.env", "/public/index.php", "/public/public/index.php", "/public/robots.txt", "/acme/.well-known/acme-challenge/tok..en"} {
			_ = os.WriteFile(www+"/"+c.Domain+f, []byte("ok\n"), 0o644)
		}
		text := RenderApacheSite(c)
		text = strings.ReplaceAll(text, "/var/www/", www+"/")
		text = strings.ReplaceAll(text, "/var/log/apache2/", dir+"/")
		text = strings.ReplaceAll(text, apacheAuthDir+"/", dir+"/")
		text = strings.ReplaceAll(text, "<VirtualHost *:80>", fmt.Sprintf("<VirtualHost 127.0.0.1:%d>", port))
		if c.Access != nil && c.Access.Auth != nil {
			_ = os.WriteFile(authFile(dir, c.Domain), htpasswd(c.Access.Auth.Users), 0o644)
		}
		conf.WriteString(text)
	}
	cf := dir + "/httpd.conf"
	if err := os.WriteFile(cf, []byte(conf.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "-t", "-f", cf).CombinedOutput(); err != nil {
		t.Fatalf("apache2 -t: %v\n%s\n%s", err, out, conf.String())
	}
	cmd := exec.Command(bin, "-X", "-f", cf)
	cmd.Env = append(os.Environ(), "APACHE_RUN_DIR="+dir)
	var serr bytes.Buffer
	cmd.Stderr = &serr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	ask := func(host, method, target, cookie string) int {
		args := []string{"-s", "-o", "/dev/null", "-w", "%{http_code}", "--path-as-is", "-g", "-H", "Host: " + host, "--max-time", "5"}
		if method == "HEAD" {
			args = append(args, "-I")
		} else {
			args = append(args, "-X", method)
		}
		if cookie != "" {
			args = append(args, "-H", "Cookie: "+cookie)
		}
		args = append(args, fmt.Sprintf("http://127.0.0.1:%d%s", port, target))
		out, _ := exec.Command("curl", args...).Output()
		var code int
		fmt.Sscan(string(out), &code)
		return code
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("needs curl")
	}
	deadline := time.Now().Add(5 * time.Second)
	for ask("wp.test", "GET", "/robots.txt", "") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("apache did not start: %s", serr.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Every attack is refused with 403 on every preset; on the Laravel site
	// before the password is asked and despite <Location "/index.php">. Apache
	// answers a few itself before any rule (400 for a path above the root, 404
	// for an encoded slash in the path); the twin without the filter shows it.
	for _, host := range []string{"laravel.test", "wp.test", "front.test", "static.test"} {
		php := host != "static.test"
		for group, reqs := range filterAttacks {
			if !php && group == "wordpress" {
				continue
			}
			for _, r := range reqs {
				if strings.ContainsAny(r.target, `\`) || r.method == "CONNECT" || r.method == "get" || r.method == "TRACE" {
					continue // curl or Apache itself answers these before any configuration
				}
				if !php && len(filterHits(t, filterSite("static", "block", group), r)) == 0 {
					continue // a PHP-only rule
				}
				got, plain := ask(host, r.method, r.target, r.cookie), ask("plain-"+host, r.method, r.target, r.cookie)
				if got != 403 && !(got == plain && (got == 400 || got == 404 && strings.Contains(strings.ToLower(r.target), "%2f"))) {
					t.Errorf("%s %s: %s answered %d (without the filter %d), want 403", host, group, r, got, plain)
				}
			}
		}
		for _, r := range filterLegit {
			if got, plain := ask(host, r.method, r.target, r.cookie), ask("plain-"+host, r.method, r.target, r.cookie); got != plain {
				t.Errorf("%s: legitimate %s answered %d, without the filter %d", host, r, got, plain)
			}
		}
	}
	if t.Failed() {
		b, _ := os.ReadFile(dir + "/error.log")
		t.Logf("error log:\n%.4000s", b)
		for _, h := range []string{"laravel.test", "wp.test", "front.test"} {
			b, _ := os.ReadFile(dir + "/josjis-" + h + ".filter.log")
			t.Logf("%s filter log:\n%.4000s", h, b)
		}
	}
	// The password still protects the Laravel site where the filter lets a request through.
	if got := ask("laravel.test", "GET", "/", ""); got != 401 {
		t.Errorf("laravel / without a password: %d (without the filter %d)", got, ask("plain-laravel.test", "GET", "/", ""))
	}
	// A direct request for /index.php is answered the same with or without the
	// filter (the access rules of the Laravel preset refuse it on Apache).
	if got, plain := ask("laravel.test", "GET", "/index.php", ""), ask("plain-laravel.test", "GET", "/index.php", ""); got != plain {
		t.Errorf("laravel /index.php without a password: %d, without the filter %d", got, plain)
	}
	if got := ask("laravel.test", "GET", "/index.php/.env", ""); got != 403 {
		t.Errorf("laravel /index.php/.env: %d", got)
	}
	if got := ask("laravel.test", "GET", "/index.php/../.env", ""); got != 403 {
		t.Errorf("laravel traversal: %d", got)
	}
	// The challenge path is never refused.
	if got := ask("wp.test", "GET", "/.well-known/acme-challenge/tok..en", ""); got != 200 {
		t.Errorf("challenge: %d", got)
	}
	// Log only: answered as usual, written to the filter log.
	if got := ask("log.test", "GET", "/index.html?x=1+union+select+1,2", ""); got != 200 {
		t.Errorf("log mode answered %d", got)
	}
	if got := ask("log.test", "GET", "/.env", ""); got != 403 { // the dotfile rule of the site itself
		t.Errorf("log mode /.env: %d", got)
	}
	_ = ask("log.test", "GET", "/index.html", "")
	time.Sleep(300 * time.Millisecond)
	logb, _ := os.ReadFile(dir + "/josjis-log.test.filter.log")
	lg := string(logb)
	if !strings.Contains(lg, "sqli:union-select;") || !strings.Contains(lg, "scanners-paths:dotfiles;") || strings.Count(lg, "\n") != 2 {
		t.Errorf("log mode wrote:\n%s", lg)
	}
	wlog, _ := os.ReadFile(dir + "/josjis-wp.test.filter.log")
	if !strings.Contains(string(wlog), "filter=traversal:dotdot") {
		t.Errorf("block mode log:\n%.2000s", wlog)
	}
}

// ---------------------------------------------------------------- real Nginx and Caddy, when there are

func TestFilterRenderedFilesPassNginxCheck(t *testing.T) {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		bin = nginxBin
	}
	if _, err := os.Stat(bin); err != nil || testing.Short() {
		t.Skip("needs nginx")
	}
	dir := t.TempDir()
	// The rendered sites include nginx's own fastcgi_params, which sits next to nginx.conf in a real install.
	if err := os.WriteFile(dir+"/fastcgi_params", []byte("fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;\nfastcgi_param QUERY_STRING $query_string;\nfastcgi_param REQUEST_METHOD $request_method;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir+"/cache", 0o755); err != nil {
		t.Fatal(err)
	}
	var conf strings.Builder
	fmt.Fprintf(&conf, "pid %s/nginx.pid;\nerror_log %s/error.log;\nevents {}\nhttp {\n", dir, dir)
	h := mustHash(t)
	sites := []Site{
		{Domain: "a.test", Kind: "php", Preset: "wordpress", PageCache: true, Filter: &SiteFilter{Mode: "block", Groups: allFilterGroups()}, Access: &SiteAccess{Auth: &AccessAuth{Users: []AccessUser{{Name: "alice", Hash: h}}}, RateLimit: 5}},
		{Domain: "b.test", Kind: "php", Preset: "laravel", Filter: &SiteFilter{Mode: "log", Groups: allFilterGroups()}},
		{Domain: "c.test", Kind: "proxy", Port: 8080, Filter: &SiteFilter{Mode: "block", Groups: []string{"traversal", "sqli", "xss", "bad-bodies"}}},
	}
	for i, s := range sites {
		text := RenderNginxSite(s)
		text = strings.ReplaceAll(text, "/var/log/nginx/", dir+"/")
		text = strings.ReplaceAll(text, "listen 80;", fmt.Sprintf("listen 127.0.0.1:%d;", 19000+i))
		text = strings.ReplaceAll(text, "listen [::]:80;", "")
		text = strings.ReplaceAll(text, nginxAuthDir+"/", dir+"/")
		conf.WriteString(text)
	}
	conf.WriteString(RenderNginxCacheZones(sites))
	conf.WriteString("}\n")
	cf := dir + "/nginx.conf"
	if err := os.WriteFile(cf, []byte(strings.ReplaceAll(conf.String(), nginxCacheBase, dir+"/cache")), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "-t", "-c", cf, "-p", dir).CombinedOutput(); err != nil {
		t.Fatalf("nginx -t: %v\n%s", err, out)
	}
}

func TestFilterRenderedCaddyfilePassesCaddyCheck(t *testing.T) {
	bin, err := exec.LookPath("caddy")
	if err != nil || testing.Short() {
		t.Skip("needs caddy")
	}
	text := RenderCaddyfile([]Site{
		{Domain: "a.test", Kind: "php", Preset: "wordpress", Filter: &SiteFilter{Mode: "block", Groups: allFilterGroups()}},
		{Domain: "c.test", Kind: "proxy", Port: 8080, Filter: &SiteFilter{Mode: "block", Groups: []string{"traversal", "sqli", "xss", "bad-bodies"}}},
	})
	f := t.TempDir() + "/Caddyfile"
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "adapt", "--config", f, "--adapter", "caddyfile").CombinedOutput(); err != nil {
		t.Fatalf("caddy adapt: %v\n%s", err, out)
	}
}
