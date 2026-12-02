package web

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

// scanAgent answers site.scan per engine and records the calls.
type scanAgent struct {
	mu      sync.Mutex
	calls   []string
	answers map[string]string // engine -> JSON
	errs    map[string]error  // engine -> error
}

func (a *scanAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, _ := params.(map[string]string)
	a.calls = append(a.calls, action+" "+p["domain"]+" "+p["engine"]+" by "+actor.User+"/"+actor.Role)
	if action == "site.list" {
		return json.RawMessage(`{"sites":[{"domain":"blog.example.com"}]}`), nil
	}
	if err := a.errs[p["engine"]]; err != nil {
		return nil, err
	}
	if r, ok := a.answers[p["engine"]]; ok {
		return json.RawMessage(r), nil
	}
	return json.RawMessage(`{"engine":"` + p["engine"] + `","findings":[],"clean":true}`), nil
}

type sent struct{ event, subject, text string }

func scanFixture(t *testing.T) (*fixture, *scanAgent, *[]sent) {
	t.Helper()
	f := setup(t, false)
	a := &scanAgent{answers: map[string]string{}, errs: map[string]error{}}
	f.s.cfg.Agent = a
	var mu sync.Mutex
	got := &[]sent{}
	old := scanNotify
	scanNotify = func(s *Server, event, subject, text string) {
		mu.Lock()
		*got = append(*got, sent{event, subject, text})
		mu.Unlock()
	}
	t.Cleanup(func() { scanNotify = old })
	return f, a, got
}

func TestScanDueOnlyInsideItsWindowAndOncePerRun(t *testing.T) {
	loc := time.UTC
	sun := time.Date(2026, 12, 6, 3, 0, 30, 0, loc) // a Sunday
	plans := map[string]ScanPlan{
		"daily.example.com":  {Enabled: true, Engine: "clamav", Every: "daily", Time: "03:00"},
		"weekly.example.com": {Enabled: true, Engine: "builtin", Every: "weekly", Day: "Sun", Time: "03:00"},
		"monday.example.com": {Enabled: true, Engine: "builtin", Every: "weekly", Day: "Mon", Time: "03:00"},
		"off.example.com":    {Enabled: false, Engine: "clamav", Every: "daily", Time: "03:00"},
		"later.example.com":  {Enabled: true, Engine: "clamav", Every: "daily", Time: "05:00"},
		"bad.example.com":    {Enabled: true, Engine: "rm -rf", Every: "daily", Time: "03:00"},
		"../etc":             {Enabled: true, Engine: "clamav", Every: "daily", Time: "03:00"},
	}
	got := dueScans(plans, nil, sun)
	if strings.Join(got, ",") != "daily.example.com,weekly.example.com" {
		t.Fatalf("due: %v", got)
	}
	// Already run since its time: not again.
	res := map[string]ScanResult{"daily.example.com": {At: sun.Unix()}}
	if got := dueScans(plans, res, sun.Add(time.Minute)); strings.Join(got, ",") != "weekly.example.com" {
		t.Fatalf("after a run: %v", got)
	}
	// A run from yesterday does not count.
	res = map[string]ScanResult{"daily.example.com": {At: sun.Add(-24 * time.Hour).Unix()}}
	if got := dueScans(plans, res, sun.Add(time.Hour)); !strings.Contains(strings.Join(got, ","), "daily.example.com") {
		t.Fatalf("yesterday's run hid today's: %v", got)
	}
	// Before the time, or long after it: nothing.
	if got := dueScans(plans, nil, sun.Add(-time.Minute)); len(got) != 0 {
		t.Fatalf("early: %v", got)
	}
	if got := dueScans(plans, nil, sun.Add(scanWindow+time.Minute)); strings.Join(got, ",") != "later.example.com" {
		t.Fatalf("late: %v", got)
	}
}

func TestScheduledScanRecordsTheResultAndAlertsWhenSomethingIsFound(t *testing.T) {
	f, a, got := scanFixture(t)
	ctx := context.Background()
	if err := f.s.saveScanMap(ctx, scanScheduleKey, map[string]ScanPlan{"blog.example.com": {Enabled: true, Engine: "clamav", Every: "daily", Time: "03:00"}}); err != nil {
		t.Fatal(err)
	}
	a.answers["clamav"] = `{"engine":"clamav","clean":false,"findings":[{"path":"public/x.php","rule":"Php.Webshell","severity":"high"},{"path":"public/y.php","rule":"Php.Shell","severity":"high"}]}`
	now := time.Date(2026, 12, 6, 3, 1, 0, 0, time.Local)
	f.s.scanTick(ctx, now)
	if len(a.calls) != 1 || a.calls[0] != "site.scan blog.example.com clamav by scheduler/operator" {
		t.Fatalf("calls: %v", a.calls)
	}
	r := f.s.scanResults(ctx)["blog.example.com"]
	if r.Clean || r.Count != 2 || r.Engine != "clamav" || r.At != now.Unix() || r.Findings[0].Path != "public/x.php" {
		t.Fatalf("result: %+v", r)
	}
	if len(*got) != 1 || (*got)[0].event != "scan.found" || (*got)[0].subject != "blog.example.com" || !strings.Contains((*got)[0].text, "public/x.php") {
		t.Fatalf("alerts: %+v", *got)
	}
	// The next tick does not scan again.
	f.s.scanTick(ctx, now.Add(30*time.Second))
	if len(a.calls) != 1 {
		t.Fatalf("scanned twice: %v", a.calls)
	}
}

