package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	calls [][]string
	out   string
	err   error
}

func (f *fakeRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{bin}, args...))
	return []byte(f.out), f.err
}

type fakeProc struct{ files map[string]string }

func (f fakeProc) ReadFile(p string) ([]byte, error) {
	s, ok := f.files[p]
	if !ok {
		return nil, errors.New("missing")
	}
	return []byte(s), nil
}
func (f fakeProc) Hostname() (string, error) { return "sg-vps-01", nil }

func env(r *fakeRunner) *Env {
	return &Env{Run: r, Proc: fakeProc{files: map[string]string{
		"/proc/meminfo": "MemTotal: 524288 kB\nMemAvailable: 300000 kB\nSwapTotal: 0 kB\n",
		"/proc/loadavg": "0.10 0.20 0.30 1/100 1234\n",
		"/proc/uptime":  "3600.55 100.0\n",
	}}, Now: time.Now}
}

func TestServiceNamesComeOnlyFromTheAllowlist(t *testing.T) {
	r := &fakeRunner{out: "active\n"}
	e := env(r)
	if _, err := ServiceRestart.Run(context.Background(), e, json.RawMessage(`{"service":"nginx"}`)); err != nil {
		t.Fatal(err)
	}
	got := r.calls[0]
	want := []string{"/usr/bin/systemctl", "restart", "--", "nginx.service"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("argv %v, want %v", got, want)
	}
}

func TestHostileServiceValuesNeverReachTheRunner(t *testing.T) {
	hostile := []string{
		"nginx;reboot", "nginx.service", "../../etc/passwd", "--now", "-H", "nginx --user", "NGINX", "",
		"nginx\n", "$(id)", "`id`", "nginx && id", "ssh", "sshd", "systemd-journald", "dbus",
	}
	for _, h := range hostile {
		for _, def := range []*Def{ServiceRestart, ServiceStatus} {
			r := &fakeRunner{}
			raw, _ := json.Marshal(map[string]string{"service": h})
			_, err := def.Run(context.Background(), env(r), raw)
			var ae *Error
			if !errors.As(err, &ae) || ae.Code != CodeInvalidParams {
				t.Errorf("%s(%q): want invalid_params, got %v", def.Name, h, err)
			}
			if len(r.calls) != 0 {
				t.Errorf("%s(%q): the runner must not be called", def.Name, h)
			}
		}
	}
}

func TestEveryAllowedServiceIsAFixedUnit(t *testing.T) {
	for k, u := range serviceUnits {
		if !strings.HasSuffix(u, ".service") || strings.ContainsAny(u, " /;&|$`\n") || strings.HasPrefix(u, "-") {
			t.Errorf("service %q maps to suspicious unit %q", k, u)
		}
	}
	for _, forbidden := range []string{"sshd", "ssh", "josjis-agent", "josjis-panel", "systemd-logind"} {
		if _, ok := serviceUnits[forbidden]; ok {
			t.Errorf("%q must not be manageable through the panel", forbidden)
		}
	}
}

