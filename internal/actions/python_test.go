package actions

import (
	"strings"
	"testing"
	"time"
)

func TestPythonAppsRunGunicornOnLoopbackInTheAppSandbox(t *testing.T) {
	e, fs, _ := appEnv(t)
	if err := addApp(e, `{"domain":"py.example.com","kind":"app","port":3005,"runtime":"python","entry":"app.wsgi:application"}`); err != nil {
		t.Fatal(err)
	}
	u := siteUser("py.example.com")
	unit := string(fs.files["/etc/systemd/system/josjis-app-"+u+".service"])
	for _, want := range []string{
		"ExecStart=/usr/bin/python3 -m gunicorn --bind 127.0.0.1:3005 --workers 2 --timeout 60 app.wsgi:application",
		"User=" + u, "WorkingDirectory=/var/www/py.example.com/current", "EnvironmentFile=-/var/www/py.example.com/shared/.env",
		"MemoryDenyWriteExecute=yes", "NoNewPrivileges=yes", "CapabilityBoundingSet=", "ProtectSystem=strict", "PrivateTmp=yes",
		"ReadWritePaths=/var/www/py.example.com/data", "SystemCallFilter=~@privileged @resources", "Restart=on-failure",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "0.0.0.0") {
		t.Error("gunicorn must listen on loopback only")
	}
}

func TestPythonEntryIsModuleColonCallableOnly(t *testing.T) {
	good := []string{"app:app", "app.wsgi:application", "_x.y_z:make_app", "Project.Web:App1"}
	for _, g := range good {
		if err := (Site{Domain: "a.example.com", Kind: "app", Port: 3000, Runtime: "python", Entry: g}).validateApp(); err != nil {
			t.Errorf("%s refused: %v", g, err)
		}
	}
	bad := []string{
		"", "app", "app:", ":app", "app:app:app", "1app:app", "app:1app", "app.wsgi:app()", "app:app --bind 0.0.0.0:80",
		"app:app;rm", "app:app\nExecStartPre=/bin/sh", "app:%n", "$HOME:app", "app/wsgi:app", "../x:app", "app-x:app",
		"app.wsgi:app.x", "a b:app", "app:+x", "-c:app", "--bind=0.0.0.0:80:app", "app..x:app", "app.:app", ".app:app",
		"app\x00:app", "app:app\x00", "'app':app", `"app":app`, "app:app'", strings.Repeat("a", 62) + ":app", "app:" + strings.Repeat("a", 62),
		"ä:app",
	}
	for _, b := range bad {
		if err := (Site{Domain: "a.example.com", Kind: "app", Port: 3000, Runtime: "python", Entry: b}).validateApp(); err == nil {
			t.Errorf("accepted %q", b)
		}
	}
}

func TestPythonReleaseNeedsItsEntryModule(t *testing.T) {
	if got := pythonModuleFiles("app.wsgi:application"); got[0] != "app/wsgi.py" || got[1] != "app/wsgi/__init__.py" {
		t.Fatalf("%v", got)
	}
}

func TestAPythonReleaseWithoutItsEntryModuleIsRefused(t *testing.T) {
	e, fs, r := deployEnv(t)
	fs.files[sitesPath] = []byte(`[{"domain":"py.example.com","kind":"app","port":3005,"runtime":"python","entry":"app.wsgi:application"}]`)
	fs.links["/var/www/py.example.com/current"] = "releases/initial"
	rel := "/var/www/py.example.com/releases/20261201-103002"
	if _, err := run(DeployRun, e, `{"domain":"py.example.com","repo":"https://github.com/acme/py.git","ref":"main"}`); err == nil || !strings.Contains(err.Error(), "app/wsgi.py") {
		t.Fatalf("a release without the module: %v", err)
	}
	if fs.links["/var/www/py.example.com/current"] != "releases/initial" {
		t.Fatal("the live release changed")
	}
	// The package form app/wsgi/__init__.py is enough.
	r.calls = nil
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 31, 0, 0, time.UTC) }
	rel = "/var/www/py.example.com/releases/20261201-103100"
	fs.files[rel+"/app/wsgi/__init__.py"] = []byte("application = None\n")
	if _, err := run(DeployRun, e, `{"domain":"py.example.com","repo":"https://github.com/acme/py.git","ref":"main"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "restart -- josjis-app-") {
		t.Error("the app was not restarted on the new release")
	}
}

func TestPythonIsAComponentFromTheDistribution(t *testing.T) {
	c, ok := FindComponent("python")
	if !ok || strings.Join(c.Packages, " ") != "python3 gunicorn" || c.Repo != "" {
		t.Fatalf("%+v", c)
	}
}
