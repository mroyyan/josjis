package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// netHost is a fake server for the private-network modes: the file system is a temporary
// directory, every command is recorded and answered from the fields.
type netHost struct {
	*fakeHost
	e        publicEnv
	active   map[string]bool // systemctl units that are active
	tools    map[string]bool // programs on the path
	noKernel bool
	addrOut  string
	routeOut string
	udpBusy  map[int]bool
	randSeq  []int
	tsIPs    []string // successive answers of `tailscale ip -4`; the last one repeats; "" = none
	tsIPCall int
	tsUpOut  string
	tsUpErr  error
	tsDNS    string
	tsEnv    string
	captures []capture
	syncs    []string // contents of the config given to `wg syncconf`
	hs       string   // output of `wg show ... latest-handshakes`
	udpFw    []string
	fwUDPRes string
	aptFail  map[string]bool
	authSeen []string // modes of the TS auth key file when tailscale up ran
}

type capture struct {
	stdin, name string
	args        []string
}

func newNetHost(t *testing.T) *netHost {
	h, e := newFakeHost(t)
	n := &netHost{fakeHost: h, active: map[string]bool{}, tools: map[string]bool{}, udpBusy: map[int]bool{}, fwUDPRes: "off", aptFail: map[string]bool{}}
	n.tools["wg"], n.tools["wg-quick"], n.tools["qrencode"] = true, true, true
	n.addrOut = "2: eth0    inet 172.31.5.9/20 brd 172.31.15.255 scope global eth0\n1: lo    inet 127.0.0.1/8 scope host lo\n"
	n.routeOut = "default via 172.31.0.1 dev eth0\n172.31.0.0/20 dev eth0 proto kernel scope link src 172.31.5.9\n"
	h.local = []string{"127.0.0.1", "172.31.5.9"}
	h.meta = serverIP
	e.Run = func(name string, args ...string) error {
		call := name + " " + strings.Join(args, " ")
		h.calls = append(h.calls, call)
		switch {
		case name == "systemctl" && len(args) > 0 && args[0] == "is-active":
			u := args[len(args)-1]
			if u == "josjis-panel" {
				u = "josjis-panel.service"
			}
			if n.active[u] || (u == "josjis-panel.service" && h.active) {
				return nil
			}
			return errors.New("inactive")
		case name == "systemctl" && len(args) > 2 && args[0] == "enable" && args[1] == "--now":
			n.active[args[2]] = true
		case name == "systemctl" && len(args) > 2 && args[0] == "disable" && args[1] == "--now":
			delete(n.active, args[2])
		case name == "modprobe":
			if n.noKernel {
				return errors.New("modprobe: FATAL: Module wireguard not found")
			}
		case name == "apt-get" || name == "env":
			for _, a := range args {
				if n.aptFail[a] {
					return errors.New("E: unable to locate package " + a)
				}
			}
			if name == "env" {
				for _, a := range args {
					switch a {
					case "wireguard-tools":
						n.tools["wg"], n.tools["wg-quick"] = true, true
					case "qrencode":
						n.tools["qrencode"] = true
					}
				}
			}
		case name == "wg" && len(args) > 0 && args[0] == "syncconf":
			b, _ := os.ReadFile(args[2])
			n.syncs = append(n.syncs, string(b))
		}
		return nil
	}
	e.Output = func(name string, args ...string) (string, error) {
		switch {
		case name == "ip" && len(args) > 0 && args[0] == "-4" && len(args) > 1 && args[1] == "-o":
			return n.addrOut, nil
		case name == "ip":
			return n.routeOut, nil
		case name == "wg":
			return n.hs, nil
		case name == "tailscale" && len(args) > 0 && args[0] == "ip":
			if len(n.tsIPs) == 0 {
				return "", errors.New("not logged in")
			}
			i := n.tsIPCall
			if i >= len(n.tsIPs) {
				i = len(n.tsIPs) - 1
			}
			n.tsIPCall++
			if n.tsIPs[i] == "" {
				return "", errors.New("Logged out.")
			}
			return n.tsIPs[i] + "\n", nil
		case name == "tailscale" && len(args) > 0 && args[0] == "status" && len(args) > 1:
			return `{"Self":{"DNSName":"` + n.tsDNS + `"}}`, nil
		case name == "tailscale" && len(args) > 0 && args[0] == "status":
			return "100.101.102.103  panel-server  you@  linux  -\n", nil
		}
		return "", nil
	}
	e.LookPath = func(p string) (string, error) {
		if n.tools[p] {
			return "/usr/bin/" + p, nil
		}
		return "", errors.New("not found")
	}
	e.Capture = func(stdin, name string, args ...string) (string, error) {
		n.captures = append(n.captures, capture{stdin, name, args})
		h.calls = append(h.calls, "CAPTURE "+name+" "+strings.Join(args, " "))
		switch name {
		case "qrencode":
			return "▄▄▄▄▄ QR-CODE-BLOCKS ▄▄▄▄▄\n", nil
		case "tailscale":
			if b, err := os.ReadFile(filepath.Join(h.root, tsAuthKeyTmp)); err == nil && len(b) > 0 {
				st, _ := os.Stat(filepath.Join(h.root, tsAuthKeyTmp))
				n.authSeen = append(n.authSeen, st.Mode().Perm().String())
			}
			return n.tsUpOut, n.tsUpErr
		}
		return "", nil
	}
	e.Outbound = func() netip.Addr { return netip.Addr{} }
	e.UDPFree = func(p int) error {
		if n.udpBusy[p] {
			return errors.New("in use")
		}
		return nil
	}
	e.RandInt = func(m int) int {
		if len(n.randSeq) == 0 {
			return 21234 % m
		}
		v := n.randSeq[0]
		n.randSeq = n.randSeq[1:]
		return v % m
	}
	e.FirewallUDP = func(port int, add bool) (string, error) {
		n.udpFw = append(n.udpFw, map[bool]string{true: "add ", false: "remove "}[add]+itoa(port))
		return n.fwUDPRes, nil
	}
	e.Getenv = func(k string) string {
		if k == "TS_AUTHKEY" {
			return n.tsEnv
		}
		return ""
	}
	e.Sleep = func(d time.Duration) { h.sleeps = append(h.sleeps, d) }
	n.e = e
	return n
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func (n *netHost) out() string { return n.fakeHost.out.String() }

func (n *netHost) accessState() accessState {
	var s accessState
	_ = json.Unmarshal([]byte(n.read(accessStatePath)), &s)
	return s
}

func (n *netHost) exists(p string) bool { return fileExists(filepath.Join(n.root, p)) }

func (n *netHost) mode(p string) os.FileMode {
	st, err := os.Stat(filepath.Join(n.root, p))
	if err != nil {
		n.t.Fatalf("%s: %v", p, err)
	}
	return st.Mode().Perm()
}

func (n *netHost) callsWith(sub string) []string { return n.called2(sub) }
func (n *netHost) called2(sub string) []string {
	var out []string
	for _, c := range n.calls {
		if strings.Contains(c, sub) {
			out = append(out, c)
		}
	}
	return out
}

var clientKeyRe = regexp.MustCompile(`(?m)^PrivateKey = (\S+)$`)

// clientPrivateKeys returns the private keys printed in the output (the devices'; the server's is never printed).
func (n *netHost) clientPrivateKeys() []string {
	var out []string
	for _, m := range clientKeyRe.FindAllStringSubmatch(n.out(), -1) {
		out = append(out, m[1])
	}
	return out
}

// walkFiles returns every file under the fake root with its text.
func (n *netHost) walkFiles() map[string]string {
	m := map[string]string{}
	_ = filepath.WalkDir(n.root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			m[strings.TrimPrefix(p, n.root)] = string(b)
		}
		return nil
	})
	return m
}

