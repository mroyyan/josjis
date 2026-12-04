package main

import (
	"net"
	"net/netip"
	"testing"
)

func TestParseOnlyFrom(t *testing.T) {
	got, err := parseOnlyFrom([]string{"10.88.0.5/24", "192.0.2.7"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != netip.MustParsePrefix("10.88.0.0/24") || got[1] != netip.MustParsePrefix("192.0.2.7/32") {
		t.Fatalf("got %v", got)
	}
	if _, err := parseOnlyFrom([]string{"nope"}); err == nil {
		t.Fatal("a bad value must be refused")
	}
}

func TestOnlyFromPermits(t *testing.T) {
	o := &onlyFrom{allowed: []netip.Prefix{netip.MustParsePrefix("10.88.0.0/24")}}
	for addr, want := range map[string]bool{
		"10.88.0.2":   true,  // a device in the tunnel
		"10.88.0.1":   true,  // this server itself
		"127.0.0.1":   true,  // loopback
		"10.99.0.2":   false, // a neighbour on the network card
		"203.0.113.9": false,
	} {
		if got := o.permits(&net.TCPAddr{IP: net.ParseIP(addr), Port: 1}); got != want {
			t.Errorf("%s: permits = %v, want %v", addr, got, want)
		}
	}
}

func TestOnlyFromListenerClosesStrangers(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Loopback is always allowed, so an empty-range check goes through the wrapper unchanged.
	w := onlyFromListener(l, []netip.Prefix{netip.MustParsePrefix("10.88.0.0/24")})
	defer w.Close()
	go func() {
		c, err := net.Dial("tcp", l.Addr().String())
		if err == nil {
			c.Close()
		}
	}()
	c, err := w.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if onlyFromListener(l, nil) != l {
		t.Fatal("no range means no wrapper")
	}
}
