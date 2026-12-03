package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// Pushes, rollbacks and undos on the fake server of stage_test.go.

// stageFS can refuse to write a file, to fail a step that writes one.
type writeFailFS struct {
	FS
	fail func(path string) bool
}

func (f *writeFailFS) WriteAtomic(p string, d []byte, m os.FileMode) error {
	if f.fail != nil && f.fail(p) {
		return errors.New("boom")
	}
	return f.FS.WriteAtomic(p, d, m)
}

func pushBody(w *stageWorld, extra map[string]any) string {
	m := map[string]any{"domain": sStg}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// liveState is everything a push can change on the live side.
type liveState struct {
	tree        map[string]string
	db          map[string]string
	env         map[string]string
	current     string
	maintenance bool
	lastPush    string
	dbs         int
}

func snapshotLive(t *testing.T, w *stageWorld) liveState {
	t.Helper()
	s := w.site(t, sLive)
	lp, _ := json.Marshal(s.LastPush)
	cur, _ := w.fs.Readlink(webRoot + "/" + sLive + "/current")
	return liveState{tree: treeOf(w.fs, webRoot+"/"+sLive), db: dbCopy(w.r.dbs[sLiveDB]), env: envFile(t, w, sLive), current: cur,
		maintenance: s.Maintenance, lastPush: string(lp)}
}

func (a liveState) same(b liveState) bool {
	return sameMap(a.tree, b.tree) && sameMap(a.db, b.db) && sameMap(a.env, b.env) && a.current == b.current && a.maintenance == b.maintenance && a.lastPush == b.lastPush
}

func noPushLeftovers(t *testing.T, w *stageWorld) {
	t.Helper()
	for k := range w.fs.files {
		if strings.HasPrefix(k, webRoot+"/.push") {
			t.Errorf("left %s", k)
		}
	}
	for k := range w.fs.dirs {
		if strings.HasPrefix(k, webRoot+"/.push") {
			t.Errorf("left folder %s", k)
		}
	}
}

// pushable changes staging after the copy, as a developer would.
func changeStaging(w *stageWorld) {
	switch w.kind {
	case "php":
		w.fs.files[webRoot+"/"+sStg+"/public/index.php"] = []byte("staging code")
		w.fs.files[webRoot+"/"+sStg+"/public/new.php"] = []byte("new file")
		w.fs.files[webRoot+"/"+sStg+"/public/uploads/a.jpg"] = []byte("staging upload")
		w.fs.files[webRoot+"/"+sStg+"/public/uploads/s.jpg"] = []byte("only on staging")
		w.fs.files[webRoot+"/"+sStg+"/public/.josjis-tmp-x"] = []byte("panel marker")
		delete(w.fs.files, webRoot+"/"+sStg+"/public/app/config.php")
	case "static":
		cur, _ := w.fs.Readlink(webRoot + "/" + sStg + "/current")
		base := webRoot + "/" + sStg + "/" + cur
		w.fs.files[base+"/index.html"] = []byte("new page")
		w.fs.files[base+"/new.html"] = []byte("another")
	case "app":
		base := webRoot + "/" + sStg
		w.fs.files[base+"/releases/20261202-120000/app/wsgi.py"] = []byte("new app")
		w.fs.files[base+"/releases/20261202-120000/app/extra.py"] = []byte("extra")
		w.fs.files[base+"/releases/20261202-120000.json"] = []byte(`{"id":"20261202-120000","repo":"https://github.com/o/r","ref":"v2","created":2}`)
		w.fs.dirs[base+"/releases/20261202-120000"] = true
		w.fs.links[base+"/current"] = "releases/20261202-120000"
	}
	if w.kind != "static" {
		db := w.r.dbs[stageDBName(sStg)]
		db["users"] = "alice;bob;carol"
		db["newtable"] = "n"
		delete(db, "orders")
	}
}

func fullPush(w *stageWorld) map[string]any {
	extra := map[string]any{"files": true}
	if w.kind != "static" {
		env := map[string]string{}
		for k, v := range stageLiveVars {
			env[k] = v
		}
		env["FEATURE"] = "off"
		env["NEW_FLAG"] = "1"
		extra["env"], extra["env_names"] = env, []string{"FEATURE", "NEW_FLAG"}
		extra["database"] = "replace"
	}
	if w.kind == "php" {
		extra["keep"] = []string{"uploads"}
	}
	return extra
}

func TestPushPHPFilesAreSwappedAfterBackupsAndOnlyThePathsKeptStay(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	stgTree := treeOf(w.fs, webRoot+"/"+sStg)
	stgDB := dbCopy(w.r.dbs[stageDBName(sStg)])
	maintDuringSwap := false
	w.pfs.failRename = func(from, to string) bool {
		if from == webRoot+"/"+sLive+"/public" {
			maintDuringSwap = w.site(t, sLive).Maintenance
		}
		return false
	}
	liveDB := dbCopy(w.r.dbs[sLiveDB])
	res, err := w.call(SitePush, pushBody(w, map[string]any{"files": true, "keep": []string{"uploads"}}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	pub := treeOf(w.fs, webRoot+"/"+sLive+"/public")
	want := map[string]string{"index.php": "staging code", "new.php": "new file", "uploads/a.jpg": "live upload", "uploads/.htaccess": "x"}
	for k, v := range want {
		if pub[k] != v {
			t.Errorf("%s = %q, want %q", k, pub[k], v)
		}
	}
	for _, gone := range []string{"uploads/s.jpg", ".josjis-tmp-x", "app/config.php"} {
		if _, ok := pub[gone]; ok {
			t.Errorf("%s is on the live site", gone)
		}
	}
	if w.fs.files[webRoot+"/"+sLive+"/logs/x"] == nil {
		t.Error("only public/ is replaced")
	}
	if !maintDuringSwap || w.site(t, sLive).Maintenance {
		t.Errorf("maintenance mode: during the swap %v, after %v", maintDuringSwap, w.site(t, sLive).Maintenance)
	}
	// Backups first, marked pre-push; the database is not touched by a files push.
	bf := res["backup_files"].(string)
	if !strings.HasPrefix(bf, "site-"+sLive) || w.fs.files[backupDir+"/"+bf] == nil || res["backup_database"] != "" {
		t.Errorf("%v", res)
	}
	if !prePushProtected(w.e)[bf] {
		t.Error("the files backup is not marked pre-push")
	}
	if !sameMap(w.r.dbs[sLiveDB], liveDB) {
		t.Error("a files push changed the database")
	}
	// The previous files wait beside the site for an undo; nothing else is left over.
	lp := w.site(t, sLive).LastPush
	if lp == nil || !lp.Files || lp.Env || lp.Database || !lp.PrevTree || lp.Staging != sStg || lp.BackupFiles != bf {
		t.Fatalf("last push: %+v", lp)
	}
	prev := treeOf(w.fs, webRoot+"/.push-prev-"+sLive)
	if prev["index.php"] != "live code" || prev["app/config.php"] == "" {
		t.Errorf("previous files: %v", prev)
	}
	for k := range w.fs.files {
		if strings.HasPrefix(k, webRoot+"/.push") && !strings.HasPrefix(k, webRoot+"/.push-prev-") {
			t.Errorf("left %s", k)
		}
	}
	// The staging site is only read.
	if !sameMap(treeOf(w.fs, webRoot+"/"+sStg), stgTree) || !sameMap(w.r.dbs[stageDBName(sStg)], stgDB) {
		t.Error("the staging site changed")
	}
	// Staging files are read as the staging site's own user, live ones as the live site's.
	u := strings.Join(w.r.units, "\n")
	if !strings.Contains(u, "User="+siteUser(sStg)) || !strings.Contains(u, "User="+siteUser(sLive)) {
		t.Errorf("units: %s", u)
	}
	noPasswordOnACommandLine(t, w, sPass)
	if !res["undo_available"].(bool) {
		t.Error("undo is not available")
	}
}

func TestPushReplacesTheLiveDatabaseAfterAnEncryptedPrePushBackup(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	loadedInMaintenance := false
	w.r.onLoad = func(db string) {
		if db == sLiveDB {
			loadedInMaintenance = w.site(t, sLive).Maintenance
		}
	}
	liveBefore := dbCopy(w.r.dbs[sLiveDB])
	res, err := w.call(SitePush, pushBody(w, map[string]any{"database": "replace"}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if !loadedInMaintenance {
		t.Error("the database was replaced outside maintenance mode")
	}
	// Replace everything: the live-only table is gone, the staging tables are there.
	if !sameMap(w.r.dbs[sLiveDB], w.r.dbs[stageDBName(sStg)]) || w.r.dbs[sLiveDB]["orders"] != "" || w.r.dbs[sLiveDB]["newtable"] != "n" {
		t.Errorf("live db: %v", w.r.dbs[sLiveDB])
	}
	bd := res["backup_database"].(string)
	if !strings.HasPrefix(bd, "db-mariadb-"+sLiveDB+"-") || !prePushProtected(w.e)[bd] || res["backup_files"] != "" {
		t.Fatalf("%v", res)
	}
	// The backup is encrypted, and it holds the database as it was.
	raw := string(w.fs.files[backupDir+"/"+bd])
	if strings.Contains(raw, "orders") || strings.Contains(raw, "alice") {
		t.Error("the backup is not encrypted")
	}
	rd, c, err := openBackup(w.e, bd)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rd)
	c.Close()
	if !strings.Contains(string(b), "orders") || !strings.Contains(string(b), "DB\t"+sLiveDB) {
		t.Errorf("backup content: %q", b)
	}
	// Order: the backup before the first change; the wipe before the load.
	calls := w.r.calls
	bk, wipe, load := indexOf(calls, "--databases "+sLiveDB), indexOf(calls, "DROP TABLE IF EXISTS `"+sLiveDB+"`"), indexOf(calls, " --binary-mode --local-infile=0 "+sLiveDB)
	if !(bk >= 0 && bk < wipe && wipe < load) {
		t.Fatalf("order %d %d %d", bk, wipe, load)
	}
	lp := w.site(t, sLive).LastPush
	if lp == nil || !lp.Database || lp.BackupDB != bd || lp.DBName != sLiveDB || lp.DBEngine != "mariadb" || lp.Files {
		t.Errorf("last push: %+v", lp)
	}
	// Triggers and routines are never dumped.
	for _, c := range calls {
		if strings.HasPrefix(c, "stream "+mariadbDump) && strings.Contains(c, stageDBName(sStg)) && (!strings.Contains(c, "--skip-triggers") || strings.Contains(c, "--routines")) {
			t.Errorf("dump: %s", c)
		}
	}
	_ = liveBefore
}

func TestPushEnvironmentTakesOnlyTheTickedVariables(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	env := map[string]string{}
	for k, v := range stageLiveVars {
		env[k] = v
	}
	env["FEATURE"] = "off"
	env["NEW_FLAG"] = "1"
	liveDB := dbCopy(w.r.dbs[sLiveDB])
	before := treeOf(w.fs, webRoot+"/"+sLive+"/public")
	w.r.calls = nil
	res, err := w.call(SitePush, pushBody(w, map[string]any{"env": env, "env_names": []string{"FEATURE", "NEW_FLAG"}}))
	if err != nil {
		t.Fatal(err)
	}
	got := envFile(t, w, sLive)
	if got["FEATURE"] != "off" || got["NEW_FLAG"] != "1" || got["STRIPE_KEY"] != "sk_live_abc" || got["DATABASE_URL"] != stageLiveVars["DATABASE_URL"] || got["APP_ENV"] != "production" || len(got) != 6 {
		t.Errorf("env: %v", got)
	}
	if w.fs.modes[webRoot+"/"+sLive+"/shared/.env"] != 0o600 {
		t.Error("the environment file is not private")
	}
	// An environment push touches neither files nor database, takes no site backup and no maintenance mode.
	if !sameMap(treeOf(w.fs, webRoot+"/"+sLive+"/public"), before) || !sameMap(w.r.dbs[sLiveDB], liveDB) || res["backup_files"] != "" || res["backup_database"] != "" {
		t.Errorf("%v", res)
	}
	if indexOf(w.r.calls, "caddy validate") >= 0 && w.site(t, sLive).Maintenance {
		t.Error("maintenance mode")
	}
	for _, c := range w.r.calls {
		if strings.Contains(c, "maintenance") {
			t.Errorf("unexpected: %s", c)
		}
	}
	prev := string(w.fs.files[stageEnvPrev(sLive)])
	if prev != RenderEnv(stageLiveVars) || w.fs.modes[stageEnvPrev(sLive)] != 0o600 {
		t.Errorf("the old environment was not kept: %q", prev)
	}
	lp := w.site(t, sLive).LastPush
	if lp == nil || !lp.Env || !lp.EnvHad || lp.Files || lp.Database {
		t.Errorf("%+v", lp)
	}
	noPasswordOnACommandLine(t, w, "sk_live_abc", sPass)
}

func TestPushNeverCarriesLiveOnlyDatabaseOrStagingDatabaseVariables(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	newDB := stageDBName(sStg)
	env := map[string]string{"A": "1", "STRIPE_KEY": "sk_test", "DATABASE_URL": envFile(t, w, sStg)["DATABASE_URL"], "SNEAKY": "host=localhost dbname=" + newDB}
	for _, name := range []string{"STRIPE_KEY", "DATABASE_URL", "SNEAKY"} {
		before := snapshotLive(t, w)
		_, err := w.call(SitePush, pushBody(w, map[string]any{"env": env, "env_names": []string{"A", name}}))
		if err == nil || !strings.Contains(err.Error(), "never pushed") {
			t.Errorf("%s: %v", name, err)
		}
		if !before.same(snapshotLive(t, w)) {
			t.Errorf("%s: the live site changed", name)
		}
	}
	if indexOf(w.r.calls, "backup") >= 0 && w.fs.files[stageEnvPrev(sLive)] != nil {
		t.Error("something was written")
	}
}

func TestPushRefusals(t *testing.T) {
	env1 := map[string]string{"A": "1"}
	cases := []struct {
		name  string
		setup func(w *stageWorld)
		body  map[string]any
		want  string
	}{
		{"nothing chosen", nil, map[string]any{}, "choose what to push"},
		{"bad database mode", nil, map[string]any{"database": "truncate"}, "must be replace or schema"},
		{"schema without a token", nil, map[string]any{"database": "schema"}, "token of the plan"},
		{"a token without schema", nil, map[string]any{"database": "replace", "schema_token": strings.Repeat("a", 64)}, "token of the plan"},
		{"keep without files", nil, map[string]any{"env": env1, "env_names": []string{"A"}, "keep": []string{"uploads"}}, "keep applies"},
		{"keep traversal", nil, map[string]any{"files": true, "keep": []string{"../../etc"}}, "kept path"},
		{"keep absolute", nil, map[string]any{"files": true, "keep": []string{"/etc"}}, "kept path"},
		{"keep dotfile", nil, map[string]any{"files": true, "keep": []string{".git"}}, "kept path"},
		{"keep glob", nil, map[string]any{"files": true, "keep": []string{"up*"}}, "kept path"},
		{"keep option", nil, map[string]any{"files": true, "keep": []string{"--to-command=x"}}, "kept path"},
		{"keep twice", nil, map[string]any{"files": true, "keep": []string{"a", "a"}}, "kept path"},
		{"env without names", nil, map[string]any{"env": env1}, "tick the variables"},
		{"names without env", nil, map[string]any{"files": true, "env_names": []string{"A"}}, "only when an environment"},
		{"ticked without value", nil, map[string]any{"env": env1, "env_names": []string{"B"}}, "no value"},
		{"bad name", nil, map[string]any{"env": map[string]string{"a b": "1"}, "env_names": []string{"a b"}}, "not valid"},
		{"bad value", nil, map[string]any{"env": map[string]string{"A": "1\n2"}, "env_names": []string{"A"}}, "not valid"},
		{"not a copy", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.ReplaceAll(w.sitesJSON(), `"staging_of":"`+sLive+`",`, ""))
		}, map[string]any{"files": true}, "not recorded"},
		{"pushing live itself", nil, map[string]any{"domain": sLive, "files": true}, "not recorded"},
		{"unknown site", nil, map[string]any{"domain": "no.example.com", "files": true}, "not a site"},
		{"hostile domain", nil, map[string]any{"domain": "../x", "files": true}, "not valid"},
		{"wordpress", func(w *stageWorld) { w.fs.files[webRoot+"/"+sStg+"/public/wp-config.php"] = []byte("<?php") }, map[string]any{"files": true}, "WordPress"},
		{"live isolated", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"php_memory":256`, `"php_memory":256,"isolated":true`, 1))
		}, map[string]any{"files": true}, "isolated"},
		{"live in maintenance", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"php_memory":256`, `"php_memory":256,"maintenance":true`, 1))
		}, map[string]any{"files": true}, "maintenance mode"},
		{"kinds differ", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"domain":"`+sStg+`","kind":"php"`, `"domain":"`+sStg+`","kind":"static"`, 1))
		}, map[string]any{"files": true}, "same kind"},
		{"no database recorded", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"stage_db"`, `"x_stage_db"`, 1))
		}, map[string]any{"database": "replace"}, "no database is recorded"},
		{"live database gone from the list", func(w *stageWorld) {
			w.fs.files[databasesJSON] = []byte(`[]`)
		}, map[string]any{"database": "replace"}, "not a database created by the panel"},
		{"live database has a view", func(w *stageWorld) { w.r.objs = map[string][]string{sLiveDB: {"VIEW\tv\tx@localhost"}} }, map[string]any{"database": "replace"}, "view"},
		{"live database has a trigger", func(w *stageWorld) { w.r.objs = map[string][]string{sLiveDB: {"TRIGGER\tt\tx@localhost"}} }, map[string]any{"database": "replace"}, "trigger"},
		{"staging database has a routine", func(w *stageWorld) { w.r.objs = map[string][]string{stageDBName(sStg): {"PROCEDURE\tp\tx@localhost"}} }, map[string]any{"database": "replace"}, "procedure"},
		{"no space", func(w *stageWorld) { pushFreeSpace = func() (uint64, error) { return 1 << 20, nil } }, map[string]any{"files": true}, "free disk space"},
		{"unknown field", nil, map[string]any{"files": true, "live": "other.example.com"}, "not valid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, _ := stagedWorld(t, "php")
			changeStaging(w)
			if c.setup != nil {
				c.setup(w)
			}
			before := snapshotFS(w.fs)
			_, err := w.call(SitePush, pushBody(w, c.body))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v, want %q", err, c.want)
			}
			if snapshotFS(w.fs) != before {
				t.Error("a refused push changed files")
			}
		})
	}
	// One backup, restore, copy or push at a time.
	wl, _ := stagedWorld(t, "php")
	backupMu.Lock()
	_, err := wl.call(SitePush, pushBody(wl, map[string]any{"files": true}))
	backupMu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "is running") {
		t.Errorf("%v", err)
	}
	// A static site has no environment and no database; keep is for PHP.
	w, _ := stagedWorld(t, "static")
	for _, b := range []map[string]any{{"env": env1, "env_names": []string{"A"}}, {"database": "replace"}, {"files": true, "keep": []string{"x"}}} {
		if _, err := w.call(SitePush, pushBody(w, b)); err == nil {
			t.Errorf("static %v accepted", b)
		}
	}
}

