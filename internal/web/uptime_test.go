package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/uptime"
)

type upFix struct {
	*fixture
	admin, op, viewer, anon *browser
	sent                    *[]sent
	mu                      *sync.Mutex
	result                  *uptime.Result
	checked                 *[]uptime.Target
}

func uptimeFixture(t *testing.T) *upFix {
	t.Helper()
	f := setup(t, false)
	f.agent.replies = map[string]string{"site.list": `{"sites":[{"domain":"blog.example.com","aliases":["www.blog.example.com"]}]}`}
	u := &upFix{fixture: f, admin: f.browser(), op: f.browser(), viewer: f.browser(), anon: f.browser(), sent: &[]sent{}, mu: &sync.Mutex{}, result: &uptime.Result{OK: true, Code: 200, Millis: 12}, checked: &[]uptime.Target{}}
	u.admin.signIn("owner")
	u.op.signIn("ops")
	u.viewer.signIn("reader")
	f.s.uptime.check = func(_ context.Context, tg uptime.Target) uptime.Result {
		u.mu.Lock()
		defer u.mu.Unlock()
		*u.checked = append(*u.checked, tg)
		return *u.result
	}
	old := uptimeNotify
	uptimeNotify = func(s *Server, event, subject, text string) {
		u.mu.Lock()
		*u.sent = append(*u.sent, sent{event, subject, text})
		u.mu.Unlock()
	}
	t.Cleanup(func() { uptimeNotify = old })
	return u
}

func (u *upFix) setResult(r uptime.Result) {
	u.mu.Lock()
	*u.result = r
	u.mu.Unlock()
}

func (u *upFix) events() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for _, s := range *u.sent {
		out = append(out, s.event)
	}
	return out
}

func goodMon() map[string]any {
	return map[string]any{"name": "Blog", "type": "http", "source": "site", "host": "blog.example.com", "scheme": "https", "path": "/", "interval": 5, "enabled": true, "public": true, "group": "Websites"}
}

func (u *upFix) add(m map[string]any) string {
	u.t.Helper()
	w := u.admin.do("POST", "/api/v1/uptime/monitors", m)
	if w.Code != 200 {
		u.t.Fatalf("add: %d %s", w.Code, body(w))
	}
	var out struct{ Monitor struct{ ID string } }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out.Monitor.ID
}

func (u *upFix) status(path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://"+host+path, nil)
	r.RemoteAddr = "203.0.113.9:4444"
	w := httptest.NewRecorder()
	u.h.ServeHTTP(w, r)
	return w
}

