package main

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// parseOnlyFrom reads the --only-from values: addresses or CIDR ranges.
func parseOnlyFrom(vals []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if p, err := netip.ParsePrefix(v); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(v)
		if err != nil {
			return nil, fmt.Errorf("--only-from %q is not an address or a CIDR range", v)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// onlyFromListener closes at once every connection whose peer is not loopback and not in allowed.
// A server that listens on its WireGuard address still has that address on the machine as a whole:
// a neighbour on the same network segment can send packets for it through the network card
// without any tunnel. Only the tunnel's own range (and this server itself) is let in, which a
// neighbour cannot fake because the answers would go into the tunnel instead of back to it.
func onlyFromListener(l net.Listener, allowed []netip.Prefix) net.Listener {
	if len(allowed) == 0 {
		return l
	}
	return &onlyFrom{Listener: l, allowed: allowed}
}

type onlyFrom struct {
	net.Listener
	allowed []netip.Prefix
}

func (o *onlyFrom) permits(a net.Addr) bool {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return false
	}
	ip, ok := netip.AddrFromSlice(ta.IP)
	if !ok {
		return false
	}
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	for _, p := range o.allowed {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (o *onlyFrom) Accept() (net.Conn, error) {
	for {
		c, err := o.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if o.permits(c.RemoteAddr()) {
			return c, nil
		}
		_ = c.Close()
	}
}
