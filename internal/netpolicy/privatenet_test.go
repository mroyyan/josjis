package netpolicy

import "testing"

// The private networks the installer sets up (WireGuard in 10.x, Tailscale in 100.64.0.0/10) are
// accepted for a panel bind; a public address is not.
func TestPrivateNetworkBindsAreAccepted(t *testing.T) {
	for _, a := range []string{"10.88.0.1:23456", "10.200.7.1:23456", "100.101.102.103:23456", "100.64.0.1:23456", "100.127.255.254:23456"} {
		if err := CheckBind(a, false); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
	for _, a := range []string{"100.128.0.1:23456", "100.63.255.255:23456", "11.0.0.1:23456", "0.0.0.0:23456"} {
		if err := CheckBind(a, false); err == nil {
			t.Errorf("%s accepted", a)
		}
	}
}
