package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"
)

// Tailscale access: the panel listens on the server's Tailscale address (100.64.0.0/10) and nothing
// else. Tailscale is a third party and Josjis does not install it: its signing key could not be
// checked against two independent official sources, so no key is built in and no repository is
// added (docs/decisions.md). Josjis prints Tailscale's own install instructions, waits for the
// program to appear, then signs this server in. An auth key is accepted from the environment
// (TS_AUTHKEY) and handed to Tailscale through a root-only file, never on a command line.

const (
	tsUnit         = "tailscaled.service"
	tsInstallURL   = "https://tailscale.com/download/linux"
	tsAuthKeyTmp   = "/run/josjis-ts-authkey"
	tsWaitLoops    = 200 // x 3 s = 10 minutes
	tsInstallLoops = 200
)

var tsCGNAT = netip.MustParsePrefix("100.64.0.0/10")

type tsState struct {
	IP      string `json:"ip"`
	DNSName string `json:"dns_name,omitempty"`
}

type tsStatus struct {
	Installed bool   `json:"installed"`
	IP        string `json:"ip"`
	DNSName   string `json:"dns_name"`
	Status    string `json:"status"`
}

var (
	urlRe     = regexp.MustCompile(`https://[^\s"'<>]+`)
	dnsNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

func tsMain(e publicEnv, args []string) error {
	const usage = "usage: josjis access tailscale enable | status | disable"
	if len(args) == 0 {
		return usageError(usage)
	}
	switch args[0] {
	case "enable":
		fs := flag.NewFlagSet("access tailscale enable", flag.ContinueOnError)
		if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
			return usageError("usage: josjis access tailscale enable (set TS_AUTHKEY in the environment to sign in without a link)")
		}
		return enableTailscale(e)
	case "status":
		return statusAccess(e, false)
	case "disable":
		return disableTailscale(e)
	}
	return usageError("unknown tailscale command " + args[0] + "\n" + usage)
}

// tsIP returns this server's Tailscale IPv4 address, if it has one.
func (e publicEnv) tsIP() (netip.Addr, bool) {
	out, err := e.Output("tailscale", "ip", "-4")
	if err != nil {
		return netip.Addr{}, false
	}
	for _, f := range strings.Fields(out) {
		if a, err := netip.ParseAddr(f); err == nil && a.Is4() && tsCGNAT.Contains(a) {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// tsDNSName is the MagicDNS name of this server, or "".
func (e publicEnv) tsDNSName() string {
	out, err := e.Output("tailscale", "status", "--json")
	if err != nil {
		return ""
	}
	var v struct {
		Self struct {
			DNSName string
		}
	}
	if json.Unmarshal([]byte(out), &v) != nil {
		return ""
	}
	n := strings.ToLower(strings.TrimSuffix(v.Self.DNSName, "."))
	if dnsNameRe.MatchString(n) {
		return n
	}
	return ""
}

// waitForTailscale tells the owner how to install Tailscale (it is not installed by Josjis) and waits
// for the program to appear.
func (e publicEnv) waitForTailscale() error {
	if e.have("tailscale") {
		return nil
	}
	e.say(`Tailscale is not installed on this server.

Tailscale is made by another company, so Josjis does not install it for you. Install it with
Tailscale's own instructions (pick your system; it is one command):

    %s

Josjis checks every few seconds and goes on as soon as the "tailscale" program exists.
`, tsInstallURL)
	if !e.Interactive {
		return fmt.Errorf("Tailscale is not installed. Install it from %s, then run this again: sudo josjis access tailscale enable", tsInstallURL)
	}
	e.say("(Waiting up to 10 minutes. Press Ctrl-C to stop waiting: nothing is changed by stopping. The panel stays\nprivate on this server (SSH tunnel) until you run this again: sudo josjis access tailscale enable)\n")
	for i := 0; i < tsInstallLoops; i++ {
		e.Sleep(3 * time.Second)
		if e.have("tailscale") {
			e.say("Tailscale found.\n")
			return nil
		}
	}
	return fmt.Errorf("Tailscale did not appear within 10 minutes. Install it from %s, then run this again: sudo josjis access tailscale enable", tsInstallURL)
}

func enableTailscale(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("Tailscale access must be set up as root (sudo)")
	}
	if err := e.waitForTailscale(); err != nil {
		return err
	}
	if err := e.Run("systemctl", "enable", "--now", tsUnit); err != nil {
		return fmt.Errorf("the Tailscale service (%s) could not be started: %w", tsUnit, err)
	}
	ip, ok := e.tsIP()
	if !ok {
		var err error
		if ip, err = e.tsLogin(); err != nil {
			return err
		}
	} else {
		e.say("This server is already signed in to Tailscale (%s).\n", ip)
	}
	dns := e.tsDNSName()
	port := e.currentPort()

	changed, err := e.leaveNetworkModes("tailscale")
	if err != nil {
		return err
	}
	if err := e.writeDropin(tsUnit); err != nil {
		return err
	}
	// The 100.x address is local to the whole machine: only Tailscale's own range may connect.
	extra := "--only-from " + tailscaleRange
	if dns != "" {
		extra += " --allow-host " + hostPort(dns, port)
	}
	c, err := e.setPanelListen(hostPort(ip.String(), port), extra)
	if err != nil {
		return err
	}
	st := e.readAccess()
	st.Mode, st.Tailscale = "tailscale", &tsState{IP: ip.String(), DNSName: dns}
	if err := e.writeAccess(st); err != nil {
		return err
	}
	if err := e.restartPanel(changed || c); err != nil {
		return err
	}
	url := "http://" + hostPort(ip.String(), port)
	e.say(`
=====================================================================
  PRIVATE NETWORK (TAILSCALE) IS ON.  Panel address:  %[1]s
=====================================================================
The panel can be reached only from devices signed in to your Tailscale network. The internet cannot
reach it. The address is plain http on purpose: Tailscale encrypts everything between your device
and this server.

What you do next:
  1. On the device you browse from (computer or phone), install Tailscale and sign in with the SAME
     account: https://tailscale.com/download
  2. With Tailscale switched on, open  %[1]s
`, url)
	if dns != "" {
		e.say("     or by name: http://%s\n", hostPort(dns, port))
	}
	e.say(`  3. No firewall port needs opening: Tailscale finds its own way through. Do not open the panel's port.
  4. See what is on: sudo josjis access status      Go back to private: sudo josjis access ssh enable
`)
	if n, err := e.adminCount(); err == nil && n == 0 {
		e.say("\nThere is no administrator yet: sudo -u josjis josjis init-admin --data /var/lib/josjis\n")
	}
	if !e.panelActive() {
		e.say("\nThe panel is not running yet: sudo systemctl enable --now josjis-agent josjis-panel\n")
	}
	return nil
}

// tsLogin signs the server in and waits for its address.
func (e publicEnv) tsLogin() (netip.Addr, error) {
	args := []string{"up", "--timeout=10s"}
	if key := e.getenv("TS_AUTHKEY"); key != "" {
		// A root-only file, removed at once: the key is never an argument and never printed.
		file := e.path(tsAuthKeyTmp)
		if err := writeAtomic(file, []byte(key+"\n"), 0o600); err != nil {
			return netip.Addr{}, err
		}
		defer os.Remove(file)
		args = append(args, "--auth-key=file:"+tsAuthKeyTmp)
	}
	out, err := e.Capture("", "tailscale", args...)
	if ip, ok := e.tsIP(); ok {
		return ip, nil
	}
	link := ""
	if m := urlRe.FindString(out); m != "" {
		link = strings.TrimRight(m, ".,)")
	}
	if link == "" {
		if err != nil {
			return netip.Addr{}, fmt.Errorf("tailscale up failed: %s", firstLines(redact(out, e.getenv("TS_AUTHKEY")), 6))
		}
		if e.getenv("TS_AUTHKEY") == "" {
			return netip.Addr{}, errors.New("tailscale did not give a sign-in link; run `sudo tailscale up` yourself, sign in, then run this again")
		}
	} else {
		e.say(`
=====================================================================
  SIGN IN TO TAILSCALE
=====================================================================
Open this link on any device (your phone is fine), sign in, and approve this server:

    %s

Josjis waits here (up to 10 minutes) and goes on as soon as you have approved it.
`, link)
	}
	for i := 0; i < tsWaitLoops; i++ {
		if ip, ok := e.tsIP(); ok {
			e.say("Signed in. This server's Tailscale address is %s.\n", ip)
			return ip, nil
		}
		e.Sleep(3 * time.Second)
	}
	return netip.Addr{}, errors.New("this server did not get a Tailscale address within 10 minutes. Nothing was changed. Run this again and finish the sign-in link in time")
}

func redact(s, secret string) string {
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "[hidden]")
	}
	return s
}