// If the encrypted backup of the live database cannot be made, nothing changes.
func TestPushRefusesWhenTheDatabaseBackupFails(t *testing.T) {
	for _, on := range []string{"--databases " + sLiveDB, "stream " + systemdRun} { // the database backup, then the files backup
		w, _ := stagedWorld(t, "php")
		changeStaging(w)
		before := snapshotLive(t, w)
		stgDB := dbCopy(w.r.dbs[stageDBName(sStg)])
		w.r.failOn, w.r.failNth, w.r.seen = on, 0, 0
		_, err := w.call(SitePush, pushBody(w, map[string]any{"files": true, "database": "replace", "keep": []string{"uploads"}}))
		if err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
			t.Fatalf("%s: %v", on, err)
		}
		if !before.same(snapshotLive(t, w)) || !sameMap(w.r.dbs[stageDBName(sStg)], stgDB) {
			t.Errorf("%s: something changed", on)
		}
		noPushLeftovers(t, w)
		if indexOf(w.r.calls, "DROP TABLE IF EXISTS `"+sLiveDB+"`") >= 0 {
			t.Errorf("%s: the live database was touched", on)
		}
		if w.fs.files[stageEnvPrev(sLive)] != nil {
			t.Error("the environment was touched")
		}
	}
	// A backup that cannot be marked (kept) is no backup.
	w, _ := stagedWorld(t, "php")
	w.e.Files = &writeFailFS{FS: w.pfs, fail: func(p string) bool { return p == prePushPath }}
	before := snapshotLive(t, w)
	if _, err := w.call(SitePush, pushBody(w, map[string]any{"database": "replace"})); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("%v", err)
	}
	if !before.same(snapshotLive(t, w)) {
		t.Error("something changed")
	}
}

