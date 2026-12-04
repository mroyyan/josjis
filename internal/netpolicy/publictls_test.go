package netpolicy

import "testing"

func TestPublicAddressNeedsTLS(t *testing.T) {
	for _, c := range []struct {
		addr string
		tls  bool
		ok   bool
	}{
		{"127.0.0.1:8888", false, true},
		{"[::1]:8888", false, true},
		{"10.1.2.3:8888", false, true},
		{"100.64.1.1:8888", false, true},
		{"[fd7a:115c:a1e0::1]:8888", false, true},
		{"203.0.113.10:8888", false, false},
		{"[2001:db8::1]:8888", false, false},
		{"203.0.113.10:8888", true, true},
		{"[::ffff:203.0.113.10]:8888", false, false},
		{"[::ffff:10.0.0.1]:8888", false, true},
		{"not an address", false, false},
	} {
		err := CheckPublicTLS(c.addr, c.tls)
		if (err == nil) != c.ok {
			t.Errorf("%s tls=%v: %v", c.addr, c.tls, err)
		}
	}
}