func TestScheduledScanFallsBackToTheBuiltInScannerWithoutClamAV(t *testing.T) {
	f, a, got := scanFixture(t)
	ctx := context.Background()
	_ = f.s.saveScanMap(ctx, scanScheduleKey, map[string]ScanPlan{"blog.example.com": {Enabled: true, Engine: "clamav", Every: "daily", Time: "03:00"}})
	a.errs["clamav"] = &agentclient.RemoteError{Code: actions.CodeInvalidParams, Message: "ClamAV needs about 1.2 GB of free memory"}
	f.s.scanTick(ctx, time.Date(2026, 12, 6, 3, 0, 0, 0, time.Local))
	if len(a.calls) != 2 || !strings.Contains(a.calls[1], " builtin ") {
		t.Fatalf("calls: %v", a.calls)
	}
	r := f.s.scanResults(ctx)["blog.example.com"]
	if !r.Clean || r.Engine != "builtin" || !strings.Contains(r.Note, "1.2 GB") {
		t.Fatalf("result: %+v", r)
	}
	if len(*got) != 0 {
		t.Fatalf("a clean scan sent an alert: %+v", *got)
	}
}

func TestAFailedScheduledScanIsRecordedAndReported(t *testing.T) {
	f, a, got := scanFixture(t)
	ctx := context.Background()
	_ = f.s.saveScanMap(ctx, scanScheduleKey, map[string]ScanPlan{"blog.example.com": {Enabled: true, Engine: "builtin", Every: "daily", Time: "03:00"}})
	a.errs["builtin"] = &agentclient.RemoteError{Code: actions.CodeFailed, Message: "the site's files could not be listed"}
	f.s.scanTick(ctx, time.Date(2026, 12, 6, 3, 0, 0, 0, time.Local))
	r := f.s.scanResults(ctx)["blog.example.com"]
	if r.Error == "" || r.Clean {
		t.Fatalf("result: %+v", r)
	}
	if len(*got) != 1 || (*got)[0].event != "scan.failed" {
		t.Fatalf("alerts: %+v", *got)
	}
}

func TestScanScheduleRoutes(t *testing.T) {
	f, a, _ := scanFixture(t)
	admin, ops, reader := f.browser(), f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	reader.signIn("reader")
	path := "/api/v1/sites/blog.example.com/scan/schedule"
	good := map[string]any{"enabled": true, "engine": "clamav", "every": "weekly", "day": "Sun", "time": "04:30"}
	if w := reader.do("GET", path, nil); w.Code != 403 {
		t.Errorf("viewer read: %d", w.Code)
	}
	if w := ops.do("PUT", path, good); w.Code != 403 {
		t.Errorf("operator changed the schedule: %d", w.Code)
	}
	if w := f.browser().do("GET", path, nil); w.Code != 401 {
		t.Errorf("anonymous: %d", w.Code)
	}
	hostile := []map[string]any{
		{"enabled": true, "engine": "clamav; rm -rf /", "every": "daily", "time": "03:00"},
		{"enabled": true, "engine": "clamav", "every": "hourly", "time": "03:00"},
		{"enabled": true, "engine": "clamav", "every": "daily", "time": "25:00"},
		{"enabled": true, "engine": "clamav", "every": "daily", "time": "3:00"},
		{"enabled": true, "engine": "clamav", "every": "daily", "time": "03:00\n"},
		{"enabled": true, "engine": "clamav", "every": "weekly", "day": "Funday", "time": "03:00"},
		{"enabled": true, "engine": "clamav", "every": "daily", "day": "Sun", "time": "03:00"},
		{"enabled": true, "engine": "clamav", "every": "daily", "time": "03:00", "extra": 1},
	}
	for _, h := range hostile {
		if w := admin.do("PUT", path, h); w.Code != 400 {
			t.Errorf("accepted %v: %d %s", h, w.Code, body(w))
		}
	}
	if w := admin.do("PUT", "/api/v1/sites/..%2Fetc/scan/schedule", good); w.Code == 200 {
		t.Error("a bad domain was accepted")
	}
	if w := admin.do("PUT", "/api/v1/sites/other.example.com/scan/schedule", good); w.Code != 404 {
		t.Errorf("a site that does not exist: %d", w.Code)
	}
	if w := admin.do("PUT", path, good); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, body(w))
	}
	w := ops.do("GET", path, nil)
	if w.Code != 200 || !strings.Contains(body(w), `"time":"04:30"`) {
		t.Fatalf("read back: %d %s", w.Code, body(w))
	}
	if !strings.Contains(strings.Join(a.calls, "\n"), "site.list") {
		t.Error("the site was not checked")
	}
}
