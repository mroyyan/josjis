package web

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var pages = []string{"login.html", "index.html", "logs.html", "settings.html", "components.html", "sites.html", "tokens.html", "databases.html", "env.html", "deployments.html", "setup.html", "backups.html", "security.html", "protect.html", "account.html", "hardening.html", "permissions.html", "updates.html", "notifications.html", "files.html", "docker.html", "servers.html", "site.html"}

// The pages and the stylesheet are generated from the designs. These tests
// keep them consistent with each other and with the strict CSP.

func TestPagesContainNoInlineCodeOrStyle(t *testing.T) {
	inline := []*regexp.Regexp{
		regexp.MustCompile(`(?is)<script(\s[^>]*)?>[^<]`), // script with a body
		regexp.MustCompile(`(?is)<style`),                 // style element
		regexp.MustCompile(`(?i)\sstyle\s*=`),             // style attribute
		regexp.MustCompile(`(?i)\son[a-z]+\s*=`),          // event handler attribute
		regexp.MustCompile(`(?i)href\s*=\s*"javascript:`), // javascript: URL
	}
	for _, name := range pages {
		b, err := fs.ReadFile(staticFS, "static/"+name)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range inline {
			if re.Match(b) {
				t.Errorf("%s matches %v", name, re)
			}
		}
	}
}

func TestEveryClassUsedByThePagesIsDefined(t *testing.T) {
	app, _ := fs.ReadFile(staticFS, "static/app.css")
	attr := regexp.MustCompile(`class="([^"]*)"`)
	link := regexp.MustCompile(`href="/static/(ui/[\w-]+\.css)"`)
	for _, name := range pages {
		b, _ := fs.ReadFile(staticFS, "static/"+name)
		var all strings.Builder
		all.Write(app)
		for _, m := range link.FindAllStringSubmatch(string(b), -1) {
			css, err := fs.ReadFile(staticFS, "static/"+m[1])
			if err != nil {
				t.Fatalf("%s links %s which is missing", name, m[1])
			}
			all.Write(css)
		}
		for _, m := range attr.FindAllStringSubmatch(string(b), -1) {
			for _, c := range strings.Fields(m[1]) {
				if strings.HasPrefix(c, "u") && len(c) > 3 && !strings.Contains(all.String(), "."+c) {
					t.Errorf("%s uses class %q that its stylesheet does not define (run make ui)", name, c)
				}
			}
		}
	}
}

func TestFontsAndStylesAreServedLocally(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	for _, p := range []string{"/static/ui/login.css", "/static/ui/fonts.css", "/static/app.css", "/static/login.js", "/static/app.js", "/static/util.js", "/static/logs.js", "/static/settings.js", "/logs", "/settings", "/components", "/static/components.js", "/sites", "/static/sites.js", "/static/addsite.js", "/tokens", "/static/tokens.js", "/databases", "/static/databases.js", "/sites/example.com/env", "/static/env.js", "/sites/example.com/deployments", "/static/deployments.js", "/setup", "/static/setup.js", "/backups", "/static/backups.js", "/security", "/static/firewall.js", "/sites/example.com/protect", "/static/protect.js", "/account", "/static/account.js", "/security/hardening", "/static/hardening.js", "/security/permissions", "/static/permissions.js", "/updates", "/static/updates.js", "/notifications", "/static/notifications.js", "/sites/example.com/files", "/static/files.js", "/docker", "/static/docker.js", "/servers", "/static/servers.js", "/sites/example.com", "/static/site.js", "/static/siteops.js", "/static/sitenav.js", "/static/avatar.js", "/static/router.js"} {
		if w := b.do("GET", p, nil); w.Code != http.StatusOK {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	fonts, _ := fs.ReadFile(staticFS, "static/ui/fonts.css")
	if strings.Contains(string(fonts), "http://") || strings.Contains(string(fonts), "https://") {
		t.Error("fonts.css must not reference remote hosts")
	}
	for _, name := range pages {
		css, _ := fs.ReadFile(staticFS, "static/ui/"+strings.TrimSuffix(name, ".html")+".css")
		if regexp.MustCompile(`url\(\s*['"]?https?:`).Match(css) || strings.Contains(string(css), "@import") {
			t.Errorf("%s stylesheet must not load remote resources", name)
		}
	}
	files, _ := fs.Glob(staticFS, "static/ui/fonts/*.woff2")
	if len(files) == 0 {
		t.Error("no font files embedded")
	}
}

func TestLoginPageHasWorkingFormFields(t *testing.T) {
	f := setup(t, false)
	w := f.browser().do("GET", "/login", nil)
	for _, want := range []string{`id="u"`, `id="p"`, `autocomplete="current-password"`, `id="c1"`, `/static/login.js`, `rel="stylesheet" href="/static/ui/login.css"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("login page lacks %s", want)
		}
	}
}

// The theme is chosen before the first paint: every page loads theme.js in its
// head, before any style sheet, and app.css defines the light colours.
func TestEveryPageSetsTheThemeBeforeItsStyles(t *testing.T) {
	all, _ := fs.Glob(staticFS, "static/*.html")
	if len(all) < len(pages) {
		t.Fatalf("only %d pages", len(all))
	}
	for _, name := range all {
		b, _ := fs.ReadFile(staticFS, name)
		head, _, ok := strings.Cut(string(b), "</head>")
		if !ok {
			t.Errorf("%s: no </head>", name)
			continue
		}
		s := strings.Index(head, `<script src="/static/theme.js"></script>`)
		css := strings.Index(head, `rel="stylesheet"`)
		if s < 0 || css < 0 || s > css {
			t.Errorf("%s: theme.js must come before the first style sheet in <head>", name)
		}
	}
	app, _ := fs.ReadFile(staticFS, "static/app.css")
	if !strings.Contains(string(app), `:root[data-theme="light"]{--jj-`) {
		t.Error("app.css has no light theme colours")
	}
	js, err := fs.ReadFile(staticFS, "static/theme.js")
	if err != nil || !strings.Contains(string(js), "prefers-color-scheme: light") || !strings.Contains(string(js), "localStorage") {
		t.Error("theme.js is missing or does not follow the system setting")
	}
}
