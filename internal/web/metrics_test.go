package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"josjis/internal/store"
)

func fakeDisk(t *testing.T, used, total uint64) {
	old, oldCores := diskUsage, cpuCores
	diskUsage = func() (uint64, uint64, bool) { return used, total, true }
	cpuCores = func() int { return 2 }
	t.Cleanup(func() { diskUsage, cpuCores = old, oldCores })
}

func setInfo(f *fixture, load string, rx, tx uint64) {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	if f.agent.replies == nil {
		f.agent.replies = map[string]string{}
	}
	f.agent.replies["system.info"] = fmt.Sprintf(`{"mem_total_kb":1000000,"mem_available_kb":250000,"load":["%s","0.5","0.4"],"net_rx":%d,"net_tx":%d}`, load, rx, tx)
}

func TestSamplerStoresRatesAndPrunesWithAFakeClock(t *testing.T) {
	f := setup(t, false)
	fakeDisk(t, 30, 100)
	ctx := context.Background()
	sm := &sampler{}
	// An old sample that must be pruned, and one just inside the window.
	old := f.now.Add(-store.MetricsRetention - time.Minute).Unix()
	keep := f.now.Add(-store.MetricsRetention + time.Hour).Unix()
	for _, ts := range []int64{old, keep} {
		if err := f.db.AddMetric(ctx, store.Metric{TS: ts, CPU: 1, RX: -1, TX: -1}); err != nil {
			t.Fatal(err)
		}
	}
	setInfo(f, "1.00", 1000, 500)
	if !f.s.sampleOnce(ctx, sm) {
		t.Fatal("sample failed")
	}
	*f.now = f.now.Add(time.Minute)
	setInfo(f, "3.00", 1000+60*100, 500+60*10)
	f.s.sampleOnce(ctx, sm)
	// A counter reset (reboot) must not produce a huge or negative speed.
	*f.now = f.now.Add(time.Minute)
	setInfo(f, "0.50", 10, 10)
	f.s.sampleOnce(ctx, sm)

	ms, err := f.db.MetricsSince(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 4 || ms[0].TS != keep {
		t.Fatalf("want the old sample pruned: %+v", ms)
	}
	a, b, c := ms[1], ms[2], ms[3]
	if a.RX != -1 || a.CPU != 500 || a.Mem != 750 || a.Disk != 300 || a.Load != 100 {
		t.Fatalf("first sample %+v", a)
	}
	if b.RX != 100 || b.TX != 10 || b.CPU != 1500 {
		t.Fatalf("second sample %+v", b)
	}
	if c.RX != -1 || c.TX != -1 {
		t.Fatalf("after a counter reset %+v", c)
	}
	// The agent is asked as a viewer, never with a second factor.
	for _, call := range f.agent.calls {
		if !strings.HasPrefix(call, "system.info null by monitor/viewer") {
			t.Fatalf("call %s", call)
		}
	}
}

func TestSamplerSurvivesBadAnswers(t *testing.T) {
	f := setup(t, false)
	fakeDisk(t, 1, 0)
	sm := &sampler{}
	for _, reply := range []string{`not json`, `{"load":["-5"],"mem_total_kb":-1,"mem_available_kb":5}`, `{"load":["NaN"],"mem_total_kb":10,"mem_available_kb":50}`, `{"load":["1e308"]}`, `{}`} {
		f.agent.replies = map[string]string{"system.info": reply}
		f.s.sampleOnce(context.Background(), sm)
		*f.now = f.now.Add(time.Minute)
	}
	ms, _ := f.db.MetricsSince(context.Background(), 0)
	for _, m := range ms {
		if m.CPU < 0 || m.CPU > 1e7 || m.Mem < 0 || m.Mem > 1000 || m.Disk != 0 {
			t.Fatalf("stored a nonsense sample %+v", m)
		}
	}
}

func TestDownsampleKeepsAtMostMaxPointsAndAverages(t *testing.T) {
	var ms []store.Metric
	from := int64(1_000_000_020)
	to := from + 14*24*3600
	for ts := from; ts < to; ts += 60 {
		ms = append(ms, store.Metric{TS: ts, CPU: 100, Mem: 200, Disk: 300, Load: 10, RX: 1000, TX: -1})
	}
	step, pts := downsample(ms, from, to, 300)
	if len(pts) > 300 || len(pts) < 290 || step%60 != 0 {
		t.Fatalf("%d points, step %d", len(pts), step)
	}
	if pts[0].CPU != 100 || pts[0].Mem != 200 || pts[0].RX != -1 {
		t.Fatalf("average %+v", pts[0])
	}
	// One hour: no averaging needed, every minute is a point.
	step, pts = downsample(ms[:60], from, from+3600, 300)
	if step != 60 || len(pts) != 60 {
		t.Fatalf("1h: step %d, %d points", step, len(pts))
	}
	// A gap stays a gap; samples outside the window are ignored.
	gap := []store.Metric{{TS: from, CPU: 1, RX: 5, TX: 5}, {TS: from + 1800, CPU: 3, RX: 7, TX: 9}, {TS: from - 60, CPU: 99}, {TS: from + 3600, CPU: 99}}
	_, pts = downsample(gap, from, from+3600, 300)
	if len(pts) != 2 || pts[1].TS != from+1800 || pts[1].RX != 7 {
		t.Fatalf("gap %+v", pts)
	}
	if _, pts = downsample(nil, from, from, 300); len(pts) != 0 {
		t.Fatal("empty")
	}
}

func TestAlertsHaveHysteresisAndAreRaisedOnce(t *testing.T) {
	c := alertConfig{CPUPercent: 80, CPUMinutes: 3, MemPercent: 90, DiskPercent: 85}
	var a alertState
	run := func(cpu, mem, disk int64) []string {
		var out []string
		for _, e := range a.step(store.Metric{CPU: cpu * 10, Mem: mem * 10, Disk: disk * 10}, c, 2) {
			out = append(out, e.event+":"+e.subject)
		}
		return out
	}
	seq := []struct {
		cpu, mem, disk int64
		want           string
	}{
		{90, 10, 10, ""},
		{90, 10, 10, ""},
		{50, 10, 10, ""}, // broken run: start again
		{90, 10, 10, ""},
		{90, 10, 10, ""},
		{95, 10, 10, "metric.cpu:high"},
		{95, 10, 10, ""}, // raised once only
		{75, 10, 10, ""}, // below threshold but inside the margin: stays raised
		{85, 10, 10, ""},
		{71, 10, 10, "metric.cpu:normal"},
		{71, 95, 86, "metric.disk:high"},
		{71, 95, 86, ""},
		{71, 95, 86, "metric.memory:high"},
		{71, 85, 84, ""}, // memory 85 is within the 9-point margin of 90; disk inside its 8-point margin
		{71, 80, 76, "metric.memory:normal metric.disk:normal"},
	}
	for i, s := range seq {
		if got := strings.Join(run(s.cpu, s.mem, s.disk), " "); got != s.want {
			t.Fatalf("step %d (%d/%d/%d): got %q, want %q", i, s.cpu, s.mem, s.disk, got, s.want)
		}
	}
	// Turning an alert off clears it silently.
	run(100, 100, 100)
	run(100, 100, 100)
	run(100, 100, 100)
	c = alertConfig{CPUMinutes: 1}
	if got := run(100, 100, 100); len(got) != 0 {
		t.Fatalf("off: %v", got)
	}
}

func TestAlertSettingsValidation(t *testing.T) {
	f := setup(t, false)
	admin, ops, reader := f.browser(), f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	reader.signIn("reader")
	good := map[string]int{"cpu_percent": 150, "cpu_minutes": 5, "mem_percent": 80, "disk_percent": 0}
	if w := ops.do("POST", "/api/v1/metrics/alerts", good); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := reader.do("GET", "/api/v1/metrics/alerts", nil); w.Code != 200 || !strings.Contains(body(w), `"cpu_percent":90`) {
		t.Fatalf("defaults: %d %s", w.Code, body(w))
	}
	for _, bad := range []string{
		`{"cpu_percent":5,"cpu_minutes":5,"mem_percent":80,"disk_percent":0}`,
		`{"cpu_percent":90,"cpu_minutes":0,"mem_percent":80,"disk_percent":0}`,
		`{"cpu_percent":90,"cpu_minutes":61,"mem_percent":80,"disk_percent":0}`,
		`{"cpu_percent":90,"cpu_minutes":5,"mem_percent":100,"disk_percent":0}`,
		`{"cpu_percent":90,"cpu_minutes":5,"mem_percent":80,"disk_percent":-1}`,
		`{"cpu_percent":90,"cpu_minutes":5,"mem_percent":80,"disk_percent":"9"}`,
		`{"cpu_percent":90,"cpu_minutes":5,"mem_percent":80,"disk_percent":0,"x":1}`,
		`{"cpu_percent":1e999}`,
		`[]`,
	} {
		if w := admin.do("POST", "/api/v1/metrics/alerts", bad); w.Code != 400 {
			t.Errorf("%s accepted: %d", bad, w.Code)
		}
	}
	if w := admin.do("POST", "/api/v1/metrics/alerts", good); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, body(w))
	}
	if w := reader.do("GET", "/api/v1/metrics/alerts", nil); !strings.Contains(body(w), `"cpu_percent":150`) {
		t.Fatalf("not saved: %s", body(w))
	}
	if c := f.s.loadAlerts(context.Background()); c.CPUPercent != 150 || c.CPUMinutes != 5 {
		t.Fatalf("%+v", c)
	}
	// A broken stored value falls back to the defaults instead of turning alerts off.
	_ = f.db.SetSetting(context.Background(), metricAlertsKey, []byte(`{"cpu_percent":-3}`))
	if c := f.s.loadAlerts(context.Background()); c != defaultAlerts {
		t.Fatalf("%+v", c)
	}
}

