package web

import (
	"net/http/httptest"
	"testing"
)

func TestParseTrustedProxyHops(t *testing.T) {
	for _, n := range []int{1, 2, 10} {
		if got, err := ParseTrustedProxyHops(n); err != nil || got != n {
			t.Errorf("%d: %d %v", n, got, err)
		}
	}
	for _, n := range []int{-1, 0, 11, 1000} {
		if _, err := ParseTrustedProxyHops(n); err == nil {
			t.Errorf("%d accepted", n)
		}
	}
}

func TestHookClientIPCountsFromTheRight(t *testing.T) {
	get := func(remote string, hops int, xff ...string) string {
		r := httptest.NewRequest("GET", "http://x/", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return hookClientIPHops(r, hops)
	}
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"default is the last entry", get("127.0.0.1:1", 1, "198.51.100.1, 203.0.113.9"), "203.0.113.9"},
		{"zero means one", get("127.0.0.1:1", 0, "198.51.100.1, 203.0.113.9"), "203.0.113.9"},
		{"CDN and a local proxy", get("127.0.0.1:1", 2, "198.51.100.1, 203.0.113.9"), "198.51.100.1"},
		{"a forged left entry is ignored", get("127.0.0.1:1", 2, "6.6.6.6, 198.51.100.1, 203.0.113.9"), "198.51.100.1"},
		{"fewer entries than hops: proxied-unknown", get("127.0.0.1:1", 3, "198.51.100.1, 203.0.113.9"), proxiedUnknown + ":127.0.0.1"},
		{"not an address: proxied-unknown", get("127.0.0.1:1", 2, "garbage, 203.0.113.9"), proxiedUnknown + ":127.0.0.1"},
		{"several header lines count as one list", get("127.0.0.1:1", 2, "198.51.100.1", "203.0.113.9"), "198.51.100.1"},
		{"from outside the header means nothing", get("192.0.2.5:1", 2, "198.51.100.1, 203.0.113.9"), "192.0.2.5"},
		{"no header", get("127.0.0.1:1", 2), "127.0.0.1"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %s want %s", c.name, c.got, c.want)
		}
	}
}

// Behind a CDN and a local proxy the visitor is the second entry from the right. With one trusted hop
// everybody shares the CDN's address and one noisy visitor blocks the rest; with two they do not.
func TestStatusPageRateLimitFollowsTrustedProxyHops(t *testing.T) {
	u := uptimeFixture(t)
	u.admin.reauthed("owner")
	if w := u.admin.do("PUT", "/api/v1/uptime/page", map[string]any{"enabled": true, "title": "T"}); w.Code != 200 {
		t.Fatal(body(w))
	}
	get := func(xff string) int {
		r := httptest.NewRequest("GET", "http://"+host+"/status", nil)
		r.RemoteAddr = "127.0.0.1:4444"
		r.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		u.h.ServeHTTP(w, r)
		return w.Code
	}
	// One hop (default): both visitors look like the CDN node, so they share a bucket.
	for i := 0; i < 400; i++ {
		get("198.51.100.1, 203.0.113.9")
	}
	if get("198.51.100.2, 203.0.113.9") != 429 {
		t.Fatal("with one hop the visitors should share the CDN's bucket")
	}
	// Two hops: the visitor is picked, and the noisy one no longer blocks the other.
	u.s.cfg.TrustedProxyHops = 2
	if c := get("198.51.100.2, 203.0.113.9"); c != 200 {
		t.Fatalf("a second visitor behind the CDN: %d", c)
	}
	limited := false
	for i := 0; i < 400; i++ {
		if get("198.51.100.1, 203.0.113.9") == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("the noisy visitor was never limited")
	}
	if c := get("198.51.100.3, 203.0.113.9"); c != 200 {
		t.Fatalf("another visitor was blocked: %d", c)
	}
}
