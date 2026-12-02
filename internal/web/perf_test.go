package web

import (
	"strings"
	"testing"
	"time"
)

func TestPerfRoutesRolesAndTypedForwarding(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")
	base := "/api/v1/sites/blog.example.com"

	// Reads are for operators.
	if w := viewer.do("GET", base+"/perf", nil); w.Code != 403 {
		t.Fatalf("viewer read: %d", w.Code)
	}
	if w := op.do("GET", base+"/perf", nil); w.Code != 200 {
		t.Fatalf("operator read: %d %s", w.Code, body(w))
	}
	if w := op.do("GET", "/api/v1/sites/bad%20domain/perf", nil); w.Code != 404 {
		t.Fatalf("bad domain: %d", w.Code)
	}

	writes := []struct {
		path string
		body any
		want string
	}{
		{base + "/phpini", map[string]any{"display_errors": "on", "max_input_vars": 5000}, `site.phpini {"date_timezone":null,"display_errors":"on","domain":"blog.example.com","error_reporting":null,"max_input_time":null,"max_input_vars":5000,"opcache_enable":null,"session_gc_maxlifetime":null} by owner/admin`},
		{base + "/preset", map[string]any{"preset": "laravel"}, `site.preset {"domain":"blog.example.com","preset":"laravel"} by owner/admin`},
		{base + "/cache", map[string]any{"enabled": true, "ttl": 600}, `site.cache {"domain":"blog.example.com","enabled":true,"ttl":600} by owner/admin`},
		{base + "/cache/purge", nil, `site.cache.purge {"domain":"blog.example.com"} by owner/admin`},
	}
	for _, c := range writes {
		if w := op.do("POST", c.path, c.body); w.Code != 403 {
			t.Errorf("operator %s: %d", c.path, w.Code)
		}
		if w := viewer.do("POST", c.path, c.body); w.Code != 403 {
			t.Errorf("viewer %s: %d", c.path, w.Code)
		}
		if w := admin.do("POST", c.path, c.body); w.Code != 200 {
			t.Errorf("admin %s: %d %s", c.path, w.Code, body(w))
		}
		if !strings.Contains(f.agentCalls(), c.want) {
			t.Errorf("not forwarded as %s:\n%s", c.want, f.agentCalls())
		}
	}
	// Unknown fields (including sandbox settings) stop at the panel.
	for _, c := range []struct{ path, body string }{
		{base + "/phpini", `{"disable_functions":""}`},
		{base + "/phpini", `{"open_basedir":"/"}`},
		{base + "/phpini", `{"auto_prepend_file":"/tmp/x"}`},
		{base + "/phpini", `{"max_input_vars":"5000"}`},
		{base + "/preset", `{"preset":"laravel","root":"/etc"}`},
		{base + "/cache", `{"enabled":true,"path":"/etc"}`},
		{base + "/redis", `{"enabled":true,"host":"10.0.0.1"}`},
	} {
		if w := admin.do("POST", c.path, c.body); w.Code != 400 {
			t.Errorf("%s %s: %d", c.path, c.body, w.Code)
		}
	}
	if w := admin.do("POST", "/api/v1/sites/bad%20domain/cache", map[string]any{"enabled": true}); w.Code != 404 {
		t.Errorf("bad domain: %d", w.Code)
	}
}

func TestPerfRedisRunsAsATaskWithAFreshCode(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	path := "/api/v1/sites/blog.example.com/redis"
	if w := op.do("POST", path, map[string]any{"enabled": true}); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("POST", path, map[string]any{"enabled": true}); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("without a fresh code: %d %s", w.Code, body(w))
	}
	f.now2()
	if w := admin.do("POST", "/api/v1/auth/reauth", map[string]string{"code": f.code("owner", 0)}); w.Code != 200 {
		t.Fatalf("reauth: %d", w.Code)
	}
	w := admin.do("POST", path, map[string]any{"enabled": true})
	if w.Code != 202 {
		t.Fatalf("admin: %d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"ok"`) {
			break
		}
	}
	if !strings.Contains(f.agentCalls(), `wp.redis {"domain":"blog.example.com","enabled":true} by owner/admin`) {
		t.Fatalf("calls: %s", f.agentCalls())
	}
}
