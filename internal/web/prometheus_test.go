package web

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// promSample is one parsed line of the text exposition format.
type promSample struct {
	name   string
	labels map[string]string
	value  float64
}

var (
	promNameRe  = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	promLabelRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// parseProm is a small strict parser for format 0.0.4: every sample needs a
// preceding TYPE, names and labels must be legal, no series appears twice.
func parseProm(t *testing.T, text string) []promSample {
	t.Helper()
	if !strings.HasSuffix(text, "\n") {
		t.Fatal("the output must end with a newline")
	}
	types := map[string]string{}
	helps := map[string]bool{}
	seen := map[string]bool{}
	var out []promSample
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		at := fmt.Sprintf("line %d %q", i+1, line)
		switch {
		case line == "":
			t.Fatalf("%s: empty line", at)
		case strings.HasPrefix(line, "# HELP "):
			f := strings.SplitN(line[7:], " ", 2)
			if len(f) != 2 || !promNameRe.MatchString(f[0]) {
				t.Fatalf("%s: bad HELP", at)
			}
			helps[f[0]] = true
		case strings.HasPrefix(line, "# TYPE "):
			f := strings.Fields(line[7:])
			if len(f) != 2 || !promNameRe.MatchString(f[0]) {
				t.Fatalf("%s: bad TYPE", at)
			}
			switch f[1] {
			case "gauge", "counter", "histogram", "summary", "untyped":
			default:
				t.Fatalf("%s: unknown type", at)
			}
			if _, dup := types[f[0]]; dup {
				t.Fatalf("%s: TYPE repeated", at)
			}
			types[f[0]] = f[1]
		case strings.HasPrefix(line, "#"):
			t.Fatalf("%s: unexpected comment", at)
		default:
			s := promSample{labels: map[string]string{}}
			rest := line
			if i := strings.IndexAny(rest, "{ "); i < 0 {
				t.Fatalf("%s: no value", at)
			} else {
				s.name = rest[:i]
				rest = rest[i:]
			}
			if !promNameRe.MatchString(s.name) {
				t.Fatalf("%s: bad metric name", at)
			}
			if strings.HasPrefix(rest, "{") {
				j := 1
				for {
					if rest[j] == '}' {
						j++
						break
					}
					eq := strings.IndexByte(rest[j:], '=')
					if eq < 0 || rest[j+eq+1] != '"' {
						t.Fatalf("%s: bad label", at)
					}
					ln := rest[j : j+eq]
					if !promLabelRe.MatchString(ln) {
						t.Fatalf("%s: bad label name %q", at, ln)
					}
					k := j + eq + 2
					var val strings.Builder
					for ; ; k++ {
						if k >= len(rest) {
							t.Fatalf("%s: unterminated label value", at)
						}
						c := rest[k]
						if c == '\\' {
							k++
							switch rest[k] {
							case '\\', '"':
								val.WriteByte(rest[k])
							case 'n':
								val.WriteByte('\n')
							default:
								t.Fatalf("%s: bad escape", at)
							}
							continue
						}
						if c == '"' {
							break
						}
						if c == '\n' {
							t.Fatalf("%s: raw newline", at)
						}
						val.WriteByte(c)
					}
					if _, dup := s.labels[ln]; dup {
						t.Fatalf("%s: label repeated", at)
					}
					s.labels[ln] = val.String()
					j = k + 1
					if rest[j] == ',' {
						j++
					}
				}
				rest = rest[j:]
			}
			if !strings.HasPrefix(rest, " ") {
				t.Fatalf("%s: missing space before value", at)
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
			if err != nil {
				t.Fatalf("%s: bad value: %v", at, err)
			}
			s.value = v
			if _, ok := types[s.name]; !ok {
				t.Fatalf("%s: sample without a TYPE line", at)
			}
			if !helps[s.name] {
				t.Fatalf("%s: sample without a HELP line", at)
			}
			key := s.name + fmt.Sprint(s.labels)
			if seen[key] {
				t.Fatalf("%s: series repeated", at)
			}
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}

func promFind(ss []promSample, name string, labels map[string]string) (promSample, bool) {
	for _, s := range ss {
		if s.name != name {
			continue
		}
		ok := true
		for k, v := range labels {
			ok = ok && s.labels[k] == v
		}
		if ok {
			return s, true
		}
	}
	return promSample{}, false
}

func promFixture(t *testing.T) (*fixture, string) {
	f := setup(t, false)
	f.agent.replies = map[string]string{
		"system.info":    `{"mem_total_kb":8000000,"mem_available_kb":2000000,"load":["1.50","1.00","0.50"],"uptime_seconds":1234,"net_rx":1000,"net_tx":2000}`,
		"site.list":      `{"sites":[{"domain":"a.example"},{"domain":"b.example"}]}`,
		"cert.list":      `{"certificates":[{"domain":"b.example","status":"ok","source":"letsencrypt","not_after":1801000000,"days_left":12},{"domain":"a\"x.example","status":"ok","source":"custom","not_after":1801000000,"days_left":-3},{"domain":"none.example","status":"none","not_after":0,"days_left":0}]}`,
		"component.list": `{"components":[{"id":"nginx","installed":true},{"id":"mariadb","installed":true},{"id":"redis","installed":false}]}`,
		"service.status": `{"service":"x","state":"active"}`,
	}
	oldDisk, oldCores := diskUsage, cpuCores
	diskUsage = func() (uint64, uint64, bool) { return 50, 200, true }
	cpuCores = func() int { return 2 }
	t.Cleanup(func() { diskUsage, cpuCores = oldDisk, oldCores })
	adm := f.browser()
	adm.signIn("owner")
	adm.reauth("owner")
	tok := adm.makeToken("prom", []string{"metrics:read"}, 30)
	return f, tok
}

func TestPrometheusIsOffUntilAnAdminTurnsItOn(t *testing.T) {
	f, tok := promFixture(t)
	if w := f.bearer("GET", "/api/v1/metrics/prometheus", tok, ""); w.Code != 404 {
		t.Fatalf("disabled endpoint: %d %s", w.Code, body(w))
	}
	// Only an administrator may switch it.
	op := f.browser()
	op.signIn("ops")
	if w := op.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": true}); w.Code != 403 {
		t.Fatalf("operator switched it: %d", w.Code)
	}
	adm := f.browser()
	adm.signIn("owner")
	adm.reauthed("owner")
	if w := adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": true}); w.Code != 200 {
		t.Fatalf("enable: %d %s", w.Code, body(w))
	}
	if w := f.bearer("GET", "/api/v1/metrics/prometheus", tok, ""); w.Code != 200 {
		t.Fatalf("enabled endpoint: %d %s", w.Code, body(w))
	}
	if w := adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": false}); w.Code != 200 {
		t.Fatal("disable")
	}
	if w := f.bearer("GET", "/api/v1/metrics/prometheus", tok, ""); w.Code != 404 {
		t.Fatalf("after disabling: %d", w.Code)
	}
}