func TestUptimeRoutesRolesAndAudit(t *testing.T) {
	u := uptimeFixture(t)
	id := u.add(goodMon())
	type call struct {
		method, path string
		body         any
	}
	writes := []call{
		{"POST", "/api/v1/uptime/monitors", goodMon()},
		{"PUT", "/api/v1/uptime/monitors/" + id, goodMon()},
		{"DELETE", "/api/v1/uptime/monitors/" + id, nil},
		{"PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "T"}},
		{"POST", "/api/v1/uptime/incidents", map[string]any{"title": "x", "status": "investigating"}},
		{"PUT", "/api/v1/uptime/incidents/i00000000", map[string]any{"title": "x", "status": "resolved"}},
		{"DELETE", "/api/v1/uptime/incidents/i00000000", nil},
	}
	for _, c := range append(writes, call{"GET", "/api/v1/uptime", nil}, call{"POST", "/api/v1/uptime/monitors/" + id + "/check", nil}) {
		if w := u.anon.do(c.method, c.path, c.body); w.Code != 401 {
			t.Errorf("anonymous %s %s: %d", c.method, c.path, w.Code)
		}
	}
	if w := u.viewer.do("GET", "/api/v1/uptime", nil); w.Code != 403 {
		t.Errorf("viewer read: %d", w.Code)
	}
	if w := u.op.do("GET", "/api/v1/uptime", nil); w.Code != 200 {
		t.Errorf("operator read: %d", w.Code)
	}
	for _, c := range writes {
		if w := u.op.do(c.method, c.path, c.body); w.Code != 403 {
			t.Errorf("operator %s %s: %d", c.method, c.path, w.Code)
		}
	}
	if w := u.op.do("POST", "/api/v1/uptime/monitors/"+id+"/check", nil); w.Code != 200 {
		t.Errorf("operator check now: %d %s", w.Code, body(w))
	}
	// The read never carries anything an anonymous visitor should not see and is not cached.
	w := u.admin.do("GET", "/api/v1/uptime", nil)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("admin read: %d %v", w.Code, w.Header())
	}
	var got struct {
		Monitors []struct {
			ID, Status string
			Days       []any
			Checks     []any
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Monitors) != 1 || len(got.Monitors[0].Days) != 90 || got.Monitors[0].Status != "up" || len(got.Monitors[0].Checks) != 1 {
		t.Fatalf("read: %v %s", err, body(w))
	}
	list, _ := u.db.AuditList(context.Background(), 100)
	dump, _ := json.Marshal(list)
	for _, want := range []string{"uptime.monitor.add", "uptime.monitor.check"} {
		if !strings.Contains(string(dump), want) {
			t.Errorf("audit lacks %s", want)
		}
	}
}

func TestUptimeLimitedUsersAndOtherServersAreRefused(t *testing.T) {
	u := uptimeFixture(t)
	u.limit("ops", "blog.example.com")
	lim := u.browser()
	lim.signIn("ops")
	if w := lim.do("GET", "/api/v1/uptime", nil); w.Code != 403 {
		t.Errorf("a site-limited user reached the monitors: %d", w.Code)
	}
}

func TestUptimeMonitorValidationIsStrict(t *testing.T) {
	u := uptimeFixture(t)
	mut := func(k string, v any) map[string]any {
		m := goodMon()
		m[k] = v
		return m
	}
	bad := []map[string]any{
		mut("host", "127.0.0.1"), mut("host", "169.254.169.254"), mut("host", "localhost"), mut("host", "[::1]"),
		mut("host", "a.example.com:22"), mut("host", "a.example.com/x"), mut("host", "user@a.example.com"),
		mut("source", "host"), // blog.example.com is fine as a host; see below for the site check
		mut("name", "<script>alert(1)</script>"), mut("name", ""), mut("name", strings.Repeat("x", 61)),
		mut("interval", 0), mut("interval", 61), mut("interval", -5),
		mut("scheme", "gopher"), mut("scheme", "file"),
		mut("path", "/a b"), mut("path", "/\r\nX: y"), mut("path", "//evil"), mut("path", "x"),
		mut("expect_status", 99), mut("keyword", "a\x00"),
		mut("type", "icmp"), mut("unknown_field", 1), mut("port", 99999),
	}
	for i, m := range bad {
		if m["source"] == "host" && m["host"] == "blog.example.com" {
			continue // valid
		}
		if w := u.admin.do("POST", "/api/v1/uptime/monitors", m); w.Code != 400 {
			t.Errorf("#%d accepted %v: %d %s", i, m, w.Code, body(w))
		}
	}
	// A "site" monitor must be one of this server's sites (or aliases), never another host.
	if w := u.admin.do("POST", "/api/v1/uptime/monitors", mut("host", "other.example.org")); w.Code != 400 || !strings.Contains(body(w), "not a site") {
		t.Errorf("foreign host as a site: %d %s", w.Code, body(w))
	}
	if w := u.admin.do("POST", "/api/v1/uptime/monitors", mut("host", "www.blog.example.com")); w.Code != 200 {
		t.Errorf("alias: %d %s", w.Code, body(w))
	}
	// An explicit public host name is accepted as such.
	m := mut("host", "status.vendor.example.org")
	m["source"] = "host"
	if w := u.admin.do("POST", "/api/v1/uptime/monitors", m); w.Code != 200 {
		t.Errorf("public host: %d %s", w.Code, body(w))
	}
	// TCP needs a port and nothing else.
	tcp := map[string]any{"name": "SSH", "type": "tcp", "source": "host", "host": "ssh.example.org", "port": 22, "interval": 1}
	if w := u.admin.do("POST", "/api/v1/uptime/monitors", tcp); w.Code != 200 {
		t.Errorf("tcp: %d %s", w.Code, body(w))
	}
	tcp["path"] = "/x"
	if w := u.admin.do("POST", "/api/v1/uptime/monitors", tcp); w.Code != 400 {
		t.Errorf("tcp with path: %d", w.Code)
	}
	// Path tricks in the id never reach storage.
	if w := u.admin.do("DELETE", "/api/v1/uptime/monitors/..%2Fx", nil); w.Code != 404 {
		t.Errorf("bad id: %d", w.Code)
	}
	// Too many monitors.
	for i := 0; i < uptime.MaxMonitors; i++ {
		m := goodMon()
		m["name"] = "n"
		if w := u.admin.do("POST", "/api/v1/uptime/monitors", m); w.Code != 200 {
			if w.Code == 400 && strings.Contains(body(w), "too many") {
				return
			}
			t.Fatalf("add %d: %d %s", i, w.Code, body(w))
		}
	}
	t.Fatal("the monitor limit was never reached")
}

func TestUptimeSchedulerAlertsOnlyOnChanges(t *testing.T) {
	u := uptimeFixture(t)
	id := u.add(goodMon())
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	tick := func(min int) { u.s.uptimeTick(ctx, now.Add(time.Duration(min)*time.Minute)) }

	tick(0) // first check: up, nothing to say
	if len(u.events()) != 0 {
		t.Fatalf("alerts after the first success: %v", u.events())
	}
	tick(1) // not due yet (5 minute interval)
	if n := len(*u.checked); n != 1 {
		t.Fatalf("checked %d times", n)
	}
	u.setResult(uptime.Result{Err: "timed out", Millis: 10000})
	tick(5)
	if len(u.events()) != 0 {
		t.Fatalf("one failure must not alert: %v", u.events())
	}
	tick(10)
	tick(15)
	if ev := u.events(); len(ev) != 1 || ev[0] != "monitor.down" {
		t.Fatalf("after two failures: %v", ev)
	}
	if s := (*u.sent)[0]; s.subject != id || !strings.Contains(s.text, "Blog") || !strings.Contains(s.text, "timed out") {
		t.Fatalf("alert: %+v", s)
	}
	u.setResult(uptime.Result{OK: true, Code: 200, Millis: 30})
	tick(20)
	if ev := u.events(); len(ev) != 2 || ev[1] != "monitor.up" {
		t.Fatalf("after recovery: %v", ev)
	}
	cfg, st := u.s.loadUptime(ctx)
	ms := st[id]
	if ms == nil || ms.Status != "up" || len(ms.Checks) != 5 || len(cfg.Monitors) != 1 {
		t.Fatalf("state: %+v", ms)
	}
	// Daily results are in the read.
	day := ms.Days[uptime.DayKey(now.Add(20*time.Minute))]
	if day.N != 5 || day.Up != 2 {
		t.Fatalf("day %+v", day)
	}
}

func TestUptimeSiteThatDisappearedIsSkippedNotDown(t *testing.T) {
	u := uptimeFixture(t)
	id := u.add(goodMon())
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	u.agent.mu.Lock()
	u.agent.replies["site.list"] = `{"sites":[]}`
	u.agent.mu.Unlock()
	u.s.uptimeTick(ctx, now)
	_, st := u.s.loadUptime(ctx)
	if len(*u.checked) != 0 || st[id] == nil || st[id].Note == "" || len(st[id].Checks) != 0 {
		t.Fatalf("checked %d, state %+v", len(*u.checked), st[id])
	}
	// An agent that cannot answer is not a site being down either.
	u.agent.mu.Lock()
	u.agent.err = context.DeadlineExceeded
	u.agent.mu.Unlock()
	u.s.uptimeTick(ctx, now.Add(10*time.Minute))
	if len(*u.checked) != 0 || len(u.events()) != 0 {
		t.Fatal("a check was made or an alert sent while the site list was unknown")
	}
}

func TestUptimeEditChangesTargetResetsHistory(t *testing.T) {
	u := uptimeFixture(t)
	id := u.add(goodMon())
	ctx := context.Background()
	u.s.uptimeTick(ctx, time.Unix(1_800_000_000, 0))
	if _, st := u.s.loadUptime(ctx); st[id] == nil {
		t.Fatal("no state")
	}
	m := goodMon()
	m["name"] = "Renamed"
	if w := u.admin.do("PUT", "/api/v1/uptime/monitors/"+id, m); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, body(w))
	}
	if _, st := u.s.loadUptime(ctx); st[id] == nil {
		t.Fatal("history was dropped by a rename")
	}
	m["path"] = "/other"
	if w := u.admin.do("PUT", "/api/v1/uptime/monitors/"+id, m); w.Code != 200 {
		t.Fatalf("path: %d", w.Code)
	}
	if _, st := u.s.loadUptime(ctx); st[id] != nil {
		t.Fatal("history of another path was kept")
	}
	if w := u.admin.do("PUT", "/api/v1/uptime/monitors/m00000000", m); w.Code != 404 {
		t.Fatalf("unknown id: %d", w.Code)
	}
	if w := u.admin.do("DELETE", "/api/v1/uptime/monitors/"+id, nil); w.Code != 200 {
		t.Fatalf("delete: %d", w.Code)
	}
	if _, st := u.s.loadUptime(ctx); len(st) != 0 {
		t.Fatalf("state kept after delete: %v", st)
	}
}

