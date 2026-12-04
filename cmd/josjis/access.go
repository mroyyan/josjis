package main

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// serverAddr is what setup could learn about the address of this server. It is only ever a help
// for the person reading the instructions: when it is not sure it says nothing, and the message
// prints the placeholder SERVER-IP instead of a wrong address.
type serverAddr struct {
	Public  netip.Addr // a public IPv4 address of this server, if one is certain
	Private netip.Addr // a private IPv4 address, used only when there is no public one
}

// notPublic lists IPv4 ranges that are never reachable from the internet, besides the private ones.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // carrier grade NAT, Tailscale
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
}

func isPublicV4(a netip.Addr) bool {
	if !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// chooseServerAddr picks the address to show. local are the addresses of the network interfaces;
// outbound is the address the system would use to reach the internet (invalid if unknown).
// A single public address is taken; with several, only the one the system uses for outgoing
// traffic; with none, a private one only if it is the outgoing one or the only one.
func chooseServerAddr(local []netip.Addr, outbound netip.Addr) serverAddr {
	var pubs, privs []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, a := range local {
		a = a.Unmap()
		if !a.Is4() || seen[a] || !a.IsGlobalUnicast() || a.IsLinkLocalUnicast() {
			continue
		}
		seen[a] = true
		if isPublicV4(a) {
			pubs = append(pubs, a)
		} else {
			privs = append(privs, a)
		}
	}
	outbound = outbound.Unmap()
	pick := func(list []netip.Addr) netip.Addr {
		if len(list) == 1 {
			return list[0]
		}
		for _, a := range list {
			if a == outbound {
				return a
			}
		}
		return netip.Addr{}
	}
	if len(pubs) > 0 {
		return serverAddr{Public: pick(pubs)}
	}
	return serverAddr{Private: pick(privs)}
}

// interfaceAddrs lists the addresses of this machine's network interfaces.
func interfaceAddrs() []netip.Addr {
	var out []netip.Addr
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Addr())
		}
	}
	return out
}

// outboundAddr is the local address the system would use to reach the internet. A UDP "connection"
// sends nothing; it only asks the routing table.
func outboundAddr() netip.Addr {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return netip.Addr{}
	}
	defer c.Close()
	if ua, ok := c.LocalAddr().(*net.UDPAddr); ok {
		if a, ok := netip.AddrFromSlice(ua.IP); ok {
			return a.Unmap()
		}
	}
	return netip.Addr{}
}

// sshUser is the account to show in the ssh command: the one that ran sudo, else a placeholder.
func sshUser(sudoUser string) string {
	if sudoUser != "" && sudoUser != "root" && !strings.ContainsAny(sudoUser, " \t\n@:/") {
		return sudoUser
	}
	return "YOUR-USER"
}

// accessMessage is what `josjis setup` prints at the end of a private install: the real port, the
// address of this server as far as it is certain, the next steps and the ways to get in.
func accessMessage(port int, addr serverAddr, user string) string {
	var b strings.Builder
	host := "SERVER-IP"
	if addr.Public.IsValid() {
		host = addr.Public.String()
	}
	fmt.Fprintf(&b, `Installed.

The panel is private: it listens on 127.0.0.1:%[1]d only (a random port, kept in %[2]s) and
nothing outside this server can reach it until you choose how.

1. On this server, create the administrator and start the services:
     sudo -u josjis josjis init-admin --data /var/lib/josjis
     sudo systemctl enable --now josjis-agent josjis-panel

2. On your own computer, open a tunnel (leave it running):
     ssh -L %[1]d:127.0.0.1:%[1]d %[3]s@%[4]s
   then open this in your browser:
     http://127.0.0.1:%[1]d
`, port, panelEnv, user, host)
	switch {
	case addr.Public.IsValid():
		fmt.Fprintf(&b, "   (%s is this server's public address.)\n", addr.Public)
	case addr.Private.IsValid():
		fmt.Fprintf(&b, `   Replace SERVER-IP with this server's public address, which your provider shows in its
   console (cloud servers often show only a private address here). The only address found on
   this server is %s, which is private: it works only from the same private network or VPN.
`, addr.Private)
	default:
		b.WriteString("   Replace SERVER-IP with the address your provider shows for this server, or find it with:\n     ip -4 addr   (look for an address that is not 127.x, 10.x, 172.16-31.x or 192.168.x)\n")
	}
	b.WriteString(`
Then sign in with the administrator and your authenticator app.

Do not want to type the tunnel command each time? Choose a private network instead, still closed to
the internet: sudo josjis access wireguard enable, or sudo josjis access tailscale enable
(docs/private-access.md). The opt-in public address is in docs/public-mode.md.
https://github.com/mroyyan/josjis/blob/main/docs/private-access.md
`)
	return b.String()
}
