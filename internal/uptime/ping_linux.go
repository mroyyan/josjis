//go:build linux

package uptime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// Ping without privileges. Linux offers ICMP "datagram" sockets
// (socket(AF_INET, SOCK_DGRAM, IPPROTO_ICMP), and the IPv6 twin) to the groups
// listed in net.ipv4.ping_group_range (systemd sets it to every group by
// default since version 243, in a file Debian and Ubuntu ship). Such a socket can
// only send ICMP echo requests and receive the replies the kernel matches to
// it: it cannot forge headers, sniff other traffic or send any other ICMP
// type, so the panel needs no capability and no raw socket. The kernel fills in
// the identifier (and, for IPv4, checks the type) itself.
//
// The panel's unit allows it as it stands: RestrictAddressFamilies has AF_INET
// and AF_INET6, socket(2) is in @system-service, and the panel shares the host's
// network namespace, where the sysctl is read.

var errPingUnavailable = errors.New("ICMP datagram sockets are not allowed")

func pingSocket(a netip.Addr) (int, error) {
	family, proto := unix.AF_INET, unix.IPPROTO_ICMP
	if a.Is6() {
		family, proto = unix.AF_INET6, unix.IPPROTO_ICMPV6
	}
	fd, err := unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		// EACCES: the group is outside ping_group_range. EAFNOSUPPORT,
		// EPROTONOSUPPORT, EPERM: a sandbox or a kernel without ping sockets.
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EPROTONOSUPPORT) {
			return -1, errPingUnavailable
		}
		return -1, err
	}
	return fd, nil
}

// PingAvailable reports whether this process may open an ICMP datagram socket.
// It sends nothing.
func PingAvailable() error {
	fd, err := pingSocket(netip.IPv4Unspecified())
	if err != nil {
		return err
	}
	_ = unix.Close(fd)
	return nil
}

// echoRequest builds an ICMP echo request. The identifier is left at zero: the
// kernel puts the socket's own one in. The IPv4 checksum is set here (the
// kernel recomputes it anyway); the IPv6 one is always the kernel's.
func echoRequest(v6 bool, seq uint16, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	b[0] = 8 // echo request
	if v6 {
		b[0] = 128
	}
	binary.BigEndian.PutUint16(b[6:], seq)
	copy(b[8:], payload)
	if !v6 {
		binary.BigEndian.PutUint16(b[2:], icmpChecksum(b))
	}
	return b
}

func icmpChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}

// isReply reports whether b is the echo reply to request seq carrying payload.
// The kernel only hands this socket replies with its identifier; the random
// payload makes a forged or stale reply useless.
func isReply(b []byte, v6 bool, seq uint16, payload []byte) bool {
	want := byte(0)
	if v6 {
		want = 129
	}
	return len(b) == 8+len(payload) && b[0] == want && b[1] == 0 && binary.BigEndian.Uint16(b[6:]) == seq && bytes.Equal(b[8:], payload)
}

// systemEcho sends PingCount echo requests to a and returns the round trip of
// each one (0 when it was lost). An error means nothing could be sent.
func systemEcho(ctx context.Context, a netip.Addr) ([]time.Duration, error) {
	if !a.IsValid() || a.Zone() != "" {
		return nil, errors.New(ErrNonPublic)
	}
	fd, err := pingSocket(a)
	if err != nil {
		return nil, err
	}
	var sa unix.Sockaddr
	if a.Is4() {
		sa = &unix.SockaddrInet4{Addr: a.As4()}
	} else {
		sa = &unix.SockaddrInet6{Addr: a.As16()}
	}
	// Connecting fixes the destination: every write goes to this one address.
	if err := unix.Connect(fd, sa); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "icmp")
	pc, err := net.FilePacketConn(f)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	defer pc.Close()
	conn, ok := pc.(net.Conn)
	if !ok {
		return nil, errors.New(ErrConnect)
	}
	payload := make([]byte, pingPayload)
	if _, err := rand.Read(payload); err != nil {
		return nil, err
	}
	v6 := a.Is6()
	rtts := make([]time.Duration, PingCount)
	buf := make([]byte, 512)
	for i := 0; i < PingCount; i++ {
		if ctx.Err() != nil {
			break
		}
		seq := uint16(i + 1)
		start := time.Now()
		if _, err := conn.Write(echoRequest(v6, seq, payload)); err != nil {
			if i == 0 {
				return nil, err
			}
			continue
		}
		deadline := start.Add(pingWait)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		_ = conn.SetReadDeadline(deadline)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				break // timed out: lost
			}
			if isReply(buf[:n], v6, seq, payload) {
				rtts[i] = time.Since(start)
				if rtts[i] <= 0 {
					rtts[i] = time.Nanosecond
				}
				break
			}
		}
		if wait := pingGap - time.Since(start); wait > 0 && i < PingCount-1 {
			select {
			case <-ctx.Done():
				return rtts, nil
			case <-time.After(wait):
			}
		}
	}
	return rtts, nil
}
