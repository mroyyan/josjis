package actions

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Found on a real Debian 13 server (2026-12-03): a Git deploy of an app that
// crashed at start, of a Node.js app without Node.js installed, and of any
// Node.js or Python app at all (killed by the system call filter) reported
// "live" while the site answered 502.

type healthRunner struct {
	calls  []string
	dpkg   string
	active string // what systemctl is-active answers
	code   string // what curl answers
}

func (h *healthRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(h.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	h.calls = append(h.calls, c)
	switch {
	case bin == systemctl && len(args) > 0 && args[0] == "is-active":
		return []byte(h.active + "\n"), nil
	case bin == systemdRun && strings.Contains(c, curlBin):
		return []byte(h.code), nil
	}
	return nil, nil
}

func healthEnv(t *testing.T, runtime, entry string) (*Env, *memFS, *healthRunner) {
	t.Helper()
	oldH, oldS := deployAppHealthy, stageSleep
	deployAppHealthy, stageSleep = appHealthy, func(time.Duration) {}
	t.Cleanup(func() { deployAppHealthy, stageSleep = oldH, oldS })
	e, fs, _ := deployEnv(t)
	r := &healthRunner{dpkg: "git ii  1:2.47\ncurl ii  8.14\nnodejs ii  20\npython3 ii  3.13\ngunicorn ii  23\n", active: "active", code: "200"}
	e.Run = r
	fs.files[sitesPath] = []byte(`[{"domain":"app.example.com","kind":"app","port":3000,"runtime":"` + runtime + `","entry":"` + entry + `"}]`)
	fs.dirs["/var/www/app.example.com/releases/20261130-090000"] = true
	fs.files["/var/www/app.example.com/releases/20261130-090000/app"] = []byte("old")
	fs.links["/var/www/app.example.com/current"] = "releases/20261130-090000"
	// The download puts the app into the new release.
	fs.files["/var/www/app.example.com/releases/20261201-103002/app"] = []byte("new")
	fs.files["/var/www/app.example.com/releases/20261201-103002/server.js"] = []byte("new")
	fs.files["/var/www/app.example.com/releases/20261201-103002/app/wsgi.py"] = []byte("new")
	return e, fs, r
}

const healthDeploy = `{"domain":"app.example.com","repo":"https://github.com/a/b","ref":"main"}`

func TestAGitDeployOfAnAppThatDoesNotAnswerPutsThePreviousReleaseBack(t *testing.T) {
	for _, tc := range []struct{ name, active, code string }{
		{"crashes at start", "activating", ""},
		{"runs but does not answer (Gunicorn's workers die, its master stays)", "active", "000"},
		{"answers with a server error", "active", "502"},
	} {
		e, fs, r := healthEnv(t, "go", "")
		r.active, r.code = tc.active, tc.code
		_, err := run(DeployRun, e, healthDeploy)
		if err == nil || !strings.Contains(err.Error(), "previous release was put back") {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := fs.links["/var/www/app.example.com/current"]; got != "releases/20261130-090000" {
			t.Fatalf("%s: current is %q", tc.name, got)
		}
		if fs.dirs["/var/www/app.example.com/releases/20261201-103002"] || fs.files["/var/www/app.example.com/releases/20261201-103002.json"] != nil {
			t.Fatalf("%s: the failed release was kept", tc.name)
		}
		restarts := strings.Count(strings.Join(r.calls, "\n"), "systemctl restart -- "+appUnit("app.example.com"))
		if restarts != 2 {
			t.Fatalf("%s: %d restarts, want the new release and then the old one", tc.name, restarts)
		}
	}
}

func TestAGitDeployOfAHealthyAppGoesLive(t *testing.T) {
	e, fs, r := healthEnv(t, "go", "")
	if _, err := run(DeployRun, e, healthDeploy); err != nil {
		t.Fatal(err)
	}
	if got := fs.links["/var/www/app.example.com/current"]; got != "releases/20261201-103002" {
		t.Fatalf("current is %q", got)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "http://127.0.0.1:3000/") {
		t.Fatal("the app's port was not checked")
	}
}

func TestADeployNeedsTheAppsRuntimeInstalled(t *testing.T) {
	for _, tc := range []struct{ runtime, entry, dpkg, want string }{
		{"node", "server.js", "git ii  1:2.47\ncurl ii  8\n", "Node.js"},
		{"python", "app.wsgi:application", "git ii  1:2.47\npython3 ii  3.13\n", "Python"},
	} {
		e, fs, r := healthEnv(t, tc.runtime, tc.entry)
		r.dpkg = tc.dpkg
		if _, err := run(DeployRun, e, healthDeploy); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", tc.runtime, err)
		}
		if len(r.calls) != 0 || fs.links["/var/www/app.example.com/current"] != "releases/20261130-090000" {
			t.Fatalf("%s: something ran or switched: %v", tc.runtime, r.calls)
		}
	}
}

func TestAppAndProcessUnitsFailDeniedSystemCallsWithEPERM(t *testing.T) {
	for _, rt := range []string{"go", "node", "python"} {
		s := Site{Domain: "app.example.com", Kind: "app", Port: 3000, Runtime: rt}
		if !strings.Contains(renderUnit(s, serverFacts(env(&fakeRunner{}))), "\nSystemCallErrorNumber=EPERM\n") {
			t.Errorf("%s app unit kills on a denied system call", rt)
		}
		u := procService(env(&fakeRunner{}), s, Proc{ID: "aaaa1111", Domain: s.Domain, Name: "w", Script: "w.js", Memory: 128})
		if !strings.Contains(u, "\nSystemCallErrorNumber=EPERM\n") {
			t.Errorf("%s process unit kills on a denied system call", rt)
		}
	}
}

func TestRestartAndRollbackRewriteAnOldUnit(t *testing.T) {
	e, fs, r := healthEnv(t, "node", "server.js")
	unit := unitsDir + "/" + appUnit("app.example.com")
	fs.files[unit] = []byte("# an older unit without SystemCallErrorNumber\n")
	if _, err := run(AppRestart, e, `{"domain":"app.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[unit]), "SystemCallErrorNumber=EPERM") || !strings.Contains(strings.Join(r.calls, "\n"), "systemctl daemon-reload") {
		t.Fatalf("the unit was not rewritten:\n%s", fs.files[unit])
	}
	// An unchanged unit is not written again.
	r.calls = nil
	fs.dirs["/var/www/app.example.com/releases/20261129-080000"] = true
	if _, err := run(DeployRollback, e, `{"domain":"app.example.com","release":"20261129-080000"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(r.calls, "\n"), "daemon-reload") {
		t.Fatalf("reloaded for an unchanged unit: %v", r.calls)
	}
}

func TestGitFailureKeepsGitsReasonOnly(t *testing.T) {
	out := []byte("Cloning into '/var/www/x/releases/1'...\nwarning: something\nfatal: Remote branch nosuch not found in upstream origin\n")
	if got := gitFailure(out); got != "Remote branch nosuch not found in upstream origin" {
		t.Fatalf("%q", got)
	}
	if got := gitFailure([]byte("fatal: \x1b[31mred\x07 " + strings.Repeat("a", 300))); strings.ContainsAny(got, "\x1b\x07") || len(got) > 163 {
		t.Fatalf("%q", got)
	}
	if gitFailure([]byte("no reason here")) != "" {
		t.Fatal("invented a reason")
	}
}
