package actions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// A fake server for staging copies and pushes of static, PHP and app sites: the
// tar, MariaDB and WP-less machinery of pushRunner (wppush_test.go), plus
// PostgreSQL, systemctl and the HTTP health check. With it a copy, a push, a
// failure at any step, the rollback and the undo can be checked end to end.

const (
	sLive   = "shop.example.com"
	sStg    = "stg-shop.example.com"
	sLiveDB = "shopdb"
	sPass   = "livepass12345"
)

var dropDBRe = regexp.MustCompile("DROP DATABASE IF EXISTS `([^`]+)`;")

type stageRunner struct {
	*pushRunner
	// pg are PostgreSQL databases as tables of text.
	pg map[string]map[string]string
	// unhealthy makes the systemd unit fail and the app not answer.
	unhealthy bool
	// onLoad runs when a database is loaded (before the data is stored).
	onLoad func(db string)
	// pgRole is the role every PostgreSQL load asked to run as.
	pgRole []string
	// stuck makes every piped command that contains it fail.
	stuck string
}

func (r *stageRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func has(args []string, s string) bool { return slicesContains(args, s) }

func (r *stageRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	switch {
	case bin == dpkgQuery:
		return []byte("php-fpm ii  2:8.4\nphp-cli ii  2:8.4\ncurl ii  8.14\nmariadb-server ii  1:11.8\npostgresql ii  16\npython3 ii  3.12\ngunicorn ii  23\nnodejs ii  20\n"), nil
	case bin == systemctl && len(args) > 0 && args[0] == "is-active":
		if err := r.log(bin + " " + strings.Join(args, " ")); err != nil {
			return nil, err
		}
		if r.unhealthy {
			return []byte("failed\n"), errors.New("inactive")
		}
		return []byte("active\n"), nil
	case bin == systemdRun && has(args, curlBin):
		if err := r.log("curl " + strings.Join(args, " ")); err != nil {
			return nil, err
		}
		if r.unhealthy {
			return []byte("502"), nil
		}
		return []byte("200"), nil
	case bin == systemdRun && has(args, psqlBin):
		c := "psql " + string(in)
		if err := r.log(c); err != nil {
			return nil, err
		}
		if _, after, ok := strings.Cut(string(in), "DROP OWNED BY "); ok {
			delete(r.pg, strings.TrimSuffix(strings.SplitN(after, "\n", 2)[0], ";"))
			// the next line is the \connect of the same database
		}
		return nil, nil
	}
	out, err := r.pushRunner.RunInput(ctx, bin, in, args...)
	if err == nil && bin == mariadbBin && strings.Contains(string(in), "DROP DATABASE IF EXISTS `") {
		for _, m := range dropDBRe.FindAllStringSubmatch(string(in), -1) {
			delete(r.dbs, m[1])
		}
	}
	if err == nil && bin == mariadbBin && strings.Contains(string(in), "DROP TABLE") {
		for _, m := range dropRe.FindAllStringSubmatch(string(in), -1) {
			if m[1] == "TABLE" {
				delete(r.dbs[m[2]], m[3])
			}
		}
	}
	return out, err
}

func (r *stageRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	if bin == systemdRun && has(args, pgDump) {
		if err := r.log("stream " + bin + " " + strings.Join(args, " ")); err != nil {
			return err
		}
		db := args[len(args)-1]
		var names []string
		for t := range r.pg[db] {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			fmt.Fprintf(w, "T\t%s\t%s\n", t, base64.StdEncoding.EncodeToString([]byte(r.pg[db][t])))
		}
		return nil
	}
	return r.pushRunner.RunStream(ctx, bin, w, args...)
}

func (r *stageRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	if r.stuck != "" && strings.Contains("pipe "+bin+" "+strings.Join(args, " "), r.stuck) {
		_, _ = io.Copy(io.Discard, in)
		return errors.New("stuck")
	}
	if bin == systemdRun && has(args, psqlBin) {
		b, _ := io.ReadAll(in)
		if err := r.log("pipe " + bin + " " + strings.Join(args, " ")); err != nil {
			return err
		}
		db := args[len(args)-1]
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		first := true
		for sc.Scan() {
			l := sc.Text()
			if first {
				first = false
				r.pgRole = append(r.pgRole, l)
				if l != "SET ROLE "+db+";" {
					return errors.New("the load does not start as the database's role")
				}
				if r.onLoad != nil {
					r.onLoad(db)
				}
				continue
			}
			if f := strings.Split(l, "\t"); f[0] == "T" {
				data, _ := base64.StdEncoding.DecodeString(f[2])
				if r.pg[db] == nil {
					r.pg[db] = map[string]string{}
				}
				r.pg[db][f[1]] = string(data)
			}
		}
		return nil
	}
	if bin == mariadbBin && r.onLoad != nil && len(args) > 0 {
		r.onLoad(args[len(args)-1])
	}
	return r.pushRunner.RunPipe(ctx, bin, in, args...)
}

type stageWorld struct {
	e     *Env
	fs    *memFS
	pfs   *pushFS
	r     *stageRunner
	sites *memSites
	kind  string
}

var stageLiveVars = map[string]string{
	"APP_ENV":      "production",
	"DATABASE_URL": "mysql://" + sLiveDB + ":" + sPass + "@localhost/" + sLiveDB,
	"BASE_URL":     "https://" + sLive,
	"STRIPE_KEY":   "sk_live_abc",
	"FEATURE":      "on",
}

func stageNow() func() time.Time {
	n := 0
	return func() time.Time { n++; return time.Date(2026, 12, 2, 10, 0, n, 0, time.UTC) }
}

// newStageWorld is a server with one live site of a kind (and one unrelated PHP
// site), with files, an environment, a MariaDB database, a task and a process.
func newStageWorld(t *testing.T, kind string) *stageWorld {
	t.Helper()
	e, mfs, _ := wpEnv(true)
	base := webRoot + "/" + sLive
	put := func(k, v string) {
		mfs.files[k] = []byte(v)
		for d := path.Dir(k); d != webRoot && d != "/"; d = path.Dir(d) {
			mfs.dirs[d] = true
		}
	}
	site := `{"domain":"` + sLive + `","kind":"` + kind + `"`
	switch kind {
	case "php":
		put(base+"/public/index.php", "live code")
		put(base+"/public/uploads/a.jpg", "live upload")
		put(base+"/public/uploads/.htaccess", "x")
		put(base+"/public/app/config.php", "<?php return ['x'=>1];")
		put(base+"/public/.josjis-readonly", "1\n")
		put(base+"/public/.maintenance", "stale")
		put(base+"/logs/x", "log")
		site += `,"php_memory":256`
	case "static":
		put(base+"/releases/20261101-100000/index.html", "live page")
		put(base+"/releases/20261101-100000/robots.txt", "User-agent: *\nAllow: /\n")
		put(base+"/releases/20261101-100000/css/site.css", "body{}")
		mfs.links[base+"/current"] = "releases/20261101-100000"
	case "app":
		put(base+"/releases/20261101-100000/app/wsgi.py", "live app")
		put(base+"/releases/20261101-100000.json", `{"id":"20261101-100000","repo":"https://github.com/o/r","ref":"main","created":1}`)
		put(base+"/data/x.sqlite", "data")
		mfs.links[base+"/current"] = "releases/20261101-100000"
		site += `,"port":5001,"runtime":"python","entry":"app.wsgi:application"`
	}
	site += `}`
	mfs.files[sitesPath] = []byte(`[` + site + `,{"domain":"other.example.com","kind":"php"}]`)
	mfs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"` + sLiveDB + `","user":"` + sLiveDB + `","created":1},{"engine":"postgresql","name":"pgdb","user":"pgdb","created":1}]`)
	if kind != "static" {
		put(base+"/shared/.env", RenderEnv(stageLiveVars))
	}
	r := &stageRunner{pushRunner: &pushRunner{fs: mfs,
		dbs:  map[string]map[string]string{sLiveDB: {"users": "alice;bob", "orders": "o1;o2"}},
		opts: map[string]map[string]string{}}, pg: map[string]map[string]string{"pgdb": {"accounts": "acct1"}}}
	pfs := &pushFS{memFS: mfs, r: r.pushRunner}
	sites := &memSites{fs: mfs, r: r.pushRunner}
	e.Run, e.Files, e.Sites = r, pfs, sites
	e.Now = stageNow()
	old, oldSleep := pushFreeSpace, stageSleep
	pushFreeSpace = func() (uint64, error) { return 1 << 40, nil }
	stageSleep = func(time.Duration) {}
	oldCost := accessBcryptCost
	accessBcryptCost = bcrypt.MinCost
	t.Cleanup(func() { pushFreeSpace, stageSleep, accessBcryptCost = old, oldSleep, oldCost })
	w := &stageWorld{e: e, fs: mfs, pfs: pfs, r: r, sites: sites, kind: kind}
	if kind != "static" {
		jb, _ := json.Marshal([]CronJob{{ID: "aaaa1111", Domain: sLive, Name: "Nightly", Kind: "php", Script: "cron/n.php", Schedule: Schedule{Every: "daily", Hour: 3}, Timeout: 60, Enabled: true}})
		mfs.files[cronJobsPath] = jb
		pb, _ := json.Marshal([]Proc{{ID: "bbbb2222", Domain: sLive, Name: "Queue", Script: "workers/q.php", Memory: 128, Enabled: true}})
		if kind == "app" {
			pb, _ = json.Marshal([]Proc{{ID: "bbbb2222", Domain: sLive, Name: "Queue", Script: "workers/q.py", Memory: 128, Enabled: true}})
			mfs.files[cronJobsPath] = nil
			delete(mfs.files, cronJobsPath)
		}
		mfs.files[procsPath] = pb
	}
	return w
}

func (w *stageWorld) site(t *testing.T, domain string) Site {
	t.Helper()
	s, err := stageFind(w.e, domain)
	if err != nil {
		t.Fatalf("%s: %v", domain, err)
	}
	return s
}

func (w *stageWorld) sitesJSON() string { return string(w.fs.files[sitesPath]) }

func (w *stageWorld) call(d *Def, body string) (map[string]any, error) {
	res, err := d.Run(context.Background(), w.e, json.RawMessage(body))
	if err != nil {
		return nil, err
	}
	b, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m, nil
}

func stageBody(kind string, extra map[string]any) string {
	m := map[string]any{"domain": sLive, "target": sStg}
	if kind != "static" {
		vars := map[string]string{}
		for k, v := range stageLiveVars {
			if k != "STRIPE_KEY" {
				vars[k] = v
			}
		}
		vars["BASE_URL"] = "https://" + sStg
		m["vars"], m["live_only"] = vars, []string{"STRIPE_KEY"}
	}
	for k, v := range extra {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func withDB(extra map[string]any) map[string]any {
	out := map[string]any{"database": map[string]string{"engine": "mariadb", "name": sLiveDB}, "db_vars": map[string]string{"url": "DATABASE_URL"}}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// stagedWorld is a world in which the staging copy has been made.
func stagedWorld(t *testing.T, kind string) (*stageWorld, map[string]any) {
	t.Helper()
	w := newStageWorld(t, kind)
	extra := map[string]any{}
	if kind != "static" {
		extra = withDB(nil)
	}
	res, err := w.call(SiteStage, stageBody(kind, extra))
	if err != nil {
		t.Fatalf("stage: %v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	return w, res
}

func envFile(t *testing.T, w *stageWorld, domain string) map[string]string {
	t.Helper()
	b, ok := w.fs.files[webRoot+"/"+domain+"/shared/.env"]
	if !ok {
		return nil
	}
	out := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, _ := strings.Cut(l, "=")
		out[k] = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(strings.Trim(v, `"`))
	}
	return out
}