func TestUptimeManualCheckIsRateLimited(t *testing.T) {
	u := uptimeFixture(t)
	id := u.add(goodMon())
	if w := u.admin.do("POST", "/api/v1/uptime/monitors/"+id+"/check", nil); w.Code != 200 {
		t.Fatalf("first: %d %s", w.Code, body(w))
	}
	if w := u.admin.do("POST", "/api/v1/uptime/monitors/"+id+"/check", nil); w.Code != 429 {
		t.Fatalf("second right away: %d", w.Code)
	}
	*u.now = u.now.Add(time.Minute)
	if w := u.admin.do("POST", "/api/v1/uptime/monitors/"+id+"/check", nil); w.Code != 200 {
		t.Fatalf("later: %d", w.Code)
	}
}

func TestStatusPageIsOffByDefault(t *testing.T) {
	u := uptimeFixture(t)
	u.add(goodMon())
	for _, p := range []string{"/status", "/status.json"} {
		w := u.status(p)
		if w.Code != 404 || strings.Contains(body(w), "Blog") || w.Header().Get("Cache-Control") == "" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s while off: %d %q %v", p, w.Code, body(w), w.Header())
		}
	}
	// Turning it on and off again closes it again at once.
	u.admin.reauthed("owner")
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "Acme status"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	if w := u.status("/status"); w.Code != 200 {
		t.Fatalf("on: %d", w.Code)
	}
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": false, "title": "Acme status"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	if w := u.status("/status"); w.Code != 404 {
		t.Fatalf("off again: %d", w.Code)
	}
}

