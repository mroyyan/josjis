package netpolicy

import "testing"

func TestCheckBind(t *testing.T) {
	ok := []string{
		"127.0.0.1:8888", "127.5.5.5:1", "[::1]:8888", "10.1.2.3:8888", "172.16.0.5:8888",
		"172.31.255.255:8888", "192.168.1.10:8888", "100.64.0.1:8888", "100.127.255.254:8888",
		"[fd00::1]:8888", "[fd7a:115c:a1e0::1]:8888", "[::ffff:127.0.0.1]:8888",
	}
	for _, a := range ok {
		if err := CheckBind(a, false); err != nil {
			t.Errorf("CheckBind(%q) should pass: %v", a, err)
		}
	}
	refused := []string{
		"0.0.0.0:8888", "[::]:8888", ":8888", "8888", "localhost:8888", "example.com:8888",
		"8.8.8.8:8888", "203.0.113.40:8888", "172.32.0.1:8888", "172.15.255.255:8888", "100.128.0.1:8888",
		"192.169.0.1:8888", "[2001:db8::1]:8888", "127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1:abc",
		"224.0.0.1:8888", "[ff02::1]:8888", "127.0.0.1", "", "[::ffff:8.8.8.8]:8888",
	}
	for _, a := range refused {
		if err := CheckBind(a, false); err == nil {
			t.Errorf("CheckBind(%q) should be refused", a)
		}
	}
}

func TestAllowPublicIsExplicit(t *testing.T) {
	if err := CheckBind("203.0.113.40:8888", true); err != nil {
		t.Errorf("public IP with explicit allow should pass: %v", err)
	}
	// Public mode listens on all addresses (a cloud server's public IP is not on an interface),
	// but only with the explicit allow.
	for _, a := range []string{"0.0.0.0:8888", "[::]:8888"} {
		if err := CheckBind(a, false); err == nil {
			t.Errorf("%q must be refused without allowPublic", a)
		}
		if err := CheckBind(a, true); err != nil {
			t.Errorf("%q must pass with allowPublic (public mode): %v", a, err)
		}
	}
	for _, a := range []string{"localhost:8888", "224.0.0.1:8888", ":8888"} {
		if err := CheckBind(a, true); err == nil {
			t.Errorf("%q must be refused even with allowPublic", a)
		}
	}
}

func TestIsLoopback(t *testing.T) {
	if !IsLoopback("127.0.0.1:8888") || !IsLoopback("[::1]:1") {
		t.Error("loopback not detected")
	}
	if IsLoopback("10.0.0.1:8888") || IsLoopback("garbage") {
		t.Error("non loopback detected as loopback")
	}
}