func noPasswordOnACommandLine(t *testing.T, w *stageWorld, secrets ...string) {
	t.Helper()
	for _, c := range w.r.calls {
		for _, s := range secrets {
			if s != "" && strings.Contains(c, s) && !strings.Contains(c, "<<<") && !strings.HasPrefix(c, "psql ") {
				t.Errorf("a secret is on a command line: %s", c)
			}
		}
	}
}

// ---- site.stage -----------------------------------------------------------------

func TestStagePHPCopiesFilesEnvironmentAndDatabase(t *testing.T) {
	w := newStageWorld(t, "php")
	liveTree := treeOf(w.fs, webRoot+"/"+sLive)
	liveDB := dbCopy(w.r.dbs[sLiveDB])
	res, err := w.call(SiteStage, stageBody("php", withDB(nil)))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	if res["domain"] != sStg || res["kind"] != "php" || res["protected"] != true || res["user"] != "staging" {
		t.Fatalf("%v", res)
	}
	stg := w.site(t, sStg)
	if stg.StagingOf != sLive || stg.Egress != "smtp" || stg.PHPMemory != 256 || stg.PageCache || stg.RedisCache {
		t.Errorf("the copy's record: %+v", stg)
	}
	// The copy is hidden from search engines and protected by the password shown once.
	a := stg.Access
	if a == nil || !a.NoIndex || a.Auth == nil || len(a.Auth.Users) != 1 || a.Auth.Users[0].Name != "staging" {
		t.Fatalf("access: %+v", a)
	}
	pw, _ := res["password"].(string)
	if len(pw) < 12 || bcrypt.CompareHashAndPassword([]byte(a.Auth.Users[0].Hash), []byte(pw)) != nil {
		t.Error("the shown password does not open the copy")
	}
	if strings.Contains(w.sitesJSON(), pw) {
		t.Error("the password is stored in clear")
	}
	if !strings.Contains(string(w.fs.files["/etc/caddy/Caddyfile"]), "X-Robots-Tag") {
		t.Error("the copy does not send X-Robots-Tag")
	}
	// Files: the live public/ without the panel's markers.
	pub := treeOf(w.fs, webRoot+"/"+sStg+"/public")
	if pub["index.php"] != "live code" || pub["uploads/a.jpg"] != "live upload" || pub["app/config.php"] == "" {
		t.Errorf("files: %v", pub)
	}
	for _, gone := range []string{".josjis-readonly", ".maintenance"} {
		if _, ok := pub[gone]; ok {
			t.Errorf("%s was copied", gone)
		}
	}
	// Database: a new one, its own name, user and password, in the copy's environment only.
	newDB := stageDBName(sStg)
	if res["database"] != newDB || !sameMap(w.r.dbs[newDB], liveDB) {
		t.Errorf("database %v: %v", res["database"], w.r.dbs[newDB])
	}
	if stg.StageDB == nil || stg.StageDB.Live != sLiveDB || stg.StageDB.Staging != newDB || stg.StageDB.Vars.URL != "DATABASE_URL" {
		t.Errorf("pair: %+v", stg.StageDB)
	}
	if !strings.Contains(string(w.fs.files[databasesJSON]), `"name":"`+newDB+`"`) {
		t.Error("the new database is not recorded")
	}
	ev := envFile(t, w, sStg)
	if !strings.HasPrefix(ev["DATABASE_URL"], "mysql://"+newDB+":") || !strings.HasSuffix(ev["DATABASE_URL"], "@localhost/"+newDB) || strings.Contains(ev["DATABASE_URL"], sLiveDB) || strings.Contains(ev["DATABASE_URL"], sPass) {
		t.Errorf("DATABASE_URL: %q", ev["DATABASE_URL"])
	}
	if ev["APP_ENV"] != "production" || ev["BASE_URL"] != "https://"+sStg || ev["FEATURE"] != "on" {
		t.Errorf("env: %v", ev)
	}
	if _, ok := ev["STRIPE_KEY"]; ok || len(stg.StageLiveOnly) != 1 || stg.StageLiveOnly[0] != "STRIPE_KEY" {
		t.Errorf("a live-only variable was copied: %v %v", ev, stg.StageLiveOnly)
	}
	if w.fs.modes[webRoot+"/"+sStg+"/shared/.env"] != 0o600 {
		t.Errorf("env mode %v", w.fs.modes[webRoot+"/"+sStg+"/shared/.env"])
	}
	env2, _ := res["env"].(map[string]any)
	if env2["DATABASE_URL"] != ev["DATABASE_URL"] || len(env2) != len(ev) {
		t.Errorf("the result's env differs from the file: %v", env2)
	}
	// Tasks and processes are copied switched off, and not started.
	var copied int
	for _, j := range loadJobs(w.e) {
		if j.Domain == sStg {
			copied++
			if j.Enabled || j.Script != "cron/n.php" || j.ID == "aaaa1111" {
				t.Errorf("task: %+v", j)
			}
		}
	}
	for _, p := range loadProcs(w.e) {
		if p.Domain == sStg {
			copied++
			if p.Enabled || p.Script != "workers/q.php" || p.ID == "bbbb2222" {
				t.Errorf("process: %+v", p)
			}
		}
	}
	if copied != 2 || res["tasks"] != float64(1) || res["processes"] != float64(1) {
		t.Errorf("copied %d: %v", copied, res)
	}
	for _, c := range w.r.calls {
		if strings.Contains(c, "enable --now") && strings.Contains(c, "josjis-job-") || strings.Contains(c, "start -- josjis-proc") || strings.Contains(c, "restart -- josjis-proc") {
			t.Errorf("a copied task or process was started: %s", c)
		}
	}
	// The live site is only read.
	if !sameMap(treeOf(w.fs, webRoot+"/"+sLive), liveTree) || !sameMap(w.r.dbs[sLiveDB], liveDB) {
		t.Error("the live site changed")
	}
	if envFile(t, w, sLive)["DATABASE_URL"] != stageLiveVars["DATABASE_URL"] {
		t.Error("the live environment changed")
	}
	if w.site(t, sLive).StagingOf != "" {
		t.Error("the live site was marked as a copy")
	}
	// Files are read as the site's own user in the sandbox; no password in an argument.
	if len(w.r.units) == 0 || !strings.Contains(strings.Join(w.r.units, "\n"), "User="+siteUser(sLive)) {
		t.Errorf("the files were not read as the site's user: %v", w.r.units)
	}
	noPasswordOnACommandLine(t, w, sPass, ev["DATABASE_URL"], pw)
	var stdinSeen bool
	for _, in := range w.r.stdin {
		if strings.Contains(in, "CREATE USER '"+newDB+"'@'localhost' IDENTIFIED BY") {
			stdinSeen = true
		}
	}
	if !stdinSeen {
		t.Error("the new database user was not created with its own password")
	}
}