type failPoint struct {
	name string
	on   string
	nth  int
	// setup runs before the push, for failures that are not a command.
	setup func(w *stageWorld)
}

func TestPushFailureAtEveryStepPutsTheLiveSiteBack(t *testing.T) {
	points := []failPoint{
		{"staging files read", "stream " + systemdRun, 1, nil},
		{"staging files unpacked", "pipe " + tarBinary, 0, nil},
		{"live files kept: read", "stream " + systemdRun, 2, nil},
		{"live files kept: unpacked", "pipe " + tarBinary, 1, nil},
		{"files given to the site's user", "settree", 0, nil},
		{"maintenance on", "caddy validate", 0, nil},
		{"database wipe", "DROP TABLE", 0, nil},
		{"database dump of staging", "stream " + mariadbDump, 1, nil},
		{"database load", "pipe " + mariadbBin, 0, nil},
		{"swap: live files set aside", "", 0, func(w *stageWorld) {
			w.pfs.failRename = func(from, to string) bool { return from == webRoot+"/"+sLive+"/public" }
		}},
		{"swap: new files put in place", "", 0, func(w *stageWorld) {
			w.pfs.failRename = func(from, to string) bool {
				return to == webRoot+"/"+sLive+"/public" && strings.Contains(from, ".push-"+sLive)
			}
		}},
		{"environment written", "", 0, func(w *stageWorld) {
			n := 0
			w.e.Files = &writeFailFS{FS: w.pfs, fail: func(p string) bool {
				if p == webRoot+"/"+sLive+"/shared/.env" {
					n++
					return n == 1
				}
				return false
			}}
		}},
		{"old environment kept", "", 0, func(w *stageWorld) {
			w.e.Files = &writeFailFS{FS: w.pfs, fail: func(p string) bool { return p == stageEnvJournal(sLive) }}
		}},
		{"maintenance off", "caddy validate", 1, nil},
	}
	for _, f := range points {
		t.Run(f.name, func(t *testing.T) {
			w, _ := stagedWorld(t, "php")
			changeStaging(w)
			if f.setup != nil {
				f.setup(w)
			}
			before := snapshotLive(t, w)
			stgDB := dbCopy(w.r.dbs[stageDBName(sStg)])
			stgTree := treeOf(w.fs, webRoot+"/"+sStg)
			w.r.failOn, w.r.failNth, w.r.seen = f.on, f.nth, 0
			body := fullPush(w)
			_, err := w.call(SitePush, pushBody(w, body))
			if err == nil {
				t.Fatalf("the push succeeded although a step failed\n%s", strings.Join(w.r.calls, "\n"))
			}
			if !strings.Contains(err.Error(), "failed while") || strings.Contains(err.Error(), "Putting the live site back failed") {
				t.Fatalf("%v", err)
			}
			now := snapshotLive(t, w)
			if !before.same(now) {
				t.Errorf("the live site is not as it was:\nfiles %v\ndb %v\nenv %v\nlink %q maint %v last %s", sameMap(before.tree, now.tree), sameMap(before.db, now.db), sameMap(before.env, now.env), now.current, now.maintenance, now.lastPush)
			}
			noPushLeftovers(t, w)
			if !sameMap(w.r.dbs[stageDBName(sStg)], stgDB) || !sameMap(treeOf(w.fs, webRoot+"/"+sStg), stgTree) {
				t.Error("the staging site changed")
			}
			if !strings.Contains(err.Error(), "put back as it was") && !strings.Contains(err.Error(), "Nothing was changed") {
				t.Errorf("the message does not say what happened: %v", err)
			}
		})
	}
}

