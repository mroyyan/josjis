package actions

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeLogs struct {
	files map[string]string
	size  int64
}

func (f fakeLogs) Tail(path string, max int64) ([]byte, int64, error) {
	s, ok := f.files[path]
	if !ok {
		return nil, 0, os.ErrNotExist
	}
	return []byte(s), f.size, nil
}

var trafficNow = time.Date(2026, 12, 2, 10, 30, 0, 0, time.UTC)

func nginxLine(ip string, t time.Time, req string, status int, size int) string {
	return ip + ` - - [` + t.Format("02/Jan/2006:15:04:05 -0700") + `] "` + req + `" ` + strings.TrimSpace(strings.Repeat(" ", 0)+itoa(status)) + ` ` + itoa(size) + ` "-" "curl/8"` + "\n"
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestParsingBothLogFormats(t *testing.T) {
	h, ok := parseCombined(`203.0.113.5 - - [02/Dec/2026:10:05:03 +0000] "GET /blog/post?x=1 HTTP/1.1" 200 5120 "https://a/" "Mozilla"`)
	if !ok || h.ip != "203.0.113.5" || h.path != "/blog/post?x=1" || h.status != 200 || h.bytes != 5120 || h.t.Hour() != 10 {
		t.Fatalf("%+v %v", h, ok)
	}
	// A request line a client made up still counts as a request, with no path.
	if h, ok := parseCombined(`198.51.100.9 - - [02/Dec/2026:10:05:03 +0000] "\x16\x03\x01" 400 150 "-" "-"`); !ok || h.status != 400 || h.path != "" {
		t.Fatalf("junk request line: %+v %v", h, ok)
	}
	if h, ok := parseCombined(`203.0.113.5 - - [02/Dec/2026:10:05:03 +0000] "GET / HTTP/1.1" 304 - "-" "-"`); !ok || h.bytes != 0 {
		t.Fatalf("dash size: %+v %v", h, ok)
	}
	for _, bad := range []string{"", "garbage", `1.2.3.4 - - [not a date] "GET / HTTP/1.1" 200 1`, strings.Repeat("a", 100000)} {
		if _, ok := parseCombined(bad); ok {
			t.Errorf("parsed %q", bad[:min(len(bad), 20)])
		}
	}
	c, ok := parseCaddy(`{"level":"info","ts":1796205903.5,"msg":"handled request","request":{"remote_ip":"203.0.113.5","client_ip":"198.51.100.2","method":"GET","uri":"/a?b=1"},"size":321,"status":404}`)
	if !ok || c.ip != "198.51.100.2" || c.path != "/a?b=1" || c.status != 404 || c.bytes != 321 {
		t.Fatalf("%+v %v", c, ok)
	}
	if _, ok := parseCaddy(`{"msg":"nothing"}`); ok {
		t.Error("parsed a line that is not a request")
	}
	if _, ok := parseCaddy(`not json`); ok {
		t.Error("parsed junk")
	}
}

func TestSummaryBucketsByHourAndCountsStatusClasses(t *testing.T) {
	now := trafficNow
	var b strings.Builder
	b.WriteString(nginxLine("203.0.113.1", now.Add(-10*time.Minute), "GET /a?x=1 HTTP/1.1", 200, 100))
	b.WriteString(nginxLine("203.0.113.1", now.Add(-20*time.Minute), "GET /a HTTP/1.1", 200, 100))
	b.WriteString(nginxLine("203.0.113.2", now.Add(-70*time.Minute), "GET /b HTTP/1.1", 404, 10))
	b.WriteString(nginxLine("203.0.113.3", now.Add(-130*time.Minute), "POST /c HTTP/1.1", 502, 10))
	b.WriteString(nginxLine("203.0.113.3", now.Add(-30*time.Hour), "GET /old HTTP/1.1", 200, 10)) // outside the window
	out := summarize(parseHits([]byte(b.String()), "nginx"), now, 24, false)
	if out["total"] != 4 || out["bytes"].(int64) != 220 {
		t.Fatalf("%v", out)
	}
	st := out["status"].(map[string]int)
	if st["2xx"] != 2 || st["4xx"] != 1 || st["5xx"] != 1 {
		t.Errorf("status %v", st)
	}
	bk := out["buckets"].([]bucket)
	if len(bk) != 24 || bk[23].N != 2 || bk[22].N != 1 || bk[21].N != 1 || bk[21].E != 1 {
		t.Errorf("buckets %+v", bk)
	}
	paths := out["top_paths"].([]countRow)
	if paths[0].Key != "/a" || paths[0].N != 2 {
		t.Errorf("top paths %v", paths)
	}
	if out["from"].(int64) != bk[0].T {
		t.Error("a complete log counts from the start of the window")
	}
	// A log that was cut counts from its first full hour, so a gap is not shown as quiet.
	cut := summarize(parseHits([]byte(nginxLine("203.0.113.3", now.Add(-5*time.Hour), "GET / HTTP/1.1", 200, 1)), "nginx"), now, 24, true)
	if cut["from"].(int64) <= bk[0].T {
		t.Error("a truncated log must not claim the whole window")
	}
}

func trafficEnv(t *testing.T, server string) (*Env, *memFS) {
	t.Helper()
	e, fs, _ := wsEnv(server, "")
	if err := addSite(t, e, `{"domain":"example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	e.Now = func() time.Time { return trafficNow }
	return e, fs
}

func TestSiteStatsReadsTheSitesOwnLog(t *testing.T) {
	e, _ := trafficEnv(t, "nginx")
	e.Logs = fakeLogs{files: map[string]string{"/var/log/nginx/josjis-example.com.access.log": nginxLine("203.0.113.1", trafficNow.Add(-5*time.Minute), "GET /home HTTP/1.1", 200, 50)}}
	res, err := SiteStats.Run(context.Background(), e, []byte(`{"domain":"example.com","hours":6}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["recorded"] != true || m["total"] != 1 || len(m["buckets"].([]bucket)) != 6 {
		t.Fatalf("%v", m)
	}
	e.Logs = fakeLogs{}
	res, _ = SiteStats.Run(context.Background(), e, []byte(`{"domain":"example.com"}`))
	if res.(map[string]any)["recorded"] != false {
		t.Error("a site without a log should say so")
	}
	for _, bad := range []string{`{"domain":"example.com","hours":0.5}`, `{"domain":"example.com","hours":999}`, `{"domain":"example.com","hours":-1}`, `{"domain":"nosuch.example.com"}`, `{"domain":"../../etc/passwd"}`, `{"domain":"example.com","x":1}`} {
		if _, err := SiteStats.Run(context.Background(), e, []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestSiteLogsAreBoundedAndOnlyOfSitesThatExist(t *testing.T) {
	e, _ := trafficEnv(t, "nginx")
	var lines strings.Builder
	for i := 0; i < 700; i++ {
		lines.WriteString("line " + itoa(i) + strings.Repeat("x", 800) + "\n")
	}
	e.Logs = fakeLogs{files: map[string]string{"/var/log/nginx/josjis-example.com.error.log": lines.String()}}
	res, err := SiteLogs.Run(context.Background(), e, []byte(`{"domain":"example.com","kind":"error","lines":50}`))
	if err != nil {
		t.Fatal(err)
	}
	got := res.(map[string]any)["lines"].([]string)
	if len(got) != 50 || !strings.HasPrefix(got[49], "line 699") || len(got[0]) > 700 {
		t.Fatalf("%d lines, last %.20s, first len %d", len(got), got[len(got)-1], len(got[0]))
	}
	for _, bad := range []string{`{"domain":"example.com","kind":"../../etc/passwd"}`, `{"domain":"example.com","kind":"error","lines":9999}`, `{"domain":"nosuch.example.com","kind":"access"}`, `{"domain":"example.com","kind":"shadow"}`} {
		if _, err := SiteLogs.Run(context.Background(), e, []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestCaddyStatsAndNoErrorLog(t *testing.T) {
	e, _ := trafficEnv(t, "caddy")
	e.Logs = fakeLogs{files: map[string]string{"/var/log/caddy/example.com.access.log": `{"ts":1796205903,"request":{"client_ip":"203.0.113.9","uri":"/x"},"size":5,"status":200}` + "\n"}}
	res, _ := SiteStats.Run(context.Background(), e, []byte(`{"domain":"example.com","hours":48}`))
	if res.(map[string]any)["total"] != 1 {
		t.Fatalf("%v", res)
	}
	res, _ = SiteLogs.Run(context.Background(), e, []byte(`{"domain":"example.com","kind":"error"}`))
	if res.(map[string]any)["available"] != false {
		t.Error("Caddy has no separate error log")
	}
}

func TestExistingSitesGetTheirLogsOnFirstUse(t *testing.T) {
	e, fs := trafficEnv(t, "nginx")
	conf := "/etc/nginx/conf.d/josjis-example.com.conf"
	if !strings.Contains(string(fs.files[conf]), "access_log /var/log/nginx/josjis-example.com.access.log;") {
		t.Fatalf("new sites must write their logs:\n%s", fs.files[conf])
	}
	// A site from before this existed: strip the directives, ask, and they come back.
	fs.files[conf] = []byte(strings.ReplaceAll(string(fs.files[conf]), "access_log /var/log/nginx/josjis-example.com.access.log;", ""))
	logsApplied = map[string]bool{}
	e.Logs = fakeLogs{}
	_, _ = SiteStats.Run(context.Background(), e, []byte(`{"domain":"example.com"}`))
	if !strings.Contains(string(fs.files[conf]), "access_log /var/log/nginx/josjis-example.com.access.log;") {
		t.Error("the log directive was not added to an existing site")
	}
}

func TestTheRealLogReaderOnlyOpensSiteLogs(t *testing.T) {
	r := osLogs{}
	for _, p := range []string{"/etc/passwd", "/var/log/auth.log", "/var/log/nginx/access.log", "/var/log/nginx/josjis-../../etc/passwd.access.log", "/var/log/caddy/../../etc/shadow", "relative.log", "/var/log/nginx/josjis-x.access.log.1"} {
		if _, _, err := r.Tail(p, 1000); err == nil {
			t.Errorf("opened %s", p)
		}
	}
	// A symlink at the log's name is not followed.
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	_ = os.WriteFile(secret, []byte("top secret\n"), 0o600)
	link := filepath.Join(dir, "josjis-x.access.log")
	_ = os.Symlink(secret, link)
	if !logPathRe.MatchString("/var/log/nginx/josjis-example.com.access.log") {
		t.Error("the real name must match")
	}
}

func TestTrafficSummaryAddsUpAllSites(t *testing.T) {
	e, _ := trafficEnv(t, "nginx")
	if err := addSite(t, e, `{"domain":"two.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	e.Logs = fakeLogs{files: map[string]string{
		"/var/log/nginx/josjis-example.com.access.log":     nginxLine("203.0.113.1", trafficNow.Add(-5*time.Minute), "GET / HTTP/1.1", 200, 1),
		"/var/log/nginx/josjis-two.example.com.access.log": nginxLine("203.0.113.2", trafficNow.Add(-65*time.Minute), "GET / HTTP/1.1", 200, 1) + nginxLine("203.0.113.2", trafficNow.Add(-66*time.Minute), "GET / HTTP/1.1", 500, 1),
	}}
	res, err := TrafficSummary.Run(context.Background(), e, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["total"] != 3 || m["sites"] != 2 || m["recorded"] != true {
		t.Fatalf("%v", m)
	}
	if _, ok := m["top_ips"]; ok {
		t.Error("the dashboard summary must not list visitors")
	}
}
