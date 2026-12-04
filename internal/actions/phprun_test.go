package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ---- phase 2: prepared releases, release commands and the switch

// cmdRunner is relRunner with an answer for the release command itself.
type cmdRunner struct {
	*relRunner
	out    []byte
	err    error
	during func()
}

func (c *cmdRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	out, err := c.relRunner.Run(ctx, bin, args...)
	if bin == systemdRun && (strings.Contains(strings.Join(args, " "), "/artisan") || strings.Contains(strings.Join(args, " "), "/bin/console")) {
		if c.during != nil {
			c.during()
		}
		return c.out, c.err
	}
	return out, err
}

func (c *cmdRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	_, err := c.relRunner.Run(ctx, bin, args...)
	return err
}

type exitErr int

func (e exitErr) Error() string { return "exit status" }
func (e exitErr) ExitCode() int { return int(e) }

const (
	liveID = "20261201-103002"
	prepID = "20261201-110000"
)

// preparedRig is a Laravel site with a live release and a prepared one, a
// MariaDB database the panel made, and the site's .env naming it.
func preparedRig(t *testing.T) (*Env, *memFS, *cmdRunner) {
	t.Helper()
	e, fs, r := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, liveID); err != nil {
		t.Fatal(err)
	}
	laravelBuild(fs, phpBase+"/releases/"+prepID)
	res, err := phpRelease(context.Background(), e, "shop.example.com", prepID, ReleaseMeta{Created: 2}, true)
	if err != nil || res["result"] != "prepared" {
		t.Fatalf("%v %v", res, err)
	}
	fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"shop","user":"shop"},{"engine":"mariadb","name":"other","user":"other"}]`)
	fs.files[phpBase+"/data/.env"] = []byte("APP_KEY=base64:c2VjcmV0LWFwcC1rZXktdmFsdWU=\nDB_CONNECTION=mysql\nDB_DATABASE=shop\nDB_PASSWORD=\"hunter2-db-pass\"\n")
	c := &cmdRunner{relRunner: r, out: []byte("INFO  Running migrations.\n")}
	e.Run = c
	return e, fs, c
}

func meta(t *testing.T, fs *memFS, id string) ReleaseMeta {
	t.Helper()
	var m ReleaseMeta
	if err := json.Unmarshal(fs.files[phpBase+"/releases/"+id+".json"], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func runCmd(e *Env, body string) (releaseRunResult, error) {
	out, err := run(ReleaseRun, e, body)
	if err != nil {
		return releaseRunResult{}, err
	}
	return out.(releaseRunResult), nil
}

func TestAPreparedReleaseIsCheckedAndLinkedButNotSwitched(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, liveID); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	laravelBuild(fs, phpBase+"/releases/"+prepID)
	res, err := phpRelease(context.Background(), e, "shop.example.com", prepID, ReleaseMeta{Created: 2}, true)
	if err != nil || res["result"] != "prepared" || res["live"] != liveID {
		t.Fatalf("%v %v", res, err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != liveID || fs.links[phpBase+"/current"] != "releases/"+liveID {
		t.Fatalf("a prepare switched: %+v", s)
	}
	if r.count("nginx") != 0 || r.count("restart") != 0 {
		t.Fatalf("a prepare touched the web server or processes: %v", r.calls)
	}
	m := meta(t, fs, prepID)
	if !m.Prepared || m.PreparedUntil != e.Now().Add(preparedTTL).Unix() || len(m.Links) != 3 {
		t.Fatalf("%+v", m)
	}
	if fs.links[phpBase+"/releases/"+prepID+"/storage"] != "../../data/storage" {
		t.Fatal("a prepared release is not linked")
	}
	// Listed as prepared, never as live; a rollback refuses it.
	l, _ := run(DeployList, e, `{"domain":"shop.example.com"}`)
	b, _ := json.Marshal(l.(map[string]any)["releases"])
	if !strings.Contains(string(b), `"id":"`+prepID+`"`) || !strings.Contains(string(b), `"prepared":true`) {
		t.Fatalf("%s", b)
	}
	if _, err := run(DeployRollback, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`); err == nil || !strings.Contains(err.Error(), "prepared") {
		t.Fatalf("a rollback to a prepared release: %v", err)
	}
	// Pruning never takes a prepared release, however many deploys follow.
	pruneReleases(e, phpBase, "releases/"+liveID)
	for i := 0; i < keepReleases+2; i++ {
		fs.dirs[phpBase+"/releases/2026113"+string(rune('0'+i))+"-000000"] = true
	}
	pruneReleases(e, phpBase, "releases/"+liveID)
	if !fs.dirs[phpBase+"/releases/"+prepID] {
		t.Fatal("a prepared release was pruned")
	}
	// At most three at once.
	for _, id := range []string{"20261201-110001", "20261201-110002"} {
		laravelBuild(fs, phpBase+"/releases/"+id)
		if _, err := phpRelease(context.Background(), e, "shop.example.com", id, ReleaseMeta{}, true); err != nil {
			t.Fatal(err)
		}
	}
	laravelBuild(fs, phpBase+"/releases/20261201-110003")
	if _, err := phpRelease(context.Background(), e, "shop.example.com", "20261201-110003", ReleaseMeta{}, true); err == nil || !strings.Contains(err.Error(), "prepared releases") {
		t.Fatalf("a fourth prepared release: %v", err)
	}
	if fs.dirs[phpBase+"/releases/20261201-110003"] {
		t.Fatal("the refused release was kept")
	}
	if err := preparedRoom(e, readSite(t, fs, "shop.example.com")); err == nil {
		t.Fatal("room for a fourth")
	}
	// Once their time is over they go, and make room.
	later := e.Now().Add(preparedTTL + time.Minute)
	e.Now = func() time.Time { return later }
	l, _ = run(DeployList, e, `{"domain":"shop.example.com"}`)
	if b, _ := json.Marshal(l); !strings.Contains(string(b), `"expired":true`) {
		t.Fatalf("an expired release is not flagged: %s", b)
	}
	if err := preparedRoom(e, readSite(t, fs, "shop.example.com")); err != nil {
		t.Fatal(err)
	}
	if fs.dirs[phpBase+"/releases/"+prepID] || !fs.dirs[phpBase+"/releases/"+liveID] {
		t.Fatal("expired prepared releases were not removed, or the live one was")
	}
	// Only a PHP site in release mode prepares.
	if err := preparedRoom(e, Site{Domain: "a.example.com", Kind: "static"}); err == nil {
		t.Fatal("a static site prepared")
	}
}

