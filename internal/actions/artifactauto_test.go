package actions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// putRecord writes the record the panel keeps next to a waiting build.
func (g *artifactRig) putRecord(t *testing.T, domain, sha, branch string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"sha256": sha, "branch": branch})
	if err := os.WriteFile(filepath.Join(g.stage, domain, sha+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *artifactRig) setSites(t *testing.T, kind, auto string) {
	t.Helper()
	site := `{"domain":"example.com","kind":"` + kind + `"` + auto + `}`
	if kind == "app" {
		site = `{"domain":"example.com","kind":"app","runtime":"go","port":3000` + auto + `}`
	}
	g.fs.files[sitesPath] = []byte(`[` + site + `,{"domain":"shop.example.com","kind":"php"}]`)
}

func (g *artifactRig) auto(t *testing.T) AutoActivate {
	t.Helper()
	list, err := loadSites(g.e)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Domain == "example.com" && s.AutoActivate != nil {
			return *s.AutoActivate
		}
	}
	return AutoActivate{}
}

const autoOn = `,"auto_activate":{"enabled":true,"branch":"main"}`

func autoBody(sha, branch string) string {
	return `{"domain":"example.com","sha256":"` + sha + `","branch":"` + branch + `"}`
}

func (g *artifactRig) stayed(t *testing.T) {
	t.Helper()
	if g.fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatalf("the site was switched: %v", g.fs.links)
	}
}

func isForbidden(err error) bool {
	var ae *Error
	return errors.As(err, &ae) && ae.Code == CodeForbidden
}

func TestAutoActivationNeverRunsOnASiteThatDidNotOptIn(t *testing.T) {
	g := newArtifactRig(t, "static")
	sha := g.put(t, "example.com", good(t))
	g.putRecord(t, "example.com", sha, "main")
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main")); !isForbidden(err) {
		t.Fatalf("a site without the setting: %v", err)
	}
	g.stayed(t)
	// Switched off, with a branch left over: still no.
	g.setSites(t, "static", `,"auto_activate":{"enabled":false,"branch":"main"}`)
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main")); !isForbidden(err) {
		t.Fatalf("a site that is switched off: %v", err)
	}
	g.stayed(t)
	// Enabled with no branch is not a valid setting either.
	g.setSites(t, "static", `,"auto_activate":{"enabled":true}`)
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main")); !isForbidden(err) {
		t.Fatalf("no branch: %v", err)
	}
	g.stayed(t)
}

func TestAutoActivationNeedsTheConfiguredBranchOnTheCallAndOnTheRecord(t *testing.T) {
	g := newArtifactRig(t, "static")
	g.setSites(t, "static", autoOn)
	sha := g.put(t, "example.com", good(t))
	// No record next to the archive.
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main")); !isForbidden(err) {
		t.Fatalf("no record: %v", err)
	}
	// A record with another branch, or none, even when the caller says "main".
	for _, rec := range []string{"dev", ""} {
		g.putRecord(t, "example.com", sha, rec)
		if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main")); !isForbidden(err) {
			t.Fatalf("record branch %q: %v", rec, err)
		}
	}
	// The caller names another branch than the setting, whatever the record says.
	g.putRecord(t, "example.com", sha, "main")
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "dev")); !isForbidden(err) {
		t.Fatalf("caller branch: %v", err)
	}
	// No branch at all is a bad request, not a refusal to second-guess.
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "")); err == nil {
		t.Fatal("a call without a branch was accepted")
	}
	// A hash that is no waiting build.
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(strings.Repeat("a", 64), "main")); !isForbidden(err) {
		t.Fatalf("unknown build: %v", err)
	}
	g.stayed(t)
	if g.auto(t).Failures != 0 {
		t.Fatal("a refusal counted as a failed activation")
	}
}

func TestAutoActivationSwitchesLikeAnAdministratorsActivation(t *testing.T) {
	g := newArtifactRig(t, "static")
	g.setSites(t, "static", `,"auto_activate":{"enabled":true,"branch":"main","failures":2}`)
	sha := g.put(t, "example.com", good(t))
	g.putRecord(t, "example.com", sha, "main")
	res, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main"))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["result"] != "live" || m["previous"] != "initial" || m["sha256"] != sha {
		t.Fatalf("%v", m)
	}
	if g.fs.links["/var/www/example.com/current"] != "releases/20261201-103002" {
		t.Fatalf("current: %v", g.fs.links)
	}
	var meta ReleaseMeta
	if err := json.Unmarshal(g.fs.files["/var/www/example.com/releases/20261201-103002.json"], &meta); err != nil || meta.Artifact != sha || meta.Branch != "main" {
		t.Fatalf("meta: %v %+v", err, meta)
	}
	if a := g.auto(t); !a.Enabled || a.Failures != 0 {
		t.Fatalf("a success must clear the failures: %+v", a)
	}
	// The old release is kept, so the usual rollback works.
	if _, err := run(DeployRollback, g.e, `{"domain":"example.com","release":"initial"}`); err != nil {
		t.Fatal(err)
	}
}