func firstLines(s string, n int) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if len(l) > n {
		l = l[:n]
	}
	return strings.Join(l, "\n")
}

func (e publicEnv) tsStatus(st accessState) tsStatus {
	out := tsStatus{Installed: e.have("tailscale")}
	if st.Tailscale != nil {
		out.IP, out.DNSName = st.Tailscale.IP, st.Tailscale.DNSName
	}
	if out.Installed {
		if ip, ok := e.tsIP(); ok {
			out.IP = ip.String()
		}
		if txt, err := e.Output("tailscale", "status"); err == nil {
			out.Status = firstLines(txt, 12)
		} else {
			out.Status = "tailscale status failed: " + firstLines(txt, 2)
		}
	}
	return out
}

// tailscaleRange is the address range Tailscale gives its devices (carrier-grade NAT space).
const tailscaleRange = "100.64.0.0/10"

// disableTailscaleCore removes the drop-in and puts the panel back on loopback. Tailscale stays.
func disableTailscaleCore(e publicEnv) (bool, error) {
	st := e.readAccess()
	if err := e.removeDropin(); err != nil {
		return false, err
	}
	cfg, _ := e.readPanelEnv()
	changed := false
	if st.Tailscale != nil && st.Tailscale.IP != "" && strings.HasPrefix(cfg.Listen, st.Tailscale.IP+":") {
		var err error
		if changed, err = e.setPanelListen(e.loopbackListen(), ""); err != nil {
			return false, err
		}
	}
	st.Mode, st.Tailscale = "ssh", nil
	return changed, e.writeAccess(st)
}

func disableTailscale(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	if st := e.readAccess(); st.Tailscale == nil {
		e.say("Tailscale access is not on. Nothing changed.\n")
		return nil
	}
	changed, err := disableTailscaleCore(e)
	if err != nil {
		return err
	}
	if err := e.restartPanel(changed); err != nil {
		return err
	}
	port := e.currentPort()
	e.say(`Tailscale access is off. The panel listens on 127.0.0.1:%[1]d only. Tailscale itself stays installed and
signed in (remove this server from your Tailscale account yourself if you want it gone).
Reach the panel with:
  ssh -L %[1]d:127.0.0.1:%[1]d USER@SERVER-IP   then   http://127.0.0.1:%[1]d
`, port)
	return nil
}