func TestASwitchPutsAPreparedReleaseLiveWithBothChecks(t *testing.T) {
	e, fs, c := preparedRig(t)
	calls := 0
	old := preSwitchCheck
	defer func() { preSwitchCheck = old }()
	preSwitchCheck = func(_ context.Context, _ *Env, _ Site, id string) phpHealth {
		calls++
		if id != prepID {
			t.Errorf("checked %s", id)
		}
		return phpHealth{Checked: true, Status: 200, ReachedPHP: "yes", passed: true}
	}
	out, err := run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	res := out.(map[string]any)
	if res["result"] != "live" || res["previous"] != liveID || calls != 1 {
		t.Fatalf("%v", res)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != prepID || fs.links[phpBase+"/current"] != "releases/"+prepID {
		t.Fatalf("%+v", s)
	}
	if m := meta(t, fs, prepID); m.Prepared || m.PreparedUntil != 0 || m.Switched == 0 {
		t.Fatalf("%+v", m)
	}
	if c.count("reload -- nginx") == 0 {
		t.Fatal("the web server was not reloaded")
	}
	// Not prepared any more: a second switch is refused; a rollback works again.
	if _, err := run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`); err == nil {
		t.Fatal("switched twice")
	}
	if _, err := run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+liveID+`"}`); err == nil {
		t.Fatal("an old, never prepared release was switched to")
	}
}