func TestStageStrictEgressIsKept(t *testing.T) {
	w := newStageWorld(t, "php")
	w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"php_memory":256`, `"php_memory":256,"egress":"strict"`, 1))
	if _, err := w.call(SiteStage, stageBody("php", nil)); err != nil {
		t.Fatal(err)
	}
	if e := w.site(t, sStg).Egress; e != "strict" {
		t.Errorf("a stricter network limit was loosened to %q", e)
	}
}

// A live-only variable can still have a value on the copy: the replacement the
// caller typed. It stays live-only, so a push never takes it back.
func TestStageLiveOnlyVariableMayHaveAReplacement(t *testing.T) {
	w := newStageWorld(t, "php")
	vars := map[string]string{"STRIPE_KEY": "sk_test_replacement", "APP_ENV": "staging"}
	if _, err := w.call(SiteStage, stageBody("php", map[string]any{"vars": vars, "live_only": []string{"STRIPE_KEY"}})); err != nil {
		t.Fatal(err)
	}
	if got := envFile(t, w, sStg)["STRIPE_KEY"]; got != "sk_test_replacement" {
		t.Errorf("STRIPE_KEY = %q", got)
	}
	if lo := w.site(t, sStg).StageLiveOnly; len(lo) != 1 || lo[0] != "STRIPE_KEY" {
		t.Errorf("live-only %v", lo)
	}
}

func TestStageWithoutPasswordIsOptIn(t *testing.T) {
	w := newStageWorld(t, "php")
	res, err := w.call(SiteStage, stageBody("php", map[string]any{"unprotected": true}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.site(t, sStg).Access
	if res["protected"] != false || res["password"] != nil || a == nil || a.Auth != nil || !a.NoIndex {
		t.Errorf("%v %+v", res, a)
	}
}

func TestStageStaticCopiesTheRelease(t *testing.T) {
	w := newStageWorld(t, "static")
	res, err := w.call(SiteStage, stageBody("static", nil))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	base := webRoot + "/" + sStg
	cur, _ := w.fs.Readlink(base + "/current")
	m := releaseLinkRe.FindStringSubmatch(cur)
	if m == nil || m[1] == "initial" {
		t.Fatalf("current -> %q", cur)
	}
	rel := treeOf(w.fs, base+"/releases/"+m[1])
	if rel["index.html"] != "live page" || rel["css/site.css"] != "body{}" {
		t.Errorf("release: %v", rel)
	}
	// Crawlers are asked to keep out, and the live robots.txt did not travel.
	if rel["robots.txt"] != "User-agent: *\nDisallow: /\n" {
		t.Errorf("robots.txt: %q", rel["robots.txt"])
	}
	if res["protected"] != true || w.site(t, sStg).Access == nil || !w.site(t, sStg).Access.NoIndex {
		t.Errorf("%v", res)
	}
	// A static site runs no code: no sandboxed unit, and root's tar reads a folder only root writes.
	if len(w.r.units) != 0 {
		t.Errorf("units: %v", w.r.units)
	}
	if w.site(t, sStg).Egress != "" || w.fs.files[base+"/shared/.env"] != nil {
		t.Error("a static copy has no network limit and no environment")
	}
	if !strings.Contains(string(w.fs.files[webRoot+"/"+sLive+"/releases/20261101-100000/robots.txt"]), "Allow") {
		t.Error("the live robots.txt changed")
	}
}

func TestStageAppRunsTheSameReleaseOnANewPort(t *testing.T) {
	w := newStageWorld(t, "app")
	res, err := w.call(SiteStage, stageBody("app", withDB(nil)))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	stg := w.site(t, sStg)
	if stg.Kind != "app" || stg.Runtime != "python" || stg.Entry != "app.wsgi:application" || stg.Port == 0 || stg.Port == 5001 || res["port"] != float64(stg.Port) {
		t.Fatalf("%+v %v", stg, res)
	}
	cur, _ := w.fs.Readlink(webRoot + "/" + sStg + "/current")
	m := releaseLinkRe.FindStringSubmatch(cur)
	if m == nil || treeOf(w.fs, webRoot+"/"+sStg+"/releases/"+m[1])["app/wsgi.py"] != "live app" {
		t.Fatalf("current -> %q", cur)
	}
	if !strings.Contains(string(w.fs.files[webRoot+"/"+sStg+"/releases/"+m[1]+".json"]), "github.com/o/r") {
		t.Error("the release's origin was not kept")
	}
	if res["started"] != true || indexOf(w.r.calls, "restart -- "+appUnit(sStg)) < 0 {
		t.Errorf("the copy was not started: %v", res)
	}
	if indexOf(w.r.calls, "restart -- "+appUnit(sLive)) >= 0 {
		t.Error("the live app was restarted")
	}
	// The live app's data stays with it.
	if w.fs.files[webRoot+"/"+sStg+"/data/x.sqlite"] != nil {
		t.Error("data was copied")
	}
	for _, p := range loadProcs(w.e) {
		if p.Domain == sStg && (p.Enabled || p.Script != "workers/q.py") {
			t.Errorf("process: %+v", p)
		}
	}
}

func TestStageRefusesWhatItShouldNotCopy(t *testing.T) {
	cases := []struct {
		name  string
		setup func(w *stageWorld)
		body  string
		want  string
	}{
		{"same domain", nil, `{"domain":"` + sLive + `","target":"` + sLive + `"}`, "different domain"},
		{"bad domain", nil, `{"domain":"` + sLive + `","target":"../x"}`, "not valid"},
		{"unknown site", nil, `{"domain":"nope.example.com","target":"` + sStg + `"}`, "not a site"},
		{"proxy", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(`[{"domain":"` + sLive + `","kind":"proxy","port":3000}]`)
		}, "", "owns no files"},
		{"wordpress", func(w *stageWorld) { w.fs.files[webRoot+"/"+sLive+"/public/wp-config.php"] = []byte("<?php") }, "", "WordPress"},
		{"isolated", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"php_memory":256`, `"php_memory":256,"isolated":true`, 1))
		}, "", "isolated"},
		{"in maintenance", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `"php_memory":256`, `"php_memory":256,"maintenance":true`, 1))
		}, "", "maintenance"},
		{"target exists", func(w *stageWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `{"domain":"other.example.com"`, `{"domain":"`+sStg+`","kind":"php"},{"domain":"other.example.com"`, 1))
		}, "", "already exists"},
		{"target folder exists", func(w *stageWorld) { w.fs.dirs[webRoot+"/"+sStg] = true }, "", "folder"},
		{"db not made by the panel", nil, stageBody("php", map[string]any{"database": map[string]string{"engine": "mariadb", "name": "mysecret"}, "db_vars": map[string]string{"url": "DATABASE_URL"}}), "not a database created by the panel"},
		{"db without variables", nil, stageBody("php", map[string]any{"database": map[string]string{"engine": "mariadb", "name": sLiveDB}}), "name the environment variables"},
		{"variables without db", nil, stageBody("php", map[string]any{"db_vars": map[string]string{"url": "DATABASE_URL"}}), "need a database"},
		{"named variable missing", nil, stageBody("php", withDB(map[string]any{"db_vars": map[string]string{"url": "NOPE"}})), "no such variable"},
		{"url of another database", nil, stageBody("php", withDB(map[string]any{"vars": map[string]string{"DATABASE_URL": "mysql://other:pw12345678@localhost/other"}})), "not an address"},
		{"unnamed variable mentions the live database", nil, stageBody("php", withDB(map[string]any{"vars": map[string]string{"DATABASE_URL": stageLiveVars["DATABASE_URL"], "REPORT_DB": "mysql://x@y/" + sLiveDB + "?ro=1"}})), "mentions the live database"},
		{"unnamed variable holds the live password", nil, stageBody("php", withDB(map[string]any{"vars": map[string]string{"DATABASE_URL": stageLiveVars["DATABASE_URL"], "DB_PASS": sPass}})), "live database password"},
		{"bad variable name", nil, stageBody("php", map[string]any{"vars": map[string]string{"lower": "x"}}), "not valid"},
		{"bad variable value", nil, stageBody("php", map[string]any{"vars": map[string]string{"A": "x\ny"}}), "not valid"},
		{"too many variables", nil, func() string {
			v := map[string]string{}
			for i := 0; i < 101; i++ {
				v[fmt.Sprintf("V%d", i)] = "x"
			}
			return stageBody("php", map[string]any{"vars": v, "live_only": nil})
		}(), "too many"},
		{"files hold the live password", func(w *stageWorld) {
			w.fs.files[webRoot+"/"+sLive+"/public/app/db.php"] = []byte("<?php $pw = '" + sPass + "';")
		}, stageBody("php", withDB(nil)), "files contain the live database password"},
		{"views in the database", func(w *stageWorld) { w.r.objs = map[string][]string{sLiveDB: {"VIEW\tv\tother@localhost"}} }, stageBody("php", withDB(nil)), "view"},
		{"no space", func(w *stageWorld) { pushFreeSpace = func() (uint64, error) { return 1 << 20, nil } }, stageBody("php", nil), "free disk space"},
		{"unknown field", nil, `{"domain":"` + sLive + `","target":"` + sStg + `","password":"x"}`, "not valid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newStageWorld(t, "php")
			if c.setup != nil {
				c.setup(w)
			}
			body := c.body
			if body == "" {
				body = stageBody("php", nil)
			}
			before := snapshotFS(w.fs)
			_, err := w.call(SiteStage, body)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
			// A refusal after the copy began removes everything it made.
			if got := snapshotFS(w.fs); got != before && c.name != "files hold the live password" {
				t.Errorf("the file system changed")
			}
			if strings.Contains(w.sitesJSON(), sStg) && c.name != "target exists" {
				t.Errorf("the copy is in the site list: %s", w.sitesJSON())
			}
			if w.fs.dirs[webRoot+"/"+sStg] && c.name != "target folder exists" || w.r.dbs[stageDBName(sStg)] != nil {
				t.Error("the copy left files or a database behind")
			}
		})
	}
	// A static site has no environment and no database.
	w := newStageWorld(t, "static")
	for _, extra := range []map[string]any{{"vars": map[string]string{"A": "b"}}, {"database": map[string]string{"engine": "mariadb", "name": sLiveDB}}, {"live_only": []string{"A"}}} {
		if _, err := w.call(SiteStage, stageBody("static", extra)); err == nil || !strings.Contains(err.Error(), "no environment and no database") {
			t.Errorf("static %v: %v", extra, err)
		}
	}
}