// leak503 matches the result code 503 only where it is written as a code (HTTP 503, code 503,
// "code":503, status 503), never as digits inside a time or an identifier.
var leak503 = regexp.MustCompile(`(?i)\b(http|code|status)\b[^0-9a-z]{0,4}503\b`)

func TestStatusPageShowsOnlyWhatIsPublicAndLeaksNothing(t *testing.T) {
	u := uptimeFixture(t)
	pub := goodMon()
	pub["name"] = "Shop & \"co\" 'x'"
	pub["path"] = "/internal-health-path"
	pub["keyword"] = "SECRETKEYWORD"
	u.add(pub)
	priv := goodMon()
	priv["name"] = "Hidden admin tool"
	priv["public"] = false
	priv["source"] = "host"
	priv["host"] = "admin-tools.internal-corp.example.org"
	u.add(priv)
	off := goodMon()
	off["name"] = "Paused thing"
	off["enabled"] = false
	u.add(off)
	u.admin.reauthed("owner")
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "Acme", "intro": "We are small.\nSecond line."}); w.Code != 200 {
		t.Fatal(body(w))
	}
	if w := u.admin.do("POST", "/api/v1/uptime/incidents", map[string]any{"title": "Slow shop", "body": "We are looking.", "status": "investigating"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	u.setResult(uptime.Result{Err: "the connection was refused", Code: 503, Millis: 5})
	for i := 0; i < 2; i++ {
		u.s.uptimeTick(context.Background(), time.Now().Add(time.Duration(i)*10*time.Minute))
	}
	u.s.uptime.cacheAt = time.Time{}
	w := u.status("/status")
	page := body(w)
	if w.Code != 200 {
		t.Fatalf("status: %d", w.Code)
	}
	for _, want := range []string{"Acme", "We are small.", "Outage", "Major outage", "Slow shop", "Investigating", "Websites", "Shop &amp; "} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, bad := range []string{"blog.example.com", "internal-health-path", "SECRETKEYWORD", "Hidden admin", "internal-corp", "Paused", "refused", "https://", "127.0.0.1", "<script"} {
		if strings.Contains(page, bad) {
			t.Errorf("the public page leaks %q", bad)
		}
	}
	// The result code is looked for as a code, not as a bare number: times and random values on the
	// page can contain the digits 503 by chance.
	if leak503.MatchString(page) {
		t.Errorf("the public page leaks the result code: %q", leak503.FindString(page))
	}
	if len(strings.Split(page, `<li class="`)) != 91 {
		t.Errorf("expected 90 bars, got %d", len(strings.Split(page, `<li class="`))-1)
	}
	// Headers.
	h := w.Header()
	csp := h.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") || strings.Contains(csp, "script-src") || !strings.Contains(csp, "style-src 'sha256-") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP: %q", csp)
	}
	if cc := h.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control: %q", cc)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" || !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Errorf("headers: %v", h)
	}
	if strings.Contains(page, "<script") || strings.Contains(page, " style=") || strings.Contains(page, "onerror") {
		t.Error("the page has script or an inline style attribute")
	}
	// The JSON is as plain.
	j := u.status("/status.json")
	var out struct {
		Status     string
		Components []map[string]any
		Incidents  []map[string]any
	}
	if err := json.Unmarshal(j.Body.Bytes(), &out); err != nil || out.Status != "major" || len(out.Components) != 1 || len(out.Incidents) != 1 {
		t.Fatalf("json: %v %s", err, body(j))
	}
	for _, bad := range []string{"blog.example.com", "internal", "SECRETKEYWORD", "refused", "Hidden"} {
		if strings.Contains(body(j), bad) {
			t.Errorf("the JSON leaks %q", bad)
		}
	}
	if leak503.MatchString(body(j)) || strings.Contains(body(j), `"Code"`) || strings.Contains(body(j), `"code"`) {
		t.Errorf("the JSON leaks the result code: %s", body(j))
	}
	if !strings.Contains(j.Header().Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(j.Header().Get("Cache-Control"), "no-store") {
		t.Errorf("json headers: %v", j.Header())
	}
}