func TestAFailedSwitchKeepsThePreparedReleaseAndTheLiveOne(t *testing.T) {
	for _, which := range []string{"before", "after"} {
		e, fs, _ := preparedRig(t)
		oldP, oldH := preSwitchCheck, deployPHPHealthy
		if which == "before" {
			preSwitchCheck = func(context.Context, *Env, Site, string) phpHealth { return phpHealth{Checked: true, Status: 500} }
		} else {
			deployPHPHealthy = func(context.Context, *Env, Site, int) phpHealth { return phpHealth{Checked: true, Status: 502} }
		}
		_, err := run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`)
		preSwitchCheck, deployPHPHealthy = oldP, oldH
		if err == nil || !strings.Contains(err.Error(), "kept as prepared") {
			t.Fatalf("%s: %v", which, err)
		}
		if s := readSite(t, fs, "shop.example.com"); s.Release != liveID || fs.links[phpBase+"/current"] != "releases/"+liveID {
			t.Fatalf("%s: %+v", which, s)
		}
		if m := meta(t, fs, prepID); !m.Prepared || !fs.dirs[phpBase+"/releases/"+prepID] {
			t.Fatalf("%s: the prepared release was not kept", which)
		}
	}
	// An expired one is refused.
	e, fs, _ := preparedRig(t)
	later := e.Now().Add(preparedTTL)
	e.Now = func() time.Time { return later }
	if _, err := run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("%v", err)
	}
	_ = fs
}

func TestADiscardRemovesOnlyAPreparedRelease(t *testing.T) {
	e, fs, _ := preparedRig(t)
	if _, err := run(ReleaseDiscard, e, `{"domain":"shop.example.com","release":"`+liveID+`"}`); err == nil {
		t.Fatal("the live release was discarded")
	}
	if _, err := run(ReleaseDiscard, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`); err != nil {
		t.Fatal(err)
	}
	if fs.dirs[phpBase+"/releases/"+prepID] || fs.files[phpBase+"/releases/"+prepID+".json"] != nil || !fs.dirs[phpBase+"/releases/"+liveID] {
		t.Fatal("the wrong release went")
	}
}

func TestReleaseCommandsComeOnlyFromTheClosedList(t *testing.T) {
	e, _, c := preparedRig(t)
	for _, cmd := range []string{"", "migrate; rm -rf /", "migrate --seed", "--force", "config:cache", "artisan migrate", "../../bin/sh",
		"tinker", "db:wipe", "storage:link", "doctrine-migrate", "MIGRATE", "migrate\n", "$(id)", "`id`", "cache-clear"} {
		b, _ := json.Marshal(map[string]any{"domain": "shop.example.com", "release": prepID, "command": cmd})
		if _, err := runCmd(e, string(b)); err == nil {
			t.Errorf("%q accepted", cmd)
		}
	}
	// Nothing but the id: arguments, a script, a path or a binary are unknown fields.
	for _, extra := range []string{`"args":["--seed"]`, `"script":"x.php"`, `"argv":["sh"]`, `"path":"/etc"`, `"php":"/bin/sh"`, `"cwd":"/"`, `"env":{"A":"b"}`} {
		if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache",`+extra+`}`); err == nil {
			t.Errorf("%s accepted", extra)
		}
	}
	if n := c.count("artisan"); n != 0 {
		t.Fatalf("something ran: %v", c.calls)
	}
	// The vector is the constant, run as the site's user in the sandbox.
	res, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`)
	if err != nil || !res.OK || res.Runs != "php artisan config:cache" {
		t.Fatalf("%+v %v", res, err)
	}
	var call string
	for _, x := range c.calls {
		if strings.Contains(x, "/artisan") {
			call = x
		}
	}
	rel := phpBase + "/releases/" + prepID
	if !strings.HasSuffix(call, " /usr/bin/php8.4 "+rel+"/artisan config:cache") {
		t.Fatalf("%s", call)
	}
	for _, want := range []string{
		"--property=User=" + siteUser("shop.example.com"), "--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet= ",
		"--property=ProtectSystem=strict", "--property=TemporaryFileSystem=/var/www:ro", "--property=BindReadOnlyPaths=" + phpBase + " ",
		"--property=ReadWritePaths=" + phpBase + "/data ", "--property=ReadWritePaths=-" + phpBase + "/tmp ", "--property=ReadWritePaths=" + rel + "/bootstrap/cache ",
		"--property=WorkingDirectory=" + rel + " ", "--property=SocketBindDeny=any", "--property=RuntimeMaxSec=600", "--property=KillMode=control-group",
		"--property=MemoryMax=512M", "--property=InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent", "--property=RestrictSUIDSGID=yes",
	} {
		if !strings.Contains(call, want) {
			t.Errorf("the unit lacks %q", want)
		}
	}
	if strings.Contains(call, "ReadWritePaths="+phpBase+" ") || strings.Contains(call, "ReadWritePaths="+rel+" ") || strings.Contains(call, "User=root") {
		t.Fatalf("the site's folder or the release is writable: %s", call)
	}
	// The record remembers the command.
	if m := meta(t, nil2(t, e), prepID); len(m.Commands) != 1 || m.Commands[0].ID != "config-cache" {
		t.Fatalf("%+v", m.Commands)
	}
	// A plain PHP site has no commands; Symfony has its own.
	if len(releaseCmds[""]) != 0 {
		t.Fatal("plain PHP has commands")
	}
	for _, l := range releaseCmds {
		for _, cm := range l {
			if cm.Argv[0] != "artisan" && cm.Argv[0] != "bin/console" {
				t.Fatalf("%v", cm)
			}
			for _, a := range cm.Argv {
				if strings.ContainsAny(a, " ;|&$`'\"\\") {
					t.Fatalf("%q", a)
				}
			}
		}
	}
}

