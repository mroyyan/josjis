//go:build linux

package uptime

import (
	"context"
	"testing"
)

func TestEchoPacket(t *testing.T) {
	payload := []byte("0123456789abcdef")
	req := echoRequest(false, 2, payload)
	if req[0] != 8 || icmpChecksum(req) != 0 {
		t.Fatalf("v4 request %x", req)
	}
	if r6 := echoRequest(true, 2, payload); r6[0] != 128 {
		t.Fatalf("v6 request %x", r6)
	}
	reply := append([]byte(nil), req...)
	reply[0], reply[4], reply[5] = 0, 0x12, 0x34 // the kernel's identifier
	if !isReply(reply, false, 2, payload) {
		t.Fatal("reply not recognised")
	}
	otherSeq := echoRequest(false, 3, payload)
	otherSeq[0] = 0
	for name, b := range map[string][]byte{
		"other seq":     otherSeq,
		"request":       req,
		"short":         reply[:10],
		"other payload": append(append([]byte(nil), reply[:8]...), []byte("fedcba9876543210")...),
		"longer":        append(append([]byte(nil), reply...), 0),
	} {
		if isReply(b, false, 2, payload) {
			t.Errorf("%s accepted", name)
		}
	}
	if isReply(reply, true, 2, payload) {
		t.Error("an IPv4 reply was accepted on an IPv6 socket")
	}
}

// A real echo to this machine, when the system allows ICMP datagram sockets
// (net.ipv4.ping_group_range). The address check is lifted for loopback only.
func TestSystemPingToLoopback(t *testing.T) {
	if err := PingAvailable(); err != nil {
		t.Skipf("ICMP datagram sockets are not allowed here: %v", err)
	}
	c := &Checker{AllowPrivate: true}
	r := c.Check(context.Background(), Target{Type: "ping", Host: "127.0.0.1"})
	if !r.OK || r.Lost != 0 {
		t.Fatalf("127.0.0.1: %+v", r)
	}
	if r := c.Check(context.Background(), Target{Type: "ping", Host: "::1"}); !r.OK {
		t.Logf("::1 (IPv6 may be off here): %+v", r)
	}
	// Without AllowPrivate the same address is refused before any socket opens.
	if r := (&Checker{}).Check(context.Background(), Target{Type: "ping", Host: "127.0.0.1"}); r.OK || !r.Refused {
		t.Fatalf("loopback was pinged: %+v", r)
	}
}
