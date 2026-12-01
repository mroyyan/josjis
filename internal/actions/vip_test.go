package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const ipOut = `1: lo    inet 127.0.0.1/8 scope host lo
2: ens3    inet 10.0.2.15/24 brd 10.0.2.255 scope global dynamic ens3
3: ens4    inet 10.9.0.1/24 scope global ens4
`

type vipRunner struct {
	dpkg   string
	failOn string
	calls  []string
	ipText string
	states map[string]string
}

func (v *vipRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	j := strings.Join(args, " ")
	if bin == dpkgQuery {
		return []byte(v.dpkg), nil
	}
	v.calls = append(v.calls, bin+" "+j)
	if v.failOn != "" && strings.Contains(j, v.failOn) {
		return nil, errBoom
	}
	if strings.Contains(j, ipBin) {
		return []byte(v.ipText), nil
	}
	if bin == systemctl && args[0] == "is-active" {
		return []byte(v.states[args[2]] + "\n"), nil
	}
	return nil, nil
}

type boom struct{}

func (boom) Error() string { return "boom" }

var errBoom = boom{}

func vipEnv(v *vipRunner) (*Env, *memFS) {
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Run, e.Files, e.WebServer = v, fs, "nginx"
	return e, fs
}

const goodVIP = `{"enabled":true,"interface":"ens4","address":"10.9.0.100/24","router_id":51,"role":"primary","secret":"Ab3dEf9h"}`

func TestFloatingAddressConfigIsWrittenCheckedAndFollowsTheWebServer(t *testing.T) {
	v := &vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut}
	e, fs := vipEnv(v)
	if _, err := run(VIPSet, e, goodVIP); err != nil {
		t.Fatal(err)
	}
	conf := string(fs.files[keepalivedConf])
	for _, want := range []string{"# Managed by JosJis.", "interface ens4", "virtual_router_id 51", "priority 150", "auth_pass Ab3dEf9h", "10.9.0.100/24 dev ens4", "/usr/bin/pgrep -x nginx", "track_script", "vrrp_script josjis_web", "state BACKUP"} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %q\n%s", want, conf)
		}
	}
	all := strings.Join(v.calls, "\n")
	ci, en, re := strings.Index(all, "--config-test"), strings.Index(all, "enable -- keepalived"), strings.Index(all, "restart -- keepalived")
	if !(ci >= 0 && ci < en && en < re) {
		t.Fatalf("the configuration must be tested before anything starts:\n%s", all)
	}
	// The secondary has the lower priority.
	e2, fs2 := vipEnv(&vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut})
	if _, err := run(VIPSet, e2, strings.Replace(goodVIP, "primary", "secondary", 1)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs2.files[keepalivedConf]), "priority 100") {
		t.Fatal("secondary priority")
	}
	// The status never shows the secret and reports who holds the address.
	res, _ := run(VIPStatus, e, `{}`)
	m := res.(map[string]any)
	if m["configured"] != true || m["interface"] != "ens4" || m["role"] != "primary" || m["address"] != "10.9.0.100/24" {
		t.Fatalf("%v", m)
	}
	if strings.Contains(toString(m), "Ab3dEf9h") {
		t.Fatal("the secret was returned")
	}
}