// nil2 gets the memFS of a rig back from its env.
func nil2(t *testing.T, e *Env) *memFS {
	t.Helper()
	return e.Files.(*memFS)
}

func TestACommandRunsOnlyOnAPreparedReleaseOrTheLiveOneWhenSaid(t *testing.T) {
	e, fs, _ := preparedRig(t)
	cases := map[string]string{
		"traversal":                   `{"domain":"shop.example.com","release":"../other.example.com/releases/` + prepID + `","command":"config-cache"}`,
		"initial":                     `{"domain":"shop.example.com","release":"initial","command":"config-cache"}`,
		"another site's release":      `{"domain":"other.example.com","release":"` + prepID + `","command":"config-cache"}`,
		"missing":                     `{"domain":"shop.example.com","release":"20261201-000001","command":"config-cache"}`,
		"live without saying so":      `{"domain":"shop.example.com","release":"` + liveID + `","command":"config-cache"}`,
		"live said of a prepared one": `{"domain":"shop.example.com","release":"` + prepID + `","command":"config-cache","live":true}`,
		"a domain that is a path":     `{"domain":"../../etc","release":"` + prepID + `","command":"config-cache"}`,
	}
	for name, body := range cases {
		if _, err := runCmd(e, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if res, err := runCmd(e, `{"domain":"shop.example.com","release":"`+liveID+`","command":"config-cache","live":true}`); err != nil || !res.Live {
		t.Fatalf("%+v %v", res, err)
	}
	// An older release that was live once and is not prepared.
	fs.dirs[phpBase+"/releases/20261130-000000"] = true
	fs.files[phpBase+"/releases/20261130-000000.json"] = []byte(`{"id":"20261130-000000","php":true,"web_dir":"public","links":[{"path":"storage","data":"storage"}]}`)
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"20261130-000000","command":"config-cache"}`); err == nil {
		t.Fatal("ran on an old release")
	}
	// A prepared release swapped for a link is never used.
	delete(fs.dirs, phpBase+"/releases/"+prepID)
	fs.links[phpBase+"/releases/"+prepID] = "/var/www/other.example.com/releases/" + prepID
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("%v", err)
	}
	if _, err := run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`); err == nil {
		t.Fatal("switched to a link")
	}
	// Expired.
	e2, _, _ := preparedRig(t)
	later := e2.Now().Add(preparedTTL)
	e2.Now = func() time.Time { return later }
	if _, err := runCmd(e2, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`); err == nil {
		t.Fatal("ran on an expired release")
	}
}

func TestAPreparedReleaseSwappedForALinkOnDiskIsRefused(t *testing.T) {
	l := newReleaseLayout(t)
	if err := releaseFolderOK(l.e, l.rel); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(l.base, "releases", "20261201-110000")
	mustT(t, os.Symlink(l.outside, other))
	if err := releaseFolderOK(l.e, other); err == nil {
		t.Fatal("a release that is a link was accepted")
	}
	// A dangling one and one to another site's release too.
	mustT(t, os.Symlink("/nonexistent", filepath.Join(l.base, "releases", "20261201-110001")))
	if err := releaseFolderOK(l.e, filepath.Join(l.base, "releases", "20261201-110001")); err == nil {
		t.Fatal("a dangling link was accepted")
	}
	l.outsideUntouched(t)
}

func TestAMigrationNeedsABackupOfADatabaseTheSiteUses(t *testing.T) {
	e, fs, c := preparedRig(t)
	bad := map[string]string{
		"no database":                 `{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate"}`,
		"not the panel's":             `{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate","backup_database":{"engine":"mariadb","name":"nosuch"}}`,
		"the panel's, not the site's": `{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate","backup_database":{"engine":"mariadb","name":"other"}}`,
		"another engine":              `{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate","backup_database":{"engine":"postgresql","name":"shop"}}`,
		"a hostile name":              `{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate","backup_database":{"engine":"mariadb","name":"shop; DROP DATABASE x"}}`,
		"mongodb":                     `{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate","backup_database":{"engine":"mongodb","name":"shop"}}`,
		"a database for a cache":      `{"domain":"shop.example.com","release":"` + prepID + `","command":"config-cache","backup_database":{"engine":"mariadb","name":"shop"}}`,
	}
	for name, body := range bad {
		if _, err := runCmd(e, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if c.count("artisan") != 0 || c.count("mariadb-dump") != 0 {
		t.Fatalf("something ran: %v", c.calls)
	}
	// The backup fails: the migration does not run.
	c.failOn = "mariadb-dump"
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"migrate","backup_database":{"engine":"mariadb","name":"shop"}}`); err == nil || !strings.Contains(err.Error(), "did not run") {
		t.Fatalf("%v", err)
	}
	if c.count("/artisan") != 0 {
		t.Fatal("the migration ran after a failed backup")
	}
	// The backup works: taken first, kept a week, named in the result.
	c.failOn, c.calls = "", nil
	res, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"migrate","backup_database":{"engine":"mariadb","name":"shop"}}`)
	if err != nil {
		t.Fatal(err)
	}
	dump, art := -1, -1
	for i, x := range c.calls {
		if strings.Contains(x, "mariadb-dump") && strings.Contains(x, "shop") {
			dump = i
		}
		if strings.Contains(x, "/artisan migrate --force") {
			art = i
		}
	}
	if dump < 0 || art < 0 || dump > art {
		t.Fatalf("the backup was not taken first: %v", c.calls)
	}
	if !strings.HasPrefix(res.Backup, "db-mariadb-shop-") || res.Database != "mariadb:shop" || !strings.Contains(res.Note, "never rolls back the database") {
		t.Fatalf("%+v", res)
	}
	if !prePushProtected(e)[res.Backup] {
		t.Fatal("the backup is not kept")
	}
	if m := meta(t, fs, prepID); len(m.Commands) != 1 || m.Commands[0].Backup != res.Backup || m.Commands[0].Database != "mariadb:shop" {
		t.Fatalf("%+v", m.Commands)
	}
	// The audit detail names the exit code and the database, never the output.
	d := res.AuditDetail()
	if !strings.Contains(d, "exit=0") || !strings.Contains(d, "database=mariadb:shop") || strings.Contains(d, "Running") {
		t.Fatalf("%q", d)
	}
	// A database URL is read too (Laravel's DB_URL, Symfony's DATABASE_URL).
	fs.files[phpBase+"/data/.env"] = []byte("DB_URL=mysql://u:p@127.0.0.1:3306/shop\n")
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"migrate","backup_database":{"engine":"mariadb","name":"shop"}}`); err != nil {
		t.Fatal(err)
	}
	fs.files[phpBase+"/data/.env"] = []byte("DB_URL=pgsql://u:p@127.0.0.1/shop\n")
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"migrate","backup_database":{"engine":"mariadb","name":"shop"}}`); err == nil {
		t.Fatal("an engine the URL does not name was accepted")
	}
}

