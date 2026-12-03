//go:build !linux

package uptime

import (
	"context"
	"errors"
	"net/netip"
	"time"
)

// Ping checks use Linux ICMP datagram sockets; elsewhere they are not offered.
var errPingUnavailable = errors.New("ICMP datagram sockets are not available on this system")

// PingAvailable reports whether this process may open an ICMP datagram socket.
func PingAvailable() error { return errPingUnavailable }

func systemEcho(context.Context, netip.Addr) ([]time.Duration, error) {
	return nil, errPingUnavailable
}