func TestPrometheusOutputParsesAndHasTheExpectedSeries(t *testing.T) {
	f, tok := promFixture(t)
	adm := f.browser()
	adm.signIn("owner")
	adm.reauthed("owner")
	adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": true})
	f.s.alertSnap.set(alertState{cpuOn: true})
	w := f.bearer("GET", "/api/v1/metrics/prometheus", tok, "")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
	ss := parseProm(t, w.Body.String())
	want := map[string]float64{
		"josjis_cpu_cores": 2, "josjis_load1": 1.5, "josjis_cpu_load_ratio": 0.75, "josjis_memory_used_ratio": 0.75,
		"josjis_memory_total_bytes": 8000000 * 1024, "josjis_disk_used_ratio": 0.25, "josjis_network_receive_bytes_total": 1000,
		"josjis_network_transmit_bytes_total": 2000, "josjis_sites": 2, "josjis_agent_up": 1, "josjis_uptime_seconds": 1234,
	}
	for n, v := range want {
		s, ok := promFind(ss, n, nil)
		if !ok || s.value != v {
			t.Errorf("%s = %v (found %v), want %v", n, s.value, ok, v)
		}
	}
	if s, ok := promFind(ss, "josjis_certificate_days_left", map[string]string{"site": "b.example"}); !ok || s.value != 12 {
		t.Errorf("cert b.example: %v %v", s, ok)
	}
	// A hostile-looking label value survives the escaping round trip.
	if s, ok := promFind(ss, "josjis_certificate_days_left", map[string]string{"site": `a"x.example`}); !ok || s.value != -3 {
		t.Errorf("cert with a quote: %v %v", s, ok)
	}
	if _, ok := promFind(ss, "josjis_certificate_days_left", map[string]string{"site": "none.example"}); ok {
		t.Error("a site without a certificate must not be listed")
	}
	if s, ok := promFind(ss, "josjis_alert_firing", map[string]string{"alert": "cpu"}); !ok || s.value != 1 {
		t.Errorf("cpu alert: %v", s)
	}
	if s, ok := promFind(ss, "josjis_alert_firing", map[string]string{"alert": "memory"}); !ok || s.value != 0 {
		t.Errorf("memory alert: %v", s)
	}
	for _, svc := range []string{"nginx", "mariadb"} {
		if s, ok := promFind(ss, "josjis_service_up", map[string]string{"service": svc}); !ok || s.value != 1 {
			t.Errorf("service %s: %v", svc, s)
		}
	}
	if _, ok := promFind(ss, "josjis_service_up", map[string]string{"service": "redis"}); ok {
		t.Error("an uninstalled service must not be listed")
	}
	// Nothing secret or private beyond the above is in the text.
	for _, bad := range []string{"password", "secret", "token", "/home", "/etc"} {
		if strings.Contains(strings.ToLower(w.Body.String()), bad) {
			t.Errorf("output mentions %q", bad)
		}
	}
}

