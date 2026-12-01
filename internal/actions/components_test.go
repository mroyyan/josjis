package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestInstallRunsAptWithFixedPackagesOnly(t *testing.T) {
	r := &fakeRunner{}
	if _, err := ComponentInstall.Run(context.Background(), env(r), json.RawMessage(`{"id":"nginx"}`)); err != nil {
		t.Fatal(err)
	}
	// The first call is the memory check reading what is installed.
	if len(r.calls) != 3 || !strings.HasSuffix(r.calls[0][0], "dpkg-query") {
		t.Fatalf("calls: %v", r.calls)
	}
	update, install := strings.Join(r.calls[1], " "), strings.Join(r.calls[2], " ")
	if !strings.HasPrefix(update, "/usr/bin/systemd-run ") || !strings.HasSuffix(update, " /usr/bin/apt-get update -qq") {
		t.Fatalf("update argv %s", update)
	}
	if !strings.Contains(install, "--setenv=DEBIAN_FRONTEND=noninteractive") ||
		!strings.HasSuffix(install, " /usr/bin/apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold -- nginx") {
		t.Fatalf("install argv %s", install)
	}
}

func TestRemoveKeepsDataAndConfig(t *testing.T) {
	r := &fakeRunner{}
	if _, err := ComponentRemove.Run(context.Background(), env(r), json.RawMessage(`{"id":"postgresql"}`)); err != nil {
		t.Fatal(err)
	}
	joined := fmt.Sprint(r.calls)
	if strings.Contains(joined, "purge") || strings.Contains(joined, "autoremove") {
		t.Fatalf("must not purge: %s", joined)
	}
	if !strings.HasSuffix(joined, " /usr/bin/apt-get remove -y -- postgresql]]") || !strings.Contains(joined, "/usr/bin/systemd-run") {
		t.Fatalf("argv %s", joined)
	}
}

func TestHostileComponentIDsNeverReachTheRunner(t *testing.T) {
	hostile := []string{"", "nginx;reboot", "nginx nginx", "--help", "-y", "../nginx", "NGINX", "nginx\n", "$(id)", "openssh-server", "golang-go", "bash", "nginx,caddy"}
	for _, h := range hostile {
		for _, d := range []*Def{ComponentInstall, ComponentRemove} {
			r := &fakeRunner{}
			b, _ := json.Marshal(map[string]string{"id": h})
			_, err := d.Run(context.Background(), env(r), b)
			if err == nil {
				t.Errorf("%s accepted %q", d.Name, h)
			}
			if len(r.calls) != 0 {
				t.Errorf("%s ran %v for %q", d.Name, r.calls, h)
			}
		}
	}
	for _, raw := range []string{`{"id":"nginx","extra":"x"}`, `{"id":"nginx"} {"id":"caddy"}`, `[]`, `{"id":1}`} {
		r := &fakeRunner{}
		if _, err := ComponentInstall.Run(context.Background(), env(r), json.RawMessage(raw)); err == nil || len(r.calls) != 0 {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestPackageChangesAreAdminOnlyAndNeedReauth(t *testing.T) {
	for _, d := range []*Def{ComponentInstall, ComponentRemove} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s: role %s sensitive %v", d.Name, d.MinRole, d.Sensitive)
		}
	}
	if ComponentList.MinRole != RoleViewer {
		t.Error("listing should be viewer")
	}
}

func TestEveryCatalogEntryIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Catalog() {
		if seen[c.ID] {
			t.Errorf("duplicate %s", c.ID)
		}
		seen[c.ID] = true
		if len(c.Packages) == 0 {
			t.Errorf("%s has no packages", c.ID)
		}
		for _, p := range c.Packages {
			if strings.HasPrefix(p, "-") || strings.ContainsAny(p, " ;|&$`\n") {
				t.Errorf("%s: odd package name %q", c.ID, p)
			}
		}
		if c.Service != "" {
			if _, ok := serviceUnits[c.Service]; !ok {
				t.Errorf("%s: service %q is not manageable", c.ID, c.Service)
			}
		}
	}
}

