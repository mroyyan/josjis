package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestInstallRunsAptWithFixedPackagesOnly(t *testing.T) {
	r := &fakeRunner{}
	if _, err := ComponentInstall.Run(context.Background(), env(r), json.RawMessage(`{"id":"nginx"}`)); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 2 {
		t.Fatalf("calls: %v", r.calls)
	}
	update, install := strings.Join(r.calls[0], " "), strings.Join(r.calls[1], " ")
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
