package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func appEnv(t *testing.T) (*Env, *memFS, *phpRunner) {
	t.Helper()
	e, fs, r := phpEnv(true)
	r.dpkg = "php-fpm ii  2\ngit ii  1:2.47\n"
	return e, fs, r
}

func addApp(e *Env, body string) error {
	_, err := SiteAdd.Run(context.Background(), e, json.RawMessage(body))
	return err
}

func TestAppSiteGetsASandboxedUnitAndAProxy(t *testing.T) {
	e, fs, r := appEnv(t)
	if err := addApp(e, `{"domain":"api.example.com","kind":"app","port":3000,"runtime":"go"}`); err != nil {
		t.Fatal(err)
	}
	u := siteUser("api.example.com")
	unit := string(fs.files["/etc/systemd/system/josjis-app-"+u+".service"])
	for _, want := range []string{
		"User=" + u, "WorkingDirectory=/var/www/api.example.com/current", "Environment=PORT=3000 HOST=127.0.0.1",
		"EnvironmentFile=-/var/www/api.example.com/shared/.env", "ExecStart=/var/www/api.example.com/current/app",
		"NoNewPrivileges=yes", "CapabilityBoundingSet=", "ProtectSystem=strict", "PrivateTmp=yes", "MemoryDenyWriteExecute=yes",
		"ReadWritePaths=/var/www/api.example.com/data", "MemoryMax=128M", "SystemCallFilter=~@privileged @resources",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q\n%s", want, unit)
		}
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "systemctl daemon-reload") {
		t.Error("no daemon-reload")
	}
	if strings.Contains(strings.Join(r.calls, "\n"), "enable") {
		t.Error("the app must not be started before there is a release")
	}
	if !strings.Contains(string(fs.files[caddyfilePath]), "reverse_proxy 127.0.0.1:3000") {
		t.Errorf("Caddyfile: %s", fs.files[caddyfilePath])
	}
	if fs.owner["/var/www/api.example.com/data"] != [2]int{990, 989} {
		t.Error("data folder not given to the site user")
	}
}

func TestNodeAppsRunTheNamedEntryWithNode(t *testing.T) {
	e, fs, _ := appEnv(t)
	if err := addApp(e, `{"domain":"web.example.com","kind":"app","port":3001,"runtime":"node","entry":"dist/server.js"}`); err != nil {
		t.Fatal(err)
	}
	unit := string(fs.files["/etc/systemd/system/josjis-app-"+siteUser("web.example.com")+".service"])
	if !strings.Contains(unit, "ExecStart=/usr/bin/node /var/www/web.example.com/current/dist/server.js") || !strings.Contains(unit, "MemoryDenyWriteExecute=no") {
		t.Fatalf("unit:\n%s", unit)
	}
}