func TestAutoActivationOfAPHPReleaseOnlySwitches(t *testing.T) {
	g := newArtifactRig(t, "static")
	g.fs.files[sitesPath] = []byte(`[{"domain":"example.com","kind":"php","releases":true` + autoOn + `}]`)
	// Only the setter's note and the shared gate matter here: a PHP site in
	// release mode is accepted as a target, a PHP site in the old layout is not.
	if _, err := run(ArtifactAutoSet, g.e, `{"domain":"example.com","enabled":true,"branch":"main","confirm":"example.com"}`); err != nil {
		t.Fatal(err)
	}
	g.fs.files[sitesPath] = []byte(`[{"domain":"example.com","kind":"php"}]`)
	if _, err := run(ArtifactAutoSet, g.e, `{"domain":"example.com","enabled":true,"branch":"main","confirm":"example.com"}`); err == nil {
		t.Fatal("a PHP site in the old layout takes auto-activation")
	}
}

func TestAutoActivationFailurePutsTheOldReleaseBackAndThreeInARowSwitchItOff(t *testing.T) {
	g := newArtifactRig(t, "app")
	g.setSites(t, "app", autoOn)
	g.fs.files["/var/www/example.com/releases/initial/app"] = []byte("old")
	sha := g.put(t, "example.com", good(t))
	g.putRecord(t, "example.com", sha, "main")
	g.r.failOn = "restart"
	for i := 1; i <= 3; i++ {
		g.e.Now = func() time.Time { return time.Date(2026, 12, 1, 10+i, 0, 0, 0, time.UTC) }
		_, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main"))
		if err == nil {
			t.Fatalf("attempt %d: a release that does not start was kept", i)
		}
		g.stayed(t)
		a := g.auto(t)
		if i < 3 && (!a.Enabled || a.Failures != i) {
			t.Fatalf("after %d failures: %+v", i, a)
		}
		if i == 3 {
			if a.Enabled || a.Failures != 3 || !strings.Contains(a.Reason, "3 failed") || a.Branch != "main" {
				t.Fatalf("the brake did not come on: %+v", a)
			}
			if !strings.Contains(err.Error(), "switched off") {
				t.Fatalf("the caller is not told: %v", err)
			}
		}
	}
	// With the brake on, the next build is refused outright, and nothing runs.
	g.r.calls = nil
	if _, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main")); !isForbidden(err) {
		t.Fatalf("after the brake: %v", err)
	}
	if len(g.r.calls) != 0 {
		t.Fatalf("commands ran after the brake: %v", g.r.calls)
	}
}

func TestASuccessBetweenFailuresStartsTheCountAgain(t *testing.T) {
	g := newArtifactRig(t, "app")
	g.setSites(t, "app", autoOn)
	g.fs.files["/var/www/example.com/releases/initial/app"] = []byte("old")
	sha := g.put(t, "example.com", good(t))
	g.putRecord(t, "example.com", sha, "main")
	step := 0
	attempt := func(fail bool) {
		step++
		g.e.Now = func() time.Time { return time.Date(2026, 12, 1, 10+step, 0, 0, 0, time.UTC) }
		g.r.failOn = ""
		if fail {
			g.r.failOn = "restart"
		}
		_, err := run(ArtifactActivateAuto, g.e, autoBody(sha, "main"))
		if (err != nil) != fail {
			t.Fatalf("step %d: %v", step, err)
		}
	}
	attempt(true)
	attempt(true)
	attempt(false)
	attempt(true)
	attempt(true)
	if a := g.auto(t); !a.Enabled || a.Failures != 2 {
		t.Fatalf("%+v", a)
	}
}

