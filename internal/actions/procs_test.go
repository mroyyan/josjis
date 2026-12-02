package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func procEnv(t *testing.T) (*Env, *memFS, *phpRunner) {
	t.Helper()
	e, fs, r := cronJobEnv(t)
	r.dpkg += "nodejs ii  20\npython3 ii  3.13\ngunicorn ii  23\ngit ii  1:2.47\n"
	return e, fs, r
}

func procRun(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

const phpProc = `{"domain":"blog.example.com","name":"Queue worker","script":"artisan-queue.php","args":["--queue=default","--sleep=3"],"memory":256,"enabled":true}`

func calls(r *phpRunner) string { return strings.Join(r.calls, "\n") }

func TestAPHPProcessIsASandboxedServiceThatRestartsAndCannotListen(t *testing.T) {
	e, fs, r := procEnv(t)
	res, err := procRun(ProcSave, e, phpProc)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	if !jobIDRe.MatchString(id) {
		t.Fatalf("id %q", id)
	}
	unit := string(fs.files[unitsDir+"/josjis-proc-"+id+".service"])
	u := siteUser("blog.example.com")
	for _, want := range []string{
		"User=" + u, "Group=" + u, "Type=simple", "Restart=on-failure", "RestartSec=5s", "StartLimitBurst=10",
		"ExecStart=/usr/bin/php8.4 /var/www/blog.example.com/public/artisan-queue.php --queue=default --sleep=3",
		"WorkingDirectory=/var/www/blog.example.com/public", "MemoryMax=256M", "TasksMax=32", "SocketBindDeny=any",
		"TemporaryFileSystem=/var/www:ro", "BindPaths=/var/www/blog.example.com", "InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q\n%s", want, unit)
		}
	}
	// Every sandbox property of the site's scheduled tasks is there too.
	for _, line := range strings.Split(sandboxedSiteService("blog.example.com", "x", "/bin/true", 5), "\n") {
		k, _, _ := strings.Cut(line, "=")
		switch k {
		case "", "Description", "Type", "ExecStart", "TimeoutStartSec", "MemoryMax", "TasksMax", "Environment", "WorkingDirectory", "[Unit]", "[Service]":
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(unit, line+"\n") {
			t.Errorf("the process lacks the task sandbox line %q", line)
		}
	}
	if strings.Contains(unit, "User=root") || strings.Contains(unit, "TimeoutStartSec") {
		t.Errorf("unit:\n%s", unit)
	}
	c := calls(r)
	if !strings.Contains(c, "systemctl enable -- josjis-proc-"+id+".service") || !strings.Contains(c, "systemctl start -- josjis-proc-"+id+".service") {
		t.Errorf("not started:\n%s", c)
	}
	// A change keeps the id and restarts it; switching it off stops it.
	r.calls = nil
	upd := strings.Replace(phpProc, `"domain"`, `"id":"`+id+`","domain"`, 1)
	if _, err := procRun(ProcSave, e, upd); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(r), "systemctl restart -- josjis-proc-"+id+".service") {
		t.Errorf("not restarted:\n%s", calls(r))
	}
	off := strings.Replace(upd, `"enabled":true`, `"enabled":false`, 1)
	if _, err := procRun(ProcSave, e, off); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(r), "systemctl disable --now -- josjis-proc-"+id+".service") || len(loadProcs(e)) != 1 {
		t.Errorf("not stopped:\n%s", calls(r))
	}
	// Control, log and delete name the site too; another site's id is refused.
	for _, op := range []string{"start", "stop", "restart"} {
		if _, err := procRun(ProcControl, e, `{"id":"`+id+`","domain":"blog.example.com","op":"`+op+`"}`); err != nil {
			t.Errorf("%s: %v", op, err)
		}
		if !strings.Contains(calls(r), "systemctl "+op+" -- josjis-proc-"+id+".service") {
			t.Errorf("%s not run", op)
		}
	}
	for _, bad := range []string{
		`{"id":"` + id + `","domain":"blog.example.com","op":"kill"}`,
		`{"id":"` + id + `","domain":"blog.example.com","op":"start; rm -rf /"}`,
		`{"id":"` + id + `","domain":"other.example.com","op":"stop"}`,
		`{"id":"../../x","domain":"blog.example.com","op":"stop"}`,
		`{"id":"deadbeef","domain":"blog.example.com","op":"stop"}`,
	} {
		if _, err := procRun(ProcControl, e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := procRun(ProcLog, e, `{"id":"`+id+`","domain":"blog.example.com","lines":50}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(r), "journalctl --no-pager --quiet -n 50 -o short-iso -u josjis-proc-"+id+".service") {
		t.Errorf("log:\n%s", calls(r))
	}
	if _, err := procRun(ProcLog, e, `{"id":"`+id+`","domain":"blog.example.com","lines":100000}`); err == nil {
		t.Error("an unbounded log was accepted")
	}
	if _, err := procRun(ProcDelete, e, `{"id":"`+id+`","domain":"other.example.com"}`); err == nil {
		t.Error("deleted through another site")
	}
	if _, err := procRun(ProcDelete, e, `{"id":"`+id+`","domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[unitsDir+"/josjis-proc-"+id+".service"]; ok || len(loadProcs(e)) != 0 {
		t.Error("not removed")
	}
}

func TestProcessesRefuseHostileInput(t *testing.T) {
	e, fs, r := procEnv(t)
	ok := func(mut ...string) string {
		b := phpProc
		for i := 0; i+1 < len(mut); i += 2 {
			b = strings.Replace(b, mut[i], mut[i+1], 1)
		}
		return b
	}
	bad := []string{
		ok(`artisan-queue.php`, `../../etc/passwd.php`),
		ok(`artisan-queue.php`, `/etc/x.php`),
		ok(`artisan-queue.php`, `worker.sh`),
		ok(`artisan-queue.php`, `worker.py`),
		ok(`artisan-queue.php`, `wp-content/uploads/x.php`),
		ok(`artisan-queue.php`, `tmp/x.php`),
		ok(`artisan-queue.php`, `.hidden/x.php`),
		ok(`artisan-queue.php`, `a/../b.php`),
		ok(`artisan-queue.php`, "a b.php"),
		ok(`artisan-queue.php`, "a.php;+/bin/sh x.php"),
		ok(`artisan-queue.php`, "a.php ; +/bin/sh -c id x.php"),
		ok(`artisan-queue.php`, "a+b.php"),
		ok(`artisan-queue.php`, "a%nb.php"),
		ok(`artisan-queue.php`, "a$HOME.php"),
		ok(`artisan-queue.php`, `a\"b.php`),
		ok(`artisan-queue.php`, "a'b.php"),
		ok(`artisan-queue.php`, `a\nExecStartPre=/bin/sh.php`),
		ok(`artisan-queue.php`, `a\u0000b.php`),
		ok(`artisan-queue.php`, "a//b.php"),
		ok(`artisan-queue.php`, "ä.php"),
		ok(`artisan-queue.php`, strings.Repeat("a", 300)+".php"),
		ok(`artisan-queue.php`, ""),
		ok(`"--queue=default"`, `"-d auto_prepend_file=/etc/passwd"`),
		ok(`"--queue=default"`, `"$(id)"`),
		ok(`"--queue=default"`, `"%n"`),
		ok(`"--queue=default"`, `"a;b"`),
		ok(`"--queue=default"`, `"a b"`),
		ok(`"--queue=default"`, `"a\nExecStart=/bin/sh"`),
		ok(`"--queue=default"`, `"`+strings.Repeat("x", 101)+`"`),
		ok(`"args":["--queue=default","--sleep=3"]`, `"args":["1","2","3","4","5","6"]`),
		ok(`"Queue worker"`, `"a\nb"`),
		ok(`"Queue worker"`, `"a%nb"`),
		ok(`"Queue worker"`, `""`),
		ok(`"Queue worker"`, `"`+strings.Repeat("x", 41)+`"`),
		ok(`"memory":256`, `"memory":99999`),
		ok(`"memory":256`, `"memory":-1`),
		ok(`"memory":256`, `"memory":"256M"`),
		ok(`"blog.example.com"`, `"../../etc"`),
		ok(`"blog.example.com"`, `"other.example.com"`),
		ok(`"domain"`, `"id":"../x","domain"`),
		ok(`"domain"`, `"id":"deadbeef","domain"`),
		ok(`"domain"`, `"user":"root","domain"`),
		ok(`"domain"`, `"exec":"/bin/sh","domain"`),
	}
	for _, b := range bad {
		before := len(fs.files)
		r.calls = nil
		if _, err := procRun(ProcSave, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(fs.files) != before || strings.Contains(calls(r), "systemctl") {
			t.Errorf("a refused process touched the system: %s\n%s", b, calls(r))
		}
	}
	if len(loadProcs(e)) != 0 {
		t.Fatal("a hostile process was saved")
	}
}

func TestProcessLimitsAndRollback(t *testing.T) {
	e, fs, r := procEnv(t)
	for i := 0; i < maxProcsSite; i++ {
		if _, err := procRun(ProcSave, e, phpProc); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := procRun(ProcSave, e, phpProc); err == nil {
		t.Fatal("more than ten processes per site")
	}
	for _, p := range loadProcs(e) {
		_, _ = procRun(ProcDelete, e, `{"id":"`+p.ID+`","domain":"blog.example.com"}`)
	}
	// systemd refuses to start it: nothing stays behind.
	r.failOn = "systemctl start"
	if _, err := procRun(ProcSave, e, phpProc); err == nil {
		t.Fatal("a process that did not start was reported as saved")
	}
	if len(loadProcs(e)) != 0 {
		t.Error("the failed process was kept")
	}
	for p := range fs.files {
		if strings.Contains(p, "josjis-proc-") {
			t.Errorf("unit left behind: %s", p)
		}
	}
	// A change that fails keeps the old unit.
	r.failOn = ""
	res, err := procRun(ProcSave, e, phpProc)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	before := string(fs.files[unitsDir+"/josjis-proc-"+id+".service"])
	r.failOn = "systemctl restart"
	upd := strings.Replace(phpProc, `"domain"`, `"id":"`+id+`","domain"`, 1)
	upd = strings.Replace(upd, `"memory":256`, `"memory":512`, 1)
	if _, err := procRun(ProcSave, e, upd); err == nil {
		t.Fatal("a failed change was reported as saved")
	}
	if got := string(fs.files[unitsDir+"/josjis-proc-"+id+".service"]); got != before {
		t.Errorf("the old unit was not put back:\n%s", got)
	}
	if loadProcs(e)[0].Memory != 256 {
		t.Error("the failed change was saved")
	}
}

func TestProcessesFollowTheSite(t *testing.T) {
	e, fs, r := procEnv(t)
	res, err := procRun(ProcSave, e, phpProc)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	unit := unitsDir + "/josjis-proc-" + id + ".service"
	// Isolating the site stops its processes and keeps them switched off.
	r.calls = nil
	if _, err := SiteIsolate.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(r), "systemctl disable --now -- josjis-proc-"+id+".service") || loadProcs(e)[0].Enabled {
		t.Errorf("isolation left the process running:\n%s", calls(r))
	}
	if _, err := procRun(ProcControl, e, `{"id":"`+id+`","domain":"blog.example.com","op":"start"}`); err == nil {
		t.Error("a process of an isolated site was started")
	}
	if _, err := SiteUnisolate.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	// Removing the site removes them.
	if _, err := SiteRemove.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[unit]; ok || len(loadProcs(e)) != 0 {
		t.Error("the process outlived its site")
	}
}

func TestProcessesFollowThePHPVersion(t *testing.T) {
	e, fs, _ := procEnv(t)
	res, err := procRun(ProcSave, e, phpProc)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	s, _ := procSite(e, "blog.example.com")
	s.PHPVersion = "8.2"
	fs.dirs["/etc/php/8.2/fpm/pool.d"] = true
	refreshProcs(context.Background(), e, s)
	if unit := string(fs.files[unitsDir+"/josjis-proc-"+id+".service"]); !strings.Contains(unit, "ExecStart=/usr/bin/php8.2 ") {
		t.Errorf("unit:\n%s", unit)
	}
}

func TestAppProcessesUseTheAppRuntimeAndSandbox(t *testing.T) {
	e, fs, _ := procEnv(t)
	for _, c := range []struct{ site, body, exec, mdwe string }{
		{`{"domain":"node.example.com","kind":"app","port":3001,"runtime":"node","entry":"server.js"}`, `{"domain":"node.example.com","name":"jobs","script":"dist/worker.js","args":["--fast"],"memory":128,"enabled":true}`, "ExecStart=/usr/bin/node /var/www/node.example.com/current/dist/worker.js --fast", "MemoryDenyWriteExecute=no"},
		{`{"domain":"go.example.com","kind":"app","port":3002,"runtime":"go"}`, `{"domain":"go.example.com","name":"jobs","args":["worker"],"memory":128,"enabled":true}`, "ExecStart=/var/www/go.example.com/current/app worker", "MemoryDenyWriteExecute=yes"},
		{`{"domain":"py.example.com","kind":"app","port":3003,"runtime":"python","entry":"app.wsgi:application"}`, `{"domain":"py.example.com","name":"celery","script":"tasks/run.py","memory":512,"enabled":true}`, "ExecStart=/usr/bin/python3 /var/www/py.example.com/current/tasks/run.py", "MemoryDenyWriteExecute=yes"},
	} {
		if err := addApp(e, c.site); err != nil {
			t.Fatal(err)
		}
		res, err := procRun(ProcSave, e, c.body)
		if err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		id := res.(map[string]any)["id"].(string)
		unit := string(fs.files[unitsDir+"/josjis-proc-"+id+".service"])
		var d struct{ Domain string }
		_ = json.Unmarshal([]byte(c.body), &d)
		root := "/var/www/" + d.Domain
		for _, want := range []string{c.exec, c.mdwe, "User=" + siteUser(d.Domain), "WorkingDirectory=" + root + "/current", "EnvironmentFile=-" + root + "/shared/.env",
			"BindReadOnlyPaths=" + root, "ReadWritePaths=" + root + "/data", "SocketBindDeny=any", "ProtectSystem=strict", "NoNewPrivileges=yes", "Restart=on-failure"} {
			if !strings.Contains(unit, want) {
				t.Errorf("%s lacks %q\n%s", d.Domain, want, unit)
			}
		}
		if strings.Contains(unit, "PORT=") {
			t.Error("a worker must not get the app's port")
		}
	}
	// The script has to match the runtime.
	for _, b := range []string{
		`{"domain":"node.example.com","name":"x","script":"worker.php","memory":128}`,
		`{"domain":"go.example.com","name":"x","script":"worker.js","memory":128}`,
		`{"domain":"py.example.com","name":"x","script":"run.js","memory":128}`,
	} {
		if _, err := procRun(ProcSave, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}

func TestProcessListReportsStateUptimeAndRestarts(t *testing.T) {
	e, _, _ := procEnv(t)
	res, err := procRun(ProcSave, e, phpProc)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	inner := e.Run
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == systemctl && len(args) > 0 && args[0] == "show" {
			return []byte("Id=josjis-proc-" + id + ".service\nActiveState=active\nSubState=running\nActiveEnterTimestampMonotonic=100000000\nNRestarts=3\nUnitFileState=enabled\n"), nil
		}
		return inner.Run(ctx, bin, args...)
	})
	e.Proc = fakeProc{files: map[string]string{"/proc/uptime": "160.50 300.00\n"}}
	out, err := procRun(ProcList, e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	for _, want := range []string{`"state":"active"`, `"sub":"running"`, `"uptime":60`, `"restarts":3`, `"at_boot":true`, `"runtime":"php"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("list lacks %s: %s", want, b)
		}
	}
	if _, err := procRun(ProcList, e, `{"domain":"../x"}`); err == nil {
		t.Error("a bad domain was listed")
	}
}

func TestProcessActionRoles(t *testing.T) {
	for _, d := range []*Def{ProcSave, ProcDelete} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s must be admin with a fresh second factor", d.Name)
		}
	}
	if ProcControl.MinRole != RoleAdmin || ProcLog.MinRole != RoleAdmin || ProcList.MinRole != RoleOperator {
		t.Error("roles")
	}
}
