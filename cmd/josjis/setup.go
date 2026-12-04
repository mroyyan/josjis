package main

import (
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"josjis/internal/version"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"josjis/deploy"
)

// setupEnv holds everything setup touches, so tests can point it at a
// temporary directory and a fake command runner.
type setupEnv struct {
	Root  string // prefix for all paths; "" on a real system
	Self  string // path of the running binary
	IsUID int    // effective uid
	Run   func(name string, args ...string) error
	Out   io.Writer
	// UnitsOnly rewrites the unit files and nothing else.
	UnitsOnly bool
	// PickPort chooses the panel's port on a fresh install; nil means a random free one.
	PickPort func() (int, error)
	// Addrs lists the addresses of the network interfaces and Outbound the one used to reach the
	// internet; nil means the real ones. SudoUser names the account to show in the ssh command.
	Addrs    func() []netip.Addr
	Outbound func() netip.Addr
	SudoUser string
	// Public, when set, also sets up the public mode (setup --public).
	Public *setupPublic
	// Admins counts the administrators (nil: unknown, the first-time steps are shown).
	Admins func() (int, error)
	// Network, when set, also sets up a private network (setup --access wireguard|tailscale).
	Network *setupNetwork
}

// setupNetwork is the private network requested with setup --access.
type setupNetwork struct {
	Env    publicEnv
	Mode   string // wireguard or tailscale
	Client string // the first WireGuard device
}

// setupPublic is the public mode requested with setup --public.
type setupPublic struct {
	Env  publicEnv
	Opts publicOpts
}

// writableDirs are the folders the agent's unit lists as writable.
var writableDirs = []string{"/etc/caddy", "/etc/mysql", "/etc/postgresql", "/etc/php", "/etc/nginx", "/etc/apache2", "/var/www", "/etc/keepalived", "/etc/josjis-certs", "/etc/josjis-redis", "/var/lib/josjis-sftp"}

const (
	// panelEnv holds the panel's listen address. A fresh install gets a random port here;
	// an install from before keeps the default of the unit (8888) because the file is absent.
	panelEnv = "/etc/josjis/panel.env"
	binPath  = "/usr/local/bin/josjis"
	unitsDir = "/etc/systemd/system"
	svcUser  = "josjis"
)

// setupArgs is what the command line of `josjis setup` asks for.
type setupArgs struct {
	Refresh bool
	Public  bool // --access public (or its alias --public)
	Network string
	Client  string
	Opts    publicOpts
}

func parseSetupArgs(args []string) (setupArgs, error) {
	var out setupArgs
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	refresh := fs.Bool("refresh-units", false, "only rewrite the systemd unit files (used by updates); installs nothing else")
	public := fs.Bool("public", false, "same as --access public")
	access := fs.String("access", "", "how the panel is reached besides the SSH tunnel: public (opt-in public mode at this server's public IP address, see docs/public-mode.md), wireguard or tailscale (private networks, see docs/private-access.md)")
	client := fs.String("client", "", "with --access wireguard: the name of the first device")
	pf := registerPublicFlags(fs, false)
	if err := fs.Parse(args); err != nil {
		return out, usageError(err.Error())
	}
	switch *access {
	case "":
	case "public":
		*public = true
	case "wireguard", "tailscale":
		if *public {
			return out, usageError("--access public and --access wireguard|tailscale are two different ways; choose one")
		}
		if *client != "" && (*access != "wireguard" || !validName(*client)) {
			return out, usageError("--client NAME belongs to --access wireguard; a name uses letters, digits, - and _")
		}
		out.Network = *access
	default:
		return out, usageError("--access is public, wireguard or tailscale here (the SSH tunnel needs nothing)")
	}
	if out.Network == "" && *client != "" {
		return out, usageError("--client belongs to --access wireguard")
	}
	out.Refresh, out.Client, out.Public = *refresh, *client, *public
	if *public {
		o, err := pf.opts()
		if err != nil {
			return out, err
		}
		out.Opts = o
	} else if *pf.email != "" || *pf.skipDNS || *pf.lookup || *pf.selfSigned || *pf.fallback || len(*pf.ips) > 0 || *pf.allowStop {
		return out, usageError("--ip, --email, --allow-ip-lookup, --self-signed, --fallback-self-signed and --allow-stop-webserver belong to --access public")
	}
	return out, nil
}

