package web

import (
	"net/http/httptest"
	"testing"

	"josjis/internal/ratelimit"
)

const zeroSHA = "0000000000000000000000000000000000000000000000000000000000000000"

func badArtifact(b *browser, remote, xff string) int {
	b.ip = remote
	h := map[string]string{"Authorization": "Bearer jja_bogus", "Content-Type": "application/gzip", "Origin": ""}
	if xff != "" {
		h["X-Forwarded-For"] = xff
	}
	return b.do("PUT", "/api/v1/sites/example.com/artifacts/"+zeroSHA, "x", opts{headers: h}).Code
}

// Behind a local reverse proxy every visitor arrives from 127.0.0.1. A stranger with bad artifact keys
// must not use up the bucket the administrator signs in with.
func TestProxiedStrangerDoesNotLockOutAdmin(t *testing.T) {
	f := setup(t, false)
	f.s.ipLimit = ratelimit.New(12, 6, 10000)
	f.s.apiLimit = ratelimit.New(600, 120, 10000)
	attacker := f.browser()
	for i := 0; i < 8; i++ {
		badArtifact(attacker, "127.0.0.1:40000", "203.0.113.9")
	}
	// The stranger is now limited under its own address...
	if c := badArtifact(attacker, "127.0.0.1:40000", "203.0.113.9"); c != 429 {
		t.Fatalf("stranger not limited: %d", c)
	}
	// ...while an SSH-tunnel user (no proxy header) and another proxied visitor are untouched.
	tunnel := f.browser()
	tunnel.ip = "127.0.0.1:40001"
	if w := tunnel.password("owner"); w.Code == 429 {
		t.Errorf("tunnel user limited by a proxied stranger")
	}
	if c := badArtifact(f.browser(), "127.0.0.1:40002", "203.0.113.77"); c == 429 {
		t.Errorf("another proxied visitor limited")
	}
}

// A request that carries proxy headers without a usable visitor address does not share the tunnel bucket.
func TestProxiedUnknownDoesNotShareTheTunnelBucket(t *testing.T) {
	f := setup(t, false)
	f.s.apiLimit = ratelimit.New(600, 120, 10000)
	for i := 0; i < 8; i++ {
		b := f.browser()
		b.ip = "127.0.0.1:9"
		b.do("PUT", "/api/v1/sites/example.com/artifacts/"+zeroSHA, "x", opts{headers: map[string]string{"Authorization": "Bearer jja_bogus", "Content-Type": "application/gzip", "Origin": "", "X-Forwarded-Proto": "https"}})
	}
	f.s.ipLimit = ratelimit.New(12, 6, 10000)
	tunnel := f.browser()
	tunnel.ip = "127.0.0.1:1"
	if w := tunnel.password("owner"); w.Code == 429 {
		t.Errorf("tunnel limited")
	}
}

func TestVisitorAddr(t *testing.T) {
	get := func(remote string, hops int, h map[string]string) string {
		r := httptest.NewRequest("GET", "http://x/", nil)
		r.RemoteAddr = remote
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return visitorAddr(r, hops)
	}
	xff := map[string]string{"X-Forwarded-For": "198.51.100.1, 203.0.113.9"}
	cases := []struct{ name, got, want string }{
		{"direct loopback keeps its own bucket", get("127.0.0.1:1", 1, nil), "127.0.0.1"},
		{"proxied loopback is the visitor", get("127.0.0.1:1", 1, xff), "203.0.113.9"},
		{"IPv6 loopback proxied", get("[::1]:1", 2, xff), "198.51.100.1"},
		{"forged header from outside is ignored", get("192.0.2.5:1", 1, xff), "192.0.2.5"},
		{"proxy without X-Forwarded-For is not the tunnel bucket", get("127.0.0.1:1", 1, map[string]string{"X-Real-Ip": "203.0.113.9"}), proxiedUnknown + ":127.0.0.1"},
		{"unusable header is not the tunnel bucket", get("127.0.0.1:1", 3, xff), proxiedUnknown + ":127.0.0.1"},
		{"mapped v4 is normalised", get("127.0.0.1:1", 1, map[string]string{"X-Forwarded-For": "::ffff:203.0.113.9"}), "203.0.113.9"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %s want %s", c.name, c.got, c.want)
		}
	}
}

// The audit log sees the same visitor the limiters do.
func TestAuditCarriesTheProxiedVisitor(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.ip = "127.0.0.1:5"
	o := opts{headers: map[string]string{"X-Forwarded-For": "203.0.113.50"}}
	w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "wrong wrong wrong"}, o)
	if w.Code != 401 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	list, _ := f.db.AuditList(t.Context(), 20)
	for _, e := range list {
		if e.IP == "203.0.113.50" {
			return
		}
	}
	t.Errorf("audit log does not carry the proxied visitor: %+v", list)
}