func TestStageFilesWithTheLivePasswordAreRemoved(t *testing.T) {
	w := newStageWorld(t, "php")
	w.fs.files[webRoot+"/"+sLive+"/public/app/db.php"] = []byte("<?php $pw = '" + sPass + "';")
	if _, err := w.call(SiteStage, stageBody("php", withDB(nil))); err == nil {
		t.Fatal("the copy would write to the live database")
	}
	for k := range w.fs.files {
		if strings.HasPrefix(k, webRoot+"/"+sStg) || strings.HasPrefix(k, webRoot+"/.stage-") {
			t.Errorf("left %s", k)
		}
	}
	if strings.Contains(w.sitesJSON(), sStg) {
		t.Error("the copy is still a site")
	}
}

// Every step that can fail removes what was made: the site, its folder, its
// database and its record.
func TestStageFailureAtEveryStepLeavesNothing(t *testing.T) {
	for _, kind := range []string{"php", "static", "app"} {
		fails := []struct {
			on  string
			nth int
		}{
			{"stream " + tarBinary, 0}, {"stream " + systemdRun, 0}, {"pipe " + tarBinary, 0}, {"chmod", 0}, {"chown", 0},
			{"CREATE DATABASE", 0}, {"stream " + mariadbDump, 0}, {"pipe " + mariadbBin, 0},
			{"daemon-reload", 1}, {"daemon-reload", 3}, {"caddy validate", 1},
		}
		for _, f := range fails {
			t.Run(fmt.Sprintf("%s/%s#%d", kind, f.on, f.nth), func(t *testing.T) {
				w := newStageWorld(t, kind)
				w.r.failOn, w.r.failNth = f.on, f.nth
				extra := map[string]any{}
				if kind != "static" {
					extra = withDB(nil)
				}
				before := treeOf(w.fs, webRoot+"/"+sLive)
				liveDB := dbCopy(w.r.dbs[sLiveDB])
				_, err := w.call(SiteStage, stageBody(kind, extra))
				if err == nil {
					if w.r.seen <= f.nth {
						t.Skip("this step does not run for this kind")
					}
					t.Fatalf("the copy succeeded although a step failed")
				}
				if strings.Contains(w.sitesJSON(), sStg) {
					t.Errorf("the copy is in the site list")
				}
				for k := range w.fs.files {
					if strings.HasPrefix(k, webRoot+"/"+sStg) || strings.HasPrefix(k, webRoot+"/.stage-") {
						t.Errorf("left %s", k)
					}
				}
				if len(w.r.dbs[stageDBName(sStg)]) != 0 || strings.Contains(string(w.fs.files[databasesJSON]), stageDBName(sStg)) {
					t.Error("the copy's database is left")
				}
				if !sameMap(treeOf(w.fs, webRoot+"/"+sLive), before) || !sameMap(w.r.dbs[sLiveDB], liveDB) {
					t.Error("the live site changed")
				}
				for _, j := range loadJobs(w.e) {
					if j.Domain == sStg {
						t.Errorf("a task of the copy is left: %+v", j)
					}
				}
				for _, p := range loadProcs(w.e) {
					if p.Domain == sStg {
						t.Errorf("a process of the copy is left: %+v", p)
					}
				}
			})
		}
	}
}

