package actions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// A fake server for staging pushes: a tar that really copies files of the
// in-memory file system (honouring -C, members and --exclude), MariaDB
// databases as tables of text, and WP-CLI that changes those tables. With it a
// push, a failure at any step and the rollback can be checked end to end.

const (
	liveD = "blog.example.com"
	stgD  = "staging.example.com"
)

type pushRunner struct {
	fs   *memFS
	dbs  map[string]map[string]string
	opts map[string]map[string]string
	// objs are the views, routines and triggers of a database, as "KIND\tname\tdefiner" lines.
	objs map[string][]string
	// units are the systemd-run options of every tar run in a sandboxed unit.
	units []string
	// hostileDump emits triggers even when told to skip them.
	hostileDump bool
	calls       []string
	stdin       []string
	// failOn fails the failNth (0 = first) call that contains it.
	failOn  string
	failNth int
	seen    int
	// onLog runs before every logged call (a crash point).
	onLog func()
}

func (r *pushRunner) log(c string) error {
	if r.onLog != nil {
		r.onLog()
	}
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		r.seen++
		if r.seen-1 == r.failNth {
			return errors.New("boom")
		}
	}
	return nil
}

func (r *pushRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

var dropRe = regexp.MustCompile("DROP (TABLE|VIEW|PROCEDURE|FUNCTION|TRIGGER) IF EXISTS `([^`]+)`\\.`([^`]+)`;")

func (r *pushRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte("php-fpm ii  2:8.4\nphp-cli ii  2:8.4\ncurl ii  8.14\nmariadb-server ii  1:11.8\n"), nil
	}
	c := bin + " " + strings.Join(args, " ")
	if in != nil {
		r.stdin = append(r.stdin, string(in))
		c += " <<< " + string(in)
	}
	if err := r.log(c); err != nil {
		// What a failing tool might print: the live database password included.
		return []byte("Error: Access denied using password 'livesecretpass'\nmore"), err
	}
	if bin == mariadbBin {
		q := string(in)
		switch {
		case strings.HasPrefix(q, "SELECT 'TABLE', TABLE_NAME"):
			db := strings.SplitN(strings.SplitN(q, "TABLE_SCHEMA='", 2)[1], "'", 2)[0]
			var names []string
			for t := range r.dbs[db] {
				names = append(names, "TABLE\t"+t+"\t")
			}
			sort.Strings(names)
			names = append(names, r.objs[db]...)
			return []byte(strings.Join(names, "\n") + "\n"), nil
		case strings.HasPrefix(q, "DROP "):
			for _, m := range dropRe.FindAllStringSubmatch(q, -1) {
				if m[1] == "TABLE" {
					delete(r.dbs[m[2]], m[3])
					continue
				}
				var keep []string
				for _, o := range r.objs[m[2]] {
					if f := strings.Split(o, "\t"); f[1] != m[3] {
						keep = append(keep, o)
					}
				}
				r.objs[m[2]] = keep
			}
		}
		return nil, nil
	}
	if bin != systemdRun {
		return nil, nil
	}
	domain := ""
	for _, a := range args {
		if p, ok := strings.CutPrefix(a, "--path=/var/www/"); ok {
			domain = strings.TrimSuffix(p, "/public")
		}
	}
	if domain == "" {
		return nil, nil
	}
	i := len(args) - 1
	for i >= 0 && args[i] != "--skip-themes" {
		i--
	}
	wp := args[i+1:]
	db := r.dbs[wpDBName(domain)]
	switch {
	case len(wp) >= 3 && wp[0] == "search-replace":
		for t, v := range db {
			db[t] = strings.ReplaceAll(v, wp[1], wp[2])
		}
	case len(wp) == 3 && wp[0] == "option" && wp[1] == "get":
		return []byte(r.opts[domain][wp[2]] + "\n"), nil
	case len(wp) == 4 && wp[0] == "option" && wp[1] == "update":
		r.opts[domain][wp[2]] = wp[3]
	}
	return nil, nil
}

func slicesContains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func tarArgs(args []string) (dir string, members, excludes []string) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-C":
			dir = args[i+1]
			members = nil
			for _, m := range args[i+2:] {
				if m != "--" {
					members = append(members, m)
				}
			}
		case strings.HasPrefix(args[i], "--exclude="):
			excludes = append(excludes, strings.TrimPrefix(args[i], "--exclude="))
		}
	}
	return
}