func TestOnlyAnAdministratorWithASecondFactorAndTheTypedDomainSetsAutoActivation(t *testing.T) {
	if !ArtifactAutoSet.Sensitive || ArtifactAutoSet.MinRole != RoleAdmin {
		t.Fatalf("the setter must be an administrator action with a fresh second factor: %+v", ArtifactAutoSet)
	}
	if ArtifactActivateAuto.Sensitive || ArtifactActivateAuto.MinRole != RoleOperator {
		t.Fatalf("the activation is for the panel's own upload path: %+v", ArtifactActivateAuto)
	}
	g := newArtifactRig(t, "static")
	for name, body := range map[string]string{
		"no confirmation":        `{"domain":"example.com","enabled":true,"branch":"main"}`,
		"wrong confirmation":     `{"domain":"example.com","enabled":true,"branch":"main","confirm":"other.com"}`,
		"no branch":              `{"domain":"example.com","enabled":true,"confirm":"example.com"}`,
		"bad branch":             `{"domain":"example.com","enabled":true,"branch":"a..b","confirm":"example.com"}`,
		"branch with space":      `{"domain":"example.com","enabled":true,"branch":"a b","confirm":"example.com"}`,
		"long branch":            `{"domain":"example.com","enabled":true,"branch":"` + strings.Repeat("a", 101) + `","confirm":"example.com"}`,
		"a PHP site, old layout": `{"domain":"shop.example.com","enabled":true,"branch":"main","confirm":"shop.example.com"}`,
		"unknown field":          `{"domain":"example.com","enabled":true,"branch":"main","confirm":"example.com","failures":0}`,
		"unknown site":           `{"domain":"nope.example.com","enabled":true,"branch":"main","confirm":"nope.example.com"}`,
	} {
		if _, err := run(ArtifactAutoSet, g.e, body); err == nil {
			t.Errorf("%s was accepted", name)
		}
		if g.auto(t).Enabled {
			t.Fatalf("%s switched it on", name)
		}
	}
	res, err := run(ArtifactAutoSet, g.e, `{"domain":"example.com","enabled":true,"branch":"main","confirm":"example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["enabled"] != true || g.auto(t) != (AutoActivate{Enabled: true, Branch: "main"}) {
		t.Fatalf("%v %+v", res, g.auto(t))
	}
	// Turning it off clears the setting, the failures and the reason; a wrong
	// typed domain is still refused, none is fine.
	if _, err := run(ArtifactAutoSet, g.e, `{"domain":"example.com","enabled":false,"confirm":"other.com"}`); err == nil {
		t.Fatal("a wrong confirmation switched it off")
	}
	if _, err := run(ArtifactAutoSet, g.e, `{"domain":"example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if g.auto(t).Enabled || g.auto(t).Branch != "" {
		t.Fatalf("%+v", g.auto(t))
	}
}

func TestNoOtherActionCanWriteTheSetting(t *testing.T) {
	g := newArtifactRig(t, "static")
	for _, c := range []struct {
		d    *Def
		body string
	}{
		{SiteAdd, `{"domain":"new.example.com","kind":"static","auto_activate":{"enabled":true,"branch":"main"}}`},
		{SiteOptions, `{"domain":"example.com","auto_activate":{"enabled":true,"branch":"main"}}`},
		{ArtifactActivate, `{"domain":"example.com","sha256":"` + strings.Repeat("a", 64) + `","auto_activate":true}`},
		{ArtifactActivateAuto, `{"domain":"example.com","sha256":"` + strings.Repeat("a", 64) + `","branch":"main","enabled":true}`},
		{ArtifactAutoStatus, `{"domain":"example.com","enabled":true}`},
	} {
		if _, err := run(c.d, g.e, c.body); err == nil {
			t.Errorf("%s accepted a field that writes the setting", c.d.Name)
		}
	}
	if g.auto(t).Enabled {
		t.Fatal("the setting was written")
	}
}

func TestAutoStatusShowsTheSetting(t *testing.T) {
	g := newArtifactRig(t, "static")
	g.setSites(t, "static", `,"auto_activate":{"enabled":false,"branch":"main","failures":3,"reason":"switched off after 3 failed activations in a row"}`)
	res, err := run(ArtifactAutoStatus, g.e, `{"domain":"example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	a := res.(AutoActivate)
	if a.Enabled || a.Branch != "main" || a.Failures != 3 || a.Reason == "" {
		t.Fatalf("%+v", a)
	}
	if res, _ := run(ArtifactAutoStatus, g.e, `{"domain":"shop.example.com"}`); res.(AutoActivate) != (AutoActivate{}) {
		t.Fatalf("%+v", res)
	}
}
