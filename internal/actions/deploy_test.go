package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

type argvRunner struct {
	calls  []string
	failOn string
}

func (a *argvRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte("git ii  1:2.47.3-0\npython3 ii  3.13\ngunicorn ii  23\nnodejs ii  20\n"), nil
	}
	c := bin + " " + strings.Join(args, " ")
	a.calls = append(a.calls, c)
	if a.failOn != "" && strings.Contains(c, a.failOn) {
		return nil, fmt.Errorf("boom")
	}
	return nil, nil
}

func deployEnv(t *testing.T) (*Env, *memFS, *argvRunner) {
	t.Helper()
	fs, r := newMemFS(), &argvRunner{}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 30, 2, 0, time.UTC) }
	fs.files[sitesPath] = []byte(`[{"domain":"example.com","kind":"static"},{"domain":"api.example.com","kind":"proxy","port":3000}]`)
	fs.dirs["/var/www/example.com/releases/initial"] = true
	fs.links["/var/www/example.com/current"] = "releases/initial"
	return e, fs, r
}

func run(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestDeployDownloadsInASandboxAsAnUnprivilegedUser(t *testing.T) {
	e, fs, r := deployEnv(t)
	res, err := run(DeployRun, e, `{"domain":"example.com","repo":"https://github.com/acme/site.git","ref":"main"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["release"] != "20261201-103002" {
		t.Fatalf("%v", res)
	}
	if len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], "/usr/bin/systemd-run ") {
		t.Fatalf("calls: %v", r.calls)
	}
	c := r.calls[0]
	for _, want := range []string{
		"--property=User=65534", "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ReadWritePaths=/var/www/example.com/releases/20261201-103002",
		"--property=MemoryMax=256M", "--property=RuntimeMaxSec=240",
		"/usr/bin/git -c core.hooksPath=/dev/null", "protocol.allow=never", "transfer.fsckObjects=true",
		"clone --depth 1 --no-tags --single-branch --no-recurse-submodules --branch main -- https://github.com/acme/site.git /var/www/example.com/releases/20261201-103002",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("argv lacks %q\n%s", want, c)
		}
	}
	if strings.Contains(c, "LoadCredential") {
		t.Error("an https repository must not get the deploy key")
	}
	if fs.links["/var/www/example.com/current"] != "releases/20261201-103002" {
		t.Fatalf("current: %q", fs.links["/var/www/example.com/current"])
	}
	if fs.owner["/var/www/example.com/releases/20261201-103002"] != [2]int{65534, 65534} {
		t.Fatal("the release folder was not handed to the unprivileged user")
	}
}

func TestSSHRepositoriesUseTheDeployKeyThroughACredential(t *testing.T) {
	e, fs, r := deployEnv(t)
	if _, err := run(DeployRun, e, `{"domain":"example.com","repo":"git@github.com:acme/site.git","ref":"main"}`); err == nil {
		t.Fatal("deployed over ssh without a key")
	}
	if _, err := run(DeployKey, e, `{"domain":"example.com"}`); err != nil {
		t.Fatal(err)
	}
	if fs.files[keysDir+"/example.com"] == nil || !strings.Contains(string(fs.files[keysDir+"/example.com"]), "PRIVATE KEY") {
		t.Fatal("private key not stored")
	}
	if _, err := run(DeployRun, e, `{"domain":"example.com","repo":"git@github.com:acme/site.git","ref":"main"}`); err != nil {
		t.Fatal(err)
	}
	c := r.calls[len(r.calls)-1]
	if !strings.Contains(c, "--property=LoadCredential=key:/var/lib/josjis-agent/keys/example.com") || !strings.Contains(c, `$CREDENTIALS_DIRECTORY/key`) {
		t.Fatalf("argv: %s", c)
	}
}

func TestDeployKeyIsStableAndPublicOnly(t *testing.T) {
	e, _, _ := deployEnv(t)
	a, err := run(DeployKey, e, `{"domain":"example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := run(DeployKey, e, `{"domain":"example.com"}`)
	pub := a.(map[string]string)["public_key"]
	if pub != b.(map[string]string)["public_key"] || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Fatalf("key %q", pub)
	}
	if strings.Contains(pub, "PRIVATE") {
		t.Fatal("private key returned")
	}
	if _, err := run(DeployKey, e, `{"domain":"api.example.com"}`); err == nil {
		t.Fatal("a key for a proxy site")
	}
	if _, err := run(DeployKey, e, `{"domain":"unknown.example.com"}`); err == nil {
		t.Fatal("a key for an unknown site")
	}
}

func TestHostileDeployParamsNeverRunAnything(t *testing.T) {
	bad := []string{
		`{"domain":"example.com","repo":"file:///etc","ref":"main"}`,
		`{"domain":"example.com","repo":"ext::sh -c id","ref":"main"}`,
		`{"domain":"example.com","repo":"/srv/repo","ref":"main"}`,
		`{"domain":"example.com","repo":"http://github.com/a/b","ref":"main"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"--upload-pack=id"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"-x"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"a..b"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"main;id"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","dir":"../etc"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","dir":"/etc"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","dir":"a/../b"}`,
		`{"domain":"../etc","repo":"https://github.com/a/b","ref":"main"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","release":"x"}`,
		`{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","extra":1}`,
		`{"domain":"api.example.com","repo":"https://github.com/a/b","ref":"main"}`,
	}
	for _, b := range bad {
		e, fs, r := deployEnv(t)
		before := len(fs.dirs)
		if _, err := run(DeployRun, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 || len(fs.dirs) != before {
			t.Errorf("%s had side effects: %v", b, r.calls)
		}
	}
}

func TestFailedDownloadLeavesTheLiveSiteAlone(t *testing.T) {
	e, fs, r := deployEnv(t)
	r.failOn = "clone"
	if _, err := run(DeployRun, e, `{"domain":"example.com","repo":"https://github.com/a/b","ref":"main"}`); err == nil {
		t.Fatal("expected failure")
	}
	if fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("the live site changed after a failed deploy")
	}
	if fs.dirs["/var/www/example.com/releases/20261201-103002"] {
		t.Fatal("the half downloaded release was left behind")
	}
}

func TestFolderOptionPointsCurrentAtTheSubfolder(t *testing.T) {
	e, fs, _ := deployEnv(t)
	fs.dirs["/var/www/example.com/releases/20261201-103002/dist"] = true
	if _, err := run(DeployRun, e, `{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","dir":"dist"}`); err != nil {
		t.Fatal(err)
	}
	if fs.links["/var/www/example.com/current"] != "releases/20261201-103002/dist" {
		t.Fatalf("current: %q", fs.links["/var/www/example.com/current"])
	}
	// A folder that is not in the repository is refused and nothing switches.
	e2, fs2, _ := deployEnv(t)
	if _, err := run(DeployRun, e2, `{"domain":"example.com","repo":"https://github.com/a/b","ref":"main","dir":"missing"}`); err == nil {
		t.Fatal("accepted a missing folder")
	}
	if fs2.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("switched to a missing folder")
	}
}

func TestRollbackSwitchesToAnExistingReleaseOnly(t *testing.T) {
	e, fs, _ := deployEnv(t)
	fs.dirs["/var/www/example.com/releases/20261130-220400"] = true
	if _, err := run(DeployRollback, e, `{"domain":"example.com","release":"20261130-220400"}`); err != nil {
		t.Fatal(err)
	}
	if fs.links["/var/www/example.com/current"] != "releases/20261130-220400" {
		t.Fatalf("%q", fs.links["/var/www/example.com/current"])
	}
	for _, rel := range []string{"", "../x", "20261130-220400/../..", "nosuch", "20250101-000000", "initial; id", "/etc"} {
		b, _ := json.Marshal(map[string]string{"domain": "example.com", "release": rel})
		if _, err := run(DeployRollback, e, string(b)); err == nil {
			t.Errorf("rolled back to %q", rel)
		}
	}
	if _, err := run(DeployRollback, e, `{"domain":"example.com","release":"initial","repo":"https://github.com/a/b"}`); err == nil {
		t.Error("extra fields accepted")
	}
}

func TestOldReleasesArePrunedButTheLiveOneStays(t *testing.T) {
	e, fs, _ := deployEnv(t)
	for i := 1; i <= 8; i++ {
		fs.dirs[fmt.Sprintf("/var/www/example.com/releases/202611%02d-120000", i)] = true
	}
	if _, err := run(DeployRun, e, `{"domain":"example.com","repo":"https://github.com/a/b","ref":"main"}`); err != nil {
		t.Fatal(err)
	}
	names, _ := fs.ReadDir("/var/www/example.com/releases")
	kept := 0
	for _, n := range names {
		if releaseIDRe.MatchString(n) && n != "initial" {
			kept++
		}
	}
	if kept != keepReleases {
		t.Fatalf("%d releases kept: %v", kept, names)
	}
	if !fs.dirs["/var/www/example.com/releases/20261201-103002"] {
		t.Fatal("the new release was pruned")
	}
}

func TestDeploymentsAreAdminOnlyAndSensitive(t *testing.T) {
	for _, d := range []*Def{DeployKey, DeployRun, DeployRollback} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s", d.Name)
		}
	}
	if DeployList.MinRole != RoleOperator {
		t.Error("list role")
	}
}

func TestListShowsTheLiveRelease(t *testing.T) {
	e, fs, _ := deployEnv(t)
	fs.dirs["/var/www/example.com/releases/20261130-220400"] = true
	fs.files["/var/www/example.com/releases/20261130-220400.json"] = []byte(`{"repo":"https://github.com/a/b","ref":"main","created":1}`)
	res, err := run(DeployList, e, `{"domain":"example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	s := string(b)
	if !strings.Contains(s, `"id":"20261130-220400"`) || !strings.Contains(s, `"repo":"https://github.com/a/b"`) || !strings.Contains(s, `"id":"initial","created":0,"live":true`) {
		t.Fatalf("%s", s)
	}
}

func TestDeployNeedsGitInstalled(t *testing.T) {
	e, fs, _ := deployEnv(t)
	e.Run = &fakeRunner{} // dpkg-query reports nothing installed
	if _, err := run(DeployRun, e, `{"domain":"example.com","repo":"https://github.com/a/b","ref":"main"}`); err == nil || !strings.Contains(err.Error(), "Git") {
		t.Fatalf("err %v", err)
	}
	if fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("the site changed")
	}
}