func TestACommandsOutputIsCappedFilteredAndItsExitCodeKept(t *testing.T) {
	e, _, c := preparedRig(t)
	flood := "\x1b[32mINFO\x1b[0m key base64:c2VjcmV0LWFwcC1rZXktdmFsdWU= pass hunter2-db-pass\r\n" + strings.Repeat("x", 70000)
	c.out = []byte(flood)[:maxOutput]
	c.err = exitErr(1)
	res, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.TimedOut || strings.Contains(res.Note, "stopped at its limit") || strings.Contains(res.AuditDetail(), "timed-out") {
		t.Fatalf("a command that failed at once is reported as timed out: %+v", res)
	}
	if res.OK || res.ExitCode != 1 || !res.OutputCut || len(res.Output) > releaseRunShow+100 {
		t.Fatalf("ok %v exit %d cut %v len %d", res.OK, res.ExitCode, res.OutputCut, len(res.Output))
	}
	for _, secret := range []string{"hunter2-db-pass", "c2VjcmV0LWFwcC1rZXktdmFsdWU", "\x1b", "\r"} {
		if strings.Contains(res.Output, secret) {
			t.Fatalf("%q is in the output", secret)
		}
	}
	if !strings.Contains(res.Output, "[filtered]") || !strings.Contains(res.Output, "INFO") {
		t.Fatalf("%q", res.Output[:200])
	}
	if strings.Contains(res.AuditDetail(), "INFO") {
		t.Fatal("the output reached the audit detail")
	}
	// A command that hangs is stopped at its limit, with its whole control group.
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ticks := 0
	old := releaseRunNow
	defer func() { releaseRunNow = old }()
	releaseRunNow = func() time.Time { ticks++; return start.Add(time.Duration(ticks-1) * releaseRunLimit) }
	c.out, c.err = nil, exitErr(-1)
	res, err = runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`)
	if err != nil || !res.TimedOut || !strings.Contains(res.Note, "stopped at its limit") || !strings.Contains(res.AuditDetail(), "timed-out") {
		t.Fatalf("%+v %v", res, err)
	}
	if ReleaseRun.Timeout < releaseRunLimit+time.Minute {
		t.Fatal("the action would be cut before the unit's own limit")
	}
}

func TestOneReleaseActionAtATimePerSite(t *testing.T) {
	e, _, c := preparedRig(t)
	var inner []error
	c.during = func() {
		// While the command runs: a second command, a switch, a discard, a
		// rollback, a deploy and a settings change on the same site all refuse.
		_, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"route-cache"}`)
		inner = append(inner, err)
		_, err = run(ReleaseSwitch, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`)
		inner = append(inner, err)
		_, err = run(ReleaseDiscard, e, `{"domain":"shop.example.com","release":"`+prepID+`"}`)
		inner = append(inner, err)
		_, err = run(DeployRollback, e, `{"domain":"shop.example.com","release":"`+liveID+`"}`)
		inner = append(inner, err)
		laravelBuild(nil2(t, e), phpBase+"/releases/20261201-120000")
		_, err = activatePHPRelease(context.Background(), e, "shop.example.com", "20261201-120000", ReleaseMeta{})
		inner = append(inner, err)
		_, err = run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"health_path":"/up"}`)
		inner = append(inner, err)
	}
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`); err != nil {
		t.Fatal(err)
	}
	if len(inner) != 6 {
		t.Fatalf("%v", inner)
	}
	for i, err := range inner {
		if err == nil || !strings.Contains(err.Error(), "running for this site") {
			t.Errorf("%d: %v", i, err)
		}
	}
	// Free again afterwards.
	c.during = nil
	if _, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"route-cache"}`); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseActionsAreForAdministratorsWithAFreshCodeAndNeverFromAWebhook(t *testing.T) {
	for _, d := range []*Def{ReleaseRun, ReleaseSwitch, ReleaseDiscard} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s: %s sensitive=%v", d.Name, d.MinRole, d.Sensitive)
		}
		if _, ok := permissionDocs[d.Name]; !ok {
			t.Errorf("%s has no permission text", d.Name)
		}
	}
	if permissionDocs["release.run"].Effect != EffectDestructive {
		t.Fatal("release.run is not marked destructive")
	}
	// deploy.auto (the webhook, operator level, no second factor) takes only
	// the domain: it can neither prepare nor name a command.
	if rt := reflect.TypeOf(autoRunParams{}); rt.NumField() != 1 || rt.Field(0).Name != "Domain" {
		t.Fatalf("deploy.auto takes more than the domain: %v", rt)
	}
	e, _, _ := phpRig(t, laravelSite)
	for _, body := range []string{`{"domain":"shop.example.com","prepare":true}`, `{"domain":"shop.example.com","command":"migrate"}`} {
		if _, err := run(DeployAuto, e, body); err == nil || !strings.Contains(err.Error(), "params") {
			t.Errorf("%s: %v", body, err)
		}
	}
	// A rollback cannot prepare; a static site cannot prepare.
	if _, err := run(DeployRollback, e, `{"domain":"shop.example.com","release":"`+liveID+`","prepare":true}`); err == nil {
		t.Fatal("a rollback took prepare")
	}
}

