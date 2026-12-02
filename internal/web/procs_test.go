package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"josjis/internal/store"
)

// featureRouteFiles are the files of this feature that add routes through
// extraRoutes; the route audit of server.go does not read them, so this does.
var featureRouteFiles = []string{"procs.go", "scans.go", "apps.go", "sftp.go"}

func featureRoutes(t *testing.T) []route {
	t.Helper()
	re := regexp.MustCompile(`mux\.Handle\("([A-Z]+) (/api/[^"]*)", s\.(authed|api|public)\((?:store\.Role(\w+))?`)
	var out []route
	for _, f := range featureRouteFiles {
		b, err := os.ReadFile(f)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "HandleFunc(") && strings.Contains(l, "/api/") {
				t.Errorf("%s: an API route bypasses the guards: %s", f, strings.TrimSpace(l))
			}
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			r := route{method: m[1], path: regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(strings.NewReplacer("{domain}", "example.com", "{id}", "0a1b2c3d", "{op}", "restart").Replace(m[2]), "x"), wrap: m[3]}
			switch m[4] {
			case "Admin":
				r.role = store.RoleAdmin
			case "Operator":
				r.role = store.RoleOperator
			case "Viewer":
				r.role = store.RoleViewer
			}
			if r.wrap == "public" {
				t.Errorf("%s %s is public", r.method, r.path)
			}
			if r.method != "GET" && r.role != store.RoleAdmin {
				t.Errorf("%s %s changes the server but is open to %s", r.method, r.path, r.role)
			}
			out = append(out, r)
		}
	}
	if len(out) < 7 {
		t.Fatalf("only %d routes parsed", len(out))
	}
	return out
}

func TestFeatureRoutesAreGuardedAndNeedCSRF(t *testing.T) {
	f := setup(t, false)
	routes := featureRoutes(t)
	anon, viewer, operator, admin := f.browser(), f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	operator.signIn("ops")
	admin.signIn("owner")
	for _, r := range routes {
		if w := anon.do(r.method, r.path, nil); w.Code != 401 {
			t.Errorf("anonymous %s %s: %d", r.method, r.path, w.Code)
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
		if r.method != "GET" {
			good := admin.csrf
			admin.csrf = ""
			if w := admin.do(r.method, r.path, nil); w.Code != 403 || !strings.Contains(body(w), "CSRF") {
				t.Errorf("%s %s without a CSRF token: %d", r.method, r.path, w.Code)
			}
			admin.csrf = good
		}
	}
}

func TestProcessRoutesCallTheAgentWithTheSiteFromThePath(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	base := "/api/v1/sites/blog.example.com/processes"
	if w := b.do("POST", base, map[string]any{"name": "Queue", "script": "q.php", "args": []string{"--x"}, "memory": 128, "enabled": true}); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, body(w))
	}
	if w := b.do("POST", base, map[string]any{"name": "Queue", "domain": "other.example.com"}); w.Code != 400 {
		t.Errorf("an extra field was accepted: %d", w.Code)
	}
	if w := b.do("POST", base+"/0a1b2c3d/restart", nil); w.Code != 200 {
		t.Fatalf("control: %d %s", w.Code, body(w))
	}
	if w := b.do("POST", base+"/0a1b2c3d/kill", nil); w.Code != 404 {
		t.Errorf("an unknown operation: %d", w.Code)
	}
	if w := b.do("GET", base+"/0a1b2c3d/log?lines=abc", nil); w.Code != 400 {
		t.Errorf("lines: %d", w.Code)
	}
	if w := b.do("GET", base+"/0a1b2c3d/log?lines=20", nil); w.Code != 200 {
		t.Errorf("log: %d", w.Code)
	}
	if w := b.do("DELETE", base+"/0a1b2c3d", nil); w.Code != 200 {
		t.Errorf("delete: %d", w.Code)
	}
	got := strings.Join(f.agent.calls, "\n")
	for _, want := range []string{
		`proc.save {"args":["--x"],"domain":"blog.example.com","enabled":true,"id":"","memory":128,"name":"Queue","script":"q.php"} by owner/admin`,
		`proc.control {"domain":"blog.example.com","id":"0a1b2c3d","op":"restart"} by owner/admin`,
		`proc.log {"domain":"blog.example.com","id":"0a1b2c3d","lines":20} by owner/admin`,
		`proc.delete {"domain":"blog.example.com","id":"0a1b2c3d"} by owner/admin`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing call %s\n%s", want, got)
		}
	}
	if strings.Contains(got, "kill") {
		t.Error("an unknown operation reached the agent")
	}
}
