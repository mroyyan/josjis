package uptime

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func fakeDNS(m map[string][]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, h string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range m[h] {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

// remapTo makes every public address connect to the test server.
func remapTo(srv *httptest.Server) func(string) string {
	return func(string) string { return srv.Listener.Addr().String() }
}

func TestRefusesNonPublicTargets(t *testing.T) {
	c := &Checker{Lookup: fakeDNS(map[string][]string{
		"loop.example.com":   {"127.0.0.1"},
		"meta.example.com":   {"169.254.169.254"},
		"priv.example.com":   {"10.1.2.3"},
		"mixed.example.com":  {"8.8.8.8", "192.168.1.1"},
		"v6loop.example.com": {"::1"},
		"mapped.example.com": {"::ffff:127.0.0.1"},
		"ula.example.com":    {"fd00:ec2::254"},
		"cgn.example.com":    {"100.64.0.1"},
		"zero.example.com":   {"0.0.0.0"},
		"empty.example.com":  {},
	})}
	for _, h := range []string{"loop", "meta", "priv", "mixed", "v6loop", "mapped", "ula", "cgn", "zero"} {
		for _, typ := range []string{"http", "tcp"} {
			tg := Target{Type: typ, Host: h + ".example.com", Scheme: "http", Path: "/", Port: 80}
			r := c.Check(context.Background(), tg)
			if r.OK || r.Err != ErrNonPublic || !r.Refused {
				t.Errorf("%s %s: %+v", typ, h, r)
			}
		}
	}
	if r := c.Check(context.Background(), Target{Type: "tcp", Host: "empty.example.com", Port: 80}); r.OK || r.Err != ErrDNS {
		t.Errorf("empty answer: %+v", r)
	}
	// Address literals are refused at connect time too.
	for _, h := range []string{"127.0.0.1", "169.254.169.254", "::1", "10.0.0.1"} {
		if r := c.Check(context.Background(), Target{Type: "tcp", Host: h, Port: 80}); r.OK || !r.Refused {
			t.Errorf("literal %s: %+v", h, r)
		}
	}
}

func TestDialerControlRefusesInternalAddresses(t *testing.T) {
	c := &Checker{}
	for _, a := range []string{"127.0.0.1:80", "169.254.169.254:80", "[::1]:80", "10.0.0.1:1", "[fe80::1]:80", "garbage"} {
		if err := c.control("tcp", a, nil); err == nil {
			t.Errorf("%s was allowed", a)
		}
	}
	if err := c.control("tcp", "8.8.8.8:443", nil); err != nil {
		t.Errorf("public address refused: %v", err)
	}
}

func TestHTTPCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "site.example.com" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			http.Error(w, "bad", 400)
			return
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("hello Welcome world"))
		case "/late":
			_, _ = w.Write([]byte(strings.Repeat("a", MaxBody+10) + "Welcome"))
		case "/boom":
			http.Error(w, "internal secret detail", 500)
		case "/moved":
			http.Redirect(w, r, "/ok", 301)
		case "/loop":
			http.Redirect(w, r, "/loop", 302)
		}
	}))
	defer srv.Close()
	c := &Checker{Remap: remapTo(srv), Lookup: fakeDNS(map[string][]string{"site.example.com": {"8.8.8.8"}})}
	run := func(tg Target) Result {
		tg.Type, tg.Host, tg.Scheme = "http", "site.example.com", "http"
		return c.Check(context.Background(), tg)
	}
	if r := run(Target{Path: "/ok"}); !r.OK || r.Code != 200 {
		t.Errorf("ok: %+v", r)
	}
	if r := run(Target{Path: "/ok", Keyword: "Welcome"}); !r.OK {
		t.Errorf("keyword: %+v", r)
	}
	if r := run(Target{Path: "/ok", Keyword: "Missing"}); r.OK || r.Err != ErrKeyword {
		t.Errorf("missing keyword: %+v", r)
	}
	// The keyword is only searched for in the first 64 KiB.
	if r := run(Target{Path: "/late", Keyword: "Welcome"}); r.OK {
		t.Errorf("keyword beyond the cap was found: %+v", r)
	}
	r := run(Target{Path: "/boom"})
	if r.OK || r.Code != 500 || strings.Contains(r.Err, "secret") {
		t.Errorf("boom: %+v", r)
	}
	if r := run(Target{Path: "/boom", ExpectStatus: 500}); !r.OK {
		t.Errorf("expected 500: %+v", r)
	}
	if r := run(Target{Path: "/moved"}); !r.OK || r.Code != 200 {
		t.Errorf("redirect: %+v", r)
	}
	if r := run(Target{Path: "/moved", ExpectStatus: 301}); !r.OK || r.Code != 301 {
		t.Errorf("redirect expected: %+v", r)
	}
	if r := run(Target{Path: "/loop"}); r.OK || r.Err != ErrRedirects {
		t.Errorf("loop: %+v", r)
	}
}

