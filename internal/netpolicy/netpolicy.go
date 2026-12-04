// Package netpolicy decides which addresses the panel may listen on. The
// panel must never be reachable from the public internet by accident.
package netpolicy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

var ErrPublic = errors.New("netpolicy: refusing to listen on a public or unspecified address")

var allowedPrefixes = mustPrefixes(
	"127.0.0.0/8",    // loopback
	"::1/128",        // loopback
	"10.0.0.0/8",     // private
	"172.16.0.0/12",  // private
	"192.168.0.0/16", // private
	"100.64.0.0/10",  // carrier grade NAT range used by Tailscale and Headscale
	"fc00::/7",       // unique local
	"fd7a:115c:a1e0::/48",
)

func mustPrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// CheckBind validates a "host:port" listen address. Only loopback and private
// network addresses are accepted. Host names, empty hosts and multicast
// addresses are always refused. allowPublic must be set by an explicit operator
// decision to accept any other IP address, including the unspecified ones
// (0.0.0.0, ::): public mode needs them, because on a cloud server the public
// address is translated by the provider and is not on any interface.
func CheckBind(addr string, allowPublic bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("netpolicy: bad listen address %q: %w", addr, err)
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("netpolicy: bad port in %q", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("netpolicy: host must be an IP address, got %q", host)
	}
	ip = ip.Unmap()
	if ip.IsMulticast() || (ip.IsUnspecified() && !allowPublic) {
		return ErrPublic
	}
	for _, p := range allowedPrefixes {
		if p.Contains(ip) {
			return nil
		}
	}
	if allowPublic {
		return nil
	}
	return ErrPublic
}

// IsLoopback reports whether the listen address is loopback only.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// IsPrivate reports whether the host of a listen address is loopback or in a private range, the
// addresses the panel accepts without --allow-public.
func IsPrivate(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, p := range allowedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ErrPublicWithoutTLS is returned for a public listen address when visitors would not be on HTTPS.
var ErrPublicWithoutTLS = errors.New("netpolicy: a public listen address needs HTTPS (--tls-cert and --tls-key, or an https --public-origin for a proxy that ends TLS): without it passwords and session cookies would cross the internet in clear text")

// CheckPublicTLS refuses a listen address that is not loopback or private unless tlsInEffect says
// visitors reach the panel over HTTPS. Call it after CheckBind.
func CheckPublicTLS(addr string, tlsInEffect bool) error {
	if IsPrivate(addr) || tlsInEffect {
		return nil
	}
	return ErrPublicWithoutTLS
}