func TestTargetsOfReleaseActionsNameWhatAndNothingElse(t *testing.T) {
	got := releaseTarget([]byte(`{"domain":"shop.example.com","release":"` + prepID + `","command":"migrate","backup_database":{"engine":"mariadb","name":"shop"}}`))
	if got != "shop.example.com release "+prepID+" command migrate database mariadb:shop" {
		t.Fatalf("%q", got)
	}
	if got := releaseTarget([]byte(`{"domain":"shop.example.com","release":"x","command":"rm -rf /"}`)); strings.Contains(got, "rm") {
		t.Fatalf("%q", got)
	}
}

func TestAGitDeployAndAnArtifactCanStopAtPrepared(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	r.onRun = func(c string) {
		if strings.Contains(c, " clone ") {
			laravelBuild(fs, c[strings.LastIndex(c, " ")+1:])
		}
	}
	res, err := run(DeployRun, e, `{"domain":"shop.example.com","repo":"https://github.com/acme/shop.git","ref":"deploy/main","prepare":true}`)
	if err != nil || res.(map[string]any)["result"] != "prepared" {
		t.Fatalf("%v %v", res, err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != "" || r.count("nginx") != 0 {
		t.Fatalf("a prepared Git release went live: %+v", s)
	}
	if m := meta(t, fs, liveID); !m.Prepared || m.Ref != "deploy/main" {
		t.Fatalf("%+v", m)
	}

	g := newArtifactRig(t, "static")
	g.fs.files[sitesPath] = []byte(`[` + laravelSite + `]`)
	g.e.WebServer = "nginx"
	g.e.LookupUser = func(name string) (int, int, error) { return siteUID, webGID, nil }
	g.fs.dirs["/etc/php/8.4/fpm/pool.d"] = true
	unpackArtifact = func(archive, dest string, want ArtifactSummary) error {
		laravelBuild(g.fs, dest)
		return nil
	}
	sha := g.put(t, "shop.example.com", good(t))
	out, err := run(ArtifactActivate, g.e, `{"domain":"shop.example.com","sha256":"`+sha+`","prepare":true}`)
	if err != nil || out.(map[string]any)["result"] != "prepared" || out.(map[string]any)["sha256"] != sha {
		t.Fatalf("%v %v", out, err)
	}
	if readSite(t, g.fs, "shop.example.com").Release != "" {
		t.Fatal("a prepared build went live")
	}
	// A static site has no prepared releases.
	st := newArtifactRig(t, "static")
	sha2 := st.put(t, "example.com", good(t))
	if _, err := run(ArtifactActivate, st.e, `{"domain":"example.com","sha256":"`+sha2+`","prepare":true}`); err == nil || !strings.Contains(err.Error(), "release mode") {
		t.Fatalf("%v", err)
	}
}

// endsRig is a runner that keeps the ends of a long output, like SystemRunner.
type endsRig struct{ *cmdRunner }

func (r endsRig) RunEnds(ctx context.Context, bin string, args ...string) ([]byte, int64, error) {
	var b endsBuffer
	out, err := r.cmdRunner.Run(ctx, bin, args...)
	b.Write(out)
	return b.Bytes(), b.cut, err
}

func TestEndsBufferKeepsTheStartAndTheEnd(t *testing.T) {
	var b endsBuffer
	total := 0
	for i := 0; total < 300000; i++ {
		line := []byte(fmt.Sprintf("line %06d\n", i))
		// odd chunk sizes, so the ring wraps in the middle of lines
		for len(line) > 0 {
			k := min(len(line), 3+i%5)
			b.Write(line[:k])
			line = line[k:]
		}
		total += 12
	}
	out := string(b.Bytes())
	if !strings.HasPrefix(out, "line 000000\n") || !strings.HasSuffix(out, fmt.Sprintf("line %06d\n", total/12-1)) {
		t.Fatalf("ends lost: %q ... %q", out[:30], out[len(out)-30:])
	}
	if want := fmt.Sprintf("[... %d bytes cut ...]", total-endsHead-endsTail); !strings.Contains(out, want) || b.cut != int64(total-endsHead-endsTail) {
		t.Fatalf("marker: cut %d, want %s", b.cut, want)
	}
	if len(out) > endsHead+endsTail+60 {
		t.Fatalf("too long: %d", len(out))
	}
	var s endsBuffer
	s.Write([]byte("hello"))
	if string(s.Bytes()) != "hello" || s.cut != 0 {
		t.Fatalf("%q", s.Bytes())
	}
}

func TestAFailedMigrationShowsTheEndOfItsOutput(t *testing.T) {
	e, _, c := preparedRig(t)
	c.out = []byte(strings.Repeat("migrating table\n", 8000) + "SQLSTATE[23000]: the real error pass hunter2-db-pass\n")
	c.err = exitErr(1)
	e.Run = endsRig{c}
	res, err := runCmd(e, `{"domain":"shop.example.com","release":"`+prepID+`","command":"config-cache"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OutputCut || !strings.Contains(res.Output, "the real error") || strings.Contains(res.Output, "hunter2-db-pass") || !strings.Contains(res.Note, "last 48 KiB") {
		t.Fatalf("%v %q %q", res.OutputCut, res.Output, res.Note)
	}
}

func TestTwoPreparesInOneSecondGetTwoSortedIDs(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite) // the clock is frozen: every call is in the same second
	r.onRun = func(c string) {
		if strings.Contains(c, " clone ") {
			laravelBuild(fs, c[strings.LastIndex(c, " ")+1:])
		}
	}
	var ids []string
	for i := 0; i < 3; i++ {
		res, err := run(DeployRun, e, `{"domain":"shop.example.com","repo":"https://github.com/acme/shop.git","ref":"deploy/main","prepare":true}`)
		if err != nil {
			t.Fatalf("prepare %d: %v", i, err)
		}
		id, _ := res.(map[string]any)["release"].(string)
		ids = append(ids, id)
	}
	for i, id := range ids {
		if !releaseIDRe.MatchString(id) || id == "initial" {
			t.Fatalf("id %q breaks the id rules", id)
		}
		if i > 0 && ids[i] <= ids[i-1] {
			t.Fatalf("ids not unique and sorted: %v", ids)
		}
		if !meta(t, fs, id).Prepared {
			t.Fatalf("%s is not prepared", id)
		}
	}
	if ids[0] != liveID {
		t.Fatalf("the first id is not the clock's second: %v", ids)
	}
	// Each can be discarded by its own name.
	if _, err := run(ReleaseDiscard, e, `{"domain":"shop.example.com","release":"`+ids[1]+`"}`); err != nil {
		t.Fatal(err)
	}
}