func TestStageRefusesWhileABackupOrPushRuns(t *testing.T) {
	w := newStageWorld(t, "php")
	backupMu.Lock()
	defer backupMu.Unlock()
	if _, err := w.call(SiteStage, stageBody("php", nil)); err == nil || !strings.Contains(err.Error(), "is running") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(w.sitesJSON(), sStg) {
		t.Error("a copy was made")
	}
}

func TestStagePostgreSQLCopyRunsAsTheNewRole(t *testing.T) {
	w := newStageWorld(t, "php")
	vars := map[string]any{"vars": map[string]string{"DATABASE_URL": "postgresql://pgdb:pgpass12345@localhost:5432/pgdb?sslmode=disable", "APP_ENV": "production"}, "live_only": nil}
	res, err := w.call(SiteStage, stageBody("php", map[string]any{"database": map[string]string{"engine": "postgresql", "name": "pgdb"}, "db_vars": map[string]string{"url": "DATABASE_URL"}, "vars": vars["vars"], "live_only": nil}))
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	newDB := stageDBName(sStg)
	if w.r.pg[newDB]["accounts"] != "acct1" || len(w.r.pgRole) != 1 || w.r.pgRole[0] != "SET ROLE "+newDB+";" {
		t.Errorf("pg %v roles %v", w.r.pg[newDB], w.r.pgRole)
	}
	u := envFile(t, w, sStg)["DATABASE_URL"]
	if !strings.HasPrefix(u, "postgresql://"+newDB+":") || !strings.Contains(u, "@localhost:5432/"+newDB+"?sslmode=disable") || strings.Contains(u, "pgpass12345") {
		t.Errorf("url %q", u)
	}
	if res["database"] != newDB {
		t.Errorf("%v", res)
	}
	var dumped bool
	for _, c := range w.r.calls {
		if strings.HasPrefix(c, "stream "+systemdRun) && strings.Contains(c, pgDump) {
			dumped = strings.Contains(c, "User=postgres") && strings.Contains(c, "--no-owner") && strings.Contains(c, "--property=RestrictAddressFamilies=AF_UNIX")
		}
	}
	if !dumped {
		t.Error("the dump did not run as the postgres user in a sandboxed unit")
	}
	noPasswordOnACommandLine(t, w, "pgpass12345", u)
}