func runSetup(args []string) error {
	sa, err := parseSetupArgs(args)
	if err != nil {
		return err
	}
	var sn *setupNetwork
	if sa.Network != "" {
		sn = &setupNetwork{Env: realPublicEnv(), Mode: sa.Network, Client: sa.Client}
	}
	var sp *setupPublic
	if sa.Public {
		sp = &setupPublic{Env: realPublicEnv(), Opts: sa.Opts}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return doSetup(setupEnv{
		Public: sp, Network: sn, Admins: countAccounts,
		Self: self, IsUID: os.Geteuid(), Out: os.Stdout, UnitsOnly: sa.Refresh, SudoUser: os.Getenv("SUDO_USER"),
		Run: func(name string, a ...string) error {
			c := exec.Command(name, a...)
			c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
			c.Stdout, c.Stderr = os.Stderr, os.Stderr
			if name == "id" {
				c.Stdout, c.Stderr = nil, nil // only the exit status matters
			}
			return c.Run()
		},
	})
}

// doSetup installs the binary and the systemd units and creates the service
// user. It does not start anything: there is no administrator yet.
func doSetup(e setupEnv) error {
	if e.UnitsOnly {
		return refreshUnits(e)
	}
	if e.IsUID != 0 {
		return errors.New("setup must run as root")
	}
	if _, err := os.Stat(e.path("/run/systemd/system")); err != nil {
		return errors.New("systemd is required")
	}
	if err := e.Run("id", "-u", svcUser); err != nil {
		if err := e.Run("useradd", "--system", "--home-dir", "/var/lib/josjis",
			"--no-create-home", "--shell", "/usr/sbin/nologin", svcUser); err != nil {
			return fmt.Errorf("creating the %s user: %w", svcUser, err)
		}
	}
	// Data directories exist before the first command, so init-admin can run
	// as the service user without systemd having started anything yet.
	if err := e.Run("install", "-d", "-m", "0700", "-o", svcUser, "-g", svcUser, "/var/lib/josjis"); err != nil {
		return fmt.Errorf("creating /var/lib/josjis: %w", err)
	}
	if err := e.Run("install", "-d", "-m", "0700", "-o", svcUser, "-g", svcUser, "/var/lib/josjis-relay"); err != nil {
		return fmt.Errorf("creating /var/lib/josjis-relay: %w", err)
	}
	if err := e.Run("install", "-d", "-m", "0700", "-o", "root", "-g", "root", "/var/lib/josjis-agent"); err != nil {
		return fmt.Errorf("creating /var/lib/josjis-agent: %w", err)
	}
	// Folders the agent is allowed to write. They must exist before it starts,
	// because its sandbox lists them explicitly.
	for _, d := range writableDirs {
		if err := e.Run("install", "-d", "-m", "0755", "-o", "root", "-g", "root", d); err != nil {
			return fmt.Errorf("creating %s: %w", d, err)
		}
	}
	if err := e.Run("install", "-d", "-m", "0700", "-o", "root", "-g", "root", "/var/backups/josjis"); err != nil {
		return fmt.Errorf("creating /var/backups/josjis: %w", err)
	}
	if err := installBinary(e.Self, e.path(binPath)); err != nil {
		return err
	}
	_, statErr := os.Stat(e.path(filepath.Join(unitsDir, "josjis-panel.service")))
	freshInstall := os.IsNotExist(statErr)
	entries, err := fs.ReadDir(deploy.Units, "systemd")
	if err != nil {
		return err
	}
	for _, ent := range entries {
		data, err := fs.ReadFile(deploy.Units, "systemd/"+ent.Name())
		if err != nil {
			return err
		}
		if err := writeAtomic(e.path(filepath.Join(unitsDir, ent.Name())), data, 0o644); err != nil {
			return err
		}
	}
	port, err := panelPort(e, freshInstall)
	if err != nil {
		return err
	}
	if err := e.Run("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w", err)
	}
	if e.Public != nil {
		// The services are not started by setup, so nothing is exposed before the administrator
		// exists; if the panel is already running (a repeated run), the administrator is required.
		pe := e.Public.Env
		pe.Root, pe.IsUID, pe.Out = e.Root, e.IsUID, e.Out
		fmt.Fprint(e.Out, "Installed. Now the public mode.\n\n")
		return enablePublic(pe, e.Public.Opts)
	}
	if e.Network != nil {
		// Like the public mode: nothing is started here, and the panel is private in every case.
		pe := e.Network.Env
		pe.Root, pe.IsUID, pe.Out = e.Root, e.IsUID, e.Out
		fmt.Fprint(e.Out, "Installed. Now the private network.\n\n")
		if e.Network.Mode == "wireguard" {
			return enableWireGuard(pe, wgOpts{Client: e.Network.Client})
		}
		return enableTailscale(pe)
	}
	if mode, _, _ := (publicEnv{Root: e.Root}).currentMode(); mode == "wireguard" || mode == "tailscale" {
		fmt.Fprintf(e.Out, "Installed.\n\nThe panel is on a private network (%s) and stays so.\nSee: sudo josjis access status   (go back to the SSH tunnel: sudo josjis access ssh enable)\n", mode)
		return nil
	}
	if c, ok := (publicEnv{Root: e.Root}).readPanelEnv(); ok && c.isPublic() {
		fmt.Fprintf(e.Out, "Installed.\n\nThe panel is in public mode and stays so: %s\nSee: josjis public status   (turn it off: sudo josjis public disable)\n", c.origin())
		return nil
	}
	if e.Admins != nil {
		if n, err := e.Admins(); err == nil && n > 0 {
			fmt.Fprintf(e.Out, `Josjis %s is installed here and an administrator exists: your settings and data are unchanged.
(The program and its unit files were refreshed. A running panel keeps the old version until it is
restarted: sudo systemctl restart josjis-agent josjis-panel)

How the panel is reached: sudo josjis access status   (listens on 127.0.0.1:%d, the SSH tunnel)
`, version.Current(), port)
			return nil
		}
	}
	addrs, outbound := e.Addrs, e.Outbound
	if addrs == nil {
		addrs = interfaceAddrs
	}
	if outbound == nil {
		outbound = outboundAddr
	}
	fmt.Fprint(e.Out, accessMessage(port, chooseServerAddr(addrs(), outbound()), sshUser(e.SudoUser)))
	return nil
}

