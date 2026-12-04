package main

import (
	"net/netip"
	"strings"
	"testing"
)

func TestRepeatedSetupWithAnAdministratorDoesNotRepeatTheFirstTimeSteps(t *testing.T) {
	n := newNetHost(t)
	n.h().admins = 0
	out, err := setupOn(t, n, nil, nil)
	if err != nil || !strings.Contains(out, "init-admin") || !strings.Contains(out, "ssh -L") {
		t.Fatalf("first run: %v\n%s", err, out)
	}
	n.h().admins = 1
	out, err = setupOn(t, n, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "init-admin") || strings.Contains(out, "ssh -L") || !strings.Contains(out, "is installed here and an administrator exists") || !strings.Contains(out, "josjis access status") || !strings.Contains(out, "unchanged") {
		t.Errorf("second run:\n%s", out)
	}
}

func TestPrivateAddressRefusalEndsWithAFullStop(t *testing.T) {
	err := validPublicIP(netip.MustParseAddr("10.0.2.15"))
	if err == nil || !strings.HasSuffix(err.Error(), "public address.") {
		t.Errorf("%v", err)
	}
}