// When the way back fails too, the live site stays in maintenance mode and the
// error names the backups to restore.
func TestPushRollbackThatFailsLeavesMaintenanceModeAndNamesTheBackups(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	w.r.failOn, w.r.failNth = " --binary-mode --local-infile=0", 0
	// Every matching call fails from here: the load, and the restore of the backup.
	w.r.stuck = " --binary-mode --local-infile=0"
	_, err := w.call(SitePush, pushBody(w, fullPush(w)))
	if err == nil || !strings.Contains(err.Error(), "Putting the live site back failed") || !strings.Contains(err.Error(), "the database") {
		t.Fatalf("%v", err)
	}
	lp := w.site(t, sLive)
	if !lp.Maintenance {
		t.Error("the site was not left in maintenance mode")
	}
	for _, f := range []string{"site-" + sLive, "db-mariadb-" + sLiveDB} {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("the error does not name %s: %v", f, err)
		}
	}
	// The backups are kept and marked.
	if len(prePushProtected(w.e)) != 2 {
		t.Errorf("protected: %v", prePushProtected(w.e))
	}
}

func TestPushHoldsTheBackupLockAndSpansEveryStepInOneJob(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	locked := false
	w.r.onLoad = func(string) { locked = !backupMu.TryLock() }
	if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err != nil {
		t.Fatal(err)
	}
	if !locked {
		t.Error("a backup or restore could run during a push")
	}
	if !backupMu.TryLock() {
		t.Fatal("the lock was not released")
	}
	backupMu.Unlock()
}

