package uptime

import (
	"strings"
	"testing"
	"time"
)

func good() Monitor {
	return Monitor{Name: "Website", Type: "http", Source: "host", Host: "www.example.com", Scheme: "https", Path: "/health", Interval: 5, Enabled: true}
}

func TestMonitorValidation(t *testing.T) {
	if m := good(); m.Validate() != nil {
		t.Fatal("a good monitor was refused")
	}
	tcp := Monitor{Name: "DB", Type: "tcp", Source: "host", Host: "db.example.com", Port: 5432, Interval: 1}
	if err := tcp.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(m *Monitor){
		"empty name":      func(m *Monitor) { m.Name = " " },
		"html name":       func(m *Monitor) { m.Name = "<script>x</script>" },
		"control name":    func(m *Monitor) { m.Name = "a\x00b" },
		"newline name":    func(m *Monitor) { m.Name = "a\nb" },
		"bidi name":       func(m *Monitor) { m.Name = "a‮b" },
		"long name":       func(m *Monitor) { m.Name = strings.Repeat("a", 61) },
		"bad group":       func(m *Monitor) { m.Group = "x\ty" },
		"bad source":      func(m *Monitor) { m.Source = "anything" },
		"ip host":         func(m *Monitor) { m.Host = "127.0.0.1" },
		"ip6 host":        func(m *Monitor) { m.Host = "::1" },
		"metadata":        func(m *Monitor) { m.Host = "169.254.169.254" },
		"decimal ip":      func(m *Monitor) { m.Host = "2130706433" },
		"localhost":       func(m *Monitor) { m.Host = "localhost" },
		"local suffix":    func(m *Monitor) { m.Host = "printer.local" },
		"internal":        func(m *Monitor) { m.Host = "api.internal" },
		"host with port":  func(m *Monitor) { m.Host = "www.example.com:8080" },
		"host with path":  func(m *Monitor) { m.Host = "www.example.com/x" },
		"host with user":  func(m *Monitor) { m.Host = "a@www.example.com" },
		"upper host":      func(m *Monitor) { m.Host = "WWW.example.com" },
		"trailing dot":    func(m *Monitor) { m.Host = "www.example.com." },
		"interval 0":      func(m *Monitor) { m.Interval = 0 },
		"interval 61":     func(m *Monitor) { m.Interval = 61 },
		"scheme ftp":      func(m *Monitor) { m.Scheme = "ftp" },
		"scheme file":     func(m *Monitor) { m.Scheme = "file" },
		"port 70000":      func(m *Monitor) { m.Port = 70000 },
		"path no slash":   func(m *Monitor) { m.Path = "health" },
		"path space":      func(m *Monitor) { m.Path = "/a b" },
		"path crlf":       func(m *Monitor) { m.Path = "/a\r\nHost: evil" },
		"path scheme":     func(m *Monitor) { m.Path = "/@evil.com" + strings.Repeat("a", 300) },
		"path double":     func(m *Monitor) { m.Path = "//evil.com" },
		"path hash":       func(m *Monitor) { m.Path = "/a#b" },
		"status 99":       func(m *Monitor) { m.ExpectStatus = 99 },
		"status 600":      func(m *Monitor) { m.ExpectStatus = 600 },
		"keyword control": func(m *Monitor) { m.Keyword = "a\x01" },
		"keyword long":    func(m *Monitor) { m.Keyword = strings.Repeat("k", 101) },
		"type icmp":       func(m *Monitor) { m.Type = "icmp" },
		"type empty":      func(m *Monitor) { m.Type = "" },
	}
	for name, mut := range bad {
		m := good()
		mut(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted %+v", name, m)
		}
	}
	for name, mut := range map[string]func(m *Monitor){
		"tcp no port":    func(m *Monitor) { m.Port = 0 },
		"tcp with path":  func(m *Monitor) { m.Path = "/x" },
		"tcp keyword":    func(m *Monitor) { m.Keyword = "x" },
		"tcp with https": func(m *Monitor) { m.Scheme = "https" },
	} {
		m := tcp
		mut(&m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStatusPageAndIncidentValidation(t *testing.T) {
	p := StatusPage{Enabled: true}
	if err := p.Validate(); err != nil || p.Title != "Service status" {
		t.Fatalf("default title: %v %q", err, p.Title)
	}
	for _, p := range []StatusPage{{Title: "<b>x</b>"}, {Title: "x", Intro: strings.Repeat("a", 301)}, {Title: "x", Intro: "a\x00"}} {
		if p.Validate() == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	i := Incident{Title: "Database slow", Body: "line 1\nline 2", Status: "investigating"}
	if err := i.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, i := range []Incident{{Title: "", Status: "investigating"}, {Title: "x", Status: "bogus"}, {Title: "x", Status: "resolved", Body: "<img src=x onerror=1>"}, {Title: "x", Status: "resolved", Body: strings.Repeat("a", 1001)}} {
		if i.Validate() == nil {
			t.Errorf("accepted %+v", i)
		}
	}
}

func TestRecordTransitionsAndRetention(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	var s MonState
	at := func(m int) time.Time { return now.Add(time.Duration(m) * time.Minute) }
	if tr := s.Record(at(0), Result{OK: true}); tr != "" || s.Status != "up" {
		t.Fatalf("first success: %q %q", tr, s.Status)
	}
	if tr := s.Record(at(1), Result{Err: "x"}); tr != "" || s.Status != "up" {
		t.Fatalf("one failure must not flip: %q %q", tr, s.Status)
	}
	if tr := s.Record(at(2), Result{Err: "x"}); tr != "down" || s.Status != "down" {
		t.Fatalf("second failure: %q %q", tr, s.Status)
	}
	if tr := s.Record(at(3), Result{Err: "x"}); tr != "" {
		t.Fatalf("still down must not alert again: %q", tr)
	}
	if tr := s.Record(at(4), Result{OK: true}); tr != "up" || s.Status != "up" {
		t.Fatalf("recovery: %q %q", tr, s.Status)
	}
	// A failed first check followed by another is a down without ever having been up.
	var f MonState
	f.Record(at(0), Result{Err: "x"})
	if tr := f.Record(at(1), Result{Err: "x"}); tr != "down" {
		t.Fatalf("down from nothing: %q", tr)
	}
	d := s.Days["2026-12-02"]
	if d.N != 5 || d.Up != 2 {
		t.Fatalf("day: %+v", d)
	}
	for i := 0; i < 250; i++ {
		s.Record(at(10+i), Result{OK: true})
	}
	if len(s.Checks) != MaxChecks {
		t.Fatalf("checks kept: %d", len(s.Checks))
	}
	// Old days go away.
	later := now.AddDate(0, 0, 120)
	s.Record(later, Result{OK: true})
	if _, ok := s.Days["2026-12-02"]; ok || len(s.Days) != 1 {
		t.Fatalf("old days kept: %v", s.Days)
	}
	ser := s.Series(later)
	if len(ser) != KeepDays || ser[len(ser)-1].Pct != 100 || ser[0].Pct != -1 {
		t.Fatalf("series: first %+v last %+v len %d", ser[0], ser[len(ser)-1], len(ser))
	}
	if u := s.Uptime(later); u != 100 {
		t.Fatalf("uptime %v", u)
	}
	var none MonState
	if none.Uptime(now) != -1 {
		t.Fatal("no data must be -1")
	}
}

func TestDueAndOverall(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	cfg := Config{Monitors: []Monitor{
		{ID: "ma0000001", Interval: 5, Enabled: true},
		{ID: "ma0000002", Interval: 5, Enabled: true},
		{ID: "ma0000003", Interval: 5, Enabled: false},
	}}
	st := State{"ma0000001": {LastRun: now.Unix() - 200}, "ma0000002": {LastRun: now.Unix() - 300}}
	due := Due(cfg, st, now)
	if len(due) != 1 || due[0].ID != "ma0000002" {
		t.Fatalf("due: %+v", due)
	}
	if Overall(cfg.Monitors, State{}) != "none" {
		t.Fatal("overall with no data")
	}
	st["ma0000001"].Status, st["ma0000002"].Status = "up", "up"
	if Overall(cfg.Monitors, st) != "operational" {
		t.Fatal("operational")
	}
	st["ma0000002"].Status = "down"
	if Overall(cfg.Monitors, st) != "partial" {
		t.Fatal("partial")
	}
	st["ma0000001"].Status = "down"
	if Overall(cfg.Monitors, st) != "major" {
		t.Fatal("major")
	}
}