// --- subnet and port ---

func TestParseUsedPrefixesAndClashDetection(t *testing.T) {
	addr := "2: eth0    inet 10.88.0.5/24 brd 10.88.0.255 scope global eth0\n3: docker0 inet 172.17.0.1/16 scope global docker0\n"
	route := "default via 10.88.0.1 dev eth0\n10.88.0.0/24 dev eth0 proto kernel\n169.254.169.254 via 10.88.0.1 dev eth0\n10.99.0.0/24 dev wg-josjis scope link\n"
	used := parseUsedPrefixes(addr, route)
	has := func(p string) bool {
		for _, u := range used {
			if u == netip.MustParsePrefix(p) {
				return true
			}
		}
		return false
	}
	if !has("10.88.0.0/24") || !has("172.17.0.0/16") || !has("169.254.169.254/32") {
		t.Fatalf("used %v", used)
	}
	if has("10.99.0.0/24") {
		t.Error("our own interface counted as a clash")
	}
	c := netip.MustParsePrefix(wgDefaultSubnet)
	if !subnetClashes(c, used) {
		t.Error("10.88.0.0/24 should clash with the interface address")
	}
	if subnetClashes(netip.MustParsePrefix("10.89.0.0/24"), used) {
		t.Error("10.89.0.0/24 is free")
	}
	// A /16 that covers the candidate clashes; a /8 route to a router does not.
	if !subnetClashes(c, []netip.Prefix{netip.MustParsePrefix("10.88.0.0/16")}) {
		t.Error("a /16 hides real addresses")
	}
	if subnetClashes(c, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}) {
		t.Error("a /8 route is no clash: ours is narrower")
	}
}