func TestPushFullPHPThenUndoRestoresEverything(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	before := snapshotLive(t, w)
	if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	after := snapshotLive(t, w)
	if after.same(before) || after.db["newtable"] != "n" || envFile(t, w, sLive)["NEW_FLAG"] != "1" {
		t.Fatal("the push did not change the live site")
	}
	// New data arrives after the push.
	w.r.dbs[sLiveDB]["late"] = "written after the push"

	// Code and environment only: the database stays as it is.
	body := `{"domain":"` + sLive + `"}`
	res, err := w.call(SitePushUndo, body)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if res["result"] != "undone" || res["database"] != false {
		t.Fatalf("%v", res)
	}
	now := snapshotLive(t, w)
	if !sameMap(now.env, before.env) || now.tree["public/index.php"] != "live code" || now.tree["public/uploads/s.jpg"] != "" {
		t.Errorf("files or environment not back: %v %v", now.env, now.tree)
	}
	if now.db["late"] != "written after the push" || now.db["newtable"] != "n" {
		t.Errorf("a code-only undo touched the database: %v", now.db)
	}
	if lp := w.site(t, sLive).LastPush; lp == nil || !lp.Undone {
		t.Errorf("%+v", lp)
	}
	if w.site(t, sLive).Maintenance {
		t.Error("maintenance mode is still on")
	}
	if res["files_set_aside_at"] == nil || !strings.HasPrefix(res["files_set_aside_at"].(string), ".push-undone-"+sLive) {
		t.Errorf("%v", res)
	}
	// A second undo is refused.
	if _, err := w.call(SitePushUndo, body); err == nil || !strings.Contains(err.Error(), "no push to undo") {
		t.Errorf("%v", err)
	}
}

func TestPushUndoWithTheDatabaseNeedsAConfirmationAndRestoresTheBackup(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	before := snapshotLive(t, w)
	if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err != nil {
		t.Fatal(err)
	}
	w.r.dbs[sLiveDB]["late"] = "written after the push"
	pushed := snapshotLive(t, w)
	for _, body := range []string{
		`{"domain":"` + sLive + `","database":true}`,
		`{"domain":"` + sLive + `","database":true,"confirm":"other.example.com"}`,
		`{"domain":"` + sLive + `","database":true,"confirm":"` + sStg + `"}`,
		`{"domain":"` + sLive + `","confirm":"` + sLive + `"}`,
	} {
		if _, err := w.call(SitePushUndo, body); err == nil {
			t.Errorf("accepted %s", body)
		}
		if !pushed.same(snapshotLive(t, w)) {
			t.Errorf("%s changed the live site", body)
		}
	}
	res, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	now := snapshotLive(t, w)
	if !sameMap(now.db, before.db) || !sameMap(now.env, before.env) || now.tree["public/index.php"] != "live code" {
		t.Errorf("db %v env %v", now.db, now.env)
	}
	// What was on the live database at the time of the undo is kept, too.
	sb, _ := res["safety_backup"].(string)
	if !strings.HasPrefix(sb, "db-mariadb-"+sLiveDB) || !prePushProtected(w.e)[sb] {
		t.Fatalf("%v", res)
	}
	rd, c, _ := openBackup(w.e, sb)
	b, _ := io.ReadAll(rd)
	c.Close()
	if !strings.Contains(string(b), "late") {
		t.Error("the data written after the push is not in the safety backup")
	}
	// The database restore ran in maintenance mode.
	if w.site(t, sLive).Maintenance {
		t.Error("maintenance mode is still on")
	}
}

func TestPushUndoFallsBackToTheFilesBackup(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	if _, err := w.call(SitePush, pushBody(w, map[string]any{"files": true})); err != nil {
		t.Fatal(err)
	}
	_ = w.fs.RemoveAll(webRoot + "/.push-prev-" + sLive)
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if got := w.fs.files[webRoot+"/"+sLive+"/public/index.php"]; string(got) != "live code" {
		t.Errorf("index.php = %q", got)
	}
}

func TestPushUndoRefusals(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	for _, body := range []string{`{"domain":"` + sLive + `"}`, `{"domain":"nope.example.com"}`, `{"domain":"../x"}`, `{"domain":"` + sLive + `","other":1}`} {
		if _, err := w.call(SitePushUndo, body); err == nil {
			t.Errorf("accepted %s with nothing to undo", body)
		}
	}
	if _, err := w.call(SitePush, pushBody(w, map[string]any{"files": true})); err != nil {
		t.Fatal(err)
	}
	// The push did not replace the database: it cannot be restored.
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "did not replace the database") {
		t.Errorf("%v", err)
	}
	// Neither the previous files nor their backup are left.
	_ = w.fs.RemoveAll(webRoot + "/.push-prev-" + sLive)
	lp := w.site(t, sLive).LastPush
	delete(w.fs.files, backupDir+"/"+lp.BackupFiles)
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "neither") {
		t.Errorf("%v", err)
	}
	// The backup of the database is gone.
	w2, _ := stagedWorld(t, "php")
	changeStaging(w2)
	res, _ := w2.call(SitePush, pushBody(w2, map[string]any{"database": "replace"}))
	delete(w2.fs.files, backupDir+"/"+res["backup_database"].(string))
	if _, err := w2.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("%v", err)
	}
	// Undo and a running backup do not mix.
	backupMu.Lock()
	defer backupMu.Unlock()
	if _, err := w2.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "is running") {
		t.Errorf("%v", err)
	}
}