func TestRedirectToInternalAddressIsRefused(t *testing.T) {
	var target string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, 302)
	}))
	defer srv.Close()
	for _, to := range []string{"http://127.0.0.1:1/", "http://169.254.169.254/latest/meta-data/", "http://[::1]/", "http://internal.example.com/", "http://user:pw@8.8.4.4/", "ftp://8.8.8.8/", "gopher://8.8.8.8/"} {
		target = to
		c := &Checker{Remap: remapTo(srv), Lookup: fakeDNS(map[string][]string{"site.example.com": {"8.8.8.8"}, "internal.example.com": {"10.9.8.7"}})}
		r := c.Check(context.Background(), Target{Type: "http", Host: "site.example.com", Scheme: "http", Path: "/"})
		if r.OK || !r.Refused {
			t.Errorf("redirect to %s: %+v", to, r)
		}
	}
}

func TestTCPCheck(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	c := &Checker{Remap: func(string) string { return l.Addr().String() }, Lookup: fakeDNS(map[string][]string{"db.example.com": {"8.8.8.8"}})}
	if r := c.Check(context.Background(), Target{Type: "tcp", Host: "db.example.com", Port: 5432}); !r.OK {
		t.Errorf("tcp: %+v", r)
	}
	l.Close()
	if r := c.Check(context.Background(), Target{Type: "tcp", Host: "db.example.com", Port: 5432}); r.OK || r.Err == "" {
		t.Errorf("closed port: %+v", r)
	}
}

func TestBadTargetsFail(t *testing.T) {
	c := &Checker{Lookup: fakeDNS(nil)}
	for _, tg := range []Target{{Type: "ping", Host: "a.example.com"}, {Type: "http", Host: "a.example.com", Scheme: "file", Path: "/"}, {Type: "http", Host: "a.example.com", Scheme: "http", Path: "x"}} {
		if r := c.Check(context.Background(), tg); r.OK {
			t.Errorf("%+v passed", tg)
		}
	}
}

func TestLocalCheckOnlyReachesWebPorts(t *testing.T) {
	for _, addr := range []string{"example.com:8888", "example.com:22", "example.com:6379", "example.com"} {
		if c, err := dialLocal(context.Background(), "tcp", addr); err == nil {
			c.Close()
			t.Errorf("%s was dialled", addr)
		}
	}
}

func TestDirectIsOnlyForWebChecksOfOwnSites(t *testing.T) {
	ok := Monitor{Name: "a", Type: "http", Source: "site", Host: "example.com", Scheme: "https", Path: "/", Interval: 5, Direct: true}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if !ok.Target().Local {
		t.Error("a direct site monitor should be local")
	}
	for _, m := range []Monitor{
		{Name: "a", Type: "http", Source: "host", Host: "example.com", Scheme: "https", Path: "/", Interval: 5, Direct: true},
		{Name: "a", Type: "tcp", Source: "site", Host: "example.com", Port: 22, Interval: 5, Direct: true},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%+v was accepted", m)
		}
	}
	m := ok
	m.Direct = false
	if m.Target().Local {
		t.Error("not direct, but local")
	}
}

// A direct check dials this machine whatever the name says, so a redirect to another name could reach
// another virtual host or a loopback-only location: only the monitored host (any scheme) is followed.
func TestLocalCheckFollowsRedirectsOnlyOnTheSameHost(t *testing.T) {
	for _, c := range []struct {
		to   string
		want bool
	}{
		{"https://example.com/login", true},
		{"http://EXAMPLE.com:80/x", true},
		{"https://example.com./x", true},
		{"https://admin.internal.example.com/", false},
		{"http://127.0.0.1/", false},
		{"http://localhost/", false},
		{"https://www.example.com/", false},
	} {
		u, _ := url.Parse(c.to)
		if got := sameHost(u, "example.com"); got != c.want {
			t.Errorf("%s: %v", c.to, got)
		}
	}
}