func TestRewriteEnvForDB(t *testing.T) {
	vars := map[string]string{"DB": "shopdb", "USR": "shopdb", "PW": "supersecret1", "URL": "postgres://shopdb:supersecret1@db.local:5433/shopdb?sslmode=require", "OTHER": "x"}
	v := StageDBVars{Name: "DB", User: "USR", Password: "PW", URL: "URL"}
	out, pass, err := rewriteEnvForDB(vars, v, "shopdb", "sgnew", "NEWpw")
	if err != nil || pass != "supersecret1" {
		t.Fatalf("%v %q", err, pass)
	}
	if out["DB"] != "sgnew" || out["USR"] != "sgnew" || out["PW"] != "NEWpw" || out["URL"] != "postgres://sgnew:NEWpw@db.local:5433/sgnew?sslmode=require" || out["OTHER"] != "x" {
		t.Errorf("%v", out)
	}
	if vars["DB"] != "shopdb" {
		t.Error("the input was changed")
	}
	bad := []struct {
		v    StageDBVars
		vars map[string]string
	}{
		{StageDBVars{}, vars},
		{StageDBVars{Name: "lower"}, map[string]string{"lower": "shopdb"}},
		{StageDBVars{Name: "DB", User: "DB"}, vars},
		{StageDBVars{Name: "OTHER"}, vars},
		{StageDBVars{Password: "NOPE"}, vars},
		{StageDBVars{Password: "EMPTY"}, map[string]string{"EMPTY": ""}},
		{StageDBVars{URL: "OTHER"}, vars},
		{StageDBVars{URL: "U", Password: "PW"}, map[string]string{"U": "postgres://shopdb:one11111@h/shopdb", "PW": "two22222"}},
		{StageDBVars{Name: "DB"}, map[string]string{"DB": "shopdb", "X": "has shopdb inside"}},
		{StageDBVars{Name: "DB", Password: "PW"}, map[string]string{"DB": "shopdb", "PW": "longpassword", "X": "a-longpassword-b"}},
	}
	for i, c := range bad {
		if _, _, err := rewriteEnvForDB(c.vars, c.v, "shopdb", "sgnew", "NEWpw"); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestStageDBNameIsValidAndStable(t *testing.T) {
	for _, d := range []string{"a.example.com", "stg-shop.example.com", strings.Repeat("a", 60) + ".example.com"} {
		n := stageDBName(d)
		if len(n) != 10 || stageDBName(d) != n || (dbParams{Engine: "mariadb", Name: n}).validate() != nil {
			t.Errorf("%s -> %q", d, n)
		}
	}
	if stageDBName("a.example.com") == stageDBName("b.example.com") {
		t.Error("two sites share a database name")
	}
}

// ---- site.link and site.pairs -----------------------------------------------------

func TestLinkRecordsAndForgetsAPairWithItsDatabase(t *testing.T) {
	w := newStageWorld(t, "php")
	w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `{"domain":"other.example.com","kind":"php"}`, `{"domain":"`+sStg+`","kind":"php"},{"domain":"other.example.com","kind":"php"}`, 1))
	w.fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"shopdb","user":"shopdb","created":1},{"engine":"mariadb","name":"stgdb","user":"stgdb","created":1}]`)
	body := `{"domain":"` + sStg + `","live":"` + sLive + `","database":{"engine":"mariadb","live":"shopdb","staging":"stgdb"},"db_vars":{"url":"DATABASE_URL"},"live_only":["STRIPE_KEY","A"]}`
	if _, err := w.call(SiteLink, body); err != nil {
		t.Fatal(err)
	}
	s := w.site(t, sStg)
	if s.StagingOf != sLive || s.StageDB == nil || s.StageDB.Staging != "stgdb" || len(s.StageLiveOnly) != 2 || s.StageLiveOnly[0] != "A" {
		t.Fatalf("%+v", s)
	}
	pairs, err := w.call(SitePairs, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	rows := pairs["pairs"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["staging"] != sStg || rows[0].(map[string]any)["live"] != sLive {
		t.Fatalf("%v", pairs)
	}
	if _, err := w.call(SiteLink, `{"domain":"`+sStg+`","live":""}`); err != nil {
		t.Fatal(err)
	}
	if s := w.site(t, sStg); s.StagingOf != "" || s.StageDB != nil || s.StageLiveOnly != nil {
		t.Errorf("not forgotten: %+v", s)
	}
}

func TestLinkRefusals(t *testing.T) {
	base := func(w *stageWorld) {
		w.fs.files[sitesPath] = []byte(`[{"domain":"` + sLive + `","kind":"php"},{"domain":"` + sStg + `","kind":"php"},{"domain":"s.example.com","kind":"static"},{"domain":"a1.example.com","kind":"app","port":5001,"runtime":"python","entry":"a.w:a"},{"domain":"a2.example.com","kind":"app","port":5002,"runtime":"node","entry":"a.js"},{"domain":"chain.example.com","kind":"php","staging_of":"` + sLive + `"},{"domain":"p.example.com","kind":"proxy","port":3000}]`)
		w.fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"shopdb","user":"shopdb","created":1},{"engine":"mariadb","name":"stgdb","user":"stgdb","created":1},{"engine":"postgresql","name":"pgdb","user":"pgdb","created":1}]`)
	}
	cases := []struct{ name, body, want string }{
		{"itself", `{"domain":"` + sLive + `","live":"` + sLive + `"}`, "itself"},
		{"unknown staging", `{"domain":"no.example.com","live":"` + sLive + `"}`, "not a site"},
		{"unknown live", `{"domain":"` + sStg + `","live":"no.example.com"}`, "not a site"},
		{"kinds differ", `{"domain":"s.example.com","live":"` + sLive + `"}`, "same kind"},
		{"runtimes differ", `{"domain":"a1.example.com","live":"a2.example.com"}`, "same kind and runtime"},
		{"proxy", `{"domain":"p.example.com","live":"` + sLive + `"}`, "owns no files"},
		{"live is a copy", `{"domain":"` + sStg + `","live":"chain.example.com"}`, "itself a staging copy"},
		{"staging already has a copy", `{"domain":"` + sLive + `","live":"` + sStg + `"}`, "live site of"},
		{"db not the panel's", `{"domain":"` + sStg + `","live":"` + sLive + `","database":{"engine":"mariadb","live":"shopdb","staging":"nope"},"db_vars":{"url":"U"}}`, "not a database created"},
		{"db same", `{"domain":"` + sStg + `","live":"` + sLive + `","database":{"engine":"mariadb","live":"shopdb","staging":"shopdb"},"db_vars":{"url":"U"}}`, "not valid"},
		{"db without variables", `{"domain":"` + sStg + `","live":"` + sLive + `","database":{"engine":"mariadb","live":"shopdb","staging":"stgdb"}}`, "name the environment variables"},
		{"variables without db", `{"domain":"` + sStg + `","live":"` + sLive + `","db_vars":{"url":"U"}}`, "need a database pair"},
		{"bad var", `{"domain":"` + sStg + `","live":"` + sLive + `","database":{"engine":"mariadb","live":"shopdb","staging":"stgdb"},"db_vars":{"url":"u;x"}}`, "not valid"},
		{"bad live-only", `{"domain":"` + sStg + `","live":"` + sLive + `","live_only":["a b"]}`, "not valid"},
		{"unlink with data", `{"domain":"` + sStg + `","live":"","live_only":["A"]}`, "unexpected"},
		{"hostile domain", `{"domain":"../etc","live":"` + sLive + `"}`, "not valid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newStageWorld(t, "php")
			base(w)
			before := w.sitesJSON()
			if _, err := w.call(SiteLink, c.body); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v, want %q", err, c.want)
			}
			if w.sitesJSON() != before {
				t.Error("the site list changed")
			}
		})
	}
	w := newStageWorld(t, "php")
	base(w)
	w.fs.files[webRoot+"/"+sStg+"/public/wp-config.php"] = []byte("<?php")
	if _, err := w.call(SiteLink, `{"domain":"`+sStg+`","live":"`+sLive+`"}`); err == nil || !strings.Contains(err.Error(), "WordPress") {
		t.Errorf("a WordPress site was linked here: %v", err)
	}
}

