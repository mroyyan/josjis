package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func cronJobEnv(t *testing.T) (*Env, *memFS, *phpRunner) {
	t.Helper()
	e, fs, r := phpEnv(true)
	withOS(e, "trixie")
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	return e, fs, r
}

func cronSave(e *Env, body string) (any, error) {
	return CronSave.Run(context.Background(), e, []byte(body))
}

const phpJob = `{"domain":"blog.example.com","name":"Nightly report","kind":"php","script":"cron/report.php","args":["--full","limit=10"],"schedule":{"every":"daily","hour":3,"minute":30},"timeout":600,"enabled":true}`

func TestAPHPTaskBecomesASandboxedTimerRunningAsTheSiteUser(t *testing.T) {
	e, fs, r := cronJobEnv(t)
	res, err := cronSave(e, phpJob)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	if !jobIDRe.MatchString(id) {
		t.Fatalf("id %q", id)
	}
	svc := string(fs.files[unitsDir+"/josjis-job-"+id+".service"])
	u := siteUser("blog.example.com")
	for _, want := range []string{"User=" + u, "Group=" + u, "Type=oneshot", "ExecStart=/usr/bin/php8.4 /var/www/blog.example.com/public/cron/report.php --full limit=10",
		"TimeoutStartSec=600", "NoNewPrivileges=yes", "CapabilityBoundingSet=", "TemporaryFileSystem=/var/www:ro", "BindPaths=/var/www/blog.example.com", "InaccessiblePaths="} {
		if !strings.Contains(svc, want) {
			t.Errorf("service lacks %q\n%s", want, svc)
		}
	}
	if strings.Contains(svc, "User=root") {
		t.Error("must not run as root")
	}
	tm := string(fs.files[unitsDir+"/josjis-job-"+id+".timer"])
	if !strings.Contains(tm, "OnCalendar=*-*-* 03:30:00") || !strings.Contains(tm, "Persistent=true") {
		t.Errorf("timer:\n%s", tm)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "systemctl enable --now -- josjis-job-"+id+".timer") {
		t.Errorf("not enabled:\n%s", strings.Join(r.calls, "\n"))
	}
	// Changing it keeps the id; turning it off disables the timer.
	upd := strings.Replace(phpJob, `"domain"`, `"id":"`+id+`","domain"`, 1)
	upd = strings.Replace(upd, `"enabled":true`, `"enabled":false`, 1)
	if _, err := cronSave(e, upd); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "systemctl disable --now -- josjis-job-"+id+".timer") {
		t.Error("not disabled")
	}
	if len(loadJobs(e)) != 1 {
		t.Error("an update created a second task")
	}
	if _, err := CronDelete.Run(context.Background(), e, []byte(`{"id":"`+id+`"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[unitsDir+"/josjis-job-"+id+".timer"]; ok || len(loadJobs(e)) != 0 {
		t.Error("the task was not removed")
	}
}

func TestAWordPressTaskIsOneOfAFixedList(t *testing.T) {
	e, fs, _ := cronJobEnv(t)
	body := `{"domain":"blog.example.com","name":"Clean","kind":"wp","preset":"transients","schedule":{"every":"hourly","minute":15},"timeout":120,"enabled":true}`
	if _, err := cronSave(e, body); err == nil {
		t.Error("a WordPress task was accepted on a site without WordPress")
	}
	fs.files["/var/www/blog.example.com/public/wp-config.php"] = []byte("<?php")
	fs.files[wpcliPath] = []byte(fakePhar)
	res, err := cronSave(e, body)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	svc := string(fs.files[unitsDir+"/josjis-job-"+id+".service"])
	if !strings.Contains(svc, "ExecStart=/usr/bin/php8.4 -d memory_limit=256M -d display_errors=0 "+wpcliPath+" --path=/var/www/blog.example.com/public --no-color --skip-plugins --skip-themes transient delete --expired") {
		t.Errorf("service:\n%s", svc)
	}
	if !strings.Contains(string(fs.files[unitsDir+"/josjis-job-"+id+".timer"]), "OnCalendar=*:15") {
		t.Error("hourly calendar")
	}
	if _, err := cronSave(e, strings.Replace(body, "transients", "db drop --yes", 1)); err == nil {
		t.Error("an arbitrary WP-CLI command was accepted")
	}
}

func TestTasksRefuseHostileInput(t *testing.T) {
	e, _, _ := cronJobEnv(t)
	ok := func(mut ...string) string {
		b := phpJob
		for i := 0; i+1 < len(mut); i += 2 {
			b = strings.Replace(b, mut[i], mut[i+1], 1)
		}
		return b
	}
	bad := []string{
		ok(`cron/report.php`, `../../etc/passwd.php`),
		ok(`cron/report.php`, `/etc/x.php`),
		ok(`cron/report.php`, `cron/report.sh`),
		ok(`cron/report.php`, `wp-content/uploads/x.php`),
		ok(`cron/report.php`, `tmp/x.php`),
		ok(`cron/report.php`, `.hidden/x.php`),
		ok(`cron/report.php`, "a b.php; rm -rf /"),
		ok(`cron/report.php`, "a.php ; +/bin/sh -c id x.php"), // a second command with full privileges
		ok(`cron/report.php`, "a.php ;+/bin/sh x.php"),
		ok(`cron/report.php`, "cron/a b.php"),
		ok(`cron/report.php`, "cron/a%n.php"),
		ok(`cron/report.php`, "cron/a$HOME.php"),
		ok(`cron/report.php`, "cron/a+b.php"),
		ok(`cron/report.php`, "cron/a;b.php"),
		ok(`cron/report.php`, "cron/a\\b.php"),
		ok(`cron/report.php`, "cron//a.php"),
		ok(`cron/report.php`, "cron/ä.php"),
		ok(`cron/report.php`, "cron/'a'.php"),
		ok(`"--full"`, `"-d auto_prepend_file=/etc/passwd"`),
		ok(`"--full"`, `"$(id)"`),
		ok(`"--full"`, `"%n"`),
		ok(`"--full"`, "\"a\\nExecStart=/bin/sh\""),
		ok(`"args":["--full","limit=10"]`, `"args":["1","2","3","4","5","6"]`),
		ok(`"every":"daily","hour":3`, `"every":"daily","hour":24`),
		ok(`"every":"daily","hour":3,"minute":30`, `"every":"daily","hour":3,"minute":60`),
		ok(`"every":"daily","hour":3`, `"every":"daily","hour":-1`),
		ok(`"every":"daily"`, `"every":"minutes","minutes":3`),
		ok(`"every":"daily"`, `"every":"weekly","day":"Funday"`),
		ok(`"every":"daily"`, `"every":"yearly"`),
		ok(`"Nightly report"`, `"a\nb"`),
		ok(`"Nightly report"`, `""`),
		ok(`"timeout":600`, `"timeout":1`),
		ok(`"timeout":600`, `"timeout":99999`),
		ok(`"kind":"php"`, `"kind":"shell"`),
		ok(`"kind":"php"`, `"kind":"php","preset":"cache-flush"`),
		ok(`"blog.example.com"`, `"nosuch.example.com"`),
		ok(`"domain"`, `"id":"../../x","domain"`),
		ok(`"domain"`, `"id":"deadbeef","domain"`), // an id that does not exist
		ok(`"enabled":true`, `"enabled":true,"x":1`),
	}
	for _, b := range bad {
		if _, err := cronSave(e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if len(loadJobs(e)) != 0 {
		t.Error("a rejected task was saved")
	}
	for _, d := range []*Def{CronSave, CronDelete} {
		if !d.Sensitive || d.MinRole != RoleAdmin {
			t.Errorf("%s role or second factor", d.Name)
		}
	}
	if _, err := CronRun.Run(context.Background(), e, []byte(`{"id":"../x"}`)); err == nil {
		t.Error("run accepted a bad id")
	}
}

func TestTheLimitOfTasksPerSite(t *testing.T) {
	e, _, _ := cronJobEnv(t)
	for i := 0; i < maxJobsSite; i++ {
		if _, err := cronSave(e, phpJob); err != nil {
			t.Fatalf("task %d: %v", i, err)
		}
	}
	if _, err := cronSave(e, phpJob); err == nil {
		t.Error("more tasks than allowed")
	}
}

func TestListShowsLastAndNextRunAndATaskGoesWithItsSite(t *testing.T) {
	e, fs, r := cronJobEnv(t)
	res, _ := cronSave(e, phpJob)
	id := res.(map[string]any)["id"].(string)
	base := e.Run
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == systemctl && len(args) > 0 && args[0] == "show" {
			return []byte("Id=josjis-job-" + id + ".service\nActiveState=inactive\nResult=success\nExecMainStatus=0\nExecMainExitTimestamp=Wed 2026-12-02 03:30:02 WIB\n\nId=josjis-job-" + id + ".timer\nActiveState=active\nNextElapseUSecRealtime=Thu 2026-12-03 03:30:00 WIB\n"), nil
		}
		return base.Run(ctx, bin, args...)
	})
	list, err := CronList.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(list)
	for _, want := range []string{`"result":"success"`, `"last_run":"Wed 2026-12-02 03:30:02 WIB"`, `"next":"Thu 2026-12-03 03:30:00 WIB"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("list lacks %s: %s", want, b)
		}
	}
	e.Run = base
	_ = r
	// Removing the site removes its tasks and their units.
	s, _ := siteByDomain(e, "blog.example.com")
	removePHP(context.Background(), e, s)
	if _, ok := fs.files[unitsDir+"/josjis-job-"+id+".timer"]; ok || len(loadJobs(e)) != 0 {
		t.Error("the task outlived its site")
	}
}

func TestTasksFollowTheSitesPHPVersion(t *testing.T) {
	e, fs, _ := cronJobEnv(t)
	fs.dirs["/etc/php/8.2/fpm/pool.d"] = true
	res, _ := cronSave(e, phpJob)
	id := res.(map[string]any)["id"].(string)
	if _, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_version":"8.2"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[unitsDir+"/josjis-job-"+id+".service"]), "ExecStart=/usr/bin/php8.2 ") {
		t.Error("the task still runs on the old PHP version")
	}
}
