package uptime

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// echoRecorder is a fake ICMP socket that remembers every address it was asked to reach.
type echoRecorder struct {
	mu    sync.Mutex
	addrs []netip.Addr
	rtts  []time.Duration
	err   map[netip.Addr]error
}

func (e *echoRecorder) echo(_ context.Context, a netip.Addr) ([]time.Duration, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.addrs = append(e.addrs, a)
	if err := e.err[a]; err != nil {
		return nil, err
	}
	return append([]time.Duration(nil), e.rtts...), nil
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestPingHostileTargetsNeverReachTheSocket(t *testing.T) {
	rec := &echoRecorder{rtts: []time.Duration{ms(1), ms(1), ms(1)}}
	c := &Checker{Echo: rec.echo, Lookup: fakeDNS(map[string][]string{
		"localhost.localdomain": {"127.0.0.1"},
		"loop.example.com":      {"127.0.0.2"},
		"meta.example.com":      {"169.254.169.254"},
		"v6meta.example.com":    {"fd00:ec2::254"},
		"mapped.example.com":    {"::ffff:10.0.0.1"},
		"mixed.example.com":     {"8.8.8.8", "192.168.0.1"},
		"zero.example.com":      {"0.0.0.0"},
		"bcast.example.com":     {"255.255.255.255"},
		"mcast.example.com":     {"224.0.0.1"},
		"link6.example.com":     {"fe80::1"},
		"cgn.example.com":       {"100.64.1.1"},
	})}
	hostile := []string{
		"-f", "-c 1000 example.com", "a b", "$(x)", "`id`", "a;b.example.com", "example.com|x", "x\n.example.com",
		strings.Repeat("a", 64) + ".example.com", strings.Repeat("a.", 130) + "com", strings.Repeat("x", 4096),
		"fe80::1%eth0", "fe80::1%25eth0", "[fe80::1%eth0]", "::1%lo",
		"localhost", "localhost.", "LOCALHOST", "ip6-localhost", "x.localhost", "printer.local", "api.internal",
		"2130706433", "0x7f000001", "127.1", "", ".", "example.com.", "EXAMPLE.com", "example.com:80", "user@example.com",
		"localhost.localdomain", "loop.example.com", "meta.example.com", "v6meta.example.com", "mapped.example.com",
		"mixed.example.com", "zero.example.com", "bcast.example.com", "mcast.example.com", "link6.example.com", "cgn.example.com",
		// Address literals are refused here too (monitors never hold one).
		"127.0.0.1", "169.254.169.254", "::1", "10.0.0.1", "::ffff:127.0.0.1", "0.0.0.0",
	}
	for _, h := range hostile {
		r := c.Check(context.Background(), Target{Type: "ping", Host: h})
		if r.OK || r.Err == "" {
			t.Errorf("%q: %+v", h, r)
		}
	}
	if len(rec.addrs) != 0 {
		t.Fatalf("echo requests were sent to %v", rec.addrs)
	}
	// The same names are refused as monitors, before anything is stored, except
	// well-formed names whose answers are internal: those are refused at each check.
	resolvesInternal := map[string]bool{"localhost.localdomain": true}
	for _, h := range hostile {
		if strings.HasSuffix(h, ".example.com") && !strings.ContainsAny(h, " ;|\n") && len(h) < 64 {
			resolvesInternal[h] = true
		}
	}
	for _, h := range hostile {
		m := Monitor{Name: "p", Type: "ping", Source: "host", Host: h, Interval: 5}
		if err := m.Validate(); (err == nil) != resolvesInternal[h] {
			t.Errorf("monitor with host %q: %v", h, err)
		}
	}
}

func TestPingResultAndLoss(t *testing.T) {
	for _, c := range []struct {
		rtts []time.Duration
		ok   bool
		lost int
		ms   int64
	}{
		{[]time.Duration{ms(10), ms(20), ms(30)}, true, 0, 20},
		{[]time.Duration{0, ms(40), 0}, true, 2, 40},
		{[]time.Duration{0, 0, 0}, false, 3, 0},
		{[]time.Duration{}, false, 3, 0},
	} {
		rec := &echoRecorder{rtts: c.rtts}
		ck := &Checker{Echo: rec.echo, Lookup: fakeDNS(map[string][]string{"host.example.com": {"8.8.8.8"}})}
		r := ck.Check(context.Background(), Target{Type: "ping", Host: "host.example.com"})
		if r.OK != c.ok || r.Lost != c.lost || r.Millis != c.ms {
			t.Errorf("%v: %+v", c.rtts, r)
		}
		if !c.ok && r.Err != ErrPingLost {
			t.Errorf("%v: err %q", c.rtts, r.Err)
		}
	}
}

// The name is resolved once; the echo requests go to that public address, so a
// name that changes its answer afterwards (DNS rebinding) cannot redirect them.
func TestPingUsesTheCheckedAddressOnly(t *testing.T) {
	calls := 0
	lookup := func(_ context.Context, h string) ([]netip.Addr, error) {
		calls++
		if calls == 1 {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	rec := &echoRecorder{rtts: []time.Duration{ms(5), ms(5), ms(5)}}
	c := &Checker{Echo: rec.echo, Lookup: lookup}
	if r := c.Check(context.Background(), Target{Type: "ping", Host: "rebind.example.com"}); !r.OK {
		t.Fatalf("%+v", r)
	}
	if calls != 1 || len(rec.addrs) != 1 || rec.addrs[0] != netip.MustParseAddr("8.8.8.8") {
		t.Fatalf("lookups %d, sent to %v", calls, rec.addrs)
	}
	// A mapped address is sent as plain IPv4.
	rec.addrs = nil
	c = &Checker{Echo: rec.echo, Lookup: fakeDNS(map[string][]string{"m.example.com": {"::ffff:8.8.4.4"}})}
	c.Check(context.Background(), Target{Type: "ping", Host: "m.example.com"})
	if len(rec.addrs) != 1 || !rec.addrs[0].Is4() {
		t.Fatalf("sent to %v", rec.addrs)
	}
}

func TestPingTriesTheNextAddressWhenOneCannotBeSentTo(t *testing.T) {
	v6, v4 := netip.MustParseAddr("2001:4860:4860::8888"), netip.MustParseAddr("8.8.8.8")
	rec := &echoRecorder{rtts: []time.Duration{ms(3), 0, ms(5)}, err: map[netip.Addr]error{v6: errors.New("network is unreachable")}}
	c := &Checker{Echo: rec.echo, Lookup: fakeDNS(map[string][]string{"dual.example.com": {v6.String(), v4.String()}})}
	r := c.Check(context.Background(), Target{Type: "ping", Host: "dual.example.com"})
	if !r.OK || r.Lost != 1 || r.Millis != 4 || len(rec.addrs) != 2 {
		t.Fatalf("%+v %v", r, rec.addrs)
	}
	rec.err[v4] = errors.New("network is unreachable")
	if r := c.Check(context.Background(), Target{Type: "ping", Host: "dual.example.com"}); r.OK || r.Err != ErrConnect || r.Unavailable {
		t.Fatalf("%+v", r)
	}
}

func TestPingUnavailableIsNotAFailedCheck(t *testing.T) {
	rec := &echoRecorder{err: map[netip.Addr]error{netip.MustParseAddr("8.8.8.8"): errPingUnavailable}}
	c := &Checker{Echo: rec.echo, Lookup: fakeDNS(map[string][]string{"host.example.com": {"8.8.8.8"}})}
	r := c.Check(context.Background(), Target{Type: "ping", Host: "host.example.com"})
	if r.OK || !r.Unavailable || r.Err != ErrPingUnavailable {
		t.Fatalf("%+v", r)
	}
}

func TestPingMonitorValidation(t *testing.T) {
	ok := Monitor{Name: "Router", Type: "ping", Source: "host", Host: "gw.example.com", Interval: 1}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if tg := ok.Target(); tg.Type != "ping" || tg.Local || tg.Port != 0 {
		t.Fatalf("%+v", tg)
	}
	for name, mut := range map[string]func(m *Monitor){
		"port":    func(m *Monitor) { m.Port = 7 },
		"scheme":  func(m *Monitor) { m.Scheme = "https" },
		"path":    func(m *Monitor) { m.Path = "/" },
		"status":  func(m *Monitor) { m.ExpectStatus = 200 },
		"keyword": func(m *Monitor) { m.Keyword = "x" },
		"direct":  func(m *Monitor) { m.Source, m.Direct = "site", true },
		"address": func(m *Monitor) { m.Host = "8.8.8.8" },
		"zone":    func(m *Monitor) { m.Host = "fe80::1%eth0" },
		"option":  func(m *Monitor) { m.Host = "-f" },
	} {
		m := ok
		mut(&m)
		if m.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, m)
		}
	}
}

func TestPingLossIsKeptInTheHistory(t *testing.T) {
	var s MonState
	now := time.Unix(1_800_000_000, 0)
	s.Record(now, Result{OK: true, Lost: 2, Millis: 40})
	if c := s.Checks[0]; !c.OK || c.Lost != 2 || c.Ms != 40 {
		t.Fatalf("%+v", c)
	}
	// All of the probes lost, twice in a row: down, as for any other check.
	s.Record(now.Add(time.Minute), Result{Err: ErrPingLost, Lost: PingCount})
	if tr := s.Record(now.Add(2*time.Minute), Result{Err: ErrPingLost, Lost: PingCount}); tr != "down" {
		t.Fatalf("transition %q", tr)
	}
}