func TestMetricsAPI(t *testing.T) {
	f := setup(t, false)
	fakeDisk(t, 1, 2)
	ctx := context.Background()
	now := f.now.Unix()
	for i := int64(0); i < 200; i++ {
		_ = f.db.AddMetric(ctx, store.Metric{TS: now - i*60, CPU: 10, RX: -1, TX: -1})
	}
	anon, reader := f.browser(), f.browser()
	reader.signIn("reader")
	if w := anon.do("GET", "/api/v1/metrics", nil); w.Code != 401 {
		t.Fatalf("anonymous: %d", w.Code)
	}
	for _, q := range []string{"0", "337", "-1", "abc", "1.5", "0001", "99999999999999999999", "1%00"} {
		if w := reader.do("GET", "/api/v1/metrics?hours="+q, nil); w.Code != 400 {
			t.Errorf("hours=%s: %d", q, w.Code)
		}
	}
	for _, h := range []string{"1", "24", "168", "336"} {
		w := reader.do("GET", "/api/v1/metrics?hours="+h, nil)
		var out struct {
			Points []store.Metric `json:"points"`
			Step   int64          `json:"step"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Points) == 0 || len(out.Points) > maxMetricPoints {
			t.Fatalf("hours=%s: %d %d points", h, w.Code, len(out.Points))
		}
	}
	// A token with system:read may read; the alert settings cannot be changed with a token at all.
	if w := reader.do("GET", "/api/v1/metrics", nil); !strings.Contains(body(w), `"step":60`) {
		t.Fatalf("%s", body(w))
	}
}

func TestMetricsAlertsAreSentThroughTheNotifier(t *testing.T) {
	f := setup(t, false)
	h := f.hook()
	fakeDisk(t, 99, 100)
	_ = f.db.SetSetting(context.Background(), metricAlertsKey, []byte(`{"cpu_percent":50,"cpu_minutes":1,"mem_percent":0,"disk_percent":90}`))
	sm := &sampler{}
	setInfo(f, "4.00", 1, 1)
	f.s.sampleOnce(context.Background(), sm)
	got := h.text(t, f)
	if !strings.Contains(got, "CPU load has been at or above 50% of 2 cores") || !strings.Contains(got, "The disk is 99% full") {
		t.Fatalf("messages: %s", got)
	}
}

// The routes of this feature live in metrics.go and serverops.go, which the
// route table checks in routes_audit_test.go do not read; check them here.
func TestServerHealthRoutesAreGuarded(t *testing.T) {
	re := regexp.MustCompile(`mux\.Handle\("([A-Z]+) (/api/[^"]*)", s\.(authed|api)\(store\.Role(\w+)`)
	f := setup(t, false)
	anon, viewer, operator, admin := f.browser(), f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	operator.signIn("ops")
	admin.signIn("owner")
	n := 0
	for _, file := range []string{"metrics.go", "serverops.go"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, `mux.Handle`) && strings.Contains(l, "/api/v1") && !strings.Contains(l, "s.authed(") && !strings.Contains(l, "s.api(") {
				t.Errorf("unguarded: %s", l)
			}
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			n++
			method, path, wrap, role := m[1], m[2], m[3], m[4]
			if w := anon.do(method, path, nil); w.Code != 401 {
				t.Errorf("anonymous %s %s: %d", method, path, w.Code)
			}
			if method != "GET" && wrap == "api" {
				t.Errorf("%s %s changes the server and is open to tokens", method, path)
			}
			if role == "Admin" || role == "Operator" {
				if w := viewer.do(method, path, nil); w.Code != 403 {
					t.Errorf("viewer %s %s: %d", method, path, w.Code)
				}
			}
			if role == "Admin" {
				if w := operator.do(method, path, nil); w.Code != 403 {
					t.Errorf("operator %s %s: %d", method, path, w.Code)
				}
				if method == "GET" {
					t.Errorf("admin-only read %s", path)
				}
			}
			if method != "GET" {
				csrf := admin.csrf
				admin.csrf = ""
				if w := admin.do(method, path, nil); w.Code != 403 || !strings.Contains(body(w), "CSRF") {
					t.Errorf("%s %s without CSRF: %d", method, path, w.Code)
				}
				admin.csrf = csrf
			}
		}
	}
	if n < 3 {
		t.Fatalf("only %d routes found", n)
	}
}