func TestPrePushBackupsOutliveTheNormalRetention(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	res, err := w.call(SitePush, pushBody(w, map[string]any{"database": "replace"}))
	if err != nil {
		t.Fatal(err)
	}
	pre := res["backup_database"].(string)
	// Ten more backups of the same database: the normal retention keeps seven.
	for i := 0; i < 10; i++ {
		if _, err := createBackupLocked(context.Background(), w.e, backupParams{Scope: "database", Engine: "mariadb", Name: sLiveDB}); err != nil {
			t.Fatal(err)
		}
	}
	if w.fs.files[backupDir+"/"+pre] == nil {
		t.Fatal("the pre-push backup was pruned by the normal retention")
	}
	n := 0
	for k := range w.fs.files {
		if strings.HasPrefix(k, backupDir+"/db-mariadb-"+sLiveDB) {
			n++
		}
	}
	if n != keepBackups+1 {
		t.Errorf("%d database backups kept, want %d (the normal ones and the pre-push one)", n, keepBackups+1)
	}
	list, _ := BackupList.Run(context.Background(), w.e, nil)
	var marked int
	for _, b := range list.(map[string]any)["backups"].([]BackupInfo) {
		if b.PrePush {
			marked++
			if b.File != pre {
				t.Errorf("marked %s", b.File)
			}
		}
	}
	if marked != 1 {
		t.Errorf("%d backups are listed as pre-push", marked)
	}
	// After a week the mark runs out and the backup is an ordinary one.
	base := w.e.Now
	w.e.Now = func() time.Time { return base().Add(8 * 24 * time.Hour) }
	for i := 0; i < 8; i++ {
		_, _ = createBackupLocked(context.Background(), w.e, backupParams{Scope: "database", Engine: "mariadb", Name: sLiveDB})
	}
	if w.fs.files[backupDir+"/"+pre] != nil {
		t.Error("an expired pre-push backup is kept for ever")
	}
	if got := loadPrePush(w.e); len(got) != 0 {
		t.Errorf("the record still lists %v", got)
	}
}

func TestMarkPrePushRefusesOtherNames(t *testing.T) {
	e, fs, _ := siteEnv()
	if markPrePush(e, "../../etc/passwd") == nil || markPrePush(e, "x") == nil {
		t.Error("an odd name was marked")
	}
	if fs.files[prePushPath] != nil {
		t.Error("written")
	}
}

// ---- static ----------------------------------------------------------------------

