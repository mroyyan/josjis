package main

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"
)

func addrs(list ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func TestChooseServerAddr(t *testing.T) {
	none := netip.Addr{}
	cases := []struct {
		name     string
		local    []netip.Addr
		out      netip.Addr
		pub, prv string
	}{
		{"one public", addrs("127.0.0.1", "15.232.145.55", "fe80::1", "2001:db8::1"), none, "15.232.145.55", ""},
		{"public wins over private", addrs("10.0.0.5", "15.232.145.55", "172.17.0.1"), none, "15.232.145.55", ""},
		{"two public, outbound decides", addrs("15.232.145.55", "18.140.1.2"), netip.MustParseAddr("18.140.1.2"), "18.140.1.2", ""},
		{"two public, unsure", addrs("15.232.145.55", "18.140.1.2"), none, "", ""},
		{"only private", addrs("127.0.0.1", "172.26.5.9"), none, "", "172.26.5.9"},
		{"two private, outbound decides", addrs("172.26.5.9", "172.17.0.1"), netip.MustParseAddr("172.26.5.9"), "", "172.26.5.9"},
		{"two private, unsure", addrs("172.26.5.9", "172.17.0.1"), none, "", ""},
		{"tailscale address is not public", addrs("100.101.102.103"), none, "", "100.101.102.103"},
		{"documentation range is not public", addrs("203.0.113.9"), none, "", "203.0.113.9"},
		{"nothing usable", addrs("127.0.0.1", "::1", "169.254.1.1"), none, "", ""},
		{"ipv4 mapped", addrs("::ffff:15.232.145.55"), none, "15.232.145.55", ""},
	}
	for _, c := range cases {
		got := chooseServerAddr(c.local, c.out)
		pub, prv := "", ""
		if got.Public.IsValid() {
			pub = got.Public.String()
		}
		if got.Private.IsValid() {
			prv = got.Private.String()
		}
		if pub != c.pub || prv != c.prv {
			t.Errorf("%s: got public %q private %q, want %q %q", c.name, pub, prv, c.pub, c.prv)
		}
	}
}

func TestAccessMessageWithAPublicAddress(t *testing.T) {
	m := accessMessage(23456, chooseServerAddr(addrs("15.232.145.55"), netip.Addr{}), "ubuntu")
	for _, want := range []string{
		"ssh -L 23456:127.0.0.1:23456 ubuntu@15.232.145.55", "http://127.0.0.1:23456", "init-admin --data /var/lib/josjis",
		"sudo systemctl enable --now josjis-agent josjis-panel", "/etc/josjis/panel.env",
		"josjis access wireguard enable", "josjis access tailscale enable", "docs/private-access.md", "docs/public-mode.md",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("missing %q in:\n%s", want, m)
		}
	}
	if strings.Contains(m, "SERVER-IP") {
		t.Errorf("a certain address must not leave the placeholder:\n%s", m)
	}
}

func TestAccessMessageWithOnlyAPrivateAddressSaysSo(t *testing.T) {
	m := accessMessage(20001, chooseServerAddr(addrs("172.26.5.9"), netip.Addr{}), "YOUR-USER")
	for _, want := range []string{"YOUR-USER@SERVER-IP", "172.26.5.9", "private", "console"} {
		if !strings.Contains(m, want) {
			t.Errorf("missing %q in:\n%s", want, m)
		}
	}
}

func TestAccessMessageWhenUnsureUsesThePlaceholderAndSaysHowToFindIt(t *testing.T) {
	m := accessMessage(20001, serverAddr{}, "YOUR-USER")
	for _, want := range []string{"ssh -L 20001:127.0.0.1:20001 YOUR-USER@SERVER-IP", "ip -4 addr", "provider"} {
		if !strings.Contains(m, want) {
			t.Errorf("missing %q in:\n%s", want, m)
		}
	}
}

func TestSSHUser(t *testing.T) {
	for in, want := range map[string]string{"ubuntu": "ubuntu", "": "YOUR-USER", "root": "YOUR-USER", "a b": "YOUR-USER", "x@y": "YOUR-USER"} {
		if got := sshUser(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}

func TestSetupPrintsTheRealValuesAtTheEnd(t *testing.T) {
	e, _, _ := fakeEnv(t)
	e.PickPort = func() (int, error) { return 27001, nil }
	e.Addrs = func() []netip.Addr { return addrs("127.0.0.1", "15.232.145.55") }
	e.SudoUser = "deploy"
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	out := e.Out.(*bytes.Buffer).String()
	for _, want := range []string{"ssh -L 27001:127.0.0.1:27001 deploy@15.232.145.55", "open this in your browser", "http://127.0.0.1:27001", "docs/public-mode.md"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