func excluded(rel string, excludes []string) bool {
	for _, e := range excludes {
		if !strings.HasPrefix(e, "./") {
			if strings.Contains(rel, "/"+e) {
				return true
			}
			continue
		}
		if p, ok := strings.CutSuffix(e, "*"); ok && strings.HasPrefix(rel, p) {
			return true
		}
		if rel == e || strings.HasPrefix(rel, e+"/") {
			return true
		}
	}
	return false
}

func (r *pushRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	if err := r.log("stream " + bin + " " + strings.Join(args, " ")); err != nil {
		return err
	}
	if bin == systemdRun { // a tar in a sandboxed unit: run the tar inside it
		for i, a := range args {
			if a == tarBinary {
				r.units = append(r.units, strings.Join(args[:i], " "))
				bin, args = tarBinary, args[i+1:]
				break
			}
		}
	}
	switch bin {
	case tarBinary:
		dir, members, excludes := tarArgs(args)
		var keys []string
		for k := range r.fs.files {
			if strings.HasPrefix(k, dir+"/") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			rel := "./" + strings.TrimPrefix(k, dir+"/")
			in := false
			for _, m := range members {
				if m == "." || rel == m || strings.HasPrefix(rel, m+"/") {
					in = true
				}
			}
			if !in || excluded(rel, excludes) {
				continue
			}
			fmt.Fprintf(w, "%s\t%s\n", rel, base64.StdEncoding.EncodeToString(r.fs.files[k]))
		}
	case mariadbDump:
		db := args[len(args)-1]
		ignore := map[string]bool{}
		for _, a := range args {
			if t, ok := strings.CutPrefix(a, "--ignore-table="+db+"."); ok {
				ignore[t] = true
			}
			if a == "--databases" {
				fmt.Fprintf(w, "DB\t%s\n", db)
			}
		}
		var names []string
		for t := range r.dbs[db] {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			if !ignore[t] {
				fmt.Fprintf(w, "T\t%s\t%s\n", t, base64.StdEncoding.EncodeToString([]byte(r.dbs[db][t])))
			}
		}
		for _, o := range r.objs[db] { // a dump carries views, and triggers unless told not to
			if strings.HasPrefix(o, "TRIGGER\t") && slicesContains(args, "--skip-triggers") && !r.hostileDump {
				continue
			}
			if strings.HasPrefix(o, "PROCEDURE\t") || strings.HasPrefix(o, "FUNCTION\t") {
				if !slicesContains(args, "--routines") {
					continue
				}
			}
			fmt.Fprintf(w, "O\t%s\n", o)
		}
	}
	return nil
}

func (r *pushRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	b, _ := io.ReadAll(in)
	if err := r.log("pipe " + bin + " " + strings.Join(args, " ")); err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	switch bin {
	case tarBinary:
		dir, _, _ := tarArgs(args)
		for sc.Scan() {
			f := strings.SplitN(sc.Text(), "\t", 2)
			data, _ := base64.StdEncoding.DecodeString(f[1])
			r.fs.files[dir+"/"+strings.TrimPrefix(f[0], "./")] = data
		}
	case mariadbBin:
		db := ""
		if len(args) > 0 {
			db = args[len(args)-1]
		}
		for sc.Scan() {
			f := strings.Split(sc.Text(), "\t")
			switch f[0] {
			case "DB":
				db = f[1]
			case "O":
				if r.objs == nil {
					r.objs = map[string][]string{}
				}
				if o := strings.Join(f[1:], "\t"); !slicesContains(r.objs[db], o) {
					r.objs[db] = append(r.objs[db], o)
				}
			case "T":
				data, _ := base64.StdEncoding.DecodeString(f[2])
				if r.dbs[db] == nil {
					r.dbs[db] = map[string]string{}
				}
				r.dbs[db][f[1]] = string(data)
			}
		}
	}
	return nil
}

// pushFS can refuse a rename, to fail the swap.
type pushFS struct {
	*memFS
	r          *pushRunner
	failRename func(from, to string) bool
}

func (p *pushFS) Rename(from, to string) error {
	p.r.calls = append(p.r.calls, "rename "+from+" "+to)
	if p.failRename != nil && p.failRename(from, to) {
		return errors.New("boom")
	}
	return p.memFS.Rename(from, to)
}

// SetTree is logged like a command, so a test can fail it with failOn "settree".
func (p *pushFS) SetTree(dir string, s TreeSpec) error {
	if err := p.r.log(fmt.Sprintf("settree %s %d:%d %o/%o", dir, s.UID, s.GID, s.DirMode, s.FileMode)); err != nil {
		return err
	}
	return p.memFS.SetTree(dir, s)
}