func TestStatusPageEscapesHostileIncidentText(t *testing.T) {
	u := uptimeFixture(t)
	// The API refuses angle brackets; a hostile value written straight into the
	// store (an older version, a restored backup) is still escaped on output.
	cfg := uptime.Config{
		Page:      uptime.StatusPage{Enabled: true, Title: `<img src=x onerror=alert(1)>`, Intro: `"><script>alert(2)</script>`},
		Monitors:  []uptime.Monitor{{ID: "m00000001", Name: `<svg/onload=alert(3)>`, Type: "tcp", Host: "a.example.org", Port: 1, Interval: 1, Enabled: true, Public: true, Group: `</h2><script>x</script>`}},
		Incidents: []uptime.Incident{{ID: "i00000001", Title: `<script>alert(4)</script>`, Body: `javascript:alert(5)<b>`, Status: "investigating", Created: time.Now().Unix(), Updated: time.Now().Unix()}},
	}
	if err := u.s.saveUptimeConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	page := body(u.status("/status"))
	for _, bad := range []string{"<script", "<img", "<svg", "<b>", `"><script`} {
		if strings.Contains(page, bad) {
			t.Errorf("unescaped %q in the page", bad)
		}
	}
	if !strings.Contains(page, "&lt;script&gt;alert(4)") {
		t.Errorf("the incident title is not shown escaped:\n%s", page)
	}
}

