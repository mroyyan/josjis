package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	ok, err := ParseTrustedProxies([]string{"10.0.0.0/24", "203.0.113.7", "2001:db8::1", "::ffff:198.51.100.2"})
	if err != nil || len(ok) != 4 {
		t.Fatalf("%v %v", ok, err)
	}
	if ok[1].String() != "203.0.113.7/32" || ok[3].String() != "198.51.100.2/32" {
		t.Fatalf("%v", ok)
	}
	for _, bad := range []string{"0.0.0.0/0", "::/0", "1.0.0.0/4", "2000::/8", "nope", "10.0.0.0/33", ""} {
		if _, err := ParseTrustedProxies([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	many := make([]string, MaxTrustedProxies+1)
	for i := range many {
		many[i] = "10.0.0.1"
	}
	if _, err := ParseTrustedProxies(many); err == nil {
		t.Error("too many entries accepted")
	}
}

func TestVisitorAddrTrustedProxies(t *testing.T) {
	trusted, _ := ParseTrustedProxies([]string{"10.1.0.0/16", "2001:db8:aa::/48"})
	get := func(remote string, hops int, h map[string]string) string {
		r := httptest.NewRequest("GET", "http://x/", nil)
		r.RemoteAddr = remote
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return visitorAddrTrusted(r, hops, trusted)
	}
	xff := map[string]string{"X-Forwarded-For": "198.51.100.1, 203.0.113.9"}
	for name, c := range map[string][2]string{
		"listed proxy is believed":               {get("10.1.2.3:1", 1, xff), "203.0.113.9"},
		"listed IPv6 proxy is believed":          {get("[2001:db8:aa::5]:1", 2, xff), "198.51.100.1"},
		"loopback is still believed":             {get("127.0.0.1:1", 1, xff), "203.0.113.9"},
		"an unlisted peer cannot forge":          {get("10.2.0.1:1", 1, xff), "10.2.0.1"},
		"a public peer cannot forge":             {get("203.0.113.50:1", 1, xff), "203.0.113.50"},
		"listed proxy without headers is itself": {get("10.1.2.3:1", 1, nil), "10.1.2.3"},
		"no usable XFF is keyed by the peer":     {get("10.1.2.3:1", 1, map[string]string{"X-Forwarded-Proto": "https"}), "proxied-unknown:10.1.2.3"},
		"too few entries is keyed by the peer":   {get("10.1.2.3:1", 3, xff), "proxied-unknown:10.1.2.3"},
		"another proxy has its own bucket":       {get("10.1.9.9:1", 3, xff), "proxied-unknown:10.1.9.9"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: got %q want %q", name, c[0], c[1])
		}
	}
}

// Through the whole handler chain: a stranger who is not a trusted proxy and sends a forged header
// cannot pick the address the audit log and the limits see.
func TestForgedForwardedForFromAnUntrustedPeerIsIgnored(t *testing.T) {
	f := setup(t, false)
	f.s.cfg.TrustedProxies, _ = ParseTrustedProxies([]string{"10.1.0.0/16"})
	b := f.browser()
	b.ip = "192.0.2.77:1"
	w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "wrong wrong wrong"}, opts{headers: map[string]string{"X-Forwarded-For": "203.0.113.50"}})
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	list, _ := f.db.AuditList(t.Context(), 20)
	for _, e := range list {
		if strings.Contains(e.IP, "203.0.113.50") {
			t.Fatalf("a forged address reached the audit log: %+v", e)
		}
	}
	// A listed proxy is believed, and the failure is then counted against the visitor, not the proxy.
	p := f.browser()
	p.ip = "10.1.4.4:1"
	p.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "wrong wrong wrong"}, opts{headers: map[string]string{"X-Forwarded-For": "203.0.113.51"}})
	u, _ := f.db.UserByName(t.Context(), "owner")
	if c, _ := f.db.BucketFailures(t.Context(), u.ID, "203.0.113.51"); c != 1 {
		t.Fatalf("not counted against the visitor: %d", c)
	}
}