func TestSubnetChoiceAvoidsWhatTheServerUses(t *testing.T) {
	n := newNetHost(t)
	if p, err := n.e.chooseSubnet(""); err != nil || p.String() != "10.88.0.0/24" {
		t.Fatalf("free server: %v %v", p, err)
	}
	n.addrOut += "4: br0 inet 10.88.0.1/24 scope global br0\n"
	n.routeOut += "10.89.0.0/16 dev docker0\n10.90.0.0/24 via 10.88.0.254 dev br0\n"
	if p, err := n.e.chooseSubnet(""); err != nil || p.String() != "10.91.0.0/24" {
		t.Fatalf("clashes: %v %v", p, err)
	}
	if _, err := n.e.chooseSubnet("10.88.0.0/24"); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("explicit clash accepted: %v", err)
	}
	if p, err := n.e.chooseSubnet("10.77.3.0/24"); err != nil || p.String() != "10.77.3.0/24" {
		t.Fatalf("explicit free: %v %v", p, err)
	}
	for _, bad := range []string{"8.8.8.0/24", "10.0.0.0/16", "10.0.0.5/24", "nope"} {
		if _, err := n.e.chooseSubnet(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestUDPPortIsRandomFreeAndNeverTheWellKnownOne(t *testing.T) {
	n := newNetHost(t)
	n.randSeq = []int{51820 - 20000, 23456 - 20000, 30000 - 20000, 31000 - 20000}
	n.udpBusy[30000] = true
	p, err := n.e.chooseUDPPort()
	if err != nil || p != 31000 {
		t.Fatalf("port %d %v (51820, the panel's own port 23456 and a busy port must be skipped)", p, err)
	}
	if p == 51820 {
		t.Fatal("51820")
	}
}

// --- WireGuard ---

func TestWireGuardEnableCreatesEverythingAndPrintsTheKeyOnce(t *testing.T) {
	n := newNetHost(t)
	n.fwUDPRes = "added"
	n.h().active = true // the panel runs
	if err := enableWireGuard(n.e, wgOpts{Client: "phone"}); err != nil {
		t.Fatal(err)
	}
	st := n.accessState()
	w := st.WireGuard
	if st.Mode != "wireguard" || w == nil || w.Subnet != "10.88.0.0/24" || w.ServerAddress != "10.88.0.1" || w.Port < 20000 || w.Port == 51820 || w.Interface != "wg-josjis" {
		t.Fatalf("state %+v", st)
	}
	if w.Endpoint != serverIP {
		t.Errorf("endpoint %q", w.Endpoint)
	}
	if len(w.Clients) != 1 || w.Clients[0].Name != "phone" || w.Clients[0].Address != "10.88.0.2" || w.Clients[0].PublicKey == "" || w.Clients[0].PresharedKey == "" {
		t.Fatalf("clients %+v", w.Clients)
	}
	// panel.env: the wg address, the old port, nothing else
	if got := n.read(panelEnv); got != "JOSJIS_LISTEN=10.88.0.1:23456\nJOSJIS_EXTRA=--only-from 10.88.0.0/24\n" {
		t.Errorf("panel.env %q", got)
	}
	if got := n.read(dropinFile); !strings.Contains(got, "After=wg-quick@wg-josjis.service") || !strings.Contains(got, "Wants=wg-quick@wg-josjis.service") {
		t.Errorf("drop-in %q", got)
	}
	// files and modes
	if m := n.mode(accessStatePath); m != 0o600 {
		t.Errorf("access.json mode %v", m)
	}
	if m := n.mode(wgConf); m != 0o600 {
		t.Errorf("conf mode %v", m)
	}
	if m := n.mode(wgKeyFile); m != 0o600 {
		t.Errorf("key mode %v", m)
	}
	if m := n.mode(wgDir); m != 0o700 {
		t.Errorf("dir mode %v", m)
	}
	conf := n.read(wgConf)
	for _, want := range []string{"Address = 10.88.0.1/24", "ListenPort = " + itoa(w.Port), "PublicKey = " + w.Clients[0].PublicKey, "AllowedIPs = 10.88.0.2/32", "PresharedKey = " + w.Clients[0].PresharedKey} {
		if !strings.Contains(conf, want) {
			t.Errorf("server conf lacks %q:\n%s", want, conf)
		}
	}
	// services, firewall
	if len(n.called2("systemctl enable --now wg-quick@wg-josjis.service")) != 1 {
		t.Errorf("calls %v", n.calls)
	}
	if len(n.called2("systemctl restart josjis-panel")) != 1 {
		t.Errorf("the panel was not restarted once: %v", n.calls)
	}
	if len(n.udpFw) != 1 || n.udpFw[0] != "add "+itoa(w.Port) {
		t.Errorf("firewall %v", n.udpFw)
	}
	if len(n.fwCalls) != 0 {
		t.Errorf("a tcp rule was touched: %v", n.fwCalls)
	}
	// the screen
	out := n.out()
	keys := n.clientPrivateKeys()
	if len(keys) != 1 {
		t.Fatalf("printed %d client keys:\n%s", len(keys), out)
	}
	for _, want := range []string{"QR-CODE-BLOCKS", "Endpoint = " + serverIP + ":" + itoa(w.Port), "AllowedIPs = 10.88.0.1/32", "Address = 10.88.0.2/32", "SHOWN ONLY THIS ONCE", "NOT stored on this server", "http://10.88.0.1:23456", "plain http", "udp " + itoa(w.Port), "https://www.wireguard.com/install/", "Scan from QR code", "remove-client phone", "Opened udp"} {
		if !strings.Contains(out, want) {
			t.Errorf("screen lacks %q", want)
		}
	}
	serverKey := strings.TrimSpace(n.read(wgKeyFile))
	if strings.Contains(out, serverKey) {
		t.Error("the SERVER private key was printed")
	}
	// the QR step got the file on stdin, not in arguments
	if len(n.captures) != 1 || n.captures[0].name != "qrencode" || !strings.Contains(n.captures[0].stdin, keys[0]) {
		t.Fatalf("captures %+v", n.captures)
	}
	if strings.Join(n.captures[0].args, " ") != "-t ansiutf8 -o -" {
		t.Errorf("qrencode args %v", n.captures[0].args)
	}
	// the device's private key is nowhere on disk and in no command line
	for p, text := range n.walkFiles() {
		if strings.Contains(text, keys[0]) {
			t.Errorf("the device's private key is stored in %s", p)
		}
	}
	for _, c := range n.calls {
		if strings.Contains(c, keys[0]) || strings.Contains(c, w.Clients[0].PresharedKey) || strings.Contains(c, serverKey) {
			t.Errorf("a secret is in a command line: %s", c)
		}
	}
	// and the public key stored matches the printed private key
	if pub, err := wgPublicOf(keys[0]); err != nil || pub != w.Clients[0].PublicKey {
		t.Errorf("public key mismatch %v", err)
	}
}

func (n *netHost) h() *fakeHost { return n.fakeHost }

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestWireGuardWithoutQrencodePrintsTextOnly(t *testing.T) {
	n := newNetHost(t)
	n.tools["qrencode"] = false
	n.aptFail["qrencode"] = true
	if err := enableWireGuard(n.e, wgOpts{}); err != nil {
		t.Fatal(err)
	}
	out := n.out()
	if !strings.Contains(out, "No QR code") || !strings.Contains(out, "[Interface]") || !strings.Contains(out, "first-device") {
		t.Errorf("screen:\n%s", out)
	}
	if len(n.captures) != 0 {
		t.Errorf("qrencode ran although it is missing: %+v", n.captures)
	}
	if !strings.Contains(out, "text only") {
		t.Errorf("the owner is not told: %s", out)
	}
}

func TestWireGuardInstallsOnlyTheMissingPackagesFromApt(t *testing.T) {
	n := newNetHost(t)
	n.tools["wg"], n.tools["wg-quick"], n.tools["qrencode"] = false, false, false
	if err := enableWireGuard(n.e, wgOpts{}); err != nil {
		t.Fatal(err)
	}
	apt := n.called2("apt-get")
	if len(apt) < 3 || apt[0] != "apt-get update -qq" {
		t.Fatalf("apt calls %v", apt)
	}
	joined := strings.Join(apt, "\n")
	if !strings.Contains(joined, "install -y --no-install-recommends wireguard-tools") || !strings.Contains(joined, "install -y --no-install-recommends qrencode") {
		t.Errorf("%s", joined)
	}
	for _, c := range n.calls {
		if strings.Contains(c, "upgrade") || strings.Contains(c, "dist-upgrade") || strings.Contains(c, "sources.list") {
			t.Errorf("more than asked: %s", c)
		}
	}
	// With everything present, apt is not used at all.
	n2 := newNetHost(t)
	if err := enableWireGuard(n2.e, wgOpts{}); err != nil || len(n2.called2("apt-get")) != 0 {
		t.Fatalf("apt used although the tools exist: %v %v", err, n2.calls)
	}
	// A failing install of the required package stops everything and changes nothing.
	n3 := newNetHost(t)
	n3.tools["wg"] = false
	n3.aptFail["wireguard-tools"] = true
	if err := enableWireGuard(n3.e, wgOpts{}); err == nil || n3.exists(accessStatePath) || n3.exists(wgConf) {
		t.Fatalf("apt failure: %v", err)
	}
}

func TestWireGuardRefusesWhenTheKernelHasNoSupport(t *testing.T) {
	n := newNetHost(t)
	n.noKernel = true
	err := enableWireGuard(n.e, wgOpts{})
	if err == nil || !strings.Contains(err.Error(), "no WireGuard support") || !strings.Contains(err.Error(), "Tailscale") {
		t.Fatalf("%v", err)
	}
	if n.exists(accessStatePath) || n.exists(wgConf) || len(n.called2("apt-get")) != 0 || n.read(panelEnv) != untouchedEnv {
		t.Errorf("something changed: %v", n.calls)
	}
	// built in (the module directory exists): fine without modprobe
	n2 := newNetHost(t)
	n2.noKernel = true
	if err := os.MkdirAll(filepath.Join(n2.root, "/sys/module/wireguard"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := enableWireGuard(n2.e, wgOpts{}); err != nil {
		t.Fatalf("built-in module: %v", err)
	}
}

func TestWireGuardNeedsRootAndGoodNames(t *testing.T) {
	n := newNetHost(t)
	n.e.IsUID = 1000
	if err := enableWireGuard(n.e, wgOpts{}); err == nil {
		t.Error("ran as a user")
	}
	n.e.IsUID = 0
	for _, bad := range []string{"../x", "a b", "-x", "é", strings.Repeat("a", 33)} {
		if err := enableWireGuard(n.e, wgOpts{Client: bad}); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if err := enableWireGuard(n.e, wgOpts{Endpoint: "1.2.3.4; rm -rf"}); err == nil {
		t.Error("bad endpoint accepted")
	}
	if n.exists(accessStatePath) {
		t.Error("state written on a refusal")
	}
}

func TestWireGuardAddAndRemoveClient(t *testing.T) {
	n := newNetHost(t)
	n.h().active = true
	if err := enableWireGuard(n.e, wgOpts{Client: "phone"}); err != nil {
		t.Fatal(err)
	}
	n.fakeHost.out.Reset()
	n.calls = nil
	if err := addWGClientCmd(n.e, "laptop", ""); err != nil {
		t.Fatal(err)
	}
	st := n.accessState()
	if len(st.WireGuard.Clients) != 2 || st.WireGuard.Clients[1].Address != "10.88.0.3" {
		t.Fatalf("%+v", st.WireGuard.Clients)
	}
	keys := n.clientPrivateKeys()
	if len(keys) != 1 || !strings.Contains(n.out(), "Address = 10.88.0.3/32") || !strings.Contains(n.out(), "QR-CODE-BLOCKS") {
		t.Fatalf("screen:\n%s", n.out())
	}
	// running interface updated in place with both peers, no restart of the tunnel
	if len(n.syncs) == 0 || strings.Count(n.syncs[len(n.syncs)-1], "[Peer]") != 2 || strings.Contains(n.syncs[len(n.syncs)-1], "Address =") {
		t.Fatalf("syncs %v", n.syncs)
	}
	if len(n.called2("restart wg-quick")) != 0 {
		t.Error("the tunnel was restarted")
	}
	if n.exists(wgSyncTmp) {
		t.Error("the temporary sync file stays")
	}
	for p, text := range n.walkFiles() {
		if strings.Contains(text, keys[0]) {
			t.Errorf("device key stored in %s", p)
		}
	}
	// a name is unique
	if err := addWGClientCmd(n.e, "phone", ""); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("duplicate: %v", err)
	}
	// removal revokes at once: the sync has only the other peer, the file too
	pub := st.WireGuard.Clients[0].PublicKey
	if err := removeWGClientCmd(n.e, "phone"); err != nil {
		t.Fatal(err)
	}
	last := n.syncs[len(n.syncs)-1]
	if strings.Contains(last, pub) || strings.Count(last, "[Peer]") != 1 || strings.Contains(n.read(wgConf), pub) {
		t.Errorf("phone still allowed:\n%s", last)
	}
	if got := n.accessState().WireGuard.Clients; len(got) != 1 || got[0].Name != "laptop" {
		t.Errorf("state %+v", got)
	}
	if err := removeWGClientCmd(n.e, "phone"); err == nil {
		t.Error("removed twice")
	}
	// the freed address is used again
	n.fakeHost.out.Reset()
	if err := addWGClientCmd(n.e, "tablet", ""); err != nil || n.accessState().WireGuard.Clients[1].Address != "10.88.0.2" {
		t.Fatalf("%v %+v", err, n.accessState().WireGuard.Clients)
	}
	// if the live update fails, the interface is restarted so the revocation still happens
	n.syncs = nil
	n.e.Run = wrapFail(n.e.Run, "wg syncconf")
	if err := removeWGClientCmd(n.e, "tablet"); err != nil || len(n.called2("systemctl restart wg-quick@wg-josjis.service")) != 1 {
		t.Fatalf("fallback: %v %v", err, n.calls)
	}
}

func wrapFail(run func(string, ...string) error, prefix string) func(string, ...string) error {
	return func(name string, args ...string) error {
		if strings.HasPrefix(name+" "+strings.Join(args, " "), prefix) {
			_ = run(name, args...)
			return errors.New("failed")
		}
		return run(name, args...)
	}
}

func TestWireGuardEnableAgainDoesNotMakeANewKey(t *testing.T) {
	n := newNetHost(t)
	if err := enableWireGuard(n.e, wgOpts{Client: "phone"}); err != nil {
		t.Fatal(err)
	}
	first := n.accessState().WireGuard
	serverKey := n.read(wgKeyFile)
	n.fakeHost.out.Reset()
	if err := enableWireGuard(n.e, wgOpts{}); err != nil {
		t.Fatal(err)
	}
	again := n.accessState().WireGuard
	if again.Port != first.Port || again.ServerPublicKey != first.ServerPublicKey || len(again.Clients) != 1 || n.read(wgKeyFile) != serverKey {
		t.Fatalf("changed: %+v", again)
	}
	if len(n.clientPrivateKeys()) != 0 || !strings.Contains(n.out(), "already set up") {
		t.Errorf("a key was printed again:\n%s", n.out())
	}
}

func TestWireGuardStatusJSONAndHandshakes(t *testing.T) {
	n := newNetHost(t)
	n.h().active = true
	if err := enableWireGuard(n.e, wgOpts{Client: "phone"}); err != nil {
		t.Fatal(err)
	}
	w := n.accessState().WireGuard
	n.hs = w.Clients[0].PublicKey + "\t1796000000\n"
	var s accessStatus
	if err := json.Unmarshal([]byte(mustJSON(n.e.accessStatus())), &s); err != nil {
		t.Fatal(err)
	}
	if s.Mode != "wireguard" || s.URL != "http://10.88.0.1:23456" || s.Listen != "10.88.0.1:23456" || s.Port != 23456 || !s.PanelRunning || s.WireGuard == nil || s.Tailscale != nil || s.Public != nil {
		t.Fatalf("%+v", s)
	}
	g := s.WireGuard
	if !g.InterfaceUp || g.UDPPort != w.Port || g.Subnet != "10.88.0.0/24" || len(g.Clients) != 1 || g.Clients[0].Name != "phone" || g.Clients[0].LastHandshake != time.Unix(1796000000, 0).UTC().Format(time.RFC3339) {
		t.Fatalf("%+v", g)
	}
	raw := mustJSON(n.e.accessStatus())
	if strings.Contains(raw, "preshared") || strings.Contains(raw, w.Clients[0].PresharedKey) || strings.Contains(raw, w.Clients[0].PublicKey) {
		t.Errorf("status leaks key material: %s", raw)
	}
	// no handshake: empty
	n.hs = ""
	if s2 := n.e.accessStatus(); s2.WireGuard.Clients[0].LastHandshake != "" {
		t.Errorf("handshake invented")
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestWireGuardDisableRestoresEverything(t *testing.T) {
	n := newNetHost(t)
	n.fwUDPRes = "added"
	n.h().active = true
	if err := enableWireGuard(n.e, wgOpts{Client: "phone"}); err != nil {
		t.Fatal(err)
	}
	port := n.accessState().WireGuard.Port
	n.calls = nil
	n.fwUDPRes = "removed"
	n.fakeHost.out.Reset()
	if err := disableWireGuard(n.e); err != nil {
		t.Fatal(err)
	}
	if got := n.read(panelEnv); got != untouchedEnv {
		t.Errorf("panel.env %q", got)
	}
	for _, p := range []string{wgConf, wgKeyFile, dropinFile, dropinDir} {
		if n.exists(p) {
			t.Errorf("%s is left behind", p)
		}
	}
	if len(n.called2("systemctl disable --now wg-quick@wg-josjis.service")) != 1 || len(n.called2("systemctl restart josjis-panel")) != 1 {
		t.Errorf("calls %v", n.calls)
	}
	if len(n.udpFw) != 2 || n.udpFw[1] != "remove "+itoa(port) {
		t.Errorf("firewall %v", n.udpFw)
	}
	st := n.accessState()
	if st.Mode != "ssh" || st.WireGuard != nil {
		t.Errorf("state %+v", st)
	}
	// nothing secret is left anywhere
	for p, text := range n.walkFiles() {
		if strings.Contains(text, "PresharedKey") || strings.Contains(text, "PrivateKey") {
			t.Errorf("secret left in %s", p)
		}
	}
	if m, _, _ := n.e.currentMode(); m != "ssh" {
		t.Errorf("mode %s", m)
	}
	if !strings.Contains(n.out(), "127.0.0.1:23456") || !strings.Contains(n.out(), "Close udp "+itoa(port)) {
		t.Errorf("screen:\n%s", n.out())
	}
	// disabling again is harmless
	if err := disableWireGuard(n.e); err != nil || !strings.Contains(n.out(), "not set up") {
		t.Errorf("again: %v", err)
	}
}

func TestWireGuardWithoutPublicAddressSaysSoInTheFile(t *testing.T) {
	n := newNetHost(t)
	n.h().meta = ""
	n.h().local = []string{"127.0.0.1", "10.0.5.9"}
	if err := enableWireGuard(n.e, wgOpts{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(n.out(), "Endpoint = SERVER-IP:") || !strings.Contains(n.out(), "--endpoint ADDRESS") {
		t.Errorf("%s", n.out())
	}
	n.fakeHost.out.Reset()
	if err := addWGClientCmd(n.e, "laptop", "vpn.example.com"); err != nil || !strings.Contains(n.out(), "Endpoint = vpn.example.com:") || n.accessState().WireGuard.Endpoint != "vpn.example.com" {
		t.Fatalf("%v\n%s", err, n.out())
	}
}

func TestWireGuardKeysAreValidCurve25519(t *testing.T) {
	priv, pub, err := newWGKeyPair(strings.NewReader(strings.Repeat("\xff", 64)))
	if err != nil {
		t.Fatal(err)
	}
	if p2, err := wgPublicOf(priv); err != nil || p2 != pub {
		t.Fatalf("%v", err)
	}
	if _, err := wgPublicOf("short"); err == nil {
		t.Error("garbage accepted")
	}
	// the clamping WireGuard expects
	b := mustB64(t, priv)
	if b[0]&7 != 0 || b[31]&128 != 0 || b[31]&64 == 0 {
		t.Error("key not clamped")
	}
}

// --- Tailscale ---

func TestTailscaleNeverInstallsAndExplainsWhenMissing(t *testing.T) {
	n := newNetHost(t)
	err := enableTailscale(n.e)
	if err == nil || !strings.Contains(err.Error(), "https://tailscale.com/download/linux") {
		t.Fatalf("non-interactive: %v", err)
	}
	if n.exists(accessStatePath) || n.read(panelEnv) != untouchedEnv {
		t.Error("changed something")
	}
	// interactive: waits, then goes on when the program appears
	n2 := newNetHost(t)
	n2.e.Interactive = true
	n2.tsIPs = []string{"100.101.102.103"}
	calls := 0
	n2.e.LookPath = func(p string) (string, error) {
		if p == "tailscale" {
			calls++
			if calls > 3 {
				return "/usr/bin/tailscale", nil
			}
		}
		return "", errors.New("no")
	}
	if err := enableTailscale(n2.e); err != nil {
		t.Fatal(err)
	}
	if len(n2.sleeps) < 2 || !strings.Contains(n2.out(), "Tailscale is made by another company") {
		t.Errorf("sleeps %v\n%s", n2.sleeps, n2.out())
	}
	// never a package or repository
	for _, n := range []*netHost{n, n2} {
		for _, c := range n.calls {
			if strings.Contains(c, "apt") || strings.Contains(c, "sources.list") || strings.Contains(c, "gpg") || strings.Contains(c, "curl") {
				t.Errorf("tailscale enable touched packages: %s", c)
			}
		}
		for p := range n.walkFiles() {
			if strings.Contains(p, "apt") || strings.Contains(p, "keyrings") {
				t.Errorf("repository file %s", p)
			}
		}
	}
	// gives up after the waiting time
	n3 := newNetHost(t)
	n3.e.Interactive = true
	if err := enableTailscale(n3.e); err == nil || !strings.Contains(err.Error(), "did not appear") || len(n3.sleeps) != tsInstallLoops {
		t.Fatalf("%v %d", err, len(n3.sleeps))
	}
}

func TestTailscaleLoginShowsTheLinkAndWaitsForTheAddress(t *testing.T) {
	n := newNetHost(t)
	n.tools["tailscale"] = true
	n.h().active = true
	n.tsUpOut = "\nTo authenticate, visit:\n\n\thttps://login.tailscale.com/a/abc123def456\n\n"
	n.tsUpErr = errors.New("context deadline exceeded")
	n.tsDNS = "Panel-Server.tail1234.ts.net."
	// no address at first (two checks), then the address after sign-in
	n.tsIPs = []string{"", "", "", "100.101.102.103"}
	if err := enableTailscale(n.e); err != nil {
		t.Fatal(err)
	}
	out := n.out()
	if !strings.Contains(out, "SIGN IN TO TAILSCALE") || !strings.Contains(out, "https://login.tailscale.com/a/abc123def456") || !strings.Contains(out, "approve this server") {
		t.Errorf("screen:\n%s", out)
	}
	if len(n.sleeps) < 1 {
		t.Error("did not wait")
	}
	if got := n.read(panelEnv); got != "JOSJIS_LISTEN=100.101.102.103:23456\nJOSJIS_EXTRA=--only-from 100.64.0.0/10 --allow-host panel-server.tail1234.ts.net:23456\n" {
		t.Errorf("panel.env %q", got)
	}
	if got := n.read(dropinFile); !strings.Contains(got, "After=tailscaled.service") || !strings.Contains(got, "Wants=tailscaled.service") {
		t.Errorf("drop-in %q", got)
	}
	st := n.accessState()
	if st.Mode != "tailscale" || st.Tailscale == nil || st.Tailscale.IP != "100.101.102.103" || st.Tailscale.DNSName != "panel-server.tail1234.ts.net" {
		t.Errorf("state %+v", st)
	}
	for _, want := range []string{"http://100.101.102.103:23456", "http://panel-server.tail1234.ts.net:23456", "No firewall port needs opening", "SAME", "plain http"} {
		if !strings.Contains(out, want) {
			t.Errorf("screen lacks %q", want)
		}
	}
	if len(n.called2("systemctl restart josjis-panel")) != 1 {
		t.Errorf("restart: %v", n.calls)
	}
	if len(n.udpFw)+len(n.fwCalls) != 0 {
		t.Errorf("a firewall port was touched: %v %v", n.udpFw, n.fwCalls)
	}
	// mode and status
	if m, _, _ := n.e.currentMode(); m != "tailscale" {
		t.Errorf("mode %s", m)
	}
	s := n.e.accessStatus()
	if s.Tailscale == nil || s.Tailscale.IP != "100.101.102.103" || !s.Tailscale.Installed || !strings.Contains(s.Tailscale.Status, "panel-server") || s.URL != "http://100.101.102.103:23456" {
		t.Errorf("%+v", s)
	}
	// disable keeps Tailscale, restores loopback
	n.calls = nil
	if err := disableTailscale(n.e); err != nil {
		t.Fatal(err)
	}
	if n.read(panelEnv) != untouchedEnv || n.exists(dropinFile) || n.accessState().Mode != "ssh" {
		t.Errorf("not restored: %q", n.read(panelEnv))
	}
	for _, c := range n.calls {
		if strings.Contains(c, "tailscale down") || strings.Contains(c, "logout") || strings.Contains(c, "disable --now tailscaled") || strings.Contains(c, "apt") {
			t.Errorf("disable touched Tailscale: %s", c)
		}
	}
}

func TestTailscaleAuthKeyIsNeverInArgumentsOrOutput(t *testing.T) {
	const key = "tskey-auth-kABCDEF1234CNTRL-supersecretsecretsecret"
	n := newNetHost(t)
	n.tools["tailscale"] = true
	n.tsEnv = key
	n.tsIPs = []string{"", "100.100.1.1"}
	n.tsUpErr = nil
	if err := enableTailscale(n.e); err != nil {
		t.Fatal(err)
	}
	for _, c := range n.captures {
		if strings.Contains(c.stdin, key) || strings.Contains(strings.Join(c.args, " "), key) {
			t.Errorf("auth key in a command: %+v", c)
		}
	}
	for _, c := range n.calls {
		if strings.Contains(c, key) {
			t.Errorf("auth key in a call: %s", c)
		}
	}
	if strings.Contains(n.out(), key) {
		t.Error("auth key printed")
	}
	if len(n.authSeen) != 1 || n.authSeen[0] != "-rw-------" {
		t.Errorf("key file modes at call time: %v", n.authSeen)
	}
	if n.exists(tsAuthKeyTmp) {
		t.Error("the auth key file stays")
	}
	up := n.captures[0]
	if up.name != "tailscale" || up.args[0] != "up" || !strings.Contains(strings.Join(up.args, " "), "--auth-key=file:"+tsAuthKeyTmp) {
		t.Errorf("%+v", up)
	}
	for p, text := range n.walkFiles() {
		if strings.Contains(text, key) {
			t.Errorf("auth key stored in %s", p)
		}
	}
	// with a key there is no sign-in link screen when none was needed
	if strings.Contains(n.out(), "SIGN IN TO TAILSCALE") {
		t.Error("link screen shown for a key sign-in")
	}
	// a failing up never echoes the key
	n2 := newNetHost(t)
	n2.tools["tailscale"] = true
	n2.tsEnv = key
	n2.tsUpOut = "error: invalid key " + key
	n2.tsUpErr = errors.New("exit 1")
	err := enableTailscale(n2.e)
	if err == nil || strings.Contains(err.Error(), key) || strings.Contains(n2.out(), key) {
		t.Fatalf("%v", err)
	}
}

func TestTailscaleAlreadySignedInSkipsUpAndTimeoutChangesNothing(t *testing.T) {
	n := newNetHost(t)
	n.tools["tailscale"] = true
	n.tsIPs = []string{"100.77.0.5"}
	if err := enableTailscale(n.e); err != nil {
		t.Fatal(err)
	}
	if len(n.captures) != 0 || !strings.Contains(n.out(), "already signed in") {
		t.Errorf("up ran: %+v", n.captures)
	}
	// never signs in: error after the waiting time, nothing changed
	n2 := newNetHost(t)
	n2.tools["tailscale"] = true
	n2.tsUpOut = "visit https://login.tailscale.com/a/zzz"
	n2.tsUpErr = errors.New("timeout")
	if err := enableTailscale(n2.e); err == nil || !strings.Contains(err.Error(), "did not get a Tailscale address") || len(n2.sleeps) != tsWaitLoops {
		t.Fatalf("%v %d", err, len(n2.sleeps))
	}
	if n2.read(panelEnv) != untouchedEnv || n2.exists(accessStatePath) || n2.exists(dropinFile) {
		t.Error("changed after a timeout")
	}
	// an address outside 100.64.0.0/10 is not taken
	n3 := newNetHost(t)
	n3.tools["tailscale"] = true
	n3.tsIPs = []string{"8.8.8.8"}
	n3.tsUpOut = "no link"
	n3.tsUpErr = errors.New("x")
	if err := enableTailscale(n3.e); err == nil {
		t.Error("a public address was accepted as Tailscale's")
	}
}

// --- switching ---

type snapshot struct {
	env     string
	dropin  bool
	wgFiles bool
	mode    string
}

func (n *netHost) snap() snapshot {
	m, _, _ := n.e.currentMode()
	return snapshot{n.read(panelEnv), n.exists(dropinFile), n.exists(wgConf) || n.exists(wgKeyFile), m}
}

func (n *netHost) switchTo(mode string) error {
	switch mode {
	case "public":
		return enablePublic(n.e, publicOpts{IPs: parseAddrs([]string{serverIP}), SelfSigned: true, NoFallback: false})
	case "wireguard":
		return enableWireGuard(n.e, wgOpts{Client: "dev-" + itoa(len(n.calls))})
	case "tailscale":
		return enableTailscale(n.e)
	case "ssh":
		return enableSSH(n.e)
	}
	panic(mode)
}

func (n *netHost) checkClean(t *testing.T, mode, trail string) {
	t.Helper()
	s := n.snap()
	if s.mode != mode {
		t.Fatalf("%s: mode %s, want %s\n%s", trail, s.mode, mode, s.env)
	}
	cfg := parsePanelEnv(s.env)
	switch mode {
	case "public":
		if strings.Contains(s.env, "--only-from") || !strings.HasPrefix(cfg.Listen, "0.0.0.0:23456") || s.dropin || s.wgFiles || n.accessState().WireGuard != nil || n.accessState().Tailscale != nil {
			t.Errorf("%s: public leftovers %+v %+v", trail, s, n.accessState())
		}
	case "wireguard":
		if cfg.Listen != "10.88.0.1:23456" || cfg.Extra != "--only-from 10.88.0.0/24" || !s.dropin || !strings.Contains(n.read(dropinFile), "wg-quick") || n.accessState().Tailscale != nil {
			t.Errorf("%s: wireguard state %+v", trail, s)
		}
	case "tailscale":
		if cfg.Listen != "100.101.102.103:23456" || !strings.Contains(cfg.Extra, "--only-from "+tailscaleRange) || strings.Contains(cfg.Extra, "10.88.0.0") || strings.Contains(s.env, "--allow-public") || !s.dropin || !strings.Contains(n.read(dropinFile), "tailscaled") || s.wgFiles || n.accessState().WireGuard != nil {
			t.Errorf("%s: tailscale state %+v", trail, s)
		}
	case "ssh":
		if s.env != untouchedEnv || s.dropin || s.wgFiles || n.accessState().WireGuard != nil || n.accessState().Tailscale != nil {
			t.Errorf("%s: ssh leftovers %+v", trail, s)
		}
	}
	// no stray enabled wireguard unit outside its mode
	if mode != "wireguard" && n.active[wgUnit] {
		t.Errorf("%s: wireguard still active", trail)
	}
	if mode != "public" && fileExists(filepath.Join(n.root, "/etc/josjis/tls/fullchain.pem")) {
		// certificate files stay (documented) but renewal must be off
		if n.active["josjis-cert-renew.timer"] {
			t.Errorf("%s: renewal timer still on", trail)
		}
	}
}

func TestSwitchingBetweenAllModesInAnyOrderLeavesNothingBehind(t *testing.T) {
	modes := []string{"public", "wireguard", "tailscale"}
	var orders [][]string
	var perm func(cur, rest []string)
	perm = func(cur, rest []string) {
		if len(rest) == 0 {
			orders = append(orders, append([]string{}, cur...))
			return
		}
		for i := range rest {
			r := append(append([]string{}, rest[:i]...), rest[i+1:]...)
			perm(append(cur, rest[i]), r)
		}
	}
	perm(nil, modes)
	orders = append(orders, []string{"wireguard", "wireguard", "tailscale", "tailscale", "public", "public", "wireguard", "ssh", "tailscale", "ssh", "public", "tailscale", "wireguard", "public"})
	for _, order := range orders {
		n := newNetHost(t)
		n.h().active = true
		n.h().local = []string{"127.0.0.1", serverIP}
		n.h().admins = 1
		n.tools["tailscale"] = true
		n.tsIPs = []string{"100.101.102.103"}
		n.fwUDPRes = "added"
		for i, m := range order {
			trail := strings.Join(order[:i+1], ">")
			if err := n.switchTo(m); err != nil {
				t.Fatalf("%s: %v", trail, err)
			}
			n.checkClean(t, m, trail)
		}
	}
}

func TestSwitchingClosesAndOpensTheRightFirewallRules(t *testing.T) {
	n := newNetHost(t)
	n.h().active = true
	n.h().local = []string{"127.0.0.1", serverIP}
	n.h().fwState = "added"
	n.fwUDPRes = "added"
	n.tools["tailscale"] = true
	n.tsIPs = []string{"100.101.102.103"}
	if err := n.switchTo("public"); err != nil {
		t.Fatal(err)
	}
	if len(n.fwCalls) != 1 || n.fwCalls[0] != "add 23456" {
		t.Fatalf("%v", n.fwCalls)
	}
	if err := n.switchTo("wireguard"); err != nil {
		t.Fatal(err)
	}
	// the public TCP rule was removed, the UDP rule added
	if got := strings.Join(n.fwCalls, ","); got != "add 23456,remove 23456" {
		t.Errorf("tcp rules: %s", got)
	}
	port := n.accessState().WireGuard.Port
	if len(n.udpFw) != 1 || n.udpFw[0] != "add "+itoa(port) {
		t.Errorf("udp rules: %v", n.udpFw)
	}
	if err := n.switchTo("tailscale"); err != nil {
		t.Fatal(err)
	}
	if len(n.udpFw) != 2 || n.udpFw[1] != "remove "+itoa(port) {
		t.Errorf("udp rule not closed: %v", n.udpFw)
	}
	if err := n.switchTo("public"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(n.fwCalls, ","); got != "add 23456,remove 23456,add 23456" {
		t.Errorf("tcp rules: %s", got)
	}
}

func TestAFailedSwitchLeavesTheOldModeAlone(t *testing.T) {
	n := newNetHost(t)
	n.h().active = true
	n.h().local = []string{"127.0.0.1", serverIP}
	n.tools["tailscale"] = true
	n.tsIPs = []string{"100.101.102.103"}
	if err := n.switchTo("tailscale"); err != nil {
		t.Fatal(err)
	}
	before := n.snap()
	n.noKernel = true
	if err := n.switchTo("wireguard"); err == nil {
		t.Fatal("no kernel support, yet it worked")
	}
	if after := n.snap(); after != before {
		t.Errorf("changed on a failed switch:\n%+v\n%+v", before, after)
	}
	// Tailscale that never signs in does not disturb a working WireGuard either
	n2 := newNetHost(t)
	n2.h().active = true
	if err := n2.switchTo("wireguard"); err != nil {
		t.Fatal(err)
	}
	before = n2.snap()
	n2.tools["tailscale"] = true
	n2.tsUpErr = errors.New("x")
	n2.tsUpOut = "nothing"
	if err := n2.switchTo("tailscale"); err == nil {
		t.Fatal("expected failure")
	}
	if after := n2.snap(); after != before {
		t.Errorf("changed on a failed switch:\n%+v\n%+v", before, after)
	}
}

func TestAccessStatusForEveryMode(t *testing.T) {
	n := newNetHost(t)
	n.h().active = true
	n.h().local = []string{"127.0.0.1", serverIP}
	n.tools["tailscale"] = true
	n.tsIPs = []string{"100.101.102.103"}
	s := n.e.accessStatus()
	if s.Mode != "ssh" || s.URL != "http://127.0.0.1:23456" || s.WireGuard != nil || s.Tailscale != nil || s.Public != nil {
		t.Fatalf("ssh %+v", s)
	}
	if err := n.switchTo("public"); err != nil {
		t.Fatal(err)
	}
	s = n.e.accessStatus()
	if s.Mode != "public" || s.Public == nil || s.Public.Mode != "ip" || !strings.HasPrefix(s.URL, "https://"+serverIP) {
		t.Fatalf("public %+v", s)
	}
	if err := n.switchTo("tailscale"); err != nil {
		t.Fatal(err)
	}
	if s = n.e.accessStatus(); s.Mode != "tailscale" || s.Tailscale == nil || s.Public != nil {
		t.Fatalf("tailscale %+v", s)
	}
	// the JSON keys are the contract
	var m map[string]any
	_ = json.Unmarshal([]byte(mustJSON(s)), &m)
	for _, k := range []string{"mode", "listen", "port", "url", "summary", "panel_running", "tailscale"} {
		if _, ok := m[k]; !ok {
			t.Errorf("key %q missing in %v", k, m)
		}
	}
	if _, ok := m["wireguard"]; ok {
		t.Error("wireguard details present for another mode")
	}
	// text output and the JSON command
	n.fakeHost.out.Reset()
	if err := accessMain(n.e, []string{"status", "--json"}); err != nil || !strings.HasPrefix(strings.TrimSpace(n.out()), "{") {
		t.Errorf("%v %q", err, n.out())
	}
	n.fakeHost.out.Reset()
	if err := accessMain(n.e, []string{"status"}); err != nil || !strings.Contains(n.out(), "Tailscale (private network)") {
		t.Errorf("%v %q", err, n.out())
	}
}

func TestAccessCommandParsing(t *testing.T) {
	n := newNetHost(t)
	for _, args := range [][]string{nil, {"bogus"}, {"wireguard"}, {"wireguard", "bogus"}, {"wireguard", "remove-client"}, {"wireguard", "add-client"}, {"tailscale", "bogus"}, {"ssh"}} {
		if err := accessMain(n.e, args); err == nil {
			t.Errorf("%v accepted", args)
		} else if _, ok := err.(usageError); !ok {
			t.Errorf("%v: not a usage error: %v", args, err)
		}
	}
	if err := accessMain(n.e, []string{"wireguard", "enable", "--client", "tablet", "--endpoint", "9.9.9.9"}); err != nil {
		t.Fatal(err)
	}
	if st := n.accessState(); st.WireGuard.Clients[0].Name != "tablet" || st.WireGuard.Endpoint != "9.9.9.9" {
		t.Errorf("%+v", st.WireGuard)
	}
	if err := accessMain(n.e, []string{"wireguard", "add-client", "laptop", "--endpoint", "vpn.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := accessMain(n.e, []string{"wireguard", "list"}); err != nil || !strings.Contains(n.out(), "laptop") {
		t.Errorf("list: %v", err)
	}
}