func TestPrometheusServiceDownAndAgentDown(t *testing.T) {
	f, tok := promFixture(t)
	adm := f.browser()
	adm.signIn("owner")
	adm.reauthed("owner")
	adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": true})
	f.agent.replies["service.status"] = `{"service":"x","state":"failed"}`
	ss := parseProm(t, f.bearer("GET", "/api/v1/metrics/prometheus", tok, "").Body.String())
	if s, ok := promFind(ss, "josjis_service_up", map[string]string{"service": "nginx"}); !ok || s.value != 0 {
		t.Errorf("failed service: %v", s)
	}
	f.s.prom.body = nil
	f.agent.err = fmt.Errorf("down")
	ss = parseProm(t, f.bearer("GET", "/api/v1/metrics/prometheus", tok, "").Body.String())
	if s, ok := promFind(ss, "josjis_agent_up", nil); !ok || s.value != 0 {
		t.Errorf("agent_up: %v", s)
	}
}

func TestMetricsTokenIsIsolated(t *testing.T) {
	f, tok := promFixture(t)
	adm := f.browser()
	adm.signIn("owner")
	adm.reauthed("owner")
	adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": true})

	// The token reaches nothing but the scrape route.
	for _, p := range [][2]string{
		{"GET", "/api/v1/metrics"}, {"GET", "/api/v1/metrics/alerts"}, {"GET", "/api/v1/system"}, {"GET", "/api/v1/sites"},
		{"GET", "/api/v1/certificates"}, {"GET", "/api/v1/services/nginx"}, {"POST", "/api/v1/services/nginx/restart"},
		{"GET", "/api/v1/me"}, {"GET", "/api/v1/audit"}, {"GET", "/api/v1/tokens"}, {"GET", "/api/v1/metrics/prometheus/settings"},
		{"PUT", "/api/v1/metrics/prometheus/settings"}, {"POST", "/api/v1/tokens"},
	} {
		payload := ""
		if p[0] != "GET" {
			payload = `{"enabled":false}`
		}
		if w := f.bearer(p[0], p[1], tok, payload); w.Code != 401 && w.Code != 403 {
			t.Errorf("%s %s reachable with a metrics token: %d", p[0], p[1], w.Code)
		}
	}
	if !f.s.promEnabled(t.Context()) {
		t.Fatal("the metrics token switched the endpoint off")
	}
	// Other tokens do not reach the scrape route.
	adm.reauth("owner")
	sys := adm.makeToken("sys", []string{"system:read", "sites:read", "services:read"}, 30)
	if w := f.bearer("GET", "/api/v1/metrics/prometheus", sys, ""); w.Code != 403 {
		t.Errorf("a system:read token scraped: %d", w.Code)
	}
	// A browser session does not reach it either, whatever its role.
	if w := adm.do("GET", "/api/v1/metrics/prometheus", nil); w.Code != 401 {
		t.Errorf("an admin session scraped: %d", w.Code)
	}
	// No credentials at all, and a bad token.
	if w := f.bearer("GET", "/api/v1/metrics/prometheus", "", ""); w.Code != 401 {
		t.Errorf("anonymous: %d", w.Code)
	}
	if w := f.bearer("GET", "/api/v1/metrics/prometheus", "jj_"+strings.Repeat("a", 43), ""); w.Code != 401 {
		t.Errorf("bad token: %d", w.Code)
	}
	// A signed-in admin's cookie plus a header that is not a valid token is refused.
	if w := adm.do("GET", "/api/v1/metrics/prometheus", nil, opts{headers: map[string]string{"Authorization": "Bearer jj_" + strings.Repeat("b", 43)}}); w.Code != 401 {
		t.Errorf("cookie with a bad token: %d", w.Code)
	}
}

