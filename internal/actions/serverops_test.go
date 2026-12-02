package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// opsRunner answers by the first rule whose text appears in the command line.
type opsRunner struct {
	calls [][]string
	rules []opsRule
}

type opsRule struct {
	match string
	out   string
	err   bool
}

func (s *opsRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, append([]string{bin}, args...))
	line := bin + " " + strings.Join(args, " ")
	for _, r := range s.rules {
		if strings.Contains(line, r.match) {
			if r.err {
				return []byte(r.out), errors.New("exit status 1")
			}
			return []byte(r.out), nil
		}
	}
	return nil, nil
}

func (s *opsRunner) lines() []string {
	var out []string
	for _, c := range s.calls {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

func opsEnv(r *opsRunner, files map[string]string) (*Env, *memFS) {
	fs := newMemFS()
	return &Env{Run: r, Proc: fakeProc{files: files}, Files: fs}, fs
}

const aptSim = `NOTE: This is only a simulation!
Reading package lists...
The following packages will be upgraded:
  base-files libssl3t64 openssl
Inst base-files [13.8] (13.8+deb13u1 Debian:13.1/stable [amd64])
Inst libssl3t64 [3.5.1-1] (3.5.1-1+deb13u1 Debian-Security:13/stable-security [amd64])
Inst openssl [3.5.1-1] (3.5.1-1+deb13u1 Debian-Security:13/stable-security, Debian:13.1/stable [amd64]) []
Inst libc6 [2.39-0ubuntu8.2] (2.39-0ubuntu8.3 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
Inst linux-image-6.12.48+deb13-amd64 (6.12.48-1 Debian-Security:13/stable-security [amd64])
Inst evil;reboot [1] (2 Debian:13/stable [amd64])
Inst ../../etc/passwd [1] (2 Debian:13/stable [amd64])
Inst UPPER [1] (2 Debian:13/stable [amd64])
Inst --force-yes [1] (2 Debian:13/stable [amd64])
Inst a [1] (2 Debian:13/stable [amd64])
Inst okname [1] ($(id) Debian:13/stable [amd64])
Inst fake-sec [1] (2 Evil:1/stable-security-not [amd64])
Inst weird-origin [1] (2 Evil<script>:1/x [amd64])
Inst base-files [13.8] (13.9 Debian:13.1/stable [amd64])
Conf base-files (13.8+deb13u1 Debian:13.1/stable [amd64])
`

func TestAptSimulationParsing(t *testing.T) {
	list, skipped, trunc := parseAptSimulation([]byte(aptSim))
	if trunc {
		t.Fatal("truncated")
	}
	got := map[string]Update{}
	for _, u := range list {
		got[u.Name] = u
	}
	for _, want := range []struct {
		name string
		sec  bool
		ver  string
	}{
		{"libssl3t64", true, "3.5.1-1+deb13u1"}, {"openssl", true, "3.5.1-1+deb13u1"}, {"libc6", true, "2.39-0ubuntu8.3"},
		{"linux-image-6.12.48+deb13-amd64", true, "6.12.48-1"}, {"base-files", false, "13.8+deb13u1"}, {"fake-sec", false, "2"}, {"weird-origin", false, "2"},
	} {
		u, ok := got[want.name]
		if !ok || u.Security != want.sec || u.Version != want.ver {
			t.Errorf("%s: %+v (present %v)", want.name, u, ok)
		}
	}
	if got["weird-origin"].Origin != "" {
		t.Error("an origin with markup must be dropped")
	}
	if got["linux-image-6.12.48+deb13-amd64"].Current != "" || got["libssl3t64"].Current != "3.5.1-1" {
		t.Error("current version")
	}
	for _, bad := range []string{"evil;reboot", "../../etc/passwd", "UPPER", "--force-yes", "a", "okname"} {
		if _, ok := got[bad]; ok {
			t.Errorf("hostile name %q accepted", bad)
		}
	}
	// 6 hostile lines and one duplicate.
	if len(list) != 7 || skipped != 7 {
		t.Fatalf("%d parsed, %d skipped: %+v", len(list), skipped, list)
	}
	if !list[0].Security || list[len(list)-1].Security {
		t.Fatal("security updates come first")
	}
	// Huge output is bounded.
	var b strings.Builder
	for i := 0; i < maxUpdates+50; i++ {
		fmt.Fprintf(&b, "Inst pkg%d [1] (2 Debian:13/stable [amd64])\n", i)
	}
	list, _, trunc = parseAptSimulation([]byte(b.String()))
	if len(list) != maxUpdates || !trunc {
		t.Fatalf("%d %v", len(list), trunc)
	}
}

func TestUpdatesListIsReadOnlyUnlessRefreshAndReportsReboot(t *testing.T) {
	r := &opsRunner{rules: []opsRule{{match: " -s ", out: aptSim}}}
	e, _ := opsEnv(r, map[string]string{"/var/run/reboot-required": "*** System restart required ***\n", "/var/run/reboot-required.pkgs": "linux-image-amd64\nlinux-image-amd64\n$(id)\n../x\n"})
	res, err := OSUpdatesList.Run(context.Background(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["count"] != 7 || m["security"] != 4 || m["reboot_required"] != true || fmt.Sprint(m["reboot_packages"]) != "[linux-image-amd64]" {
		t.Fatalf("%v", m)
	}
	if len(r.calls) != 1 || !strings.HasSuffix(strings.Join(r.calls[0], " "), "/usr/bin/apt-get -s -o Debug::NoLocking=1 upgrade --with-new-pkgs") || r.calls[0][0] != systemdRun {
		t.Fatalf("calls %v", r.lines())
	}
	r.calls = nil
	if _, err := OSUpdatesList.Run(context.Background(), e, json.RawMessage(`{"refresh":true}`)); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 || !strings.HasSuffix(r.lines()[0], "/usr/bin/apt-get update -qq") {
		t.Fatalf("calls %v", r.lines())
	}
	if OSUpdatesList.MinRole != RoleOperator || OSUpdatesList.Sensitive {
		t.Fatal("role")
	}
}

func TestUpdatesApply(t *testing.T) {
	if OSUpdatesApply.MinRole != RoleAdmin || !OSUpdatesApply.Sensitive {
		t.Fatal("apply must be admin with a fresh second factor")
	}
	r := &opsRunner{rules: []opsRule{{match: " -s ", out: aptSim}}}
	e, _ := opsEnv(r, map[string]string{})
	res, err := OSUpdatesApply.Run(context.Background(), e, json.RawMessage(`{"security_only":true}`))
	if err != nil {
		t.Fatal(err)
	}
	l := r.lines()
	last := l[len(l)-1]
	if !strings.HasSuffix(l[0], "apt-get update -qq") || !strings.Contains(last, "--setenv=DEBIAN_FRONTEND=noninteractive") ||
		!strings.HasSuffix(last, "/usr/bin/apt-get install -y --only-upgrade --no-install-recommends -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -- libc6 libssl3t64 linux-image-6.12.48+deb13-amd64 openssl") {
		t.Fatalf("calls %v", l)
	}
	if m := res.(map[string]any); m["count"] != 4 || m["reboot_required"] != false {
		t.Fatalf("%v", m)
	}
	r.calls = nil
	if _, err := OSUpdatesApply.Run(context.Background(), e, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	l = r.lines()
	if !strings.HasSuffix(l[len(l)-1], "/usr/bin/apt-get upgrade -y --with-new-pkgs -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold") {
		t.Fatalf("calls %v", l)
	}
	for _, c := range l {
		if strings.Contains(c, "reboot") || strings.Contains(c, "dist-upgrade") || strings.Contains(c, "autoremove") || strings.Contains(c, "purge") {
			t.Fatalf("unexpected %s", c)
		}
	}
	// A failed upgrade is reported as such.
	r = &opsRunner{rules: []opsRule{{match: " -s ", out: aptSim}, {match: "apt-get upgrade -y", err: true, out: "E: secret detail"}}}
	e, _ = opsEnv(r, map[string]string{})
	if _, err := OSUpdatesApply.Run(context.Background(), e, nil); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err %v", err)
	}
	for _, bad := range []string{`{"security_only":"yes"}`, `{"packages":["bash"]}`, `{"security_only":true,"x":1}`} {
		if _, err := OSUpdatesApply.Run(context.Background(), e, json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestUnattendedUpgrades(t *testing.T) {
	if OSUnattendedSet.MinRole != RoleAdmin || !OSUnattendedSet.Sensitive {
		t.Fatal("set must be admin with a fresh second factor")
	}
	// The file content is fixed and parses back as on or off.
	on, off := autoUpgradesFile(true), autoUpgradesFile(false)
	if !parseAutoUpgrades(on) || parseAutoUpgrades(off) {
		t.Fatal("round trip")
	}
	if string(on) != "// Written by Josjis (Server page, automatic updates). It is replaced when the switch is changed there.\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n" {
		t.Fatalf("%q", on)
	}
	for _, c := range []struct {
		text string
		on   bool
	}{
		{"APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n", true},
		{"APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"0\";\n", false},
		{"APT::Periodic::Update-Package-Lists \"7\";\n  APT::Periodic::Unattended-Upgrade   \"1\" ;\n", true},
		{"// APT::Periodic::Unattended-Upgrade \"1\";\n", false},
		{"", false},
	} {
		if parseAutoUpgrades([]byte(c.text)) != c.on {
			t.Errorf("%q", c.text)
		}
	}

	// Not installed: switching on installs the package, then writes the file atomically.
	r := &opsRunner{rules: []opsRule{{match: "dpkg-query", out: ""}}}
	e, fs := opsEnv(r, map[string]string{})
	if _, err := OSUnattendedSet.Run(context.Background(), e, json.RawMessage(`{"enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	l := r.lines()
	want := []string{"dpkg-query", "apt-get update -qq", "apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold -- unattended-upgrades",
		"/usr/bin/install -o root -g root -m 0644 -- /var/lib/josjis-agent/serverops/20auto-upgrades /etc/apt/apt.conf.d/20auto-upgrades.josjis-new",
		"/usr/bin/mv -f -T -- /etc/apt/apt.conf.d/20auto-upgrades.josjis-new /etc/apt/apt.conf.d/20auto-upgrades"}
	if len(l) != len(want) {
		t.Fatalf("calls %v", l)
	}
	for i, w := range want {
		if !strings.HasSuffix(l[i], w) && !strings.Contains(l[i], w) {
			t.Errorf("call %d: %s, want %s", i, l[i], w)
		}
	}
	if _, staged := fs.files[opsStage+"/20auto-upgrades"]; staged {
		t.Error("the staged copy must be removed")
	}
	// Installed: switching off only writes the file; the package stays.
	r = &opsRunner{rules: []opsRule{{match: "dpkg-query", out: "unattended-upgrades ii 2.12\n"}}}
	e, _ = opsEnv(r, map[string]string{autoUpgradesConf: string(on)})
	st, _ := OSUnattendedGet.Run(context.Background(), e, nil)
	if fmt.Sprint(st) != "map[enabled:true installed:true]" {
		t.Fatalf("%v", st)
	}
	if _, err := OSUnattendedSet.Run(context.Background(), e, json.RawMessage(`{"enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.lines() {
		if strings.Contains(c, "apt-get") {
			t.Fatalf("switching off ran %s", c)
		}
	}
	for _, bad := range []string{`{}`, `{"enabled":"1"}`, `{"enabled":null}`, `{"enabled":true,"content":"APT::x"}`} {
		r.calls = nil
		if _, err := OSUnattendedSet.Run(context.Background(), e, json.RawMessage(bad)); err == nil || len(r.calls) != 0 {
			t.Errorf("%s accepted or ran %v", bad, r.lines())
		}
	}
}
