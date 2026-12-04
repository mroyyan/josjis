package main

import (
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// WireGuard access: a small private network between this server and the devices of the owner.
// Josjis makes the interface wg-josjis (a /24 chosen not to clash with anything on the server),
// the panel listens on the server's address inside it, and the only thing open to the internet is
// one random UDP port, which answers nobody without a key. The first device's key is made here so
// a beginner needs no tools: it is printed once (text and QR code) and never stored.

const (
	wgIface   = "wg-josjis"
	wgUnit    = "wg-quick@" + wgIface + ".service"
	wgDir     = "/etc/wireguard"
	wgConf    = wgDir + "/" + wgIface + ".conf"
	wgKeyFile = wgDir + "/" + wgIface + ".key"
	wgSyncTmp = "/run/josjis-wg-sync.conf"
	// wgDefaultSubnet is tried first; the others when something on the server already uses it.
	wgDefaultSubnet = "10.88.0.0/24"
	wgDownload      = "https://www.wireguard.com/install/"
)

type wgClient struct {
	Name         string    `json:"name"`
	Address      string    `json:"address"`
	PublicKey    string    `json:"public_key"`
	PresharedKey string    `json:"preshared_key"` // the private key of the device is NOT stored
	Created      time.Time `json:"created"`
}

type wgState struct {
	Interface       string     `json:"interface"`
	Subnet          string     `json:"subnet"`
	ServerAddress   string     `json:"server_address"`
	Port            int        `json:"udp_port"`
	ServerPublicKey string     `json:"server_public_key"`
	Endpoint        string     `json:"endpoint,omitempty"` // what the devices connect to (the server's public address)
	Clients         []wgClient `json:"clients"`
}

type wgOpts struct {
	Client   string
	Endpoint string
	Subnet   string
}

// --- keys ---

func newWGKeyPair(r io.Reader) (priv, pub string, err error) {
	b := make([]byte, 32)
	if _, err = io.ReadFull(r, b); err != nil {
		return "", "", err
	}
	b[0] &= 248
	b[31] = (b[31] & 127) | 64
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(b), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func newWGPSK(r io.Reader) (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func wgPublicOf(priv string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(priv))
	if err != nil || len(b) != 32 {
		return "", errors.New("the server key file is damaged")
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// --- subnet and port ---

// parseUsedPrefixes reads the output of `ip -4 -o addr show` and `ip -4 route show` into the
// networks the server already uses. The default route and anything on our own interface are skipped.
func parseUsedPrefixes(addrOut, routeOut string) []netip.Prefix {
	var out []netip.Prefix
	add := func(s string) {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(s); err == nil && a.Is4() {
			out = append(out, netip.PrefixFrom(a, 32))
		}
	}
	for _, line := range strings.Split(addrOut, "\n") {
		f := strings.Fields(line)
		if strings.Contains(line, wgIface) {
			continue
		}
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "inet" {
				add(f[i+1])
			}
		}
	}
	for _, line := range strings.Split(routeOut, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "default" || strings.Contains(line, " dev "+wgIface) {
			continue
		}
		add(f[0])
	}
	return out
}

// subnetClashes reports whether the candidate overlaps a network the server uses. A very wide
// route (shorter than /16, such as a 10.0.0.0/8 that points at a router) is not a clash: ours is
// narrower and wins, and it hides no real address.
func subnetClashes(cand netip.Prefix, used []netip.Prefix) bool {
	for _, u := range used {
		if u.Bits() >= 16 && u.Overlaps(cand) {
			return true
		}
	}
	return false
}

func subnetCandidates() []netip.Prefix {
	var c []netip.Prefix
	for o := 88; o <= 99; o++ {
		c = append(c, netip.MustParsePrefix(fmt.Sprintf("10.%d.0.0/24", o)))
	}
	for o := 100; o <= 250; o++ {
		c = append(c, netip.MustParsePrefix(fmt.Sprintf("10.%d.88.0/24", o)))
	}
	return c
}

func (e publicEnv) usedNetworks() []netip.Prefix {
	a, _ := e.Output("ip", "-4", "-o", "addr", "show")
	r, _ := e.Output("ip", "-4", "route", "show")
	return parseUsedPrefixes(a, r)
}

// chooseSubnet takes the one asked for (it must be free) or the first free candidate.
func (e publicEnv) chooseSubnet(want string) (netip.Prefix, error) {
	used := e.usedNetworks()
	if want != "" {
		p, err := netip.ParsePrefix(want)
		if err != nil || !p.Addr().Is4() || p.Bits() != 24 || p.Masked() != p || !p.Addr().IsPrivate() {
			return netip.Prefix{}, usageError(fmt.Sprintf("%q is not a private /24 network written like 10.88.0.0/24", want))
		}
		if subnetClashes(p, used) {
			return netip.Prefix{}, usageError(fmt.Sprintf("%s overlaps a network this server already uses; choose another or leave --subnet out", want))
		}
		return p, nil
	}
	for _, c := range subnetCandidates() {
		if !subnetClashes(c, used) {
			return c, nil
		}
	}
	return netip.Prefix{}, errors.New("no free 10.x.y.0/24 network was found on this server; give one with --subnet")
}

// chooseUDPPort picks a random free UDP port that is not WireGuard's well-known 51820.
func (e publicEnv) chooseUDPPort() (int, error) {
	avoid := e.currentPort()
	for i := 0; i < 100; i++ {
		p := 20000 + e.randInt(40000)
		if p == 51820 || p == avoid {
			continue
		}
		if e.UDPFree != nil && e.UDPFree(p) != nil {
			continue
		}
		return p, nil
	}
	return 0, errors.New("no free UDP port found")
}

func nextClientAddr(subnet netip.Prefix, clients []wgClient, server netip.Addr) (netip.Addr, error) {
	taken := map[netip.Addr]bool{server: true}
	for _, c := range clients {
		if a, err := netip.ParseAddr(c.Address); err == nil {
			taken[a] = true
		}
	}
	a := subnet.Addr().Next().Next() // .2
	for subnet.Contains(a) {
		if !taken[a] && a != subnet.Addr() {
			last := a.As4()[3]
			if last != 255 && last != 0 {
				return a, nil
			}
		}
		a = a.Next()
	}
	return netip.Addr{}, errors.New("this private network is full (253 devices); remove one first")
}

// --- support and packages ---

// wgSupported checks the kernel: the module is built in or can be loaded.
func (e publicEnv) wgSupported() error {
	if fileExists(e.path("/sys/module/wireguard")) {
		return nil
	}
	if err := e.Run("modprobe", "wireguard"); err == nil {
		return nil
	}
	return errors.New("this server's kernel has no WireGuard support (the module cannot be loaded), which happens on some container-based servers and very old systems. Nothing was changed. Use the SSH tunnel, or Tailscale (josjis access tailscale enable), which can work without it")
}

func (e publicEnv) ensureWGPackages() error {
	var missing []string
	if !e.have("wg") || !e.have("wg-quick") {
		missing = append(missing, "wireguard-tools")
	}
	if len(missing) > 0 {
		e.say("Installing %s from your distribution (apt update, then install; nothing else is installed)...\n", strings.Join(missing, ", "))
		if err := e.Run("apt-get", "update", "-qq"); err != nil {
			return fmt.Errorf("apt-get update failed: %w", err)
		}
		args := append([]string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "--no-install-recommends"}, missing...)
		if err := e.Run("env", args...); err != nil {
			return fmt.Errorf("installing %s failed: %w", strings.Join(missing, ", "), err)
		}
	}
	if !e.have("qrencode") {
		// The QR code is a convenience: without it the text is printed.
		if len(missing) == 0 {
			_ = e.Run("apt-get", "update", "-qq")
		}
		e.say("Installing qrencode (for the QR code)...\n")
		if err := e.Run("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "--no-install-recommends", "qrencode"); err != nil {
			e.say("qrencode could not be installed (%v): the key will be printed as text only.\n", err)
		}
	}
	return nil
}

// --- config text ---

var endpointRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

func validEndpoint(s string) bool {
	if a, err := netip.ParseAddr(s); err == nil {
		return !a.IsUnspecified() && !a.IsLoopback()
	}
	return len(s) <= 253 && endpointRe.MatchString(s)
}

// serverConf is /etc/wireguard/wg-josjis.conf. withAddress false gives the form `wg syncconf` takes.
func serverConf(w *wgState, priv string, withAddress bool) string {
	var b strings.Builder
	b.WriteString("# Written by `josjis access wireguard`. Changes made here are overwritten.\n[Interface]\n")
	if withAddress {
		subnet, _ := netip.ParsePrefix(w.Subnet)
		fmt.Fprintf(&b, "Address = %s/%d\n", w.ServerAddress, subnet.Bits())
	}
	fmt.Fprintf(&b, "ListenPort = %d\nPrivateKey = %s\n", w.Port, priv)
	for _, c := range w.Clients {
		fmt.Fprintf(&b, "\n[Peer]\n# %s\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n", c.Name, c.PublicKey, c.PresharedKey, c.Address)
	}
	return b.String()
}

// clientConf is what the device imports. Only the panel's address goes through the tunnel; the
// rest of the device's traffic is not touched.
func clientConf(w *wgState, priv, addr, psk, endpoint string) string {
	return fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = %s/32

[Peer]
PublicKey = %s
PresharedKey = %s
Endpoint = %s
AllowedIPs = %s/32
PersistentKeepalive = 25
`, priv, addr, w.ServerPublicKey, psk, hostPort(endpoint, w.Port), w.ServerAddress)
}

// endpoint is what the devices connect to: the flag, the saved value, the cloud's metadata, or an
// address of this server that is certainly public. Empty when none is certain.
func (e publicEnv) findEndpoint(flagVal, saved string) string {
	if flagVal != "" {
		return flagVal
	}
	if saved != "" {
		return saved
	}
	if e.Metadata != nil {
		if a, err := e.Metadata(); err == nil && a.IsValid() && isPublicV4(a.Unmap()) {
			return a.Unmap().String()
		}
	}
	var out netip.Addr
	if e.Outbound != nil {
		out = e.Outbound()
	}
	if e.LocalAddrs != nil {
		if sa := chooseServerAddr(e.LocalAddrs(), out); sa.Public.IsValid() {
			return sa.Public.String()
		}
	}
	return ""
}

// --- enable ---

func wgMain(e publicEnv, args []string) error {
	const usage = "usage: josjis access wireguard enable [--client NAME] [--endpoint ADDRESS] [--subnet 10.88.0.0/24] | add-client NAME [--endpoint ADDRESS] | remove-client NAME | list | status | disable"
	if len(args) == 0 {
		return usageError(usage)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "enable":
		fs := flag.NewFlagSet("access wireguard enable", flag.ContinueOnError)
		client := fs.String("client", "", "name of the first device (default first-device)")
		endpoint := fs.String("endpoint", "", "the address devices connect to, when it cannot be found (this server's public address or a name)")
		subnet := fs.String("subnet", "", "the private /24 network to use (default: 10.88.0.0/24, or the next free one)")
		if err := fs.Parse(rest); err != nil {
			return usageError(err.Error())
		}
		return enableWireGuard(e, wgOpts{Client: *client, Endpoint: *endpoint, Subnet: *subnet})
	case "add-client":
		fs := flag.NewFlagSet("access wireguard add-client", flag.ContinueOnError)
		endpoint := fs.String("endpoint", "", "the address devices connect to")
		if err := fs.Parse(reorderName(rest)); err != nil || fs.NArg() != 1 {
			return usageError("usage: josjis access wireguard add-client NAME [--endpoint ADDRESS]")
		}
		return addWGClientCmd(e, fs.Arg(0), *endpoint)
	case "remove-client":
		if len(rest) != 1 {
			return usageError("usage: josjis access wireguard remove-client NAME")
		}
		return removeWGClientCmd(e, rest[0])
	case "list":
		return listWGClients(e)
	case "status":
		return statusAccess(e, false)
	case "disable":
		return disableWireGuard(e)
	}
	return usageError("unknown wireguard command " + sub + "\n" + usage)
}

// reorderName lets the flags come after the name: add-client phone --endpoint 1.2.3.4.
func reorderName(args []string) []string {
	var flags, names []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			flags = append(flags, args[i])
			if !strings.Contains(args[i], "=") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			names = append(names, args[i])
		}
	}
	return append(flags, names...)
}

func (e publicEnv) wgPrivate() (string, error) {
	b, err := os.ReadFile(e.path(wgKeyFile))
	if err != nil {
		return "", fmt.Errorf("the server key %s is missing: WireGuard cannot be repaired from here; run: sudo josjis access wireguard disable, then enable again", wgKeyFile)
	}
	return strings.TrimSpace(string(b)), nil
}

// writeWGFiles writes the server's config from the state.
func (e publicEnv) writeWGFiles(w *wgState, priv string) error {
	if err := os.MkdirAll(e.path(wgDir), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(e.path(wgDir), 0o700); err != nil {
		return err
	}
	if err := writeAtomic(e.path(wgKeyFile), []byte(priv+"\n"), 0o600); err != nil {
		return err
	}
	return writeAtomic(e.path(wgConf), []byte(serverConf(w, priv, true)), 0o600)
}

// applyWG tells a running interface about the new peers without dropping the others; if that fails
// the interface is restarted.
func (e publicEnv) applyWG(w *wgState, priv string) error {
	if e.Run("systemctl", "is-active", "--quiet", wgUnit) != nil {
		return e.Run("systemctl", "enable", "--now", wgUnit)
	}
	tmp := e.path(wgSyncTmp)
	if err := writeAtomic(tmp, []byte(serverConf(w, priv, false)), 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := e.Run("wg", "syncconf", wgIface, tmp); err != nil {
		return e.Run("systemctl", "restart", wgUnit)
	}
	return nil
}

func enableWireGuard(e publicEnv, o wgOpts) error {
	if e.IsUID != 0 {
		return errors.New("WireGuard access must be set up as root (sudo)")
	}
	if o.Client != "" && !validName(o.Client) {
		return usageError("the device name may use letters, digits, - and _ (at most 32), for example: phone")
	}
	if o.Endpoint != "" && !validEndpoint(o.Endpoint) {
		return usageError(fmt.Sprintf("%q is not an address or a name devices could connect to", o.Endpoint))
	}
	if err := e.wgSupported(); err != nil {
		return err
	}
	if err := e.ensureWGPackages(); err != nil {
		return err
	}
	st := e.readAccess()
	port := e.currentPort()
	fresh := st.WireGuard == nil
	var w *wgState
	var priv string
	if fresh {
		subnet, err := e.chooseSubnet(o.Subnet)
		if err != nil {
			return err
		}
		udp, err := e.chooseUDPPort()
		if err != nil {
			return err
		}
		p, pub, err := newWGKeyPair(e.rand())
		if err != nil {
			return err
		}
		priv = p
		w = &wgState{Interface: wgIface, Subnet: subnet.String(), ServerAddress: subnet.Addr().Next().String(), Port: udp, ServerPublicKey: pub, Clients: []wgClient{}}
	} else {
		w = st.WireGuard
		var err error
		if priv, err = e.wgPrivate(); err != nil {
			return err
		}
	}
	w.Endpoint = e.findEndpoint(o.Endpoint, w.Endpoint)

	// Everything that can fail has been checked: now the old way (public address, Tailscale) goes.
	changed, err := e.leaveNetworkModes("wireguard")
	if err != nil {
		return err
	}
	if err := e.writeWGFiles(w, priv); err != nil {
		return err
	}
	if fresh {
		e.say("Private network %s (this server is %s), UDP port %d.\n", w.Subnet, w.ServerAddress, w.Port)
	}
	if err := e.applyWG(w, priv); err != nil {
		return fmt.Errorf("the WireGuard interface did not start: %w (look at: journalctl -u %s)", err, wgUnit)
	}
	fwLine := e.wgFirewall(w.Port, true)
	if err := e.writeDropin(wgUnit); err != nil {
		return err
	}
	c, err := e.setPanelListen(hostPort(w.ServerAddress, port), "--only-from "+w.Subnet)
	if err != nil {
		return err
	}
	st = e.readAccess() // leaving another mode rewrote it
	st.Mode, st.WireGuard = "wireguard", w
	if err := e.writeAccess(st); err != nil {
		return err
	}
	if err := e.restartPanel(changed || c || fresh); err != nil {
		return err
	}

	name := o.Client
	switch {
	case name != "":
	case len(w.Clients) == 0:
		name = "first-device"
	}
	url := "http://" + hostPort(w.ServerAddress, port)
	if name != "" {
		if err := e.addWGClient(&st, name); err != nil {
			return err
		}
	} else {
		e.say("WireGuard is already set up with %d device(s); no new key was made. Add another device with: sudo josjis access wireguard add-client NAME\n", len(w.Clients))
	}
	e.wgEnd(w, url, fwLine, port)
	return nil
}

func (e publicEnv) wgFirewall(port int, add bool) string {
	if e.FirewallUDP == nil {
		return ""
	}
	fw, err := e.FirewallUDP(port, add)
	switch {
	case err != nil && add:
		return fmt.Sprintf("WARNING: the host firewall could not be updated: %v\n    Open udp %d by hand.", err, port)
	case err != nil:
		return fmt.Sprintf("WARNING: could not close udp %d in the host firewall: %v. Close it by hand.", port, err)
	case fw == "off":
		return "The host firewall of this project is off: nothing to open here."
	case fw == "added":
		return fmt.Sprintf("Opened udp %d in the host firewall (only that port).", port)
	case fw == "removed":
		return fmt.Sprintf("Closed udp %d in the host firewall.", port)
	case add:
		return fmt.Sprintf("udp %d is already open in the host firewall.", port)
	}
	return ""
}

func (e publicEnv) wgEnd(w *wgState, url, fwLine string, port int) {
	e.say(`
=====================================================================
  PRIVATE NETWORK (WIREGUARD) IS ON.  Panel address:  %[1]s
=====================================================================
The panel can be reached only by a device that has a WireGuard key of this server, and only while
that device's WireGuard is switched on. The internet cannot reach it. The address is plain http on
purpose: everything between the device and this server is already encrypted by the tunnel.

What you do next:
  1. In your cloud provider's firewall (Lightsail: Networking, IPv4 Firewall; EC2: the security
     group) open ONLY  udp %[2]d  to everyone. Do not open any tcp port for the panel.
     %[3]s
  2. On the device: switch the WireGuard tunnel on, then open %[1]s in the browser.
  3. Another device: sudo josjis access wireguard add-client NAME
     Lost or stolen device: sudo josjis access wireguard remove-client NAME (it stops working at once).
  4. See what is on: sudo josjis access status      Go back to private: sudo josjis access ssh enable
`, url, w.Port, fwLine)
	if w.Endpoint == "" {
		e.say("\nNOTE: this server's public address could not be found, so the device file says SERVER-IP.\nReplace SERVER-IP with the address your provider shows, or give it with --endpoint ADDRESS.\n")
	}
	if n, err := e.adminCount(); err == nil && n == 0 {
		e.say("\nThere is no administrator yet: sudo -u josjis josjis init-admin --data /var/lib/josjis\n")
	}
	if !e.panelActive() {
		e.say("\nThe panel is not running yet: sudo systemctl enable --now josjis-agent josjis-panel\n")
	}
}

func (e publicEnv) adminCount() (int, error) {
	if e.Admins == nil {
		return 1, nil
	}
	return e.Admins()
}

// --- clients ---

// addWGClient makes a device: its key pair is made here, held in memory and printed once; only its
// public key and a preshared key are kept (in the server's files, root only).
func (e publicEnv) addWGClient(st *accessState, name string) error {
	w := st.WireGuard
	if w == nil {
		return errors.New("WireGuard is not set up: sudo josjis access wireguard enable")
	}
	for _, c := range w.Clients {
		if strings.EqualFold(c.Name, name) {
			return fmt.Errorf("a device named %q already exists; choose another name, or remove it first", name)
		}
	}
	subnet, err := netip.ParsePrefix(w.Subnet)
	if err != nil {
		return errors.New("the saved network is damaged")
	}
	addr, err := nextClientAddr(subnet, w.Clients, netip.MustParseAddr(w.ServerAddress))
	if err != nil {
		return err
	}
	priv, pub, err := newWGKeyPair(e.rand())
	if err != nil {
		return err
	}
	psk, err := newWGPSK(e.rand())
	if err != nil {
		return err
	}
	serverPriv, err := e.wgPrivate()
	if err != nil {
		return err
	}
	w.Clients = append(w.Clients, wgClient{Name: name, Address: addr.String(), PublicKey: pub, PresharedKey: psk, Created: e.now().UTC()})
	if err := e.writeWGFiles(w, serverPriv); err != nil {
		return err
	}
	if err := e.applyWG(w, serverPriv); err != nil {
		return fmt.Errorf("the device was saved but the interface could not be updated: %w", err)
	}
	if err := e.writeAccess(*st); err != nil {
		return err
	}
	e.printClient(name, clientConf(w, priv, addr.String(), psk, orPlaceholder(w.Endpoint)))
	return nil
}

func orPlaceholder(endpoint string) string {
	if endpoint == "" {
		return "SERVER-IP"
	}
	return endpoint
}

// printClient shows the device's file once, as a QR code (when qrencode exists) and as text.
func (e publicEnv) printClient(name, conf string) {
	e.say("\n=====================================================================\n  DEVICE %q: SAVE THIS NOW. IT IS SHOWN ONLY THIS ONCE.\n=====================================================================\n", name)
	if e.have("qrencode") && e.Capture != nil {
		if qr, err := e.Capture(conf, "qrencode", "-t", "ansiutf8", "-o", "-"); err == nil && strings.TrimSpace(qr) != "" {
			e.say("\n%s\n", strings.TrimRight(qr, "\n"))
		} else {
			e.say("\n(The QR code could not be made; use the text below.)\n")
		}
	} else {
		e.say("\n(No QR code: qrencode is not installed. Use the text below.)\n")
	}
	e.say("\n----- begin %s.conf -----\n%s----- end %s.conf -----\n", name, conf, name)
	e.say(`
This is the key to the panel. Anyone who gets it can open the panel's private network.
It is NOT stored on this server, so it cannot be shown again. If it is lost or leaked:
  sudo josjis access wireguard remove-client %[1]s
and add the device again.

How to use it (the WireGuard app is free, official download: %[2]s):
  * Phone or tablet: install the WireGuard app, tap "+", choose "Scan from QR code", scan the
    code above, give it a name and switch it on.
  * Computer: install WireGuard from %[2]s . Copy the text between the two lines into a new file named
    %[1]s.conf. In the app choose "Import tunnel(s) from file" (Windows, macOS) and pick it, then
    "Activate". On Linux: sudo wg-quick up ./%[1]s.conf
When you are done, clear this screen (type: clear) so the key does not stay in the scrollback.
`, name, wgDownload)
}

func addWGClientCmd(e publicEnv, name, endpoint string) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	if !validName(name) {
		return usageError("the device name may use letters, digits, - and _ (at most 32), for example: laptop")
	}
	if endpoint != "" && !validEndpoint(endpoint) {
		return usageError(fmt.Sprintf("%q is not an address or a name devices could connect to", endpoint))
	}
	st := e.readAccess()
	if st.Mode != "wireguard" || st.WireGuard == nil {
		return errors.New("WireGuard access is not on: sudo josjis access wireguard enable")
	}
	st.WireGuard.Endpoint = e.findEndpoint(endpoint, st.WireGuard.Endpoint)
	if err := e.addWGClient(&st, name); err != nil {
		return err
	}
	return nil
}

func removeWGClientCmd(e publicEnv, name string) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	st := e.readAccess()
	if st.WireGuard == nil {
		return errors.New("WireGuard access is not set up")
	}
	w := st.WireGuard
	idx := -1
	for i, c := range w.Clients {
		if c.Name == name {
			idx = i
		}
	}
	if idx < 0 {
		return fmt.Errorf("there is no device named %q (see: sudo josjis access wireguard list)", name)
	}
	w.Clients = append(w.Clients[:idx:idx], w.Clients[idx+1:]...)
	priv, err := e.wgPrivate()
	if err != nil {
		return err
	}
	if err := e.writeWGFiles(w, priv); err != nil {
		return err
	}
	if err := e.applyWG(w, priv); err != nil {
		return fmt.Errorf("the device was removed from the file but the running interface could not be updated: %w (restart it: sudo systemctl restart %s)", err, wgUnit)
	}
	if err := e.writeAccess(st); err != nil {
		return err
	}
	e.say("Device %q was removed. Its key stops working at once.\n", name)
	return nil
}

type wgClientStatus struct {
	Name          string `json:"name"`
	Address       string `json:"address"`
	Created       string `json:"created"`
	LastHandshake string `json:"last_handshake"` // RFC 3339, empty if the device never connected
}

type wgStatus struct {
	Interface     string           `json:"interface"`
	Subnet        string           `json:"subnet"`
	ServerAddress string           `json:"server_address"`
	UDPPort       int              `json:"udp_port"`
	InterfaceUp   bool             `json:"interface_up"`
	Endpoint      string           `json:"endpoint"`
	Clients       []wgClientStatus `json:"clients"`
}

func (e publicEnv) wgStatus(st accessState) wgStatus {
	w := st.WireGuard
	out := wgStatus{Interface: w.Interface, Subnet: w.Subnet, ServerAddress: w.ServerAddress, UDPPort: w.Port, Endpoint: w.Endpoint, Clients: []wgClientStatus{}}
	out.InterfaceUp = e.Run("systemctl", "is-active", "--quiet", wgUnit) == nil
	hs := map[string]int64{}
	if out.InterfaceUp {
		if txt, err := e.Output("wg", "show", w.Interface, "latest-handshakes"); err == nil {
			for _, line := range strings.Split(txt, "\n") {
				f := strings.Fields(line)
				if len(f) == 2 {
					if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
						hs[f[0]] = n
					}
				}
			}
		}
	}
	for _, c := range w.Clients {
		cs := wgClientStatus{Name: c.Name, Address: c.Address, Created: c.Created.UTC().Format(time.RFC3339)}
		if n := hs[c.PublicKey]; n > 0 {
			cs.LastHandshake = time.Unix(n, 0).UTC().Format(time.RFC3339)
		}
		out.Clients = append(out.Clients, cs)
	}
	sort.Slice(out.Clients, func(i, j int) bool { return out.Clients[i].Name < out.Clients[j].Name })
	return out
}

func printWGClients(e publicEnv, cs []wgClientStatus) {
	if len(cs) == 0 {
		e.say("Devices:  none (sudo josjis access wireguard add-client NAME)\n")
		return
	}
	e.say("Devices:\n")
	for _, c := range cs {
		hs := "never connected"
		if c.LastHandshake != "" {
			hs = "last connected " + c.LastHandshake
		}
		e.say("  %-20s %-12s %s\n", c.Name, c.Address, hs)
	}
}

func listWGClients(e publicEnv) error {
	st := e.readAccess()
	if st.WireGuard == nil {
		e.say("WireGuard access is not set up.\n")
		return nil
	}
	printWGClients(e, e.wgStatus(st).Clients)
	return nil
}

// --- disable ---

// disableWireGuardCore removes the interface, its keys, its firewall rule and the drop-in, and
// puts the panel back on loopback. It reports whether the panel's settings changed.
func disableWireGuardCore(e publicEnv) (bool, error) {
	st := e.readAccess()
	w := st.WireGuard
	_ = e.Run("systemctl", "disable", "--now", wgUnit)
	port := e.currentPort()
	if w != nil {
		if line := e.wgFirewall(w.Port, false); strings.HasPrefix(line, "WARNING") {
			e.say("%s\n", line)
		}
	}
	for _, p := range []string{wgConf, wgKeyFile, wgSyncTmp} {
		if err := os.Remove(e.path(p)); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	}
	if err := e.removeDropin(); err != nil {
		return false, err
	}
	cfg, _ := e.readPanelEnv()
	changed := false
	if w != nil && strings.HasPrefix(cfg.Listen, w.ServerAddress+":") {
		var err error
		if changed, err = e.setPanelListen(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
			return false, err
		}
	}
	st.Mode, st.WireGuard = "ssh", nil
	return changed, e.writeAccess(st)
}

func disableWireGuard(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	st := e.readAccess()
	if st.WireGuard == nil {
		e.say("WireGuard access is not set up. Nothing changed.\n")
		return nil
	}
	udp := st.WireGuard.Port
	changed, err := disableWireGuardCore(e)
	if err != nil {
		return err
	}
	if err := e.restartPanel(changed); err != nil {
		return err
	}
	port := e.currentPort()
	e.say(`WireGuard access is off. The interface %[1]s, its keys and every device's access were removed;
nothing secret is left on this server (the WireGuard program stays installed). The panel listens on
127.0.0.1:%[2]d only. Reach it with:
  ssh -L %[2]d:127.0.0.1:%[2]d USER@SERVER-IP   then   http://127.0.0.1:%[2]d
Close udp %[3]d in your cloud provider's firewall too. The devices can delete their tunnel.
To use a private network again: sudo josjis access wireguard enable (every device gets a new key).
`, wgIface, port, udp)
	return nil
}
