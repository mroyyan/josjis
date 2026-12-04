package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// The ways to reach the panel through a private network (WireGuard, Tailscale) and the one place
// that knows which way is on. The panel itself is never reachable from the internet in these
// modes: it listens on the address of the private network only, on the port it always had.
// Public mode (public.go) is the other way; the three are exclusive and switching is clean:
// the old way's units, environment, firewall rule and key files are removed first.
// See docs/private-access.md.

const (
	accessStatePath = "/etc/josjis/access.json"
	dropinDir       = unitsDir + "/josjis-panel.service.d"
	dropinFile      = dropinDir + "/10-josjis-access.conf"
)

// accessState is /etc/josjis/access.json (root only, 0600: it holds the preshared keys of the
// WireGuard devices). Mode is ssh, wireguard or tailscale; the public mode keeps its own file.
type accessState struct {
	Mode      string    `json:"mode"`
	WireGuard *wgState  `json:"wireguard,omitempty"`
	Tailscale *tsState  `json:"tailscale,omitempty"`
	Updated   time.Time `json:"updated"`
}

func (e publicEnv) readAccess() accessState {
	var s accessState
	if b, err := os.ReadFile(e.path(accessStatePath)); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	if s.Mode == "" {
		s.Mode = "ssh"
	}
	return s
}

func (e publicEnv) writeAccess(s accessState) error {
	s.Updated = e.now().UTC()
	b, _ := json.MarshalIndent(s, "", "  ")
	return writeAtomic(e.path(accessStatePath), append(b, '\n'), 0o600)
}

func (e publicEnv) rand() io.Reader {
	if e.Rand != nil {
		return e.Rand
	}
	return rand.Reader
}