func TestPushStaticMakesANewReleaseAndKeepsTheLiveRobots(t *testing.T) {
	w, _ := stagedWorld(t, "static")
	changeStaging(w)
	before := snapshotLive(t, w)
	res, err := w.call(SitePush, pushBody(w, map[string]any{"files": true}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	cur, _ := w.fs.Readlink(webRoot + "/" + sLive + "/current")
	m := releaseLinkRe.FindStringSubmatch(cur)
	if m == nil || cur == before.current {
		t.Fatalf("current -> %q", cur)
	}
	rel := treeOf(w.fs, webRoot+"/"+sLive+"/releases/"+m[1])
	if rel["index.html"] != "new page" || rel["new.html"] != "another" || rel["css/site.css"] != "body{}" {
		t.Errorf("release: %v", rel)
	}
	if !strings.Contains(rel["robots.txt"], "Allow") || strings.Contains(rel["robots.txt"], "Disallow") {
		t.Errorf("the staging robots.txt reached live: %q", rel["robots.txt"])
	}
	// The old release is untouched and kept; a static switch is atomic, so no maintenance page.
	if treeOf(w.fs, webRoot+"/"+sLive+"/releases/20261101-100000")["index.html"] != "live page" {
		t.Error("the old release changed")
	}
	if w.site(t, sLive).Maintenance {
		t.Error("maintenance")
	}
	lp := w.site(t, sLive).LastPush
	if lp == nil || lp.PrevLink != "releases/20261101-100000" || lp.NewLink != cur || !lp.Files || res["backup_files"] == "" {
		t.Errorf("%+v %v", lp, res)
	}
	// Undo: the link goes back.
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err != nil {
		t.Fatal(err)
	}
	if back, _ := w.fs.Readlink(webRoot + "/" + sLive + "/current"); back != "releases/20261101-100000" {
		t.Errorf("current -> %q", back)
	}
	// And a deploy after the push makes undo refuse.
	w2, _ := stagedWorld(t, "static")
	changeStaging(w2)
	if _, err := w2.call(SitePush, pushBody(w2, map[string]any{"files": true})); err != nil {
		t.Fatal(err)
	}
	w2.fs.links[webRoot+"/"+sLive+"/current"] = "releases/20261203-000000"
	if _, err := w2.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "deployed again") {
		t.Errorf("%v", err)
	}
}

func TestPushStaticFailureRemovesTheNewReleaseAndKeepsTheLink(t *testing.T) {
	for _, f := range []failPoint{
		{"read", "stream " + tarBinary, 1, nil},
		{"unpack", "pipe " + tarBinary, 0, nil},
		{"chmod", "settree", 0, nil},
	} {
		t.Run(f.name, func(t *testing.T) {
			w, _ := stagedWorld(t, "static")
			changeStaging(w)
			before := snapshotLive(t, w)
			w.r.failOn, w.r.failNth, w.r.seen = f.on, f.nth, 0
			if _, err := w.call(SitePush, pushBody(w, map[string]any{"files": true})); err == nil {
				t.Fatal("succeeded")
			}
			if !before.same(snapshotLive(t, w)) {
				t.Error("the live site changed")
			}
		})
	}
	// The link cannot be switched.
	w, _ := stagedWorld(t, "static")
	changeStaging(w)
	before := snapshotLive(t, w)
	w.e.Files = &symlinkFailFS{FS: w.pfs, fail: func(link string) bool { return link == webRoot+"/"+sLive+"/current" }}
	if _, err := w.call(SitePush, pushBody(w, map[string]any{"files": true})); err == nil {
		t.Fatal("succeeded")
	}
	if !before.same(snapshotLive(t, w)) {
		t.Error("the live site changed")
	}
}

type symlinkFailFS struct {
	FS
	fail func(link string) bool
}

func (f *symlinkFailFS) Symlink(target, link string) error {
	if f.fail != nil && f.fail(link) {
		return errors.New("boom")
	}
	return f.FS.Symlink(target, link)
}

// ---- apps: the tested release is promoted ----------------------------------------

func TestPushAppPromotesTheTestedReleaseAndChecksItAnswers(t *testing.T) {
	w, _ := stagedWorld(t, "app")
	changeStaging(w)
	stgRelease := treeOf(w.fs, webRoot+"/"+sStg+"/releases/20261202-120000")
	before := snapshotLive(t, w)
	inMaintenance := false
	w.r.onLoad = func(db string) {
		if db == sLiveDB {
			inMaintenance = w.site(t, sLive).Maintenance
		}
	}
	w.r.calls = nil
	_, err := w.call(SitePush, pushBody(w, fullPush(w)))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	cur, _ := w.fs.Readlink(webRoot + "/" + sLive + "/current")
	m := releaseLinkRe.FindStringSubmatch(cur)
	if m == nil || cur == before.current || m[1] == "20261202-120000" {
		t.Fatalf("current -> %q", cur)
	}
	// Byte for byte what was tested; nothing was rebuilt or downloaded.
	if got := treeOf(w.fs, webRoot+"/"+sLive+"/releases/"+m[1]); !sameMap(got, stgRelease) {
		t.Errorf("the promoted release differs from the tested one: %v", got)
	}
	if !strings.Contains(string(w.fs.files[webRoot+"/"+sLive+"/releases/"+m[1]+".json"]), `"ref":"v2"`) {
		t.Error("the release's origin was not kept")
	}
	if treeOf(w.fs, webRoot+"/"+sLive+"/releases/20261101-100000")["app/wsgi.py"] != "live app" {
		t.Error("the previous release changed")
	}
	// Restart, then a health check on the live port; workers restart too.
	rs, hc := indexOf(w.r.calls, "restart -- "+appUnit(sLive)), indexOf(w.r.calls, "http://127.0.0.1:5001/")
	if rs < 0 || hc < rs {
		t.Errorf("restart %d, health %d", rs, hc)
	}
	if indexOf(w.r.calls, "restart -- "+procUnit("bbbb2222")) < hc {
		t.Error("the live workers were not restarted after the app answered")
	}
	if indexOf(w.r.calls, "restart -- "+appUnit(sStg)) >= 0 {
		t.Error("the staging app was restarted")
	}
	if !inMaintenance {
		t.Error("the database was replaced outside maintenance mode")
	}
	if got := envFile(t, w, sLive); got["FEATURE"] != "off" || got["NEW_FLAG"] != "1" || got["STRIPE_KEY"] != "sk_live_abc" {
		t.Errorf("env %v", got)
	}
	lp := w.site(t, sLive).LastPush
	if lp == nil || lp.PrevLink != "releases/20261101-100000" || lp.NewLink != cur || !lp.Files || !lp.Env || !lp.Database {
		t.Errorf("%+v", lp)
	}
	if w.site(t, sLive).Maintenance {
		t.Error("maintenance mode is still on")
	}
	// Undo: the old release runs again with the old environment.
	w.r.calls = nil
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if back, _ := w.fs.Readlink(webRoot + "/" + sLive + "/current"); back != "releases/20261101-100000" {
		t.Errorf("current -> %q", back)
	}
	if !sameMap(envFile(t, w, sLive), before.env) || indexOf(w.r.calls, "restart -- "+appUnit(sLive)) < 0 {
		t.Error("the environment or the app was not put back")
	}
}

func TestPushAppThatDoesNotStartIsRolledBack(t *testing.T) {
	for _, mode := range []string{"unit fails", "no answer"} {
		t.Run(mode, func(t *testing.T) {
			w, _ := stagedWorld(t, "app")
			changeStaging(w)
			before := snapshotLive(t, w)
			stgDB := dbCopy(w.r.dbs[stageDBName(sStg)])
			w.r.unhealthy = true
			_, err := w.call(SitePush, pushBody(w, fullPush(w)))
			if err == nil || !strings.Contains(err.Error(), "did not start or did not answer") || !strings.Contains(err.Error(), "put back as it was") {
				t.Fatalf("%v", err)
			}
			w.r.unhealthy = false
			if !before.same(snapshotLive(t, w)) {
				t.Errorf("the live site is not as it was: %+v", snapshotLive(t, w).current)
			}
			// The old app is started again.
			restarts := 0
			for _, c := range w.r.calls {
				if strings.Contains(c, "restart -- "+appUnit(sLive)) {
					restarts++
				}
			}
			if restarts != 2 {
				t.Errorf("the live app was restarted %d times, want 2 (new release, then the old one)", restarts)
			}
			if !sameMap(w.r.dbs[stageDBName(sStg)], stgDB) {
				t.Error("staging changed")
			}
			for k := range w.fs.files {
				if strings.Contains(k, webRoot+"/"+sLive+"/releases/2026120") {
					t.Errorf("the failed release is left: %s", k)
				}
			}
		})
	}
}

func TestPushAppFailureAtEveryStepPutsTheLiveAppBack(t *testing.T) {
	points := []failPoint{
		{"release read", "stream " + tarBinary, 0, nil},
		{"release unpacked", "pipe " + tarBinary, 0, nil},
		{"release made readable", "settree", 0, nil},
		{"maintenance on", "caddy validate", 0, nil},
		{"database wipe", "DROP TABLE", 0, nil},
		{"database load", "pipe " + mariadbBin, 0, nil},
		{"link switched", "", 0, func(w *stageWorld) {
			w.e.Files = &symlinkFailFS{FS: w.pfs, fail: func(l string) bool { return l == webRoot+"/"+sLive+"/current" }}
		}},
		{"environment written", "", 0, func(w *stageWorld) {
			n := 0
			w.e.Files = &writeFailFS{FS: w.pfs, fail: func(p string) bool {
				if p == webRoot+"/"+sLive+"/shared/.env" {
					n++
					return n == 1
				}
				return false
			}}
		}},
		{"restart", "restart -- " + appUnit(sLive), 0, nil},
		{"maintenance off", "caddy validate", 1, nil},
	}
	for _, f := range points {
		t.Run(f.name, func(t *testing.T) {
			w, _ := stagedWorld(t, "app")
			changeStaging(w)
			if f.setup != nil {
				f.setup(w)
			}
			before := snapshotLive(t, w)
			w.r.failOn, w.r.failNth, w.r.seen = f.on, f.nth, 0
			if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err == nil || strings.Contains(err.Error(), "Putting the live site back failed") {
				t.Fatalf("%v", err)
			}
			if now := snapshotLive(t, w); !before.same(now) {
				t.Errorf("the live app is not as it was: link %q, env %v, db %v", now.current, now.env, now.db)
			}
			for k := range w.fs.files {
				if strings.Contains(k, webRoot+"/"+sLive+"/releases/2026120") {
					t.Errorf("the failed release is left: %s", k)
				}
			}
		})
	}
}

func TestPushAppUndoRefusesAfterAnotherDeploy(t *testing.T) {
	w, _ := stagedWorld(t, "app")
	changeStaging(w)
	if _, err := w.call(SitePush, pushBody(w, map[string]any{"files": true})); err != nil {
		t.Fatal(err)
	}
	w.fs.links[webRoot+"/"+sLive+"/current"] = "releases/20261210-000000"
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "deployed again") {
		t.Errorf("%v", err)
	}
	// The previous release was pruned.
	w2, _ := stagedWorld(t, "app")
	changeStaging(w2)
	if _, err := w2.call(SitePush, pushBody(w2, map[string]any{"files": true})); err != nil {
		t.Fatal(err)
	}
	_ = w2.fs.RemoveAll(webRoot + "/" + sLive + "/releases/20261101-100000")
	if _, err := w2.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("%v", err)
	}
}