func TestListParsesDpkgAndIgnoresNoise(t *testing.T) {
	r := &fakeRunner{out: "nginx ii  1.26.2-1\ndpkg-query: no packages found matching caddy\ncaddy un \npostgresql ii  17.1\n"}
	res, err := ComponentList.Run(context.Background(), env(r), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	var out struct {
		Components []installedInfo `json:"components"`
	}
	_ = json.Unmarshal(b, &out)
	got := map[string]installedInfo{}
	for _, c := range out.Components {
		got[c.ID] = c
	}
	if !got["nginx"].Installed || got["nginx"].Version != "1.26.2-1" {
		t.Errorf("nginx: %+v", got["nginx"])
	}
	if got["caddy"].Installed || got["apache"].Installed {
		t.Error("caddy/apache must not be reported installed")
	}
	if !got["postgresql"].Installed {
		t.Error("postgresql")
	}
}

func TestSystemRunnerAllowsOnlyListedPrograms(t *testing.T) {
	for _, bin := range []string{"/usr/bin/apt", "/usr/bin/dpkg", "/bin/sh", "/usr/bin/../bin/apt-get", "apt-get"} {
		if _, err := (SystemRunner{}).Run(context.Background(), bin, "x"); err == nil {
			t.Errorf("%s should be refused", bin)
		}
	}
}

func smallEnv(r *fakeRunner, kb string) *Env {
	e := env(r)
	e.Files = newMemFS()
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: " + kb + " kB\nMemAvailable: 1 kB\n"}}
	return e
}

func TestInstallRefusesWhatCannotFitInMemoryUnlessForced(t *testing.T) {
	r := &fakeRunner{}
	_, err := ComponentInstall.Run(context.Background(), smallEnv(r, "218000"), json.RawMessage(`{"id":"mariadb"}`))
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeInvalidParams || !strings.Contains(ae.Message, "not enough memory") {
		t.Fatalf("want a memory refusal, got %v", err)
	}
	for _, c := range r.calls {
		if strings.Contains(strings.Join(c, " "), "apt-get") {
			t.Fatalf("apt ran despite the refusal: %v", r.calls)
		}
	}
	// Forcing is the person's call.
	r = &fakeRunner{}
	if _, err := ComponentInstall.Run(context.Background(), smallEnv(r, "218000"), json.RawMessage(`{"id":"mariadb","force":true}`)); err != nil {
		t.Fatal(err)
	}
	// Small things still fit on a small server, and a big server takes the database.
	if _, err := ComponentInstall.Run(context.Background(), smallEnv(&fakeRunner{}, "218000"), json.RawMessage(`{"id":"nginx"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ComponentInstall.Run(context.Background(), smallEnv(&fakeRunner{}, "524288"), json.RawMessage(`{"id":"mariadb"}`)); err != nil {
		t.Fatalf("512 MB must take MariaDB: %v", err)
	}
}

func TestMemoryCheckCountsWhatIsAlreadyInstalled(t *testing.T) {
	// MariaDB is installed (90 MB); on 512 MB, adding CrowdSec (100 MB) still fits, ClamAV does not.
	r := &fakeRunner{out: "mariadb-server ii 1\n"}
	if _, err := ComponentInstall.Run(context.Background(), smallEnv(r, "524288"), json.RawMessage(`{"id":"crowdsec"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ComponentInstall.Run(context.Background(), smallEnv(&fakeRunner{out: "mariadb-server ii 1\n"}, "524288"), json.RawMessage(`{"id":"clamav"}`)); err == nil {
		t.Fatal("ClamAV on 512 MB must be refused")
	}
}

func TestInstallingADatabaseTunesItForThisServer(t *testing.T) {
	e, fs, r := tuneEnv("218000", "mariadb-server ii  1:11.8\n")
	if _, err := ComponentInstall.Run(context.Background(), e, json.RawMessage(`{"id":"mariadb","force":true}`)); err != nil {
		t.Fatal(err)
	}
	got, err := fs.ReadFile("/etc/mysql/mariadb.conf.d/99-josjis.cnf")
	if err != nil || !strings.Contains(string(got), "innodb_buffer_pool_size = 32M") {
		t.Fatalf("no tuning written: %q %v", got, err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "restart -- mariadb") {
		t.Fatalf("not restarted: %v", r.calls)
	}
}