func TestHostileAppParamsAreRefused(t *testing.T) {
	bad := []string{
		`{"domain":"a.example.com","kind":"app","port":3000}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"python"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"go","entry":"x.js"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"node"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"node","entry":"../../bin/sh"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"node","entry":"/bin/sh"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"node","entry":"server.sh"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"node","entry":"a.js; rm -rf /"}`,
		`{"domain":"a.example.com","kind":"app","port":3000,"runtime":"node","entry":"a b.js"}`,
		`{"domain":"a.example.com","kind":"app","port":80,"runtime":"go"}`,
		`{"domain":"a.example.com","kind":"app","port":0,"runtime":"go"}`,
		`{"domain":"a.example.com","kind":"static","runtime":"go"}`,
		`{"domain":"a.example.com","kind":"proxy","port":3000,"runtime":"go"}`,
	}
	for _, b := range bad {
		e, fs, r := appEnv(t)
		before := len(fs.files)
		if err := addApp(e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 || len(fs.files) != before {
			t.Errorf("%s had side effects: %v", b, r.calls)
		}
	}
}

func TestTwoSitesCannotShareAPort(t *testing.T) {
	e, _, _ := appEnv(t)
	if err := addApp(e, `{"domain":"a.example.com","kind":"app","port":3000,"runtime":"go"}`); err != nil {
		t.Fatal(err)
	}
	if err := addApp(e, `{"domain":"b.example.com","kind":"app","port":3000,"runtime":"go"}`); err == nil {
		t.Fatal("two apps on one port")
	}
}

func TestDeployingAnAppChecksTheFilesThenStartsIt(t *testing.T) {
	e, fs, r := appEnv(t)
	_ = addApp(e, `{"domain":"api.example.com","kind":"app","port":3000,"runtime":"go"}`)
	r.calls = nil
	// A release without the binary is refused and nothing switches.
	if _, err := DeployRun.Run(context.Background(), e, json.RawMessage(`{"domain":"api.example.com","repo":"https://github.com/a/b","ref":"main"}`)); err == nil || !strings.Contains(err.Error(), "no app") {
		t.Fatalf("err %v", err)
	}
	if fs.links["/var/www/api.example.com/current"] != "releases/initial" {
		t.Fatal("switched to a release without the binary")
	}
	// With the binary present it switches and starts the service.
	e.Now = nil
	r.calls = nil
	e2, fs2, r2 := appEnv(t)
	_ = addApp(e2, `{"domain":"api.example.com","kind":"app","port":3000,"runtime":"go"}`)
	e2.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == dpkgQuery {
			return []byte("git ii  1:2.47\n"), nil
		}
		r2.calls = append(r2.calls, bin+" "+strings.Join(args, " "))
		if bin == systemdRun && strings.Contains(strings.Join(args, " "), " clone ") {
			fs2.files[args[len(args)-1]+"/app"] = []byte("binary") // the downloaded release
		}
		return nil, nil
	})
	_ = fs2
	e2.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 30, 2, 0, time.UTC) }
	if _, err := DeployRun.Run(context.Background(), e2, json.RawMessage(`{"domain":"api.example.com","repo":"https://github.com/a/b","ref":"main"}`)); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r2.calls, "\n")
	unit := appUnit("api.example.com")
	if !strings.Contains(joined, "systemctl enable -- "+unit) || !strings.Contains(joined, "systemctl restart -- "+unit) {
		t.Fatalf("service not started:\n%s", joined)
	}
}

func TestAppControlActions(t *testing.T) {
	e, _, r := appEnv(t)
	_ = addApp(e, `{"domain":"api.example.com","kind":"app","port":3000,"runtime":"go"}`)
	r.calls = nil
	if _, err := AppRestart.Run(context.Background(), e, json.RawMessage(`{"domain":"api.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "systemctl restart -- "+appUnit("api.example.com")) {
		t.Fatalf("calls %v", r.calls)
	}
	if _, err := AppLogs.Run(context.Background(), e, json.RawMessage(`{"domain":"api.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	last := r.calls[len(r.calls)-1]
	if !strings.HasPrefix(last, "/usr/bin/journalctl --no-pager --quiet -n 100 -o short-iso -u josjis-app-") {
		t.Fatalf("journal call %s", last)
	}
	for _, d := range []*Def{AppRestart, AppStatus, AppLogs} {
		for _, bad := range []string{`{"domain":"nosuch.example.com"}`, `{"domain":"../x"}`, `{"domain":"api.example.com","unit":"sshd.service"}`} {
			if _, err := d.Run(context.Background(), e, json.RawMessage(bad)); err == nil {
				t.Errorf("%s accepted %s", d.Name, bad)
			}
		}
	}
	if AppLogs.MinRole != RoleAdmin || AppRestart.MinRole != RoleOperator || AppStatus.MinRole != RoleOperator {
		t.Error("roles")
	}
}

func TestRemovingAnAppDeletesItsUnitButKeepsFiles(t *testing.T) {
	e, fs, r := appEnv(t)
	_ = addApp(e, `{"domain":"api.example.com","kind":"app","port":3000,"runtime":"go"}`)
	fs.files["/var/www/api.example.com/data/db.sqlite"] = []byte("precious")
	r.calls = nil
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"api.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/systemd/system/"+appUnit("api.example.com")]; ok {
		t.Fatal("unit left behind")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "disable --now -- "+appUnit("api.example.com")) {
		t.Fatalf("calls %v", r.calls)
	}
	if string(fs.files["/var/www/api.example.com/data/db.sqlite"]) != "precious" {
		t.Fatal("the app's data was deleted")
	}
}
