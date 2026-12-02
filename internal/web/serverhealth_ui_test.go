package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The Monitoring and Server pages are generated (tools/pages/serverhealth.mjs);
// they are checked like the other pages once they exist.
func TestServerHealthPagesFollowTheCSP(t *testing.T) {
	inline := []*regexp.Regexp{
		regexp.MustCompile(`(?is)<script(\s[^>]*)?>[^<]`),
		regexp.MustCompile(`(?is)<style`),
		regexp.MustCompile(`(?i)\sstyle\s*=`),
		regexp.MustCompile(`(?i)\son[a-z]+\s*=`),
		regexp.MustCompile(`(?i)href\s*=\s*"javascript:`),
	}
	for _, name := range []string{"monitoring.html", "server.html"} {
		b, err := fs.ReadFile(staticFS, "static/"+name)
		if err != nil {
			t.Skipf("%s is not generated yet (run make ui)", name)
		}
		for _, re := range inline {
			if re.Match(b) {
				t.Errorf("%s matches %v", name, re)
			}
		}
		for _, s := range []string{"/static/util.js", "/static/router.js"} {
			if !strings.Contains(string(b), s) {
				t.Errorf("%s does not load %s", name, s)
			}
		}
	}
	for _, js := range []string{"monitoring.js", "serverops.js"} {
		b, err := fs.ReadFile(staticFS, "static/"+js)
		if err != nil {
			t.Skipf("%s is not generated yet", js)
		}
		// Text goes in with textContent; no markup is built from data.
		for _, bad := range []string{"innerHTML", "insertAdjacentHTML", "eval(", "new Function", "setAttribute('style'", "document.write"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s uses %s", js, bad)
			}
		}
	}
}