func TestMetricsScopeCannotBeMixed(t *testing.T) {
	f := setup(t, false)
	adm := f.browser()
	adm.signIn("owner")
	adm.reauth("owner")
	if w := adm.do("POST", "/api/v1/tokens", map[string]any{"name": "mix", "scopes": []string{"metrics:read", "system:read"}}); w.Code != 400 {
		t.Errorf("mixed scopes: %d %s", w.Code, body(w))
	}
	if w := adm.do("POST", "/api/v1/tokens", map[string]any{"name": "lim", "scopes": []string{"metrics:read"}, "sites": []string{"a.example"}}); w.Code != 400 {
		t.Errorf("site limited: %d %s", w.Code, body(w))
	}
	if w := adm.do("POST", "/api/v1/tokens", map[string]any{"name": "ok", "scopes": []string{"metrics:read"}}); w.Code != 201 {
		t.Errorf("plain: %d %s", w.Code, body(w))
	}
}

// Opening the metrics endpoint or the public status page is an exposure and needs a fresh second factor;
// closing them does not.
func TestExposingSettingsNeedAFreshSecondFactor(t *testing.T) {
	f, _ := promFixture(t)
	adm := f.browser()
	adm.signIn("owner")
	if w := adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": true}); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("prometheus on without reauth: %d %s", w.Code, body(w))
	}
	if f.s.promEnabled(t.Context()) {
		t.Fatal("switched on without reauth")
	}
	if w := adm.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "T"}); w.Code != 403 {
		t.Fatalf("status page on without reauth: %d %s", w.Code, body(w))
	}
	if w := adm.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": false, "title": "T"}); w.Code != 200 {
		t.Fatalf("status page off needs no reauth: %d %s", w.Code, body(w))
	}
	if w := adm.do("PUT", "/api/v1/metrics/prometheus/settings", map[string]bool{"enabled": false}); w.Code != 200 {
		t.Fatalf("prometheus off needs no reauth: %d", w.Code)
	}
}
