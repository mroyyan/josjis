package main

import (
	"bytes"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeEnv(t *testing.T) (setupEnv, *[]string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "run/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(t.TempDir(), "josjis")
	if err := os.WriteFile(self, []byte("#!binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls []string
	return setupEnv{
		Root: root, Self: self, IsUID: 0, Out: &bytes.Buffer{},
		Addrs: func() []netip.Addr { return nil }, Outbound: func() netip.Addr { return netip.Addr{} },
		Run: func(name string, args ...string) error {
			calls = append(calls, name+" "+strings.Join(args, " "))
			if name == "id" {
				return errors.New("no such user")
			}
			return nil
		},
	}, &calls, root
}

func TestSetupRefusesNonRoot(t *testing.T) {
	e, calls, _ := fakeEnv(t)
	e.IsUID = 1000
	if err := doSetup(e); err == nil {
		t.Fatal("setup ran as a normal user")
	}
	if len(*calls) != 0 {
		t.Fatalf("commands ran: %v", *calls)
	}
}

func TestSetupRefusesWithoutSystemd(t *testing.T) {
	e, _, root := fakeEnv(t)
	_ = os.RemoveAll(filepath.Join(root, "run"))
	if err := doSetup(e); err == nil || !strings.Contains(err.Error(), "systemd") {
		t.Fatalf("err %v", err)
	}
}

func TestSetupInstallsBinaryUnitsAndUser(t *testing.T) {
	e, calls, root := fakeEnv(t)
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(root, "usr/local/bin/josjis"))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("binary: %v %v", st, err)
	}
	for _, u := range []string{"josjis-agent.service", "josjis-panel.service"} {
		p := filepath.Join(root, "etc/systemd/system", u)
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != 0o644 {
			t.Fatalf("%s: %v %v", u, st, err)
		}
		b, _ := os.ReadFile(p)
		if !strings.Contains(string(b), "ExecStart=/usr/local/bin/josjis") {
			t.Errorf("%s has an unexpected ExecStart", u)
		}
	}
	joined := strings.Join(*calls, "\n")
	for _, want := range []string{"useradd --system", "--shell /usr/sbin/nologin josjis", "systemctl daemon-reload",
		"install -d -m 0700 -o josjis -g josjis /var/lib/josjis", "install -d -m 0700 -o root -g root /var/lib/josjis-agent", "install -d -m 0755 -o root -g root /etc/caddy", "install -d -m 0755 -o root -g root /etc/mysql", "install -d -m 0755 -o root -g root /etc/postgresql", "install -d -m 0755 -o root -g root /etc/php", "install -d -m 0755 -o root -g root /etc/nginx", "install -d -m 0755 -o root -g root /etc/apache2", "install -d -m 0755 -o root -g root /var/www", "install -d -m 0700 -o root -g root /var/backups/josjis"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	// Nothing is enabled or started: there is no administrator yet.
	if strings.Contains(joined, "enable") || strings.Contains(joined, "start") {
		t.Errorf("setup must not start services:\n%s", joined)
	}
}

func TestSetupIsRepeatableAndKeepsExistingUser(t *testing.T) {
	e, calls, _ := fakeEnv(t)
	e.Run = func(name string, args ...string) error {
		*calls = append(*calls, name+" "+strings.Join(args, " "))
		return nil // the user exists
	}
	for i := 0; i < 2; i++ {
		if err := doSetup(e); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(strings.Join(*calls, "\n"), "useradd") {
		t.Fatal("tried to create a user that exists")
	}
}

func TestRefreshUnitsWritesOnlyUnitFilesAndReloads(t *testing.T) {
	root := t.TempDir()
	var ran []string
	e := setupEnv{Root: root, IsUID: 0, UnitsOnly: true, Out: io.Discard, Run: func(n string, a ...string) error {
		ran = append(ran, n+" "+strings.Join(a, " "))
		return nil
	}}
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	if len(ran) == 0 || ran[len(ran)-1] != "systemctl daemon-reload" {
		t.Fatalf("a refresh must end with a reload: %v", ran)
	}
	// The only other thing a refresh may do is make sure the folders the units list exist.
	for _, c := range ran[:len(ran)-1] {
		ok := false
		for _, d := range writableDirs {
			if c == "install -d -m 0755 -o root -g root "+d {
				ok = true
			}
		}
		if !ok {
			t.Errorf("a refresh ran %q", c)
		}
	}
	if !strings.Contains(strings.Join(ran, "\n"), "/etc/keepalived") {
		t.Error("the folder the agent unit now lists must exist before the restart")
	}
	for _, u := range []string{"josjis-agent.service", "josjis-panel.service", "josjis-relay.service"} {
		if _, err := os.Stat(filepath.Join(root, unitsDir, u)); err != nil {
			t.Errorf("%s not written", u)
		}
	}
	if _, err := os.Stat(filepath.Join(root, binPath)); err == nil {
		t.Error("a refresh must not install the binary")
	}
	if err := doSetup(setupEnv{Root: root, IsUID: 1000, UnitsOnly: true, Run: e.Run, Out: io.Discard}); err == nil {
		t.Error("a refresh ran without root")
	}
}

func TestFreshInstallGetsARandomPortKeptInAnEnvFile(t *testing.T) {
	e, _, root := fakeEnv(t)
	out := e.Out.(*bytes.Buffer)
	e.PickPort = func() (int, error) { return 23456, nil }
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "etc/josjis/panel.env"))
	if err != nil || string(b) != "JOSJIS_LISTEN=127.0.0.1:23456\n" {
		t.Fatalf("env file: %q %v", b, err)
	}
	unit, _ := os.ReadFile(filepath.Join(root, "etc/systemd/system/josjis-panel.service"))
	for _, want := range []string{"EnvironmentFile=-/etc/josjis/panel.env", "--listen ${JOSJIS_LISTEN}", "Environment=JOSJIS_LISTEN=127.0.0.1:8888"} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("unit lacks %q", want)
		}
	}
	if !strings.Contains(out.String(), "ssh -L 23456:127.0.0.1:23456") {
		t.Errorf("the port is not in the instructions:\n%s", out)
	}
}

