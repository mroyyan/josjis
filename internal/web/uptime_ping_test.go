package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"josjis/internal/uptime"
)

func pingMon() map[string]any {
	return map[string]any{"name": "Router", "type": "ping", "source": "host", "host": "gw.vendor.example.org", "interval": 1, "enabled": true, "public": true, "group": "Network"}
}

func TestUptimePingMonitor(t *testing.T) {
	u := uptimeFixture(t)
	u.s.uptime.pingAvail = func() error { return nil }
	ctx := context.Background()
	// Meaningless fields are refused, as for the other kinds.
	for k, v := range map[string]any{"port": 7, "path": "/", "scheme": "https", "keyword": "x", "expect_status": 200, "direct": true} {
		m := pingMon()
		m[k] = v
		if k == "direct" {
			m["source"], m["host"] = "site", "blog.example.com"
		}
		if w := u.admin.do("POST", "/api/v1/uptime/monitors", m); w.Code != 400 {
			t.Errorf("ping with %s accepted: %d %s", k, w.Code, body(w))
		}
	}
	// Hostile host names never reach storage (and nothing is ever run with them).
	for _, h := range []string{"-f", "-c 100000 x.example.org", "$(x)", "`id`.example.org", "a b", "a;b.example.org", "169.254.169.254", "127.0.0.1", "::1", "fe80::1%eth0", "[fe80::1%25eth0]", "localhost", "localhost.", "x.localhost", "ip6-localhost", "2130706433", strings.Repeat("a", 300) + ".com", strings.Repeat("b", 64) + ".example.org"} {
		m := pingMon()
		m["host"] = h
		if w := u.admin.do("POST", "/api/v1/uptime/monitors", m); w.Code != 400 {
			t.Errorf("ping host %q accepted: %d", h, w.Code)
		}
	}
	// A site of this server can be pinged too (through its public address).
	site := pingMon()
	site["source"], site["host"] = "site", "blog.example.com"
	u.add(site)
	id := u.add(pingMon())
	// Operators cannot add one.
	if w := u.op.do("POST", "/api/v1/uptime/monitors", pingMon()); w.Code != 403 {
		t.Errorf("operator added a monitor: %d", w.Code)
	}
	now := time.Unix(1_800_000_000, 0)
	u.setResult(uptime.Result{OK: true, Millis: 23, Lost: 1})
	u.s.uptimeTick(ctx, now)
	u.mu.Lock()
	for _, tg := range *u.checked {
		if tg.Type != "ping" || tg.Local || tg.Port != 0 {
			t.Errorf("target %+v", tg)
		}
	}
	u.mu.Unlock()
	// All echo requests lost twice in a row: down, with the usual alert.
	u.setResult(uptime.Result{Err: uptime.ErrPingLost, Lost: uptime.PingCount})
	u.s.uptimeTick(ctx, now.Add(time.Minute))
	u.s.uptimeTick(ctx, now.Add(2*time.Minute))
	var down []sent
	u.mu.Lock()
	for _, s := range *u.sent {
		if s.event == "monitor.down" && s.subject == id {
			down = append(down, s)
		}
	}
	u.mu.Unlock()
	if len(down) != 1 || !strings.Contains(down[0].text, "ping gw.vendor.example.org") || !strings.Contains(down[0].text, uptime.ErrPingLost) {
		t.Fatalf("alerts: %+v", down)
	}
	_, st := u.s.loadUptime(ctx)
	if c := st[id].Checks; len(c) != 3 || c[0].Lost != 1 || c[0].Ms != 23 || c[2].Lost != uptime.PingCount {
		t.Fatalf("checks: %+v", c)
	}
	// The read says whether ping works here.
	w := u.op.do("GET", "/api/v1/uptime", nil)
	if w.Code != 200 || !strings.Contains(body(w), `"ping":{"available":true,"count":3}`) || !strings.Contains(body(w), `"lost":3`) {
		t.Fatalf("read: %d %s", w.Code, body(w))
	}
	// The public page shows the name and nothing of the target.
	u.admin.reauthed("owner")
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "Acme"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	u.s.uptime.cacheAt = time.Time{}
	for _, p := range []string{"/status", "/status.json"} {
		pg := body(u.status(p))
		if !strings.Contains(pg, "Router") {
			t.Errorf("%s lacks the name", p)
		}
		for _, bad := range []string{"gw.vendor", "ping", "echo", "lost", "blog.example.com"} {
			if strings.Contains(pg, bad) {
				t.Errorf("%s leaks %q", p, bad)
			}
		}
	}
}

func TestUptimePingWhereTheSystemDoesNotAllowIt(t *testing.T) {
	u := uptimeFixture(t)
	u.s.uptime.pingAvail = func() error { return nil }
	id := u.add(pingMon())
	httpID := u.add(goodMon())
	u.s.uptime.pingAvail = func() error { return errors.New("EACCES") }
	// No new ping monitors, and no turning another monitor into one; the reason is given.
	w := u.admin.do("POST", "/api/v1/uptime/monitors", pingMon())
	if w.Code != 400 || !strings.Contains(body(w), "ping_group_range") {
		t.Fatalf("add: %d %s", w.Code, body(w))
	}
	if w := u.admin.do("PUT", "/api/v1/uptime/monitors/"+httpID, pingMon()); w.Code != 400 {
		t.Fatalf("http turned into ping: %d", w.Code)
	}
	// An existing one can still be renamed or paused.
	m := pingMon()
	m["name"] = "Renamed"
	if w := u.admin.do("PUT", "/api/v1/uptime/monitors/"+id, m); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, body(w))
	}
	if w := u.op.do("GET", "/api/v1/uptime", nil); !strings.Contains(body(w), `"available":false`) || !strings.Contains(body(w), "ping_group_range") {
		t.Fatalf("read: %s", body(w))
	}
	// A check that cannot be made is a note, never a failure or an alert.
	u.setResult(uptime.Result{Err: uptime.ErrPingUnavailable, Unavailable: true})
	ctx := context.Background()
	now := u.now.Add(-time.Hour)
	for i := 0; i < 4; i++ {
		u.s.uptimeTick(ctx, now.Add(time.Duration(i)*10*time.Minute))
	}
	_, st := u.s.loadUptime(ctx)
	if ms := st[id]; ms == nil || ms.Status != "" || len(ms.Checks) != 0 || !strings.Contains(ms.Note, "ping_group_range") {
		t.Fatalf("state %+v", ms)
	}
	for _, e := range u.events() {
		if e == "monitor.down" {
			t.Fatal("an unavailable ping raised monitor.down")
		}
	}
	*u.now = u.now.Add(time.Minute)
	w = u.op.do("POST", "/api/v1/uptime/monitors/"+id+"/check", nil)
	if w.Code != 200 || !strings.Contains(body(w), "ping_group_range") || strings.Contains(body(w), `"check"`) {
		t.Fatalf("check now: %d %s", w.Code, body(w))
	}
}
