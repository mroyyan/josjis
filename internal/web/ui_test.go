package web

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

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
	for _, name := range []string{"login.html", "index.html", "logs.html", "settings.html", "components.html", "sites.html", "sites-new.html", "tokens.html", "databases.html", "env.html", "deployments.html"} {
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
	css, err := fs.ReadFile(staticFS, "static/ui/ui.css")
	if err != nil {
		t.Fatal(err)
	}
	app, _ := fs.ReadFile(staticFS, "static/app.css")
	all := string(css) + string(app)
	attr := regexp.MustCompile(`class="([^"]*)"`)
	for _, name := range []string{"login.html", "index.html", "logs.html", "settings.html", "components.html", "sites.html", "sites-new.html", "tokens.html", "databases.html", "env.html", "deployments.html"} {
		b, _ := fs.ReadFile(staticFS, "static/"+name)
		for _, m := range attr.FindAllStringSubmatch(string(b), -1) {
			for _, c := range strings.Fields(m[1]) {
				if strings.HasPrefix(c, "u") && len(c) > 3 && !strings.Contains(all, "."+c) {
					t.Errorf("%s uses class %q that no stylesheet defines (run make ui)", name, c)
				}
			}
		}
	}
}

func TestFontsAndStylesAreServedLocally(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	for _, p := range []string{"/static/ui/ui.css", "/static/ui/fonts.css", "/static/app.css", "/static/login.js", "/static/app.js", "/static/util.js", "/static/logs.js", "/static/settings.js", "/logs", "/settings", "/components", "/static/components.js", "/sites", "/sites/new", "/static/sites.js", "/static/add-site.js", "/tokens", "/static/tokens.js", "/databases", "/static/databases.js", "/sites/example.com/env", "/static/env.js", "/sites/example.com/deployments", "/static/deployments.js"} {
		if w := b.do("GET", p, nil); w.Code != http.StatusOK {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	fonts, _ := fs.ReadFile(staticFS, "static/ui/fonts.css")
	if strings.Contains(string(fonts), "http://") || strings.Contains(string(fonts), "https://") {
		t.Error("fonts.css must not reference remote hosts")
	}
	ui, _ := fs.ReadFile(staticFS, "static/ui/ui.css")
	if regexp.MustCompile(`url\(\s*['"]?https?:`).Match(ui) || strings.Contains(string(ui), "@import") {
		t.Error("ui.css must not load remote resources")
	}
	files, _ := fs.Glob(staticFS, "static/ui/fonts/*.woff2")
	if len(files) == 0 {
		t.Error("no font files embedded")
	}
}

func TestLoginPageHasWorkingFormFields(t *testing.T) {
	f := setup(t, false)
	w := f.browser().do("GET", "/login", nil)
	for _, want := range []string{`id="u"`, `id="p"`, `autocomplete="current-password"`, `id="c1"`, `/static/login.js`, `rel="stylesheet" href="/static/ui/ui.css"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("login page lacks %s", want)
		}
	}
}