// panelPort returns the port the panel will use. A fresh install gets a random free port
// above the well-known ones and below the range the system uses for outgoing connections,
// written to panelEnv; an existing install keeps what it has (the file, or 8888 without it).
func panelPort(e setupEnv, fresh bool) (int, error) {
	file := e.path(panelEnv)
	if b, err := os.ReadFile(file); err == nil {
		if p := portFromEnv(string(b)); p > 0 {
			return p, nil
		}
	}
	if !fresh {
		return 8888, nil
	}
	pick := e.PickPort
	if pick == nil {
		pick = randomFreePort
	}
	p, err := pick()
	if err != nil {
		return 0, fmt.Errorf("choosing a port for the panel: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return 0, err
	}
	if err := writeAtomic(file, []byte(fmt.Sprintf("JOSJIS_LISTEN=127.0.0.1:%d\n", p)), 0o644); err != nil {
		return 0, err
	}
	return p, nil
}

// portFromEnv reads the port out of the JOSJIS_LISTEN line of the panel's environment file.
func portFromEnv(text string) int {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "JOSJIS_LISTEN="); ok {
			if i := strings.LastIndex(v, ":"); i >= 0 {
				if p, err := strconv.Atoi(strings.TrimSpace(v[i+1:])); err == nil && p >= 1024 && p <= 65535 {
					return p
				}
			}
		}
	}
	return 0
}

// randomFreePort picks a port from 20000 to 31999 that nothing listens on now.
func randomFreePort() (int, error) {
	for i := 0; i < 100; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(12000))
		if err != nil {
			return 0, err
		}
		p := 20000 + int(n.Int64())
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		_ = l.Close()
		return p, nil
	}
	return 0, errors.New("no free port found")
}

// refreshUnits rewrites the unit files from the ones built into this program,
// so an update that changes how a service is sandboxed takes effect at the next
// restart. The running services are not touched.
func refreshUnits(e setupEnv) error {
	if e.IsUID != 0 {
		return errors.New("refreshing units must run as root")
	}
	entries, err := fs.ReadDir(deploy.Units, "systemd")
	if err != nil {
		return err
	}
	// A unit may list a folder it needs; it must exist or the service will not start.
	for _, d := range writableDirs {
		if err := e.Run("install", "-d", "-m", "0755", "-o", "root", "-g", "root", d); err != nil {
			return fmt.Errorf("creating %s: %w", d, err)
		}
	}
	for _, ent := range entries {
		data, err := fs.ReadFile(deploy.Units, "systemd/"+ent.Name())
		if err != nil {
			return err
		}
		if err := writeAtomic(e.path(filepath.Join(unitsDir, ent.Name())), data, 0o644); err != nil {
			return err
		}
	}
	return e.Run("systemctl", "daemon-reload")
}

func (e setupEnv) path(p string) string { return filepath.Join(e.Root, p) }

func installBinary(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return writeFrom(dst, f, 0o755)
}

func writeAtomic(dst string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".josjis-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	return finishWrite(tmp, dst, mode)
}

func writeFrom(dst string, r io.Reader, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".josjis-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	return finishWrite(tmp, dst, mode)
}

// finishWrite fsyncs, sets the mode and renames over the destination, so a
// running binary or unit is replaced atomically and never half written.
func finishWrite(tmp *os.File, dst string, mode os.FileMode) error {
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