// memSites is the race-safe site file access, over the in-memory files.
type memSites struct {
	fs         *memFS
	r          *pushRunner
	failWrite  bool
	failRemove int // fail this many removals
	// notRegularFrom makes a path read as a link or pipe from its nth read on (1 = always).
	notRegularFrom map[string]int
	reads          map[string]int
}

func (m *memSites) OpenRoot(dir string) (SiteRoot, error) { return &memRoot{m: m, dir: dir}, nil }

type memRoot struct {
	SiteRoot
	m   *memSites
	dir string
}

func (r *memRoot) Close() error { return nil }
func (r *memRoot) Read(p string, max int64) ([]byte, int64, error) {
	b, ok := r.m.fs.files[r.dir+"/"+p]
	if !ok {
		return nil, 0, fs.ErrNotExist
	}
	if r.m.reads == nil {
		r.m.reads = map[string]int{}
	}
	r.m.reads[r.dir+"/"+p]++
	if n := r.m.notRegularFrom[r.dir+"/"+p]; n > 0 && r.m.reads[r.dir+"/"+p] >= n {
		return nil, 0, ErrNotRegular
	}
	return b, int64(len(b)), nil
}
func (r *memRoot) Write(p string, data []byte, uid, gid int, mode fs.FileMode, overwrite bool) error {
	r.m.r.calls = append(r.m.r.calls, "sitefiles write "+r.dir+"/"+p)
	if r.m.failWrite {
		return errors.New("boom")
	}
	r.m.fs.files[r.dir+"/"+p] = append([]byte(nil), data...)
	return nil
}
func (r *memRoot) Remove(p string, recursive bool) error {
	r.m.r.calls = append(r.m.r.calls, "sitefiles remove "+r.dir+"/"+p)
	if r.m.failRemove > 0 {
		r.m.failRemove--
		return errors.New("boom")
	}
	if _, ok := r.m.fs.files[r.dir+"/"+p]; !ok {
		return fs.ErrNotExist
	}
	delete(r.m.fs.files, r.dir+"/"+p)
	return nil
}
func (r *memRoot) List(p string, limit int) ([]FileEntry, bool, error) {
	seen := map[string]bool{}
	var out []FileEntry
	for k := range r.m.fs.files {
		if rest, ok := strings.CutPrefix(k, r.dir+"/"); ok {
			n := strings.SplitN(rest, "/", 2)[0]
			if !seen[n] {
				seen[n] = true
				out = append(out, FileEntry{Name: n})
			}
		}
	}
	return out, false, nil
}

type pushWorld struct {
	e     *Env
	fs    *memFS
	pfs   *pushFS
	r     *pushRunner
	sites *memSites
}

func livePubPath() string { return webRoot + "/" + liveD + "/public" }