func TestFloatingAddressRefusesBadInputBeforeAnythingIsWritten(t *testing.T) {
	bad := []string{
		strings.Replace(goodVIP, "ens4", "ens4; reboot", 1), strings.Replace(goodVIP, "ens4", "nosuchif", 1), strings.Replace(goodVIP, "10.9.0.100/24", "10.9.0.100", 1),
		strings.Replace(goodVIP, "10.9.0.100/24", "127.0.0.1/8", 1), strings.Replace(goodVIP, "10.9.0.100/24", "224.0.0.1/24", 1), strings.Replace(goodVIP, "10.9.0.100/24", "fe80::1/64", 1),
		strings.Replace(goodVIP, "10.9.0.100/24", "10.9.0.100/31", 1), strings.Replace(goodVIP, "51", "0", 1), strings.Replace(goodVIP, "51", "300", 1), strings.Replace(goodVIP, "primary", "boss", 1),
		strings.Replace(goodVIP, "Ab3dEf9h", "short", 1), strings.Replace(goodVIP, "Ab3dEf9h", "has space", 1), strings.Replace(goodVIP, "Ab3dEf9h", "Ab3dEf9\n", 1),
		strings.Replace(goodVIP, "}", `,"extra":1}`, 1), `{"enabled":false,"interface":"ens4"}`, `[]`,
	}
	for _, b := range bad {
		v := &vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut}
		e, fs := vipEnv(v)
		if _, err := run(VIPSet, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(fs.files) != 0 {
			t.Errorf("%s wrote a file", b)
		}
		for _, c := range v.calls {
			if strings.Contains(c, "enable") || strings.Contains(c, "restart") {
				t.Errorf("%s started something: %s", b, c)
			}
		}
	}
	// Without the package, or over somebody else's configuration, nothing is touched.
	e, fs := vipEnv(&vipRunner{ipText: ipOut})
	if _, err := run(VIPSet, e, goodVIP); err == nil {
		t.Error("configured without Keepalived")
	}
	e, fs = vipEnv(&vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut})
	fs.files[keepalivedConf] = []byte("vrrp_instance MINE { }\n")
	if _, err := run(VIPSet, e, goodVIP); err == nil || string(fs.files[keepalivedConf]) != "vrrp_instance MINE { }\n" {
		t.Error("overwrote a configuration JosJis did not write")
	}
}

func TestFloatingAddressRollsBackWhenKeepalivedRejectsOrFailsToStart(t *testing.T) {
	for _, fail := range []string{"--config-test", "enable -- keepalived", "restart -- keepalived"} {
		v := &vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut, failOn: fail}
		e, fs := vipEnv(v)
		if _, err := run(VIPSet, e, goodVIP); err == nil {
			t.Errorf("%s: expected failure", fail)
		}
		if _, ok := fs.files[keepalivedConf]; ok {
			t.Errorf("%s: the new configuration was left behind", fail)
		}
	}
	// A previous JosJis configuration is put back.
	v := &vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut, failOn: "restart -- keepalived"}
	e, fs := vipEnv(v)
	fs.files[keepalivedConf] = []byte("# Managed by JosJis. old\n")
	_, _ = run(VIPSet, e, goodVIP)
	if string(fs.files[keepalivedConf]) != "# Managed by JosJis. old\n" {
		t.Fatalf("%q", fs.files[keepalivedConf])
	}
}

func TestFloatingAddressCanBeTurnedOff(t *testing.T) {
	v := &vipRunner{dpkg: "keepalived ii  2.2\n", ipText: ipOut}
	e, fs := vipEnv(v)
	_, _ = run(VIPSet, e, goodVIP)
	if _, err := run(VIPSet, e, `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[keepalivedConf]; ok {
		t.Fatal("the configuration is still there")
	}
	if !strings.Contains(strings.Join(v.calls, "\n"), "disable --now -- keepalived.service") {
		t.Fatal("not disabled")
	}
	if VIPSet.MinRole != RoleAdmin || !VIPSet.Sensitive || VIPStatus.MinRole != RoleOperator {
		t.Fatal("roles")
	}
	if c, ok := FindComponent("keepalived"); !ok || c.Packages[0] != "keepalived" {
		t.Fatal("component")
	}
}

func TestEveryProcessNameIsOneOfTheKnownWebServers(t *testing.T) {
	for id, want := range map[string]string{"caddy": "caddy", "nginx": "nginx", "apache": "apache2"} {
		if webProcess(id) != want {
			t.Errorf("%s -> %s", id, webProcess(id))
		}
	}
	if webProcess("evil; rm") != "" {
		t.Error("an unknown server produced a process name")
	}
	_ = json.Marshal
}

// Debian 13's Keepalived has no track_process keyword (found on a real
// server), so the configuration may only use what that build understands.
func TestKeepalivedConfigAvoidsKeywordsDebianBuildsLackAndNeverHoldsUserText(t *testing.T) {
	conf := renderKeepalived(vipParams{Interface: "ens4", Address: "10.9.0.100/24", RouterID: 51, Role: "primary", Secret: "Ab3dEf9h"}, "nginx")
	if strings.Contains(conf, "track_process") {
		t.Fatal("track_process is not available in the distribution build")
	}
	if strings.Count(conf, "\tscript \"") != 1 || !strings.Contains(conf, "script_user root") {
		t.Fatalf("%s", conf)
	}
}