func TestStrictDecode(t *testing.T) {
	cases := map[string]string{
		"unknown field": `{"service":"nginx","extra":1}`,
		"trailing":      `{"service":"nginx"} {"x":1}`,
		"wrong type":    `{"service":5}`,
		"array":         `["nginx"]`,
		"truncated":     `{"service":"nginx"`,
		"duplicate":     `{"service":"nginx","service":"caddy"}`,
	}
	for name, raw := range cases {
		var p serviceParams
		err := Decode(json.RawMessage(raw), &p)
		if name == "duplicate" {
			// encoding/json keeps the last value; the allowlist still decides.
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
	var p serviceParams
	if err := Decode(json.RawMessage(strings.Repeat(" ", MaxParamsBytes+1)), &p); err == nil {
		t.Error("oversized params must be rejected")
	}
	var none struct{}
	if err := Decode(nil, &none); err != nil {
		t.Error("absent params mean an empty object")
	}
	if err := Decode(json.RawMessage(`{"a":1}`), &none); err == nil {
		t.Error("unexpected fields on a no-argument action must be rejected")
	}
}

func TestServiceStatusNormalisesOutput(t *testing.T) {
	r := &fakeRunner{out: "ACTIVE; rm -rf /\n"}
	res, err := ServiceStatus.Run(context.Background(), env(r), json.RawMessage(`{"service":"nginx"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["state"] != "unknown" {
		t.Fatal("unexpected output must collapse to unknown")
	}
	r2 := &fakeRunner{out: "active\n", err: errors.New("exit 3")}
	res, _ = ServiceStatus.Run(context.Background(), env(r2), json.RawMessage(`{"service":"nginx"}`))
	if res.(map[string]string)["state"] != "active" {
		t.Fatal("state parsed")
	}
}

func TestRestartFailureHidesInternalDetail(t *testing.T) {
	r := &fakeRunner{err: errors.New("exec: /usr/bin/systemctl: secret path details")}
	_, err := ServiceRestart.Run(context.Background(), env(r), json.RawMessage(`{"service":"nginx"}`))
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeFailed || strings.Contains(ae.Message, "secret") {
		t.Fatalf("error leaks detail: %v", err)
	}
}

func TestSystemInfo(t *testing.T) {
	res, err := SystemInfo.Run(context.Background(), env(&fakeRunner{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["hostname"] != "sg-vps-01" || m["mem_total_kb"].(int64) != 524288 || m["uptime_seconds"].(int64) != 3600 {
		t.Fatalf("%v", m)
	}
	// CPU, system and disk come from the agent's own server, so a panel that
	// manages it shows them and not its own.
	defer func(f func() (uint64, uint64, bool)) { rootDiskUsage = f }(rootDiskUsage)
	rootDiskUsage = func() (uint64, uint64, bool) { return 40 << 30, 2 << 30, true }
	e := env(&fakeRunner{})
	e.Proc.(fakeProc).files["/etc/os-release"] = "NAME=\"Debian\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n"
	res, err = SystemInfo.Run(context.Background(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	m = res.(map[string]any)
	if m["disk_total"] != uint64(40<<30) || m["disk_used"] != uint64(2<<30) || m["distro"] != "Debian GNU/Linux 13 (trixie)" || m["cpu_cores"].(int) < 1 {
		t.Fatalf("%v", m)
	}
}

func TestRegistryIsClosedAndSane(t *testing.T) {
	r := Default()
	for _, n := range []string{"system.info", "service.status", "service.restart"} {
		if _, ok := r.Get(n); !ok {
			t.Errorf("missing %s", n)
		}
	}
	for _, n := range []string{"exec", "shell", "run", "system.exec", "file.write", ""} {
		if _, ok := r.Get(n); ok {
			t.Errorf("%q must not exist", n)
		}
	}
	for _, n := range r.Names() {
		d, _ := r.Get(n)
		if d.MinRole.Rank() == 0 || d.Run == nil || d.Timeout <= 0 {
			t.Errorf("action %s is incomplete", n)
		}
	}
}

func TestDuplicateRegistrationPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate action names must panic at start up")
		}
	}()
	NewRegistry(&Def{Name: "a"}, &Def{Name: "a"})
}

func TestSystemRunnerRefusesUnknownPrograms(t *testing.T) {
	for _, bin := range []string{"/bin/sh", "/usr/bin/id", "systemctl", "/usr/bin/../bin/sh", "/usr/bin/systemctl/../sh", ""} {
		if _, err := (SystemRunner{}).Run(context.Background(), bin, "x"); err == nil {
			t.Errorf("%q must be refused", bin)
		}
	}
	if _, err := (SystemRunner{}).Run(context.Background(), "/usr/bin/systemctl", "a\x00b"); err == nil {
		t.Error("NUL in an argument must be refused")
	}
}

func TestOSProcOnlyReadsKnownFiles(t *testing.T) {
	for _, p := range []string{"/etc/passwd", "/etc/shadow", "/proc/self/environ", "/proc/../etc/passwd"} {
		if _, err := (OSProc{}).ReadFile(p); err == nil {
			t.Errorf("%q must not be readable", p)
		}
	}
}