func (e publicEnv) randInt(n int) int {
	if e.RandInt != nil {
		return e.RandInt(n)
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(v.Int64())
}

func (e publicEnv) getenv(k string) string {
	if e.Getenv != nil {
		return e.Getenv(k)
	}
	return os.Getenv(k)
}

func (e publicEnv) have(prog string) bool {
	if e.LookPath == nil {
		return false
	}
	_, err := e.LookPath(prog)
	return err == nil
}

// setPanelListen writes the panel's listen address (and extra flags) and reports whether the
// file changed. Lines it does not know are kept.
func (e publicEnv) setPanelListen(listen, extra string) (bool, error) {
	cur, _ := e.readPanelEnv()
	next := cur
	next.Listen, next.Extra = listen, extra
	if next.render() == cur.render() {
		return false, nil
	}
	return true, writeAtomic(e.path(panelEnv), []byte(next.render()), 0o644)
}

// writeDropin makes the panel start after (and pull in) the unit that brings its network up, so
// the address it listens on exists. Without a mode there is no drop-in and nothing changes.
func (e publicEnv) writeDropin(unit string) error {
	text := fmt.Sprintf("# Written by `josjis access`; removed when the access mode is switched off.\n[Unit]\nAfter=%[1]s\nWants=%[1]s\n", unit)
	if err := writeAtomic(e.path(dropinFile), []byte(text), 0o644); err != nil {
		return err
	}
	return e.Run("systemctl", "daemon-reload")
}

func (e publicEnv) removeDropin() error {
	if !fileExists(e.path(dropinFile)) {
		return nil
	}
	if err := os.Remove(e.path(dropinFile)); err != nil {
		return err
	}
	_ = os.Remove(e.path(dropinDir)) // only if empty
	return e.Run("systemctl", "daemon-reload")
}

// loopbackListen is what the panel listens on when no network mode is on.
func (e publicEnv) loopbackListen() string {
	return fmt.Sprintf("127.0.0.1:%d", e.currentPort())
}

// restartPanel restarts the panel when it runs and something changed.
func (e publicEnv) restartPanel(changed bool) error {
	if !changed || !e.panelActive() {
		return nil
	}
	if err := e.Run("systemctl", "restart", "josjis-panel"); err != nil {
		return fmt.Errorf("the settings are written but the panel did not restart: %w (look at: journalctl -u josjis-panel)", err)
	}
	e.say("The panel was restarted with the new settings.\n")
	return nil
}

// leaveNetworkModes switches off every way of reaching the panel except keep ("public",
// "wireguard", "tailscale"; anything else, such as "ssh", keeps none). It returns whether the panel's
// settings changed. The panel is not restarted: the caller does that once it is done.
func (e publicEnv) leaveNetworkModes(keep string) (bool, error) {
	changed := false
	cfg, _ := e.readPanelEnv()
	if keep != "public" && cfg.isPublic() {
		q := e
		q.Out = io.Discard
		q.Run = func(name string, args ...string) error {
			if name == "systemctl" && len(args) > 0 && args[0] == "restart" {
				return nil // the caller restarts once
			}
			return e.Run(name, args...)
		}
		if err := disablePublic(q); err != nil {
			return changed, err
		}
		e.say("The public address was switched off (certificate files stay in %s, closed in the host firewall).\n", tlsDir)
		changed = true
	}
	st := e.readAccess()
	if keep != "wireguard" && st.Mode == "wireguard" {
		c, err := disableWireGuardCore(e)
		if err != nil {
			return changed, err
		}
		e.say("WireGuard was switched off: the interface, its keys and its firewall rule were removed.\n")
		changed = changed || c
	}
	st = e.readAccess()
	if keep != "tailscale" && st.Mode == "tailscale" {
		c, err := disableTailscaleCore(e)
		if err != nil {
			return changed, err
		}
		e.say("The Tailscale access was switched off (Tailscale itself stays installed and signed in).\n")
		changed = changed || c
	}
	return changed, nil
}

// currentMode says how the panel is reached now, judged by what the panel really listens on.
func (e publicEnv) currentMode() (string, accessState, panelCfg) {
	cfg, _ := e.readPanelEnv()
	st := e.readAccess()
	switch {
	case cfg.isPublic():
		return "public", st, cfg
	case st.Mode == "wireguard" && st.WireGuard != nil && strings.HasPrefix(cfg.Listen, st.WireGuard.ServerAddress+":"):
		return "wireguard", st, cfg
	case st.Mode == "tailscale" && st.Tailscale != nil && st.Tailscale.IP != "" && strings.HasPrefix(cfg.Listen, st.Tailscale.IP+":"):
		return "tailscale", st, cfg
	}
	return "ssh", st, cfg
}

// accessStatus is the answer of `access status --json`, of the agent action panel.access.status and of
// GET /api/v1/panel/access. Only the details of the active mode are present.
type accessStatus struct {
	Mode         string         `json:"mode"` // ssh, public, wireguard or tailscale
	Listen       string         `json:"listen"`
	Port         int            `json:"port"`
	URL          string         `json:"url"`
	Summary      string         `json:"summary"`
	PanelRunning bool           `json:"panel_running"`
	WireGuard    *wgStatus      `json:"wireguard,omitempty"`
	Tailscale    *tsStatus      `json:"tailscale,omitempty"`
	Public       *addressStatus `json:"public,omitempty"`
}

func (e publicEnv) accessStatus() accessStatus {
	mode, st, cfg := e.currentMode()
	port := e.currentPort()
	out := accessStatus{Mode: mode, Listen: cfg.Listen, Port: port, PanelRunning: e.panelActive()}
	if out.Listen == "" {
		out.Listen = fmt.Sprintf("127.0.0.1:%d", port)
	}
	switch mode {
	case "public":
		ps := e.status("")
		out.Public, out.URL = &ps, ps.URL
		out.Summary = "Public address: anyone on the internet can reach the sign-in page, behind two-factor authentication."
	case "wireguard":
		ws := e.wgStatus(st)
		out.WireGuard, out.URL = &ws, "http://"+out.Listen
		out.Summary = "Private network (WireGuard): reachable only from devices that have a WireGuard key of this server."
	case "tailscale":
		ts := e.tsStatus(st)
		out.Tailscale, out.URL = &ts, "http://"+out.Listen
		out.Summary = "Private network (Tailscale): reachable only from devices signed in to your Tailscale network."
	default:
		out.URL = "http://" + out.Listen
		out.Summary = "SSH tunnel: the panel listens on this server only; you reach it through an ssh tunnel."
	}
	return out
}

func statusAccess(e publicEnv, asJSON bool) error {
	s := e.accessStatus()
	if asJSON {
		b, _ := json.Marshal(s)
		fmt.Fprintln(e.Out, string(b))
		return nil
	}
	e.say("Access:  %s\nListens: %s\nAddress: %s\n", map[string]string{"ssh": "SSH tunnel", "public": "PUBLIC address", "wireguard": "WireGuard (private network)", "tailscale": "Tailscale (private network)"}[s.Mode], s.Listen, s.URL)
	if s.PanelRunning {
		e.say("Panel:   running\n")
	} else {
		e.say("Panel:   not running\n")
	}
	switch s.Mode {
	case "ssh":
		e.say("Reach it:  ssh -L %[1]d:127.0.0.1:%[1]d USER@SERVER-IP   then open %[2]s\n", s.Port, s.URL)
	case "wireguard":
		w := s.WireGuard
		up := "DOWN (sudo systemctl restart " + wgUnit + ")"
		if w.InterfaceUp {
			up = "up"
		}
		e.say("Interface: %s %s, udp %d, %s\n", w.Interface, w.Subnet, w.UDPPort, up)
		printWGClients(e, w.Clients)
	case "tailscale":
		t := s.Tailscale
		e.say("Tailscale address: %s\n", t.IP)
		if t.DNSName != "" {
			e.say("Name:     http://%s:%d\n", t.DNSName, s.Port)
		}
		if t.Status != "" {
			e.say("%s\n", t.Status)
		}
	case "public":
		e.say("Details:  josjis public status\n")
	}
	return nil
}

// runAccessCmd is `josjis access status|ssh|wireguard|tailscale ...`.
func runAccessCmd(args []string) error {
	return accessMain(realPublicEnv(), args)
}

func accessMain(e publicEnv, args []string) error {
	const usage = "usage: josjis access status [--json] | ssh enable | wireguard enable|add-client NAME|remove-client NAME|list|status|disable | tailscale enable|status|disable"
	if len(args) == 0 {
		return usageError(usage)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "status":
		fs := flag.NewFlagSet("access status", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the state as JSON")
		if err := fs.Parse(rest); err != nil {
			return usageError(err.Error())
		}
		return statusAccess(e, *asJSON)
	case "ssh":
		if len(rest) != 1 || rest[0] != "enable" {
			return usageError("usage: josjis access ssh enable")
		}
		return enableSSH(e)
	case "wireguard":
		return wgMain(e, rest)
	case "tailscale":
		return tsMain(e, rest)
	}
	return usageError("unknown access command " + sub + "\n" + usage)
}

// enableSSH goes back to the private default: every other way is switched off.
func enableSSH(e publicEnv) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	changed, err := e.leaveNetworkModes("ssh")
	if err != nil {
		return err
	}
	c, err := e.setPanelListen(e.loopbackListen(), "")
	if err != nil {
		return err
	}
	st := e.readAccess()
	st.Mode = "ssh"
	if err := e.writeAccess(st); err != nil {
		return err
	}
	if err := e.restartPanel(changed || c); err != nil {
		return err
	}
	port := e.currentPort()
	e.say("The panel is reachable through an SSH tunnel only: it listens on 127.0.0.1:%d.\n  ssh -L %[1]d:127.0.0.1:%[1]d USER@SERVER-IP   then   http://127.0.0.1:%[1]d\n", port)
	return nil
}

// validClientName: letters, digits, dash and underscore, as the name of a device.
func validName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || (i > 0 && (r == '-' || r == '_'))
		if !ok {
			return false
		}
	}
	return true
}

func hostPort(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }
