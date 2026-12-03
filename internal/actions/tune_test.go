package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type tuneRunner struct {
	dpkg   string
	calls  []string
	failOn string
}

func (r *tuneRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func tuneEnv(ram string, dpkg string) (*Env, *memFS, *tuneRunner) {
	fs, r := newMemFS(), &tuneRunner{dpkg: dpkg}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: " + ram + " kB\nMemAvailable: 1 kB\n"}}
	return e, fs, r
}

func tuneCall(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestPlanReflectsTheServerAndWhatIsInstalled(t *testing.T) {
	e, fs, _ := tuneEnv("524288", "mariadb-server ii  1:11.8\n")
	fs.dirs["/etc/postgresql/17"] = true
	res, err := tuneCall(TunePlan, e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	s := string(b)
	for _, want := range []string{`"ram_mb":512`, `"profile":"tiny"`, `"component":"mariadb"`, `"installed":true`, `performance_schema = OFF`, `/etc/postgresql/17/main/conf.d/99-josjis.conf`} {
		if !strings.Contains(s, want) {
			t.Errorf("plan lacks %s\n%s", want, s)
		}
	}
	// PostgreSQL is not installed, so it is reported but not installable for tuning.
	if !strings.Contains(s, `"component":"postgresql"`) || strings.Count(s, `"installed":true`) != 1 {
		t.Errorf("installed flags wrong: %s", s)
	}
}

func TestApplyWritesRestartsAndReportsTuned(t *testing.T) {
	e, fs, r := tuneEnv("524288", "mariadb-server ii  1:11.8\n")
	res, err := tuneCall(TuneApply, e, `{"component":"mariadb"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["result"] != "tuned" {
		t.Fatalf("%v", res)
	}
	if !strings.HasPrefix(string(fs.files["/etc/mysql/mariadb.conf.d/99-josjis.cnf"]), tuneHeader) {
		t.Fatal("file not written")
	}
	if len(r.calls) != 1 || r.calls[0] != "/usr/bin/systemctl restart -- mariadb.service" {
		t.Fatalf("calls %v", r.calls)
	}
	// Applying again changes nothing and does not restart.
	r.calls = nil
	res, _ = tuneCall(TuneApply, e, `{"component":"mariadb"}`)
	if res.(map[string]string)["result"] != "already tuned" || len(r.calls) != 0 {
		t.Fatalf("second apply: %v %v", res, r.calls)
	}
}

func TestFailedRestartPutsThePreviousFileBack(t *testing.T) {
	e, fs, r := tuneEnv("524288", "mariadb-server ii  1:11.8\n")
	old := tuneHeader + "\n[mysqld]\nmax_connections = 10\n"
	fs.files["/etc/mysql/mariadb.conf.d/99-josjis.cnf"] = []byte(old)
	r.failOn = "restart -- mariadb.service"
	if _, err := tuneCall(TuneApply, e, `{"component":"mariadb"}`); err == nil {
		t.Fatal("expected failure")
	}
	if string(fs.files["/etc/mysql/mariadb.conf.d/99-josjis.cnf"]) != old {
		t.Fatal("the previous tuning was not restored")
	}
	// With no previous file, the new one is removed.
	e2, fs2, r2 := tuneEnv("524288", "mariadb-server ii  1:11.8\n")
	r2.failOn = "restart"
	_, _ = tuneCall(TuneApply, e2, `{"component":"mariadb"}`)
	if _, ok := fs2.files["/etc/mysql/mariadb.conf.d/99-josjis.cnf"]; ok {
		t.Fatal("a failed first apply left its file behind")
	}
}

func TestATuningFileWeDidNotWriteIsNeverOverwritten(t *testing.T) {
	e, fs, _ := tuneEnv("524288", "mariadb-server ii  1:11.8\n")
	fs.files["/etc/mysql/mariadb.conf.d/99-josjis.cnf"] = []byte("[mysqld]\nmy_own = 1\n")
	if _, err := tuneCall(TuneApply, e, `{"component":"mariadb"}`); err == nil {
		t.Fatal("overwrote a file JosJis did not write")
	}
	if !strings.Contains(string(fs.files["/etc/mysql/mariadb.conf.d/99-josjis.cnf"]), "my_own") {
		t.Fatal("the file changed")
	}
}

func TestApplyRefusesBadInputAndUninstalledComponents(t *testing.T) {
	for _, b := range []string{`{"component":"nginx"}`, `{"component":"../../etc"}`, `{"component":""}`, `{"component":"mariadb","path":"/etc/passwd"}`, `[]`} {
		e, fs, r := tuneEnv("524288", "mariadb-server ii  1:11.8\n")
		if _, err := tuneCall(TuneApply, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(fs.files) != 0 || len(r.calls) != 0 {
			t.Errorf("%s had side effects", b)
		}
	}
	e, _, r := tuneEnv("524288", "")
	if _, err := tuneCall(TuneApply, e, `{"component":"mariadb"}`); err == nil || len(r.calls) != 0 {
		t.Fatal("tuned something that is not installed")
	}
	if TuneApply.MinRole != RoleAdmin || !TuneApply.Sensitive || TunePlan.MinRole != RoleViewer {
		t.Fatal("roles")
	}
}

func TestRedisGetsAMemoryCapThroughASystemdDropIn(t *testing.T) {
	r := &fakeRunner{out: "redis-server ii  7\n"}
	e := env(r)
	fs := newMemFS()
	e.Files = fs
	res, err := TuneApply.Run(context.Background(), e, json.RawMessage(`{"component":"redis"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]string)["result"] != "tuned" {
		t.Fatalf("%v", res)
	}
	text := string(fs.files[redisDropIn])
	for _, want := range []string{"# Managed by JosJis.", "[Service]", "ExecStart=\n", "--maxmemory ", "--maxmemory-policy allkeys-lru", "--busy-reply-threshold 2000", "--supervised systemd --daemonize no"} {
		if !strings.Contains(text, want) {
			t.Errorf("drop-in lacks %q:\n%s", want, text)
		}
	}
	var calls []string
	for _, c := range r.calls {
		calls = append(calls, strings.Join(c, " "))
	}
	all := strings.Join(calls, "\n")
	if strings.Index(all, "daemon-reload") < 0 || strings.Index(all, "daemon-reload") > strings.Index(all, "restart -- redis-server.service") {
		t.Fatalf("daemon-reload must come before the restart:\n%s", all)
	}
	// A file JosJis did not write is never replaced.
	fs.files[redisDropIn] = []byte("[Service]\nExecStart=/custom\n")
	if _, err := TuneApply.Run(context.Background(), e, json.RawMessage(`{"component":"redis"}`)); err == nil {
		t.Fatal("overwrote somebody else's drop-in")
	}
	// Without the package nothing is written.
	e2 := env(&fakeRunner{})
	e2.Files = newMemFS()
	if _, err := TuneApply.Run(context.Background(), e2, json.RawMessage(`{"component":"redis"}`)); err == nil {
		t.Fatal("tuned Redis without Redis")
	}
}