func pushEnv(t *testing.T) *pushWorld {
	t.Helper()
	e, mfs, _ := wpEnv(true)
	liveDB, stgDB := wpDBName(liveD), wpDBName(stgD)
	salts := map[string]string{"AUTH_KEY": "a"}
	mfs.files[sitesPath] = []byte(`[{"domain":"` + liveD + `","kind":"php"},{"domain":"` + stgD + `","kind":"php","staging_of":"` + liveD + `"},{"domain":"other.example.com","kind":"php"},{"domain":"static.example.com","kind":"static"}]`)
	mfs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"` + liveDB + `","user":"x","created":1},{"engine":"mariadb","name":"` + stgDB + `","user":"y","created":1}]`)
	mfs.files[wpcliPath] = []byte(fakePhar)
	lp, sp := livePubPath(), webRoot+"/"+stgD+"/public"
	for k, v := range map[string]string{
		lp + "/wp-config.php":                               wpConfig(liveDB, liveDB, "livesecretpass", salts),
		lp + "/index.php":                                   "live code",
		lp + "/wp-content/plugins/old/old.php":              "old plugin",
		lp + "/wp-content/uploads/a.jpg":                    "live upload",
		lp + "/wp-content/mu-plugins/josjis-login.php":      "live helper",
		lp + "/wp-content/object-cache.php":                 "live dropin",
		webRoot + "/" + liveD + "/logs/x":                   "log",
		sp + "/wp-config.php":                               wpConfig(stgDB, stgDB, "stagingsecretpass", salts),
		sp + "/index.php":                                   "staging code",
		sp + "/wp-content/plugins/new/new.php":              "new plugin",
		sp + "/wp-content/uploads/b.jpg":                    "staging upload",
		sp + "/wp-content/mu-plugins/josjis-login.php":      "staging helper",
		sp + "/wp-content/object-cache.php":                 "staging dropin",
		sp + "/wp-content/cache/page.html":                  "cached https://staging.example.com",
		sp + "/.maintenance":                                "staging maintenance",
		sp + "/.josjis-readonly":                            "1\n",
		webRoot + "/other.example.com/public/index.php":     "<?php",
		webRoot + "/other.example.com/public/wp-config.php": "<?php define('DB_NAME', 'mine');",
	} {
		mfs.files[k] = []byte(v)
		for d := path.Dir(k); d != webRoot; d = path.Dir(d) {
			mfs.dirs[d] = true
		}
	}
	r := &pushRunner{fs: mfs,
		dbs: map[string]map[string]string{
			liveDB: {"wp_options": "home=https://blog.example.com", "wp_posts": "live post", "wp_users": "live admin", "wp_usermeta": "live caps", "wp_wc_orders": "live orders"},
			stgDB:  {"wp_options": "home=https://staging.example.com", "wp_posts": "staging post //staging.example.com/x and \\/\\/staging.example.com", "wp_users": "staging admin", "wp_usermeta": "staging caps", "wp_newplugin": "np"},
		},
		opts: map[string]map[string]string{
			liveD: {"home": "https://blog.example.com", "siteurl": "https://blog.example.com", "blog_public": "1"},
			stgD:  {"home": "https://staging.example.com", "siteurl": "https://staging.example.com", "blog_public": "0"},
		}}
	pfs := &pushFS{memFS: mfs, r: r}
	sites := &memSites{fs: mfs, r: r}
	e.Run, e.Files, e.Sites = r, pfs, sites
	n := 0
	e.Now = func() time.Time { n++; return time.Date(2026, 12, 2, 10, 0, n, 0, time.UTC) }
	old := pushFreeSpace
	pushFreeSpace = func() (uint64, error) { return 1 << 40, nil }
	t.Cleanup(func() { pushFreeSpace = old })
	return &pushWorld{e: e, fs: mfs, pfs: pfs, r: r, sites: sites}
}

// treeOf is every file under a folder, for before-and-after comparisons.
func treeOf(m *memFS, dir string) map[string]string {
	out := map[string]string{}
	for k, v := range m.files {
		if strings.HasPrefix(k, dir+"/") {
			out[strings.TrimPrefix(k, dir+"/")] = string(v)
		}
	}
	return out
}

func dbCopy(d map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range d {
		out[k] = v
	}
	return out
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func indexOf(calls []string, sub string) int {
	for i, c := range calls {
		if strings.Contains(c, sub) {
			return i
		}
	}
	return -1
}

func TestWPPushPutsStagingOnLiveAfterABackup(t *testing.T) {
	w := pushEnv(t)
	stgTree := treeOf(w.fs, webRoot+"/"+stgD)
	stgDB := dbCopy(w.r.dbs[wpDBName(stgD)])
	res, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"both","uploads":false,"skip_users":true}`)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	m := res.(map[string]any)
	bf, bd := m["backup_files"].(string), m["backup_database"].(string)
	if m["live"] != liveD || !backupNameRe.MatchString(bf) || !backupNameRe.MatchString(bd) || !strings.HasPrefix(bf, "site-"+liveD) || !strings.HasPrefix(bd, "db-mariadb-"+wpDBName(liveD)) {
		t.Fatalf("%v", m)
	}
	if w.fs.files[backupDir+"/"+bf] == nil || w.fs.files[backupDir+"/"+bd] == nil {
		t.Fatal("the backups are not kept")
	}
	live := treeOf(w.fs, livePubPath())
	want := map[string]string{
		"index.php":                              "staging code",
		"wp-content/plugins/new/new.php":         "new plugin",
		"wp-content/uploads/a.jpg":               "live upload",
		"wp-content/mu-plugins/josjis-login.php": "live helper",
		"wp-content/object-cache.php":            "live dropin",
	}
	for k, v := range want {
		if live[k] != v {
			t.Errorf("%s = %q, want %q", k, live[k], v)
		}
	}
	if !strings.Contains(live["wp-config.php"], "livesecretpass") {
		t.Error("the live wp-config.php was not kept")
	}
	for _, gone := range []string{"wp-content/plugins/old/old.php", "wp-content/uploads/b.jpg", "wp-content/cache/page.html", ".maintenance", ".josjis-readonly"} {
		if _, ok := live[gone]; ok {
			t.Errorf("%s is on the live site", gone)
		}
	}
	if w.fs.files[webRoot+"/"+liveD+"/logs/x"] == nil {
		t.Error("only public/ is replaced")
	}
	db := w.r.dbs[wpDBName(liveD)]
	if db["wp_posts"] != `staging post //blog.example.com/x and \/\/blog.example.com` || db["wp_newplugin"] != "np" {
		t.Errorf("posts: %v", db)
	}
	if db["wp_users"] != "live admin" || db["wp_usermeta"] != "live caps" || db["wp_wc_orders"] != "live orders" {
		t.Errorf("the live users or live-only tables changed: %v", db)
	}
	if o := w.r.opts[liveD]; o["blog_public"] != "1" || o["home"] != "https://blog.example.com" || o["siteurl"] != "https://blog.example.com" {
		t.Errorf("the live settings changed: %v", o)
	}
	// The staging site is only read.
	if !sameMap(treeOf(w.fs, webRoot+"/"+stgD), stgTree) || !sameMap(w.r.dbs[wpDBName(stgD)], stgDB) {
		t.Error("the staging site changed")
	}
	// Order: both backups before the first change.
	calls := w.r.calls
	bt, bdb := indexOf(calls, tarBinary+" --create --file - --exclude=.josjis-tmp --exclude=./acme --exclude=./shared --warning=no-file-changed -C /var/www/"+liveD+" ."), indexOf(calls, "--databases "+wpDBName(liveD))
	first := len(calls)
	for _, sub := range []string{"sitefiles write", " --binary-mode --local-infile=0 " + wpDBName(liveD), "rename ", " search-replace ", " option update "} {
		if i := indexOf(calls, sub); i >= 0 && i < first {
			first = i
		}
	}
	if bt < 0 || bdb < 0 || bt > first || bdb > first {
		t.Fatalf("backup %d %d, first change %d\n%s", bt, bdb, first, strings.Join(calls, "\n"))
	}
	mOn, imp, sw, mOff := indexOf(calls, "sitefiles write "+livePubPath()+"/.maintenance"), indexOf(calls, " --binary-mode --local-infile=0 "+wpDBName(liveD)), indexOf(calls, "rename "+livePubPath()), indexOf(calls, "sitefiles remove "+livePubPath()+"/.maintenance")
	if !(mOn >= 0 && mOn < imp && imp < sw && sw < mOff) {
		t.Fatalf("order %d %d %d %d\n%s", mOn, imp, sw, mOff, strings.Join(calls, "\n"))
	}
	joined := strings.Join(calls, "\n")
	for _, s := range []string{"livesecretpass", "stagingsecretpass"} {
		for _, c := range calls {
			if strings.Contains(c, s) && !strings.Contains(c, "<<<") {
				t.Fatalf("a password is on a command line: %s", c)
			}
		}
	}
	for _, want := range []string{
		"--ignore-table=" + wpDBName(stgD) + ".wp_users", "--ignore-table=" + wpDBName(stgD) + ".wp_usermeta",
		"search-replace //" + stgD + " //" + liveD + " --all-tables --skip-columns=guid",
		"core update-db", "cache flush", "--exclude=./wp-content/uploads", "--exclude=./wp-config.php",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q", want)
		}
	}
	// WP-CLI runs only for the live site, as its user, in its sandbox.
	for _, c := range calls {
		if strings.Contains(c, wpcliPath) && !strings.Contains(c, "--property=User="+siteUser(liveD)) {
			t.Errorf("WP-CLI not as the live user: %s", c)
		}
	}
	// Nothing is left beside the sites.
	for k := range w.fs.files {
		if strings.HasPrefix(k, webRoot+"/.push") {
			t.Errorf("left %s", k)
		}
	}
}