func TestAnExistingInstallKeepsItsPort(t *testing.T) {
	// An install from before: the panel unit exists and there is no env file, so 8888 stays.
	e, _, root := fakeEnv(t)
	if err := os.MkdirAll(filepath.Join(root, "etc/systemd/system"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/systemd/system/josjis-panel.service"), []byte("[Service]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.PickPort = func() (int, error) { t.Fatal("must not choose a port for an existing install"); return 0, nil }
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/josjis/panel.env")); err == nil {
		t.Fatal("an existing install must not get a new port")
	}
	if !strings.Contains(e.Out.(*bytes.Buffer).String(), "ssh -L 8888:127.0.0.1:8888") {
		t.Error("the old port is not in the instructions")
	}
}

func TestARepeatedSetupKeepsTheChosenPort(t *testing.T) {
	e, _, root := fakeEnv(t)
	e.PickPort = func() (int, error) { return 24001, nil }
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	e.PickPort = func() (int, error) { t.Fatal("chosen again"); return 0, nil }
	if err := doSetup(e); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(root, "etc/josjis/panel.env"))
	if !strings.Contains(string(b), "24001") {
		t.Fatalf("port changed: %q", b)
	}
}

func TestRandomFreePortIsInTheChosenRange(t *testing.T) {
	for i := 0; i < 20; i++ {
		p, err := randomFreePort()
		if err != nil || p < 20000 || p >= 32000 {
			t.Fatalf("port %d: %v", p, err)
		}
	}
	for text, want := range map[string]int{
		"JOSJIS_LISTEN=127.0.0.1:23456\n": 23456, "# x\nJOSJIS_LISTEN=127.0.0.1:80\n": 0,
		"JOSJIS_LISTEN=0.0.0.0:23456": 23456, "nonsense": 0, "JOSJIS_LISTEN=127.0.0.1:99999": 0,
	} {
		if got := portFromEnv(text); got != want {
			t.Errorf("%q: got %d want %d", text, got, want)
		}
	}
}
