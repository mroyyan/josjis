package main

import "testing"

func TestCookieSecureFollowsTheHTTPSOrigin(t *testing.T) {
	for _, c := range []struct {
		tls    bool
		origin string
		want   bool
	}{
		{false, "", false},
		{false, "http://127.0.0.1:8888", false},
		{false, "https://panel.example.com", true},
		{true, "", true},
		{true, "https://panel.example.com", true},
	} {
		if got := cookieSecure(c.tls, c.origin); got != c.want {
			t.Errorf("%v %q: %v", c.tls, c.origin, got)
		}
	}
}
