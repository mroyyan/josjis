package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"josjis/internal/store"
)

type route struct {
	method, path, wrap string
	role               store.Role
}

// routesFromSource reads the real route table, so a route added tomorrow is
// covered by these checks without anyone remembering to list it.
func routesFromSource(t *testing.T) ([]route, string) {
	t.Helper()
	b, err := webSources()
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	re := regexp.MustCompile(`mux\.Handle\("([A-Z]+) (/api/[^"]*)", s\.(authed|api|public|artifactKey)\((?:store\.Role(\w+))?`)
	var out []route
	for _, m := range re.FindAllStringSubmatch(src, -1) {
		r := route{method: m[1], path: strings.NewReplacer("{domain}", "example.com", "{name}", "ops", "{id}", "1", "{file}", "x.jjbk", "{engine}", "mariadb", "{component}", "mariadb", "{service}", "nginx").Replace(m[2]), wrap: m[3]}
		r.path = regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(r.path, "x")
		switch m[4] {
		case "Admin":
			r.role = store.RoleAdmin
		case "Operator":
			r.role = store.RoleOperator
		case "Viewer":
			r.role = store.RoleViewer
		}
		out = append(out, r)
	}
	return out, src
}

func TestEveryAPIRouteIsGuarded(t *testing.T) {
	routes, src := routesFromSource(t)
	if len(routes) < 60 {
		t.Fatalf("only %d routes parsed; the pattern no longer matches server.go", len(routes))
	}
	// No API route may be registered in a way that skips the guards.
	for _, l := range strings.Split(src, "\n") {
		if strings.Contains(l, "HandleFunc(") && strings.Contains(l, `/api/v1`) {
			t.Errorf("an API route bypasses the guards: %s", strings.TrimSpace(l))
		}
		if strings.Contains(l, `mux.Handle("`) && strings.Contains(l, "/api/v1") && !strings.Contains(l, "s.authed(") && !strings.Contains(l, "s.api(") && !strings.Contains(l, "s.public(") && !strings.Contains(l, "s.artifactKey(") {
			t.Errorf("an API route has no guard: %s", strings.TrimSpace(l))
		}
	}
	public := map[string]bool{"/api/v1/auth/login": true, "/api/v1/auth/totp": true, "/api/v1/auth/recovery": true,
		"/api/v1/auth/passkey/options": true, "/api/v1/auth/passkey": true, "/api/v1/auth/passkey/login/options": true, "/api/v1/auth/passkey/login": true}
	for _, r := range routes {
		if r.wrap == "public" && !public[r.path] {
			t.Errorf("%s %s is reachable without signing in", r.method, r.path)
		}
	}
}

func TestEveryGuardedRouteRefusesAnonymousAndLowerRoles(t *testing.T) {
	f := setup(t, false)
	routes, _ := routesFromSource(t)
	anon := f.browser()
	viewer, operator := f.browser(), f.browser()
	viewer.signIn("reader")
	operator.signIn("ops")
	for _, r := range routes {
		if r.wrap == "public" {
			continue
		}
		if w := anon.do(r.method, r.path, nil); w.Code != 401 {
			t.Errorf("anonymous %s %s: %d", r.method, r.path, w.Code)
		}
		if r.wrap != "authed" {
			continue
		}
		if r.role == store.RoleAdmin || r.role == store.RoleOperator {
			if w := viewer.do(r.method, r.path, nil); w.Code != 403 {
				t.Errorf("viewer %s %s: %d", r.method, r.path, w.Code)
			}
		}
		if r.role == store.RoleAdmin {
			if w := operator.do(r.method, r.path, nil); w.Code != 403 {
				t.Errorf("operator %s %s: %d", r.method, r.path, w.Code)
			}
		}
	}
}

// State changing routes must carry the CSRF check: a signed-in browser that
// forgets the token is refused everywhere.
func TestEveryStateChangingRouteNeedsTheCSRFToken(t *testing.T) {
	f := setup(t, false)
	routes, _ := routesFromSource(t)
	b := f.browser()
	b.signIn("owner")
	good := b.csrf
	b.csrf = ""
	for _, r := range routes {
		if r.method == "GET" || r.wrap == "public" || r.wrap == "artifactKey" || r.path == "/api/v1/auth/logout" {
			continue
		}
		w := b.do(r.method, r.path, nil)
		if w.Code != 403 || !strings.Contains(body(w), "CSRF") {
			t.Errorf("%s %s without a token: %d %s", r.method, r.path, w.Code, body(w))
		}
	}
	b.csrf = good
}

// webSources is the text of every non-test Go file of this package, so routes added
// from files of their own (extraRoutes) are read like those in server.go.
func webSources() ([]byte, error) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		return nil, err
	}
	var all []byte
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		all = append(all, b...)
		all = append(all, '\n')
	}
	return all, nil
}