func TestStatusPageIsRateLimitedAndOnlyGET(t *testing.T) {
	u := uptimeFixture(t)
	u.admin.reauthed("owner")
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "T"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		r := httptest.NewRequest(m, "http://"+host+"/status", strings.NewReader("{}"))
		w := httptest.NewRecorder()
		u.h.ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
			t.Errorf("%s /status: %d", m, w.Code)
		}
	}
	limited := false
	for i := 0; i < 400; i++ {
		if u.status("/status").Code == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Error("the public page is not rate limited")
	}
	// Another address is not affected.
	r := httptest.NewRequest("GET", "http://"+host+"/status", nil)
	r.RemoteAddr = "198.51.100.7:1"
	w := httptest.NewRecorder()
	u.h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Errorf("another sender: %d", w.Code)
	}
}

func TestStatusPageRefusesUnknownHostsLikeTheRestOfThePanel(t *testing.T) {
	u := uptimeFixture(t)
	u.admin.reauthed("owner")
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "T"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	r := httptest.NewRequest("GET", "http://evil.example.org/status", nil)
	w := httptest.NewRecorder()
	u.h.ServeHTTP(w, r)
	if w.Code != 421 {
		t.Errorf("unknown host: %d", w.Code)
	}
}

func TestIncidentLifecycleAndValidation(t *testing.T) {
	u := uptimeFixture(t)
	w := u.admin.do("POST", "/api/v1/uptime/incidents", map[string]any{"title": "DB slow", "body": "line1\nline2", "status": "investigating"})
	if w.Code != 200 {
		t.Fatal(body(w))
	}
	var out struct{ Incident uptime.Incident }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	id := out.Incident.ID
	if !uptime.ValidIncidentID(id) || out.Incident.Resolved != 0 {
		t.Fatalf("incident: %+v", out.Incident)
	}
	if w := u.admin.do("PUT", "/api/v1/uptime/incidents/"+id, map[string]any{"title": "DB slow", "status": "resolved"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	var got struct{ Incidents []uptime.Incident }
	_ = json.Unmarshal(u.admin.do("GET", "/api/v1/uptime", nil).Body.Bytes(), &got)
	if len(got.Incidents) != 1 || got.Incidents[0].Resolved == 0 || got.Incidents[0].Status != "resolved" {
		t.Fatalf("after resolve: %+v", got.Incidents)
	}
	for _, bad := range []map[string]any{
		{"title": "", "status": "investigating"}, {"title": "<b>", "status": "investigating"}, {"title": "x", "status": "nope"},
		{"title": "x", "status": "resolved", "body": strings.Repeat("a", 1001)}, {"title": "x", "status": "resolved", "extra": 1},
	} {
		if w := u.admin.do("POST", "/api/v1/uptime/incidents", bad); w.Code != 400 {
			t.Errorf("accepted %v: %d", bad, w.Code)
		}
	}
	if w := u.admin.do("DELETE", "/api/v1/uptime/incidents/"+id, nil); w.Code != 200 {
		t.Fatal(body(w))
	}
	if w := u.admin.do("DELETE", "/api/v1/uptime/incidents/"+id, nil); w.Code != 404 {
		t.Fatalf("twice: %d", w.Code)
	}
	for i := 0; i < uptime.MaxIncidents; i++ {
		if w := u.admin.do("POST", "/api/v1/uptime/incidents", map[string]any{"title": "x", "status": "resolved"}); w.Code != 200 {
			t.Fatalf("incident %d: %d", i, w.Code)
		}
	}
	if w := u.admin.do("POST", "/api/v1/uptime/incidents", map[string]any{"title": "x", "status": "resolved"}); w.Code != 400 {
		t.Fatalf("beyond the limit: %d", w.Code)
	}
}