func TestPairsSkipsWordPressAndShowsTheLastPush(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	w.fs.files[sitesPath] = []byte(strings.Replace(w.sitesJSON(), `{"domain":"other.example.com","kind":"php"}`, `{"domain":"wpstg.example.com","kind":"php","staging_of":"other.example.com"},{"domain":"other.example.com","kind":"php"}`, 1))
	w.fs.files[webRoot+"/wpstg.example.com/public/wp-config.php"] = []byte("<?php")
	pairs, _ := w.call(SitePairs, `{}`)
	rows := pairs["pairs"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["staging"] != sStg {
		t.Fatalf("%v", pairs)
	}
	if rows[0].(map[string]any)["database"] == nil {
		t.Error("the database pair is not listed")
	}
}

func TestRemovingASiteForgetsItsPair(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	if _, err := w.call(SiteRemove, `{"domain":"`+sLive+`"}`); err != nil {
		t.Fatal(err)
	}
	s := w.site(t, sStg)
	if s.StagingOf != "" || s.StageDB != nil || s.StageLiveOnly != nil {
		t.Errorf("a new site named like the removed one would inherit %+v", s)
	}
}

func TestSiteFieldsValidation(t *testing.T) {
	s := Site{Domain: "a.example.com", Kind: "php"}
	s.LastPush = &LastPush{Staging: "b.example.com", BackupDB: "db-mariadb-shop-20261202-100000.sql.gz.jjbk", PrevLink: "releases/20261101-100000/dist"}
	if err := s.validate(); err != nil {
		t.Fatalf("%v", err)
	}
	for _, bad := range []func(*Site){
		func(s *Site) { s.LastPush.Staging = "../x" },
		func(s *Site) { s.LastPush.BackupDB = "../../etc/passwd" },
		func(s *Site) { s.LastPush.PrevLink = "../../etc" },
		func(s *Site) { s.LastPush.PrevLink = "releases/20261101-100000/../../x" },
		func(s *Site) { s.LastPush.DBName = "a;b" },
		func(s *Site) { s.StageDB = &StageDB{Engine: "mariadb", Live: "a", Staging: "b"} }, // not a staging site
		func(s *Site) {
			s.StagingOf, s.StageDB = "x.example.com", &StageDB{Engine: "oracle", Live: "aa", Staging: "bb"}
		},
		func(s *Site) { s.StageLiveOnly = []string{"a b"} },
	} {
		c := s
		lp := *s.LastPush
		c.LastPush = &lp
		bad(&c)
		if c.validate() == nil {
			t.Errorf("%+v was accepted", c)
		}
	}
}

func TestReleaseLinkOK(t *testing.T) {
	for _, ok := range []string{"releases/initial", "releases/20261101-100000", "releases/20261101-100000/dist", "releases/20261101-100000/a/b-c_d.e"} {
		if !releaseLinkOK(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "/etc", "releases/../x", "releases/x", "releases/20261101-100000/..", "releases/20261101-100000/../../etc", "../releases/initial", "releases/20261101-100000//x", "releases/20261101-100000/a\\b", "releases/initial/\x00"} {
		if releaseLinkOK(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStageActionsAreAdminSensitiveAndDocumented(t *testing.T) {
	r := Default()
	for name, admin := range map[string]bool{"site.stage": true, "site.push": true, "site.push.undo": true, "site.link": true, "site.pairs": false} {
		d, ok := r.Get(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if admin && (d.MinRole != RoleAdmin || !d.Sensitive) || !admin && (d.MinRole != RoleOperator || d.Sensitive) {
			t.Errorf("%s: role %s sensitive %v", name, d.MinRole, d.Sensitive)
		}
		if permissionDocs[name].Text == "" {
			t.Errorf("%s is not in permissionDocs", name)
		}
		if admin && name != "site.link" && d.Timeout < 20*time.Minute {
			t.Errorf("%s runs as a background job: timeout %v", name, d.Timeout)
		}
	}
}

func TestNoindexPreservedWhenTheAccessTabSaves(t *testing.T) {
	a, err := buildAccess(accessParams{}, &SiteAccess{NoIndex: true})
	if err != nil || a == nil || !a.NoIndex {
		t.Fatalf("%+v %v", a, err)
	}
	if h := (&SiteAccess{NoIndex: true}).headers(true); len(h) != 1 || h[0][0] != "X-Robots-Tag" || !strings.Contains(h[0][1], "noindex") {
		t.Errorf("%v", h)
	}
}

var _ = os.ErrNotExist
