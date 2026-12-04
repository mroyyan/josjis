package main

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// countReader gives the same bytes every time, so the keys in the screens are the same in every run.
type countReader struct{ n byte }

func (c *countReader) Read(p []byte) (int, error) {
	for i := range p {
		c.n = c.n*31 + 7
		p[i] = c.n
	}
	return len(p), nil
}

// setupOn runs `josjis setup` on the fake server with the given network request, as the installer does.
func setupOn(t *testing.T, n *netHost, sn *setupNetwork, sp *setupPublic) (string, error) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(n.root, "run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(t.TempDir(), "josjis")
	if err := os.WriteFile(self, []byte("#!binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	run := n.e.Run
	err := doSetup(setupEnv{
		Root: n.root, Self: self, IsUID: 0, Out: &out, Network: sn, Public: sp, SudoUser: "ubuntu", Admins: n.e.Admins,
		PickPort: func() (int, error) { return 23456, nil },
		Addrs:    func() []netip.Addr { return parseAddrs([]string{"127.0.0.1", serverIP}) }, Outbound: func() netip.Addr { return netip.MustParseAddr(serverIP) },
		Run: func(name string, args ...string) error {
			if name == "id" {
				return errors.New("no such user")
			}
			return run(name, args...)
		},
	})
	return out.String(), err
}

func TestSetupWithAPrivateNetworkSetsItUp(t *testing.T) {
	n := newNetHost(t)
	n.rewind()
	out, err := setupOn(t, n, &setupNetwork{Env: n.e, Mode: "wireguard", Client: "phone"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Installed. Now the private network.") || !strings.Contains(out, "DEVICE \"phone\"") || !strings.Contains(out, "http://10.88.0.1:23456") {
		t.Errorf("%s", out)
	}
	if got := n.read(panelEnv); got != "JOSJIS_LISTEN=10.88.0.1:23456\nJOSJIS_EXTRA=--only-from 10.88.0.0/24\n" {
		t.Errorf("panel.env %q", got)
	}
	if strings.Contains(out, "ssh -L") {
		t.Error("the SSH tunnel text is shown for a private network")
	}
	// Tailscale
	n2 := newNetHost(t)
	n2.tools["tailscale"] = true
	n2.tsIPs = []string{"100.101.102.103"}
	out, err = setupOn(t, n2, &setupNetwork{Env: n2.e, Mode: "tailscale"}, nil)
	if err != nil || !strings.Contains(out, "PRIVATE NETWORK (TAILSCALE) IS ON") || n2.read(panelEnv) != "JOSJIS_LISTEN=100.101.102.103:23456\nJOSJIS_EXTRA=--only-from 100.64.0.0/10\n" {
		t.Fatalf("%v\n%s", err, out)
	}
	// A repeated plain setup keeps the private network and says so
	out, err = setupOn(t, n2, nil, nil)
	if err != nil || !strings.Contains(out, "private network (tailscale) and stays so") || n2.read(panelEnv) != "JOSJIS_LISTEN=100.101.102.103:23456\nJOSJIS_EXTRA=--only-from 100.64.0.0/10\n" {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestSetupFlagsForTheNetworkModes(t *testing.T) {
	for _, args := range [][]string{
		{"--access", "carrier-pigeon"}, {"--access", "ssh"}, {"--client", "phone"},
		{"--access", "tailscale", "--client", "phone"}, {"--access", "wireguard", "--client", "a b"},
		{"--access", "wireguard", "--public"}, {"--access", "public", "--client", "x"},
	} {
		if _, err := parseSetupArgs(args); err == nil {
			t.Errorf("%v accepted", args)
		} else if _, ok := err.(usageError); !ok {
			t.Errorf("%v: not a usage error: %v", args, err)
		}
	}
}

func TestSetupAccessPublicIsAcceptedAndPublicIsAnAlias(t *testing.T) {
	for _, args := range [][]string{
		{"--access", "public", "--ip", "15.232.145.55", "--email", "a@example.com"},
		{"--public", "--ip", "15.232.145.55", "--email", "a@example.com"},
		{"--access=public", "--public", "--public-ip", "15.232.145.55", "--email", "a@example.com"},
	} {
		sa, err := parseSetupArgs(args)
		if err != nil || !sa.Public || sa.Network != "" || sa.Opts.Email != "a@example.com" || len(sa.Opts.IPs) != 1 || sa.Opts.IPs[0].String() != "15.232.145.55" {
			t.Errorf("%v: %+v %v", args, sa, err)
		}
	}
	if sa, err := parseSetupArgs([]string{"--access", "wireguard", "--client", "phone"}); err != nil || sa.Public || sa.Network != "wireguard" || sa.Client != "phone" {
		t.Errorf("%+v %v", sa, err)
	}
	if _, err := parseSetupArgs([]string{"--ip", "15.232.145.55"}); err == nil || !strings.Contains(err.Error(), "--access public") {
		t.Errorf("%v", err)
	}
}

func (n *netHost) rewind() { n.e.Rand = &countReader{} }

func TestInstallerScreensDocumentIsCurrent(t *testing.T) {
	doc := installerScreens(t)
	const path = "../../docs/installer-screens.md"
	if os.Getenv("UPDATE_SCREENS") == "1" {
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v: run  UPDATE_SCREENS=1 go test ./cmd/josjis -run TestInstallerScreensDocumentIsCurrent", err)
	}
	if string(got) != doc {
		t.Fatal("docs/installer-screens.md differs from what the installer prints now: run  UPDATE_SCREENS=1 go test ./cmd/josjis -run TestInstallerScreensDocumentIsCurrent")
	}
}

// menuText is the question the installer asks, taken from install.sh itself.
func menuText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "<<'MENU'\n")
	j := strings.Index(s, "\nMENU\n")
	if i < 0 || j < i {
		t.Fatal("the menu is not in install.sh")
	}
	menu := s[i+len("<<'MENU'\n") : j]
	return strings.Trim(menu, "\n") + "\n\nChoose 1-4 [1]: "
}

func screenHost(t *testing.T) *netHost {
	n := newNetHost(t)
	n.rewind()
	n.e.Capture = func(stdin, name string, args ...string) (string, error) {
		switch name {
		case "qrencode":
			return "[ a QR code made of block characters appears here ]\n", nil
		case "tailscale":
			return n.tsUpOut, n.tsUpErr
		}
		return "", nil
	}
	n.h().local = []string{"127.0.0.1", serverIP}
	return n
}

func installerScreens(t *testing.T) string {
	var b strings.Builder
	block := func(title, intro, text string) {
		b.WriteString("## " + title + "\n\n" + intro + "\n\n```text\n" + strings.TrimRight(text, "\n") + "\n```\n\n")
	}
	b.WriteString(`# What the installer shows

This page is produced by a test (` + "`TestInstallerScreensDocumentIsCurrent`" + ` in cmd/josjis) from the real installer text and the real
messages of ` + "`josjis setup`" + `, run against a pretend server, so it cannot drift from the code. The addresses, ports and
keys are made up for the example. To update it after a change: ` + "`UPDATE_SCREENS=1 go test ./cmd/josjis -run TestInstallerScreensDocumentIsCurrent`" + `.

The menu is shown only when you run the installer on a terminal without ` + "`--access`" + `. Give ` + "`--access ssh|wireguard|tailscale|public`" + ` to skip it (` + "`josjis setup`" + ` takes the same ` + "`--access`" + ` for all but ` + "`ssh`" + `, which needs nothing).
See [private-access.md](private-access.md) for what each choice means.

`)
	block("The menu", "Asked first, before anything is downloaded.", menuText(t))

	// SSH tunnel
	n := screenHost(t)
	n.h().admins = 0
	out, err := setupOn(t, n, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	block("1) SSH tunnel: the end message", "Nothing is installed besides Josjis. The panel listens on this server only.", out)
	n.h().admins = 1
	out, err = setupOn(t, n, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	block("Running the installer again", "On a server that is already installed and has an administrator, the first-time steps are not shown again.", out)

	// WireGuard
	n = screenHost(t)
	out, err = setupOn(t, n, &setupNetwork{Env: n.e, Mode: "wireguard", Client: "phone"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	block("2) WireGuard: the end message", "With `--client phone`. The key and QR code are shown once. The WireGuard program and the QR tool are installed from the distribution first if they are missing.", out)

	// Tailscale: not installed yet (non-interactive), then the sign-in
	n = screenHost(t)
	out, err = setupOn(t, n, &setupNetwork{Env: n.e, Mode: "tailscale"}, nil)
	if err == nil {
		t.Fatal("tailscale without the program must stop")
	}
	block("3) Tailscale: when Tailscale is not installed", "Josjis does not install Tailscale. Run from a terminal, it waits and goes on by itself once the program exists; run without a terminal, it stops with this message.", out+"\nerror: "+err.Error()+"\n")

	n = screenHost(t)
	n.tools["tailscale"] = true
	n.tsUpOut = "\nTo authenticate, visit:\n\n\thttps://login.tailscale.com/a/0123456789abcdef\n"
	n.tsUpErr = errors.New("timeout")
	n.tsDNS = "panel-server.tail1a2b3.ts.net."
	n.tsIPs = []string{"", "", "100.101.102.103"}
	out, err = setupOn(t, n, &setupNetwork{Env: n.e, Mode: "tailscale"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	block("3) Tailscale: sign-in and the end message", "Tailscale is already installed here and this server is not yet signed in.", out)

	// Public
	n = screenHost(t)
	n.h().admins = 1
	out, err = setupOn(t, n, nil, &setupPublic{Env: n.e, Opts: publicOpts{IPs: parseAddrs([]string{serverIP}), Email: "owner@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	block("4) Public address: the end message", "With `--access public --ip 15.232.145.55 --email owner@example.com`.", out)
	return b.String()
}