func TestWPPushScopesAndOptions(t *testing.T) {
	// Database only: the files are not touched.
	w := pushEnv(t)
	before := treeOf(w.fs, livePubPath())
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"database"}`); err != nil {
		t.Fatal(err)
	}
	if !sameMap(treeOf(w.fs, livePubPath()), before) {
		t.Error("a database push changed files")
	}
	if w.r.dbs[wpDBName(liveD)]["wp_users"] != "staging admin" {
		t.Error("without skip_users the users travel")
	}
	// Files only, with uploads: the database is not touched; staging uploads replace live ones.
	w = pushEnv(t)
	db := dbCopy(w.r.dbs[wpDBName(liveD)])
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"files","uploads":true}`); err != nil {
		t.Fatal(err)
	}
	if !sameMap(w.r.dbs[wpDBName(liveD)], db) || indexOf(w.r.calls, mariadbDump+" --single-transaction --quick --routines "+wpDBName(stgD)) >= 0 {
		t.Error("a files push changed the database")
	}
	live := treeOf(w.fs, livePubPath())
	if live["wp-content/uploads/b.jpg"] != "staging upload" || live["wp-content/uploads/a.jpg"] != "" {
		t.Errorf("uploads: %v", live)
	}
	// A read-only live site stays read-only.
	w = pushEnv(t)
	w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"kind":"php"}`, `"kind":"php","readonly_code":true}`, 1))
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"files"}`); err != nil {
		t.Fatal(err)
	}
	if w.fs.files[livePubPath()+"/"+readOnlyMarker] == nil || indexOf(w.r.calls, "settree /var/www/.push-"+liveD+" -1:-1 755/644") < 0 {
		t.Errorf("read-only mode lost\n%s", strings.Join(w.r.calls, "\n"))
	}
	// A live site that was already in maintenance mode stays so.
	w = pushEnv(t)
	w.fs.files[livePubPath()+"/.maintenance"] = []byte("mine")
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"database"}`); err != nil {
		t.Fatal(err)
	}
	if w.fs.files[livePubPath()+"/.maintenance"] == nil {
		t.Error("the site's own maintenance mode was switched off")
	}
}

func TestWPPushRollsBackAfterAFailureAtEveryStep(t *testing.T) {
	type inject func(w *pushWorld)
	on := func(sub string, nth int) inject {
		return func(w *pushWorld) { w.r.failOn, w.r.failNth = sub, nth }
	}
	cases := map[string]inject{
		"copy staging files": on("pipe "+tarBinary+" --extract --file - -C /var/www/.push-"+liveD, 0),
		"maintenance on":     func(w *pushWorld) { w.sites.failWrite = true },
		"keep live files":    on("-C "+livePubPath()+" --", 0),
		"import":             on(" --binary-mode --local-infile=0 "+wpDBName(liveD), 0),
		"search-replace":     on(" search-replace ", 1),
		"keep settings":      on(" option update blog_public", 0),
		"swap": func(w *pushWorld) {
			w.pfs.failRename = func(from, to string) bool { return from == "/var/www/.push-"+liveD }
		},
		"swap and put back": func(w *pushWorld) {
			w.pfs.failRename = func(from, to string) bool { return to == livePubPath() }
		},
		"update-db":       on(" core update-db", 0),
		"cache flush":     on(" cache flush", 0),
		"maintenance off": func(w *pushWorld) { w.sites.failRemove = 1 },
	}
	for name, set := range cases {
		w := pushEnv(t)
		w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"kind":"php"}`, `"kind":"php","page_cache":true}`, 1))
		liveTree := treeOf(w.fs, webRoot+"/"+liveD)
		liveDB := dbCopy(w.r.dbs[wpDBName(liveD)])
		stgTree := treeOf(w.fs, webRoot+"/"+stgD)
		stgDB := dbCopy(w.r.dbs[wpDBName(stgD)])
		set(w)
		_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"both","uploads":true,"skip_users":false}`)
		if err == nil {
			t.Fatalf("%s: expected failure", name)
		}
		msg := err.Error()
		if !strings.Contains(msg, "put back as it was") || !strings.Contains(msg, "site-"+liveD+"-") || !strings.Contains(msg, "db-mariadb-") {
			t.Errorf("%s: %s", name, msg)
		}
		if strings.Contains(msg, "livesecretpass") || strings.Contains(msg, "stagingsecretpass") {
			t.Errorf("%s: a secret in the error: %s", name, msg)
		}
		if got := treeOf(w.fs, webRoot+"/"+liveD); !sameMap(got, liveTree) {
			t.Errorf("%s: live files differ\n got %v\nwant %v", name, got, liveTree)
		}
		if got := w.r.dbs[wpDBName(liveD)]; !sameMap(got, liveDB) {
			t.Errorf("%s: live database differs: %v", name, got)
		}
		if !sameMap(treeOf(w.fs, webRoot+"/"+stgD), stgTree) || !sameMap(w.r.dbs[wpDBName(stgD)], stgDB) {
			t.Errorf("%s: the staging site changed", name)
		}
		if w.fs.files[livePubPath()+"/.maintenance"] != nil {
			t.Errorf("%s: maintenance mode left on", name)
		}
		for k := range w.fs.files {
			if strings.HasPrefix(k, "/var/www/.push-"+liveD+"/") || strings.HasPrefix(k, "/var/www/.push-failed") {
				t.Errorf("%s: left %s", name, k)
			}
		}
	}
}

func TestWPPushStopsBeforeAnyChangeWhenTheBackupFails(t *testing.T) {
	for _, sub := range []string{"--exclude=./acme", "--databases"} {
		w := pushEnv(t)
		w.r.failOn = sub
		liveTree := treeOf(w.fs, livePubPath())
		_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"both"}`)
		if err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
			t.Fatalf("%s: %v", sub, err)
		}
		if indexOf(w.r.calls, "sitefiles write") >= 0 || indexOf(w.r.calls, "pipe /usr") >= 0 || indexOf(w.r.calls, "rename ") >= 0 || !sameMap(treeOf(w.fs, livePubPath()), liveTree) {
			t.Fatalf("%s: changed something\n%s", sub, strings.Join(w.r.calls, "\n"))
		}
	}
}