func TestHealthCheckAcceptsAnyAnswerBelow500(t *testing.T) {
	for code, ok := range map[string]bool{"200": true, "302": true, "404": true, "499": true, "500": false, "502": false, "000": false, "": false} {
		w := newStageWorld(t, "app")
		r := runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			if bin == systemctl {
				return []byte("active\n"), nil
			}
			if bin == systemdRun && strings.Contains(strings.Join(args, " "), curlBin) {
				return []byte(code), nil
			}
			return w.r.Run(ctx, bin, args...)
		})
		w.e.Run = r
		err := appHealthy(context.Background(), w.e, Site{Domain: sLive, Kind: "app", Port: 5001})
		if (err == nil) != ok {
			t.Errorf("%q: %v", code, err)
		}
	}
	// The probe runs as an unprivileged user in a throwaway unit, to the loopback port only.
	w := newStageWorld(t, "app")
	_ = appHealthy(context.Background(), w.e, Site{Domain: sLive, Kind: "app", Port: 5001})
	var probe string
	for _, c := range w.r.calls {
		if strings.Contains(c, curlBin) {
			probe = c
		}
	}
	for _, want := range []string{"--property=User=65534", "--property=NoNewPrivileges=yes", "http://127.0.0.1:5001/", "--max-time 5"} {
		if !strings.Contains(probe, want) {
			t.Errorf("probe %q lacks %q", probe, want)
		}
	}
}

func TestStagePushParamsValidate(t *testing.T) {
	for _, p := range []stagePushParams{
		{Domain: "a.example.com", Files: true},
		{Domain: "a.example.com", Database: "replace"},
		{Domain: "a.example.com", Env: map[string]string{"A": "1"}, EnvNames: []string{"A"}},
		{Domain: "a.example.com", Files: true, Keep: []string{"uploads", "storage/app"}},
	} {
		if err := p.validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	long := strings.Repeat("a", 201)
	for _, p := range []stagePushParams{
		{Domain: "A.example.com", Files: true},
		{Domain: "a.example.com"},
		{Domain: "a.example.com", Files: true, Keep: []string{long}},
		{Domain: "a.example.com", Files: true, Keep: make([]string, 11)},
		{Domain: "a.example.com", Files: true, Keep: []string{"a/"}},
		{Domain: "a.example.com", Files: true, Keep: []string{"a/../b"}},
		{Domain: "a.example.com", Files: true, Keep: []string{"a/.hidden"}},
		{Domain: "a.example.com", Files: true, Keep: []string{"a b"}},
		{Domain: "a.example.com", Files: true, Keep: []string{"a\nb"}},
	} {
		if p.validate() == nil {
			t.Errorf("%+v accepted", p)
		}
	}
}

var _ = fmt.Sprint

// ---- PostgreSQL ------------------------------------------------------------------

func pgStagedWorld(t *testing.T) *stageWorld {
	t.Helper()
	w := newStageWorld(t, "php")
	vars := map[string]string{"APP_ENV": "production", "DATABASE_URL": "postgresql://pgdb:pgpass12345@localhost:5432/pgdb"}
	w.fs.files[webRoot+"/"+sLive+"/shared/.env"] = []byte(RenderEnv(vars))
	body := stageBody("php", map[string]any{"database": map[string]string{"engine": "postgresql", "name": "pgdb"}, "db_vars": map[string]string{"url": "DATABASE_URL"}, "vars": vars, "live_only": nil})
	if _, err := w.call(SiteStage, body); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	w.r.pg[stageDBName(sStg)]["accounts"] = "acct1;acct2"
	w.r.pg[stageDBName(sStg)]["extra"] = "x"
	return w
}

func TestPushReplacesAPostgreSQLDatabaseAsItsOwnRoleAndUndoRestoresIt(t *testing.T) {
	w := pgStagedWorld(t)
	w.r.pgRole = nil
	w.r.calls = nil
	res, err := w.call(SitePush, pushBody(w, map[string]any{"database": "replace"}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if w.r.pg["pgdb"]["accounts"] != "acct1;acct2" || w.r.pg["pgdb"]["extra"] != "x" {
		t.Errorf("live: %v", w.r.pg["pgdb"])
	}
	if len(w.r.pgRole) != 1 || w.r.pgRole[0] != "SET ROLE pgdb;" {
		t.Errorf("roles %v", w.r.pgRole)
	}
	// The live database is emptied (everything its role owns) before it is filled, after the backup.
	wipe, bk, load := indexOf(w.r.calls, "psql \\connect pgdb\nDROP OWNED BY pgdb;"), indexOf(w.r.calls, pgDump+" --no-owner --clean --if-exists pgdb"), indexOf(w.r.calls, "pipe "+systemdRun)
	if !(bk >= 0 && bk < wipe && wipe < load) {
		t.Fatalf("order backup %d, wipe %d, load %d\n%s", bk, wipe, load, strings.Join(w.r.calls, "\n"))
	}
	if !strings.HasPrefix(res["backup_database"].(string), "db-postgresql-pgdb-") {
		t.Errorf("%v", res)
	}
	w.r.pg["pgdb"]["late"] = "after"
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if w.r.pg["pgdb"]["accounts"] != "acct1" || w.r.pg["pgdb"]["extra"] != "" || w.r.pg["pgdb"]["late"] != "" {
		t.Errorf("after undo: %v", w.r.pg["pgdb"])
	}
	if got := w.r.pgRole[len(w.r.pgRole)-1]; got != "SET ROLE pgdb;" {
		t.Errorf("the restore did not run as the database's role: %q", got)
	}
}

func TestPushOfAPostgreSQLDatabaseRollsBackWhenTheLoadFails(t *testing.T) {
	w := pgStagedWorld(t)
	before := dbCopy(w.r.pg["pgdb"])
	w.r.failOn, w.r.failNth, w.r.seen = "pipe "+systemdRun, 0, 0 // the first load into the live database
	_, err := w.call(SitePush, pushBody(w, map[string]any{"database": "replace"}))
	if err == nil || !strings.Contains(err.Error(), "put back as it was") {
		t.Fatalf("%v", err)
	}
	if !sameMap(w.r.pg["pgdb"], before) || w.site(t, sLive).Maintenance {
		t.Errorf("live: %v", w.r.pg["pgdb"])
	}
}
