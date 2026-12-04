package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installedHost is a fake server with Josjis installed (units, program, state, data) and some of
// what the panel made for a site.
func installedHost(t *testing.T) *netHost {
	t.Helper()
	n := newNetHost(t)
	n.h().admins = 1
	put := func(p, text string) {
		full := filepath.Join(n.root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range ownUnits() {
		put(unitsDir+"/"+u, "[Unit]\n")
	}
	put(binPath, "#!bin")
	put(binPath+".prev", "#!old")
	put(panelEnv, "JOSJIS_LISTEN=127.0.0.1:23456\n")
	put("/var/lib/josjis/panel.db", "db")
	put("/var/lib/josjis/master.key", "key")
	put("/var/lib/josjis-agent/audit.log", "log")
	put("/var/lib/josjis-agent/firewall.nft", "table")
	put("/var/lib/josjis-sftp/user1/file", "sftp")
	put("/var/backups/josjis/b1.enc", "backup")
	put("/var/www/example.com/index.php", "site")
	put(unitsDir+"/josjis-php-83-example.service", "[Service]\n")
	put(unitsDir+"/josjis-job-abc.timer", "[Timer]\n")
	put("/etc/nginx/conf.d/example.com.conf", "server {}")
	put("/etc/josjis-certs/example.com/fullchain.pem", "cert")
	return n
}

func runUninstallOn(n *netHost, o uninstallOpts, host string, answer string) (string, error) {
	var out bytes.Buffer
	e := n.e
	e.Out = &out
	e.IsUID = 0
	if answer != "" {
		e.Interactive = true
		e.Ask = func(string) (string, error) { return answer, nil }
	} else {
		e.Interactive, e.Ask = false, nil
	}
	err := uninstall(e, func() string { return host }, o)
	return out.String(), err
}

func TestUninstallKeepsDataAndSitesByDefault(t *testing.T) {
	n := installedHost(t)
	if err := n.switchTo("wireguard"); err != nil {
		t.Fatal(err)
	}
	out, err := runUninstallOn(n, uninstallOpts{}, "srv1", "")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, gone := range []string{binPath, binPath + ".prev", etcJosjis, dropinDir, unitsDir + "/josjis-panel.service", unitsDir + "/josjis-agent.service", unitsDir + "/josjis-cert-renew.timer", unitsDir + "/josjis-relay.service"} {
		if n.exists(gone) {
			t.Errorf("%s was not removed", gone)
		}
	}
	if n.accessState().WireGuard != nil || n.exists("/etc/wireguard/"+wgIface+".conf") || n.active[wgUnit] {
		t.Error("the WireGuard access was left behind")
	}
	for _, kept := range []string{"/var/lib/josjis/panel.db", "/var/lib/josjis/master.key", "/var/backups/josjis/b1.enc", "/var/lib/josjis-agent/audit.log", "/var/lib/josjis-sftp/user1/file", "/var/www/example.com/index.php", "/etc/nginx/conf.d/example.com.conf", "/etc/josjis-certs/example.com/fullchain.pem", unitsDir + "/josjis-php-83-example.service", unitsDir + "/josjis-job-abc.timer"} {
		if !n.exists(kept) {
			t.Errorf("%s must stay", kept)
		}
	}
	for _, c := range n.h().calls {
		if strings.HasPrefix(c, "userdel") {
			t.Error("the user was removed without --purge-data")
		}
	}
	for _, want := range []string{"Removed:", "Left in place:", "/var/lib/josjis (the panel's own data", "your sites", "nginx", "nft delete table inet josjis", "cloud firewall"} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary lacks %q:\n%s", want, out)
		}
	}
	// Run again: nothing is installed any more.
	if _, err := runUninstallOn(n, uninstallOpts{}, "srv1", ""); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("second run: %v", err)
	}
}

func TestUninstallPurgeNeedsTheHostNameAndRemovesOnlyThePanelsData(t *testing.T) {
	n := installedHost(t)
	if _, err := runUninstallOn(n, uninstallOpts{Purge: true}, "srv1", ""); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("no terminal: %v", err)
	}
	if _, err := runUninstallOn(n, uninstallOpts{Purge: true}, "srv1", "wrong"); err == nil || !strings.Contains(err.Error(), "nothing was removed") {
		t.Fatalf("wrong name: %v", err)
	}
	if !n.exists(binPath) || !n.exists("/var/lib/josjis/panel.db") {
		t.Fatal("something was removed before the confirmation")
	}
	out, err := runUninstallOn(n, uninstallOpts{Purge: true}, "srv1", "srv1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, gone := range []string{"/var/lib/josjis", "/var/lib/josjis-agent", "/var/backups/josjis", binPath, etcJosjis} {
		if n.exists(gone) {
			t.Errorf("%s was not removed", gone)
		}
	}
	for _, kept := range []string{"/var/lib/josjis-sftp/user1/file", "/var/www/example.com/index.php", "/etc/nginx/conf.d/example.com.conf", "/etc/josjis-certs/example.com/fullchain.pem", unitsDir + "/josjis-php-83-example.service"} {
		if !n.exists(kept) {
			t.Errorf("%s must stay even with --purge-data", kept)
		}
	}
	if len(n.callsWith("userdel")) != 1 {
		t.Errorf("userdel calls: %v", n.callsWith("userdel"))
	}
}

func TestUninstallNeedsRootAndSomethingInstalled(t *testing.T) {
	n := newNetHost(t)
	n.e.Root = t.TempDir()
	if _, err := runUninstallOn(n, uninstallOpts{}, "srv1", ""); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("empty server: %v", err)
	}
	n = installedHost(t)
	e := n.e
	e.IsUID = 1000
	if err := uninstall(e, func() string { return "x" }, uninstallOpts{}); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("not root: %v", err)
	}
	if !n.exists(binPath) {
		t.Error("removed without root")
	}
}

func TestUninstallArguments(t *testing.T) {
	if o, err := parseUninstallArgs(nil); err != nil || o.Purge {
		t.Errorf("default: %+v %v", o, err)
	}
	if o, err := parseUninstallArgs([]string{"--keep-data"}); err != nil || o.Purge {
		t.Errorf("keep: %+v %v", o, err)
	}
	if o, err := parseUninstallArgs([]string{"--purge-data"}); err != nil || !o.Purge {
		t.Errorf("purge: %+v %v", o, err)
	}
	for _, bad := range [][]string{{"--keep-data", "--purge-data"}, {"--all"}, {"x"}} {
		if _, err := parseUninstallArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