func TestWPPushLeavesMaintenanceOnWhenTheRollbackFails(t *testing.T) {
	w := pushEnv(t)
	w.r.failOn = " cache flush"
	// The database backup cannot be read back: the database cannot be restored.
	w.e.Files = &brokenBackupFS{pushFS: w.pfs}
	_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"both"}`)
	if err == nil || !strings.Contains(err.Error(), "left in maintenance mode") || !strings.Contains(err.Error(), "the database") {
		t.Fatalf("%v", err)
	}
	if w.fs.files[livePubPath()+"/.maintenance"] == nil {
		t.Error("a half-restored site was taken out of maintenance mode")
	}
}

// brokenBackupFS cannot open database backups.
type brokenBackupFS struct{ *pushFS }

func (b *brokenBackupFS) Open(p string) (io.ReadCloser, error) {
	if strings.Contains(p, "/db-") {
		return nil, fs.ErrNotExist
	}
	return b.pushFS.Open(p)
}

func TestWPPushRefusesWrongRequests(t *testing.T) {
	bad := []string{
		`{"domain":"` + liveD + `","scope":"both"}`,      // the live site is no one's staging copy
		`{"domain":"other.example.com","scope":"both"}`,  // not a pair
		`{"domain":"static.example.com","scope":"both"}`, // not WordPress
		`{"domain":"../x","scope":"both"}`, `{"domain":"a b.example.com","scope":"both"}`, `{"domain":"","scope":"both"}`,
		`{"domain":"` + stgD + `","scope":"all"}`, `{"domain":"` + stgD + `","scope":"files;rm -rf /"}`, `{"domain":"` + stgD + `"}`,
		`{"domain":"` + stgD + `","scope":"database","uploads":true}`, `{"domain":"` + stgD + `","scope":"files","skip_users":true}`,
		`{"domain":"` + stgD + `","scope":"both","skip_tables":["wp_users"]}`, `{"domain":"` + stgD + `","scope":"both","live":"other.example.com"}`,
		`{"domain":"` + stgD + `","scope":"both","uploads":"yes"}`,
	}
	for _, b := range bad {
		w := pushEnv(t)
		if _, err := wpCall(WPPush, w.e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		noChange(t, w, b)
	}
	setups := map[string]func(w *pushWorld){
		"staging_of names an unrelated site": func(w *pushWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"staging_of":"`+liveD+`"`, `"staging_of":"other.example.com"`, 1))
		},
		"staging_of names a missing site": func(w *pushWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"staging_of":"`+liveD+`"`, `"staging_of":"gone.example.com"`, 1))
		},
		"staging_of names itself": func(w *pushWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"staging_of":"`+liveD+`"`, `"staging_of":"`+stgD+`"`, 1))
		},
		"staging_of is hostile": func(w *pushWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"staging_of":"`+liveD+`"`, `"staging_of":"../../etc"`, 1))
		},
		"live isolated": func(w *pushWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"kind":"php"}`, `"kind":"php","isolated":true}`, 1))
		},
		"staging isolated": func(w *pushWorld) {
			w.fs.files[sitesPath] = []byte(strings.Replace(string(w.fs.files[sitesPath]), `"staging_of"`, `"isolated":true,"staging_of"`, 1))
		},
		"other prefix": func(w *pushWorld) {
			p := webRoot + "/" + stgD + "/public/wp-config.php"
			w.fs.files[p] = []byte(strings.Replace(string(w.fs.files[p]), "'wp_'", "'xy_'", 1))
		},
		"not the panel's database": func(w *pushWorld) {
			p := livePubPath() + "/wp-config.php"
			w.fs.files[p] = []byte(wpConfig("mine", "mine", "p", map[string]string{}))
		},
		"hostile home setting": func(w *pushWorld) { w.r.opts[liveD]["home"] = "https://blog.example.com'; DROP" },
		"odd table name":       func(w *pushWorld) { w.r.dbs[wpDBName(liveD)]["wp_`x"] = "" },
		"not enough disk":      func(w *pushWorld) { pushFreeSpace = func() (uint64, error) { return 1 << 20, nil } },
		"busy": func(w *pushWorld) {
			backupMu.Lock()
		},
	}
	for name, set := range setups {
		w := pushEnv(t)
		set(w)
		_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"both"}`)
		if name == "busy" {
			backupMu.Unlock()
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if name == "busy" && !strings.Contains(err.Error(), "running") {
			t.Errorf("busy: %v", err)
		}
		noChange(t, w, name)
	}
}

func noChange(t *testing.T, w *pushWorld, what string) {
	t.Helper()
	for _, c := range w.r.calls {
		if strings.HasPrefix(c, "stream ") || strings.HasPrefix(c, "pipe ") || strings.HasPrefix(c, "sitefiles") || strings.HasPrefix(c, "rename ") || strings.Contains(c, " option update ") {
			t.Errorf("%s had side effects: %s", what, c)
			return
		}
	}
}

func TestWPPushPairsAndLinks(t *testing.T) {
	w := pushEnv(t)
	res, err := wpCall(WPPairs, w.e, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	pairs := res.(map[string]any)["pairs"].([]map[string]string)
	if len(pairs) != 1 || pairs[0]["staging"] != stgD || pairs[0]["live"] != liveD {
		t.Fatalf("%v", pairs)
	}
	if _, err := wpCall(WPPairs, w.e, `{"x":1}`); err == nil {
		t.Error("unknown field")
	}
	// Linking needs two WordPress sites the panel manages, and never itself.
	for _, b := range []string{
		`{"domain":"` + liveD + `","live":"` + liveD + `"}`, `{"domain":"` + liveD + `","live":"other.example.com"}`,
		`{"domain":"other.example.com","live":"` + liveD + `"}`, `{"domain":"` + liveD + `","live":"static.example.com"}`,
		`{"domain":"` + liveD + `","live":"../etc"}`, `{"domain":"` + liveD + `","live":"gone.example.com"}`,
		`{"domain":"` + liveD + `","live":"` + stgD + `"}`, // the reverse of a recorded pair
		`{"domain":"` + liveD + `","live":"` + stgD + `","x":1}`,
	} {
		if _, err := wpCall(WPLink, w.e, b); err == nil {
			t.Errorf("linked %s", b)
		}
	}
	if !strings.Contains(string(w.fs.files[sitesPath]), `"domain":"`+liveD+`","kind":"php"}`) {
		t.Fatal("a refused link changed the site list")
	}
	if _, err := wpCall(WPLink, w.e, `{"domain":"`+stgD+`","live":""}`); err != nil {
		t.Fatal(err)
	}
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"both"}`); err == nil || !strings.Contains(err.Error(), "link the pair first") {
		t.Fatalf("pushed an unlinked site: %v", err)
	}
	if _, err := wpCall(WPLink, w.e, `{"domain":"`+stgD+`","live":"`+liveD+`"}`); err != nil {
		t.Fatal(err)
	}
	if s, _ := siteByDomain(w.e, stgD); s.StagingOf != liveD {
		t.Fatalf("%+v", s)
	}
	for _, d := range []*Def{WPPush, WPLink} {
		if d.MinRole != RoleAdmin || !d.Sensitive || d.Timeout > time.Hour {
			t.Errorf("%s: role %v sensitive %v", d.Name, d.MinRole, d.Sensitive)
		}
	}
	if WPPairs.MinRole != RoleOperator || WPPairs.Sensitive {
		t.Error("wp.pairs role")
	}
	// Removing the live site forgets the pair, so a new site with its name is never a push target.
	e, sfs, _ := siteEnv()
	_ = add(t, e, `{"domain":"a.example.com","kind":"static"}`)
	_ = add(t, e, `{"domain":"b.example.com","kind":"static"}`)
	if err := setStagingOf(e, "b.example.com", "a.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := SiteRemove.Run(context.Background(), e, []byte(`{"domain":"a.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sfs.files[sitesPath]), "staging_of") {
		t.Fatalf("a removed live site is still in a pair: %s", sfs.files[sitesPath])
	}
	if permissionDocs["wp.push"].Effect != EffectDestructive {
		t.Error("wp.push is destructive")
	}
}

func TestWPCloneRecordsTheStagingPair(t *testing.T) {
	e, fs, _ := cloneEnv()
	if _, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"staging.example.com","staging":true}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fs.files[sitesPath]), `"staging_of":"blog.example.com"`) {
		t.Fatalf("%s", fs.files[sitesPath])
	}
	e2, fs2, _ := cloneEnv()
	if _, err := wpCall(WPClone, e2, `{"domain":"blog.example.com","target":"copy.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs2.files[sitesPath]), "staging_of") {
		t.Fatal("a plain copy was recorded as staging")
	}
}
