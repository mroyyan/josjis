package actions

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// ---- a PHP site in release mode, on an in-memory file system

// relRunner answers package queries (git, curl and PHP installed), records
// every other call, fails those that contain failOn, and answers curl with
// the next of codes (the last one repeats).
type relRunner struct {
	calls  []string
	failOn string
	codes  []string
	noCurl bool
	onRun  func(call string)
	// cloneOut is what a clone prints (the commit line of cloneScript).
	cloneOut string
}

func (r *relRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	_, err := r.Run(ctx, bin, args...)
	return err
}

func (r *relRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	_, err := r.Run(ctx, bin, args...)
	return err
}

func (r *relRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		if r.noCurl {
			return []byte("git ii  1:2.47\nphp8.4-fpm ii  8.4\nphp-cli ii 8.4\n"), nil
		}
		return []byte("git ii  1:2.47\ncurl ii  8.14\nphp8.4-fpm ii  8.4\nphp-cli ii 8.4\n"), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, fmt.Errorf("boom")
	}
	if r.onRun != nil {
		r.onRun(c)
	}
	if strings.Contains(c, curlBin) {
		if len(r.codes) == 0 {
			return []byte("200"), nil
		}
		code := r.codes[0]
		if len(r.codes) > 1 {
			r.codes = r.codes[1:]
		}
		return []byte(code), nil
	}
	if r.cloneOut != "" && strings.Contains(c, " clone ") {
		return []byte(r.cloneOut), nil
	}
	return nil, nil
}

func (r *relRunner) count(sub string) int {
	n := 0
	for _, c := range r.calls {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

const (
	phpBase = "/var/www/shop.example.com"
	siteUID = 1001
	webGID  = 33
)

func phpRig(t *testing.T, site string) (*Env, *memFS, *relRunner) {
	t.Helper()
	fs, r := newMemFS(), &relRunner{}
	e := env(&fakeRunner{})
	e.Run, e.Files, e.WebServer = r, fs, "nginx"
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 30, 2, 0, time.UTC) }
	e.LookupUser = func(name string) (int, int, error) {
		if name == "www-data" || name == "caddy" {
			return 33, webGID, nil
		}
		return siteUID, siteUID, nil
	}
	fs.files[sitesPath] = []byte(`[` + site + `]`)
	fs.dirs["/etc/php/8.4/fpm/pool.d"] = true
	fs.dirs[phpBase] = true
	return e, fs, r
}

const laravelSite = `{"domain":"shop.example.com","kind":"php","preset":"laravel","releases":true,"web_dir":"public","links":["storage",".env"]}`

func readSite(t *testing.T, fs *memFS, domain string) Site {
	t.Helper()
	var list []Site
	if err := json.Unmarshal(fs.files[sitesPath], &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Domain == domain {
			return s
		}
	}
	t.Fatalf("no site %s", domain)
	return Site{}
}

// laravelBuild fills a release folder the way an unpacked Laravel build looks.
func laravelBuild(fs *memFS, dest string, extra ...string) {
	fs.dirs[dest] = true
	for _, f := range []string{"public/index.php", "artisan", "vendor/autoload.php", "app/Models/User.php", "bootstrap/app.php", "public/build/app.js"} {
		fs.files[dest+"/"+f] = []byte("<?php")
	}
	for _, f := range extra {
		if strings.HasSuffix(f, "/") {
			fs.dirs[dest+"/"+strings.TrimSuffix(f, "/")] = true
		} else {
			fs.files[dest+"/"+f] = []byte("x")
		}
	}
}

func activate(t *testing.T, e *Env, fs *memFS, id string, extra ...string) (map[string]any, error) {
	t.Helper()
	laravelBuild(fs, phpBase+"/releases/"+id, extra...)
	return activatePHPRelease(context.Background(), e, "shop.example.com", id, ReleaseMeta{Created: 1})
}

func TestAPHPReleaseIsCheckedLinkedSwitchedAndRecorded(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	fs.files[phpBase+"/public/index.php"] = []byte(phpPlaceholder)
	res, err := activate(t, e, fs, "20261201-103002")
	if err != nil {
		t.Fatal(err)
	}
	if res["release"] != "20261201-103002" || res["result"] != "live" {
		t.Fatalf("%v", res)
	}
	rel := phpBase + "/releases/20261201-103002"
	// The record names the release; the web server serves it by name.
	if s := readSite(t, fs, "shop.example.com"); s.Release != "20261201-103002" {
		t.Fatalf("record: %+v", s)
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-shop.example.com.conf"])
	if !strings.Contains(conf, "root "+rel+"/public;") || !strings.Contains(conf, "disable_symlinks if_not_owner;") {
		t.Fatalf("nginx:\n%s", conf)
	}
	if fs.links[phpBase+"/current"] != "releases/20261201-103002" {
		t.Fatalf("current: %v", fs.links)
	}
	if fs.owner[phpBase+"/releases"] != [2]int{0, 0} || fs.modes[phpBase+"/releases"] != 0o755 {
		t.Fatalf("releases/ is not root's: %v %o", fs.owner[phpBase+"/releases"], fs.modes[phpBase+"/releases"])
	}
	// Links with fixed relative targets into data/, owned by the site's user.
	want := map[string]string{
		rel + "/storage":        "../../data/storage",
		rel + "/.env":           "../../data/.env",
		rel + "/public/storage": "../../../data/storage/app/public",
	}
	for at, target := range want {
		if fs.links[at] != target {
			t.Errorf("%s -> %q, want %q", at, fs.links[at], target)
		}
		if fs.owner[at] != [2]int{siteUID, webGID} {
			t.Errorf("%s owned by %v", at, fs.owner[at])
		}
		// The target, resolved from the link's folder, stays in the site's data/.
		got := filepath.Clean(filepath.Join(filepath.Dir(at), target))
		if !strings.HasPrefix(got, phpBase+"/data/") {
			t.Errorf("%s resolves to %s", at, got)
		}
	}
	// Root's and read-only, no execute bits; only bootstrap/cache is the site's.
	sp, ok := fs.specs[rel]
	if !ok || sp.UID != 0 || sp.GID != 0 || sp.KeepExec || sp.FileMode != 0o644 || sp.DirMode != 0o755 {
		t.Fatalf("release modes: %+v", sp)
	}
	w, ok := fs.specs[rel+"/bootstrap/cache"]
	if !ok || w.UID != siteUID || w.GID != webGID || w.KeepExec {
		t.Fatalf("writable folder: %+v %v", w, fs.specs)
	}
	for p, s := range fs.specs {
		if strings.HasPrefix(p, rel) && s.UID == siteUID && p != rel+"/bootstrap/cache" {
			t.Errorf("%s was given to the site", p)
		}
	}
	// data/ and Laravel's storage skeleton are the site's.
	for _, d := range []string{"data", "data/storage", "data/storage/app/public", "data/storage/framework/views", "data/storage/logs"} {
		if !fs.dirs[phpBase+"/"+d] || fs.owner[phpBase+"/"+d] != [2]int{siteUID, webGID} {
			t.Errorf("%s: %v %v", d, fs.dirs[phpBase+"/"+d], fs.owner[phpBase+"/"+d])
		}
	}
	// The record of the release keeps its links, for a rollback and a restore.
	var meta ReleaseMeta
	if err := json.Unmarshal(fs.files[rel+".json"], &meta); err != nil || !meta.PHP || len(meta.Links) != 3 || meta.WebDir != "public" || meta.Writable[0] != "bootstrap/cache" {
		t.Fatalf("meta %v %+v", err, meta)
	}
	if fs.modes[rel+".json"] != 0o644 {
		t.Fatalf("the record is not readable for the site's backup: %o", fs.modes[rel+".json"])
	}
	// The placeholder of the old layout is gone; nothing ran from the build.
	if fs.files[phpBase+"/public/index.php"] != nil {
		t.Fatal("the placeholder stayed")
	}
	for _, c := range r.calls {
		if strings.Contains(c, "artisan") || strings.Contains(c, "composer") || strings.Contains(c, "/usr/bin/php") {
			t.Fatalf("something from the build ran: %s", c)
		}
	}
	if r.count("php8.4-fpm") != 0 || r.count("reload-or-restart") != 0 {
		t.Fatalf("PHP-FPM was reloaded by a switch: %v", r.calls)
	}
	if r.count("reload -- nginx") != 1 {
		t.Fatalf("nginx reloads: %v", r.calls)
	}
}

func TestASecondReleaseKeepsThePreviousOneAndRollbackGoesBack(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, "20261201-103002"); err != nil {
		t.Fatal(err)
	}
	res, err := activate(t, e, fs, "20261201-110000")
	if err != nil {
		t.Fatal(err)
	}
	if res["previous"] != "20261201-103002" {
		t.Fatalf("%v", res)
	}
	if !fs.dirs[phpBase+"/releases/20261201-103002"] {
		t.Fatal("the previous release was removed")
	}
	r.calls = nil
	out, err := run(DeployRollback, e, `{"domain":"shop.example.com","release":"20261201-103002"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["release"] != "20261201-103002" || !strings.Contains(m["note"].(string), "database") {
		t.Fatalf("%v", m)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != "20261201-103002" || fs.links[phpBase+"/current"] != "releases/20261201-103002" {
		t.Fatalf("not switched back: %+v %v", s, fs.links)
	}
	if !strings.Contains(string(fs.files["/etc/nginx/conf.d/josjis-shop.example.com.conf"]), "releases/20261201-103002/public;") {
		t.Fatal("the web server still serves the newer release")
	}
	// Listing reports the record's release as live.
	l, err := run(DeployList, e, `{"domain":"shop.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	lm := l.(map[string]any)
	b, _ := json.Marshal(lm["releases"])
	var rows []struct {
		ID   string `json:"id"`
		Live bool   `json:"live"`
		PHP  bool   `json:"php"`
	}
	_ = json.Unmarshal(b, &rows)
	if len(rows) != 2 || rows[0].ID != "20261201-110000" || rows[0].Live || rows[1].ID != "20261201-103002" || !rows[1].Live || !rows[1].PHP {
		t.Fatalf("%s", b)
	}
	if lm["current_differs"] != false {
		t.Fatalf("%v", lm)
	}
	// A current that disagrees with the record is flagged.
	fs.links[phpBase+"/current"] = "releases/20261201-110000"
	l, _ = run(DeployList, e, `{"domain":"shop.example.com"}`)
	if l.(map[string]any)["current_differs"] != true {
		t.Fatal("a current that disagrees was not flagged")
	}
	// Refusals: the live one, a missing one, a malformed one, "initial".
	for _, id := range []string{"20261201-103002", "20991231-000000", "../../etc", "initial"} {
		if _, err := run(DeployRollback, e, `{"domain":"shop.example.com","release":"`+id+`"}`); err == nil {
			t.Errorf("rollback to %q accepted", id)
		}
	}
	// A release folder without a PHP record (planted, or of another layout) is refused.
	fs.dirs[phpBase+"/releases/20261130-000000"] = true
	if _, err := run(DeployRollback, e, `{"domain":"shop.example.com","release":"20261130-000000"}`); err == nil {
		t.Fatal("a release without a PHP record was rolled back to")
	}
}

func TestABuildThatIsNotARunnableLaravelReleaseIsRefusedBeforeAnythingChanges(t *testing.T) {
	cases := map[string][]string{
		"storage in the build":        {"storage/logs/laravel.log"},
		"an empty storage folder":     {"storage/"},
		".env in the build":           {".env"},
		"public/storage in the build": {"public/storage/x.jpg"},
		".git at the top":             {".git/config"},
		".git deep inside":            {"vendor/acme/lib/.git/HEAD"},
		"a file where a folder goes":  {"bootstrap/cache"},
	}
	for name, extra := range cases {
		e, fs, _ := phpRig(t, laravelSite)
		if _, err := activate(t, e, fs, "20261201-103002", extra...); err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if s := readSite(t, fs, "shop.example.com"); s.Release != "" || fs.links[phpBase+"/current"] != "" {
			t.Errorf("%s: the site was switched", name)
		}
		if fs.dirs[phpBase+"/releases/20261201-103002"] || fs.files[phpBase+"/releases/20261201-103002/artisan"] != nil {
			t.Errorf("%s: the refused release was kept", name)
		}
	}
	// No vendor/: the most common mistake, said plainly.
	e, fs, _ := phpRig(t, laravelSite)
	rel := phpBase + "/releases/20261201-103002"
	fs.dirs[rel] = true
	fs.files[rel+"/public/index.php"] = []byte("<?php")
	fs.files[rel+"/artisan"] = []byte("<?php")
	_, err := activatePHPRelease(context.Background(), e, "shop.example.com", "20261201-103002", ReleaseMeta{})
	if err == nil || !strings.Contains(err.Error(), "vendor/autoload.php: run composer install in CI") {
		t.Fatalf("%v", err)
	}
	// A link in the release (a Git tree's links are stripped first; this is the check behind it).
	e, fs, _ = phpRig(t, laravelSite)
	laravelBuild(fs, rel)
	fs.links[rel+"/public/evil"] = "/etc"
	if _, err := activatePHPRelease(context.Background(), e, "shop.example.com", "20261201-103002", ReleaseMeta{}); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a release with a link: %v", err)
	}
	// No web root.
	e, fs, _ = phpRig(t, `{"domain":"shop.example.com","kind":"php","preset":"front-controller","releases":true,"web_dir":"public","links":["var/log","var/sessions",".env.local"]}`)
	fs.dirs[rel] = true
	fs.files[rel+"/index.php"] = []byte("<?php")
	if _, err := activatePHPRelease(context.Background(), e, "shop.example.com", "20261201-103002", ReleaseMeta{}); err == nil || !strings.Contains(err.Error(), "public/") {
		t.Fatalf("no web root: %v", err)
	}
}

func TestTooManyEntriesInAReleaseAreRefused(t *testing.T) {
	old := artifactMaxEntries
	artifactMaxEntries = 5
	defer func() { artifactMaxEntries = old }()
	e, fs, _ := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, "20261201-103002", "a", "b", "c"); err == nil || !strings.Contains(err.Error(), "limits") {
		t.Fatalf("%v", err)
	}
}

func TestAReleaseThatAnswers500IsPutBackAndRemoved(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	procs, _ := json.Marshal([]Proc{{ID: "aaaaaaaa", Domain: "shop.example.com", Name: "queue", Script: "artisan", Args: []string{"queue:work"}, Memory: 256, Enabled: true}})
	fs.files[procsPath] = procs
	if _, err := activate(t, e, fs, "20261201-103002"); err != nil {
		t.Fatal(err)
	}
	old := deployPHPHealthy
	defer func() { deployPHPHealthy = old }()
	deployPHPHealthy = func(context.Context, *Env, Site, int) phpHealth {
		return phpHealth{Checked: true, Status: 500, Note: "the site answered 500"}
	}
	r.calls = nil
	_, err := activate(t, e, fs, "20261201-110000")
	if err == nil || !strings.Contains(err.Error(), "answered 500") || !strings.Contains(err.Error(), "previous release was put back") {
		t.Fatalf("%v", err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != "20261201-103002" {
		t.Fatalf("record not put back: %+v", s)
	}
	if fs.links[phpBase+"/current"] != "releases/20261201-103002" {
		t.Fatalf("current not put back: %v", fs.links)
	}
	if !strings.Contains(string(fs.files["/etc/nginx/conf.d/josjis-shop.example.com.conf"]), "releases/20261201-103002/public;") {
		t.Fatal("the web server still serves the failed release")
	}
	if fs.dirs[phpBase+"/releases/20261201-110000"] || fs.files[phpBase+"/releases/20261201-110000.json"] != nil {
		t.Fatal("the failed release was kept")
	}
	if fs.links[phpBase+"/releases/20261201-110000/storage"] != "" {
		t.Fatal("a link of the failed release was kept")
	}
	if n := r.count("restart -- josjis-proc-aaaaaaaa.service"); n != 2 {
		t.Fatalf("processes restarted %d times (switch and put back): %v", n, r.calls)
	}

	// The very first release failing puts the placeholder back.
	e, fs, _ = phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, "20261201-103002"); err == nil || !strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("%v", err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != "" || fs.links[phpBase+"/current"] != "" {
		t.Fatalf("%+v %v", s, fs.links)
	}
}

func TestAWebServerThatRefusesTheSwitchChangesNothing(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, "20261201-103002"); err != nil {
		t.Fatal(err)
	}
	conf := string(fs.files["/etc/nginx/conf.d/josjis-shop.example.com.conf"])
	r.failOn = "nginx -t"
	if _, err := activate(t, e, fs, "20261201-110000"); err == nil {
		t.Fatal("a release the web server refused went live")
	}
	if s := readSite(t, fs, "shop.example.com"); s.Release != "20261201-103002" || fs.links[phpBase+"/current"] != "releases/20261201-103002" {
		t.Fatalf("%+v %v", s, fs.links)
	}
	if string(fs.files["/etc/nginx/conf.d/josjis-shop.example.com.conf"]) != conf {
		t.Fatal("the configuration was not put back")
	}
	if fs.dirs[phpBase+"/releases/20261201-110000"] {
		t.Fatal("the refused release was kept")
	}
}

func TestTheHealthCheckCountsAnswersAndSaysWhenItDidNotReachTheCode(t *testing.T) {
	oldSleep := stageSleep
	stageSleep = func(time.Duration) {}
	defer func() { stageSleep = oldSleep }()
	s := Site{Domain: "shop.example.com", Kind: "php", Releases: true, Release: "20261201-103002", HealthPath: "/up"}
	cases := []struct {
		codes   []string
		passed  bool
		reached string
	}{
		{[]string{"200"}, true, "yes"},
		{[]string{"500", "502", "200"}, true, "yes"},
		{[]string{"401"}, true, "unknown"},
		{[]string{"403"}, true, "unknown"},
		{[]string{"301"}, true, "unknown"},
		{[]string{"404"}, true, "yes"},
		{[]string{"500"}, false, ""},
		{[]string{"000"}, false, ""},
		{[]string{"garbage"}, false, ""},
	}
	for _, c := range cases {
		e, _, r := phpRig(t, laravelSite)
		r.codes = c.codes
		h := phpHealthCheck(context.Background(), e, s, phpHealthTries)
		if h.passed != c.passed || h.ReachedPHP != c.reached || !h.Checked {
			t.Errorf("%v: %+v", c.codes, h)
		}
		if c.reached == "unknown" && !strings.Contains(h.Note, "did not reach your code") {
			t.Errorf("%v: %q", c.codes, h.Note)
		}
		for _, call := range r.calls {
			if !strings.Contains(call, "--property=User=65534") || !strings.Contains(call, "--resolve shop.example.com:80:127.0.0.1") ||
				!strings.HasSuffix(call, "-- http://shop.example.com/up") || strings.Contains(call, "--location") {
				t.Fatalf("%s", call)
			}
		}
		if !c.passed && r.count(curlBin) != phpHealthTries {
			t.Errorf("%v: %d tries", c.codes, r.count(curlBin))
		}
	}
	// No curl: not checked, and that is said.
	e, _, r := phpRig(t, laravelSite)
	r.noCurl = true
	if h := phpHealthCheck(context.Background(), e, s, 5); h.Checked || !h.passed || !strings.Contains(h.Note, "curl") {
		t.Fatalf("%+v", h)
	}
	// HTTPS with a certificate (and always on Caddy), then plain HTTP when it does not answer.
	e, _, r = phpRig(t, laravelSite)
	e.WebServer = "caddy"
	r.codes = []string{"000", "308"}
	h := phpHealthCheck(context.Background(), e, s, 1)
	if !h.passed || h.Status != 308 || r.count("https://shop.example.com/up") != 1 || r.count("--insecure") != 1 {
		t.Fatalf("%+v %v", h, r.calls)
	}
	// A health path from a hand-edited record that is not valid is never sent.
	bad := s
	bad.HealthPath = "/x --data @/etc/shadow"
	e, _, r = phpRig(t, laravelSite)
	phpHealthCheck(context.Background(), e, bad, 1)
	if r.count("@/etc/shadow") != 0 || r.count("-- http://shop.example.com/") != 1 {
		t.Fatalf("%v", r.calls)
	}
}

func TestAGitDeployOfAPHPSiteGoesThroughTheSameChecks(t *testing.T) {
	e, fs, r := phpRig(t, laravelSite)
	// The clone itself is the fake runner's; it fills the folder as git would.
	rel := phpBase + "/releases/20261201-103002"
	var extra []string
	r.onRun = func(c string) {
		if strings.Contains(c, " clone ") {
			dest := c[strings.LastIndex(c, " ")+1:]
			laravelBuild(fs, dest, extra...)
			fs.files[dest+"/.git/HEAD"] = []byte("ref")
		}
	}
	// Found on a real server: the commit was not recorded for a PHP release.
	sha := strings.Repeat("ab12", 10)
	r.cloneOut = headMarker + sha + "\n"
	res, err := run(DeployRun, e, `{"domain":"shop.example.com","repo":"https://github.com/acme/shop.git","ref":"deploy/main"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["release"] != "20261201-103002" || res.(map[string]any)["commit"] != sha {
		t.Fatalf("%v", res)
	}
	var meta ReleaseMeta
	_ = json.Unmarshal(fs.files[rel+".json"], &meta)
	if meta.Repo != "https://github.com/acme/shop.git" || meta.Ref != "deploy/main" || !meta.PHP || meta.Commit != sha {
		t.Fatalf("%+v", meta)
	}
	if r.count("--property=User=65534") == 0 {
		t.Fatal("the clone did not run as nobody")
	}
	// Found on a real server: the downloader (nobody) cannot reach releases/
	// inside the site's folder (the site's, 0750). It downloads beside the
	// sites, and the tree is moved in once it is root's.
	staging := "/var/www/.deploy-shop.example.com-20261201-103002"
	if r.count("--property=ReadWritePaths="+staging) != 1 || r.count("ReadWritePaths="+rel) != 0 {
		t.Fatalf("the clone did not write outside the site's folder: %v", r.calls)
	}
	if fs.Exists(staging) || fs.Exists(staging+"/artisan") || !fs.Exists(rel+"/artisan") || fs.Exists(rel+"/.git/HEAD") {
		t.Fatal("the downloaded tree was not moved into releases/")
	}
	if fs.owner[phpBase+"/releases"] != [2]int{0, 0} {
		t.Fatalf("releases/ was not made root's before the move: %v", fs.owner[phpBase+"/releases"])
	}
	// A folder inside the repository is not offered for PHP.
	if _, err := run(DeployRun, e, `{"domain":"shop.example.com","repo":"https://github.com/acme/shop.git","ref":"main","dir":"app"}`); err == nil || !strings.Contains(err.Error(), "top of the repository") {
		t.Fatalf("%v", err)
	}
	// A Git tree with storage/ committed is refused like an archive.
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC) }
	extra = []string{"storage/app/secret.txt"}
	if _, err := run(DeployRun, e, `{"domain":"shop.example.com","repo":"https://github.com/acme/shop.git","ref":"main"}`); err == nil || !strings.Contains(err.Error(), "storage") {
		t.Fatalf("%v", err)
	}
	if readSite(t, fs, "shop.example.com").Release != "20261201-103002" {
		t.Fatal("a refused Git release went live")
	}
	for p := range fs.files {
		if strings.HasPrefix(p, "/var/www/.deploy-") || strings.HasPrefix(p, phpBase+"/releases/20261201-110000") {
			t.Fatalf("a refused Git release left %s", p)
		}
	}
	// A clone that fails leaves nothing behind either.
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	r.failOn = " clone "
	if _, err := run(DeployRun, e, `{"domain":"shop.example.com","repo":"https://github.com/acme/shop.git","ref":"main"}`); err == nil {
		t.Fatal("a failed download was accepted")
	}
	for p := range fs.files {
		if strings.HasPrefix(p, "/var/www/.deploy-") {
			t.Fatalf("a failed download left %s", p)
		}
	}
	for p := range fs.dirs {
		if strings.HasPrefix(p, "/var/www/.deploy-") {
			t.Fatalf("a failed download left %s", p)
		}
	}
}

func TestAnArtifactOfAPHPSiteIsActivatedIntoARelease(t *testing.T) {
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
	res, err := run(ArtifactActivate, g.e, `{"domain":"shop.example.com","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["sha256"] != sha || m["release"] != "20261201-103002" {
		t.Fatalf("%v", m)
	}
	var meta ReleaseMeta
	_ = json.Unmarshal(g.fs.files[phpBase+"/releases/20261201-103002.json"], &meta)
	if meta.Artifact != sha || !meta.PHP {
		t.Fatalf("%+v", meta)
	}
	// An archive that holds a link, a hard link, a device or a name that leaves
	// the folder is refused by the scan, before any release folder exists.
	for name, ents := range map[string][]tent{
		"symlink":   {{name: "public/storage", typ: tar.TypeSymlink, link: "/etc"}, {name: "ok", body: "x"}},
		"hard link": {{name: "ok", body: "x"}, {name: "h", typ: tar.TypeLink, link: "/etc/shadow"}},
		"device":    {{name: "dev", typ: tar.TypeChar}, {name: "ok", body: "x"}},
		"dot dot":   {{name: "../../data/.env", body: "x"}},
		"absolute":  {{name: "/var/www/shop.example.com/data/.env", body: "x"}},
		"odd name":  {{name: "a\\..\\b", body: "x"}},
	} {
		g.e.Now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
		s := g.put(t, "shop.example.com", mkArtifact(t, ents...))
		if _, err := run(ArtifactActivate, g.e, `{"domain":"shop.example.com","sha256":"`+s+`"}`); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if g.fs.dirs[phpBase+"/releases/20261201-120000"] {
			t.Errorf("%s: a release folder was left", name)
		}
	}
	if readSite(t, g.fs, "shop.example.com").Release != "20261201-103002" {
		t.Fatal("a refused archive changed the site")
	}
}

func TestAPHPSiteNotInReleaseModeTakesNoDeployment(t *testing.T) {
	e, _, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
	for _, d := range []*Def{DeployRun, DeployKey, ArtifactActivate} {
		body := `{"domain":"shop.example.com","repo":"https://github.com/a/b.git","ref":"main"}`
		if d == ArtifactActivate {
			body = `{"domain":"shop.example.com","sha256":"` + strings.Repeat("a", 64) + `"}`
		}
		if d == DeployKey {
			body = `{"domain":"shop.example.com"}`
		}
		if _, err := run(d, e, body); err == nil || !strings.Contains(err.Error(), "release mode") {
			t.Errorf("%s: %v", d.Name, err)
		}
	}
	// An isolated release-mode site takes none either.
	e, fs, _ := phpRig(t, strings.Replace(laravelSite, `"releases":true`, `"releases":true,"isolated":true`, 1))
	if _, err := activate(t, e, fs, "20261201-103002"); err == nil || !strings.Contains(err.Error(), "isolated") {
		t.Fatalf("%v", err)
	}
}

// ---- turning release mode on

func TestReleaseModeIsOnlyForANewOrEmptyPHPSite(t *testing.T) {
	e, fs, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
	fs.files[phpBase+"/public/index.php"] = []byte(phpPlaceholder)
	fs.dirs[phpBase+"/tmp"] = true
	res, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"preset":"laravel","health_path":"/up"}`)
	if err != nil {
		t.Fatal(err)
	}
	s := readSite(t, fs, "shop.example.com")
	if !s.Releases || s.Preset != "laravel" || s.WebDir != "public" || strings.Join(s.Links, ",") != "storage,.env" || s.HealthPath != "/up" || s.Release != "" {
		t.Fatalf("%+v %v", s, res)
	}
	if !fs.dirs[phpBase+"/data/storage/framework/sessions"] || !fs.dirs[phpBase+"/public/public"] {
		t.Fatal("data/ or the placeholder's web root was not made")
	}
	// Until the first release the placeholder answers.
	if !strings.Contains(string(fs.files["/etc/nginx/conf.d/josjis-shop.example.com.conf"]), "root "+phpBase+"/public/public;") {
		t.Fatal("the placeholder is not served")
	}
	// Extra persistent paths; the preset's own stay.
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"links":["public/uploads","resources/lang"]}`); err != nil {
		t.Fatal(err)
	}
	if s := readSite(t, fs, "shop.example.com"); strings.Join(s.Links, ",") != "storage,.env,public/uploads,resources/lang" {
		t.Fatalf("%v", s.Links)
	}
	// Off again, before any release.
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if s := readSite(t, fs, "shop.example.com"); s.Releases || len(s.Links) != 0 || s.HealthPath != "" {
		t.Fatalf("%+v", s)
	}

	// Sites that are not empty, or have things attached to the old layout.
	blocked := map[string]func(fs *memFS){
		"code in public/":       func(fs *memFS) { fs.files[phpBase+"/public/index.php"] = []byte("<?php echo 1;") },
		"another file":          func(fs *memFS) { fs.files[phpBase+"/public/app.php"] = []byte("<?php") },
		"WordPress":             func(fs *memFS) { fs.files[phpBase+"/public/wp-config.php"] = []byte("<?php") },
		"something in the root": func(fs *memFS) { fs.files[phpBase+"/notes.txt"] = []byte("x") },
		"data in data/":         func(fs *memFS) { fs.files[phpBase+"/data/x"] = []byte("x") },
		"a task": func(fs *memFS) {
			fs.files[cronJobsPath] = []byte(`[{"id":"aaaaaaaa","domain":"shop.example.com","name":"x","kind":"php","script":"a.php","schedule":{"every":"hourly"},"timeout":60}]`)
		},
		"a process": func(fs *memFS) {
			fs.files[procsPath] = []byte(`[{"id":"aaaaaaaa","domain":"shop.example.com","name":"x","script":"a.php","memory":64}]`)
		},
		"an SFTP account": func(fs *memFS) {
			fs.files[sftpStatePath] = []byte(`{"accounts":[{"domain":"shop.example.com","name":"dev"}]}`)
		},
	}
	for name, setup := range blocked {
		e, fs, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
		setup(fs)
		if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true}`); err == nil {
			t.Errorf("%s: release mode was turned on", name)
		}
		if readSite(t, fs, "shop.example.com").Releases {
			t.Errorf("%s: the record changed", name)
		}
	}
	for name, site := range map[string]string{
		"static site":      `{"domain":"shop.example.com","kind":"static"}`,
		"nextcloud preset": `{"domain":"shop.example.com","kind":"php","preset":"nextcloud"}`,
		"wordpress preset": `{"domain":"shop.example.com","kind":"php","preset":"wordpress"}`,
		"staging copy":     `{"domain":"shop.example.com","kind":"php","staging_of":"live.example.com"}`,
		"read-only code":   `{"domain":"shop.example.com","kind":"php","readonly_code":true}`,
		"isolated":         `{"domain":"shop.example.com","kind":"php","isolated":true}`,
	} {
		e, _, _ := phpRig(t, site)
		if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true}`); err == nil {
			t.Errorf("%s: release mode was turned on", name)
		}
	}
}

func TestReleaseSettingsAreFixedWhereTheyMustBeAndPathsAreChecked(t *testing.T) {
	e, fs, _ := phpRig(t, laravelSite)
	if _, err := activate(t, e, fs, "20261201-103002"); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"domain":"shop.example.com","enabled":true,"preset":"front-controller"}`,
		`{"domain":"shop.example.com","enabled":true,"web_dir":""}`,
		`{"domain":"shop.example.com","enabled":false}`,
	} {
		if _, err := run(SiteReleases, e, body); err == nil {
			t.Errorf("accepted with a live release: %s", body)
		}
	}
	// Links and the health path can still change (from the next release on).
	if _, err := run(SiteReleases, e, `{"domain":"shop.example.com","enabled":true,"links":["public/uploads"],"health_path":"/up"}`); err != nil {
		t.Fatal(err)
	}
	// The preset of the Performance tab is locked too.
	if _, err := run(SitePreset, e, `{"domain":"shop.example.com","preset":"plain"}`); err == nil {
		t.Fatal("the preset changed under a live release")
	}
	hostile := []string{
		"../data", "../../etc", "/etc/passwd", ".git", ".ssh/authorized_keys", "a/.htaccess", ".user.ini", "storage/../../x",
		"vendor", "vendor/autoload.php", "artisan", "public", "public/index.php", "bootstrap/cache", "bootstrap", "storage/app",
		"a b", "a;b", "a\nb", "a\x00b", "a//b", "a/", "./a", "é", strings.Repeat("a/", 9) + "a", strings.Repeat("x", 201),
		"composer.json", "index.php", "public/storage", "public/storage/x",
	}
	for _, h := range hostile {
		b, _ := json.Marshal(map[string]any{"domain": "shop.example.com", "enabled": true, "links": []string{h}})
		if _, err := run(SiteReleases, e, string(b)); err == nil {
			t.Errorf("persistent path %q accepted", h)
		}
	}
	six, _ := json.Marshal(map[string]any{"domain": "shop.example.com", "enabled": true, "links": []string{"a", "b", "c", "d", "e", "f"}})
	if _, err := run(SiteReleases, e, string(six)); err == nil {
		t.Error("six extra paths accepted")
	}
	for _, h := range []string{"/up", "/health check", "up", "/x?y", "/x\n"} {
		b, _ := json.Marshal(map[string]any{"domain": "shop.example.com", "enabled": true, "health_path": h})
		_, err := run(SiteReleases, e, string(b))
		if (err == nil) != (h == "/up") {
			t.Errorf("health path %q: %v", h, err)
		}
	}
	// A hand-edited record cannot point the web server anywhere else.
	for _, rel := range []string{"../../etc", "initial", "20261201-103002/../../x", ""} {
		s := Site{Domain: "shop.example.com", Kind: "php", Releases: true, Release: rel, WebDir: "public", Preset: "laravel"}
		if strings.Contains(RenderNginxSite(s)+RenderApacheSite(s)+RenderCaddyfile([]Site{s}), "/releases/") {
			t.Errorf("release %q was rendered", rel)
		}
	}
	s := Site{Domain: "shop.example.com", Kind: "php", Releases: true, Release: "20261201-103002", WebDir: "../x"}
	if strings.Contains(RenderNginxSite(s), "/releases/") {
		t.Error("a web folder that is not valid was rendered")
	}
}

func TestEveryWebServerNamesTheReleaseAndChecksLinksWhereItCan(t *testing.T) {
	s := Site{Domain: "shop.example.com", Kind: "php", Preset: "laravel", Releases: true, Release: "20261201-103002", WebDir: "public", Links: []string{"storage", ".env"}}
	root := phpBase + "/releases/20261201-103002/public"
	ng := RenderNginxSite(s)
	if !strings.Contains(ng, "root "+root+";") || !strings.Contains(ng, "disable_symlinks if_not_owner;") || strings.Contains(ng, "/current") {
		t.Fatalf("nginx:\n%s", ng)
	}
	ap := RenderApacheSite(s)
	if !strings.Contains(ap, "DocumentRoot "+root+"\n") || !strings.Contains(ap, "<Directory "+root+">") || !strings.Contains(ap, "+SymLinksIfOwnerMatch") || strings.Contains(ap, "/current") {
		t.Fatalf("apache:\n%s", ap)
	}
	cd := RenderCaddyfile([]Site{s})
	if !strings.Contains(cd, "root * "+root+"\n") || strings.Contains(cd, "/current") {
		t.Fatalf("caddy:\n%s", cd)
	}
	// Plain PHP from the release itself: dotfiles (.env) are still never served.
	p := Site{Domain: "shop.example.com", Kind: "php", Releases: true, Release: "20261201-103002"}
	if ng := RenderNginxSite(p); !strings.Contains(ng, "root "+phpBase+"/releases/20261201-103002;") || !strings.Contains(ng, `location ~ /\.(?!well-known)`) {
		t.Fatalf("%s", ng)
	}
	// Without a release yet, the old public/ (the placeholder) is served.
	p.Release = ""
	if ng := RenderNginxSite(p); !strings.Contains(ng, "root "+phpBase+"/public;") || strings.Contains(ng, "disable_symlinks") {
		t.Fatalf("%s", ng)
	}
}

// ---- processes, tasks, files, SFTP, backups

func TestProcessesAndTasksOfAReleaseModeSiteRunFromCurrent(t *testing.T) {
	s := Site{Domain: "shop.example.com", Kind: "php", Preset: "laravel", Releases: true}
	e, _, _ := phpRig(t, laravelSite)
	for _, script := range []string{"artisan", "bin/console", "worker.php"} {
		p := Proc{ID: "aaaaaaaa", Domain: s.Domain, Name: "q", Script: script, Args: []string{"queue:work"}, Memory: 256}
		if err := p.validate(s); err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		unit := procService(e, s, p)
		if !strings.Contains(unit, "ExecStart=/usr/bin/php8.4 "+phpBase+"/current/"+script+" queue:work\n") || !strings.Contains(unit, "WorkingDirectory="+phpBase+"/current\n") {
			t.Fatalf("%s:\n%s", script, unit)
		}
	}
	// The two names only, and only in release mode.
	old := Site{Domain: "shop.example.com", Kind: "php"}
	for _, script := range []string{"artisan", "bin/console"} {
		if err := (Proc{Domain: s.Domain, Name: "q", Script: script, Memory: 256}).validate(old); err == nil {
			t.Errorf("%s allowed outside release mode", script)
		}
	}
	for _, script := range []string{"artisan2", "bin/console.sh", "./artisan", "bin/../artisan", "Artisan", "artisan "} {
		if err := (Proc{Domain: s.Domain, Name: "q", Script: script, Memory: 256}).validate(s); err == nil {
			t.Errorf("%q allowed", script)
		}
	}
	j := CronJob{ID: "bbbbbbbb", Domain: s.Domain, Name: "sched", Kind: "php", Script: "artisan", Args: []string{"schedule:run"}, Timeout: 60}
	if !strings.Contains(jobExec(e, s, j), phpBase+"/current/artisan schedule:run") {
		t.Fatal(jobExec(e, s, j))
	}
	svc := sandboxedSiteServiceIn(s.Domain, "t", jobExec(e, s, j), 60, s.codeDir())
	if !strings.Contains(svc, "WorkingDirectory="+phpBase+"/current\n") {
		t.Fatalf("%s", svc)
	}
	// Saving such a task: allowed on the release-mode site, refused elsewhere.
	body := `{"domain":"shop.example.com","name":"sched","kind":"php","script":"artisan","args":["schedule:run"],"schedule":{"every":"minutes","minutes":1},"timeout":60,"enabled":true}`
	if _, err := run(CronSave, e, body); err != nil {
		t.Fatal(err)
	}
	e2, _, _ := phpRig(t, `{"domain":"shop.example.com","kind":"php"}`)
	if _, err := run(CronSave, e2, body); err == nil {
		t.Fatal("artisan accepted outside release mode")
	}
	if _, err := run(CronSave, e, `{"domain":"shop.example.com","name":"wp","kind":"wp","preset":"cron-run","schedule":{"every":"hourly"},"timeout":60}`); err == nil {
		t.Fatal("a WordPress task accepted on a release-mode site")
	}
}

func TestTheFileManagerChangesOnlyDataAndSFTPLandsThere(t *testing.T) {
	s := Site{Domain: "shop.example.com", Kind: "php", Releases: true}
	if fmDir(s) != phpBase {
		t.Fatal(fmDir(s))
	}
	for _, p := range []string{"data/.env", "data/storage/app/public/a.jpg", "data/x"} {
		if err := canWrite(s, p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"data", "data/", "releases/20261201-103002/public/index.php", "current/x", "public/x", "tmp/x", "datax/y", ".env", "releases"} {
		if err := canWrite(s, p); err == nil {
			t.Errorf("%s writable", p)
		}
	}
	a := sftpAccount{Domain: "shop.example.com", Name: "dev", User: sftpUser("shop.example.com", "dev"), Start: "data"}
	if a.forceCommand() != "internal-sftp -u 0027 -d /site/data -P symlink,hardlink" {
		t.Fatal(a.forceCommand())
	}
	a.Start = "../../etc"
	if a.check() == nil {
		t.Fatal("an unknown start folder was accepted")
	}
	if (sftpAccount{}).forceCommand() != "internal-sftp -u 0027 -d /site/public -P symlink,hardlink" {
		t.Fatal("the old layout changed")
	}
}

func TestABackupKeepsOnlyTheLiveReleaseAndARestoreMakesTheLinksAgain(t *testing.T) {
	e, fs, _ := phpRig(t, laravelSite)
	for _, id := range []string{"20261201-103002", "20261201-110000"} {
		e.Now = func() time.Time { return time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC) }
		if _, err := activate(t, e, fs, id); err != nil {
			t.Fatal(err)
		}
	}
	s := readSite(t, fs, "shop.example.com")
	ex := strings.Join(releaseBackupExcludes(e, s), " ")
	if ex != "./releases/20261201-103002 ./releases/20261201-103002.json" {
		t.Fatalf("%q", ex)
	}
	if releaseBackupExcludes(e, Site{Domain: "x.example.com", Kind: "php"}) != nil {
		t.Fatal("a site of the old layout got exclusions")
	}
	// After a restore: no links (stripped), files root's. The layout is made again.
	for k := range fs.links {
		delete(fs.links, k)
	}
	fs.specs = nil
	delete(fs.files, phpBase+"/releases/20261201-103002.json")
	delete(fs.dirs, phpBase+"/releases/20261201-103002")
	// Found on a real server: tar, run as root with the agent's umask, left
	// releases/ 0700 and the records 0600 (the web server answered "File not
	// found", and the next backup, made as the site's user, could not read them).
	rel := phpBase + "/releases/20261201-110000"
	fs.modes[phpBase+"/releases"], fs.owner[phpBase+"/releases"] = 0o700, [2]int{0, 999}
	fs.modes[rel+".json"] = 0o600
	if err := restoreReleaseLayout(context.Background(), e, s); err != nil {
		t.Fatal(err)
	}
	if fs.modes[phpBase+"/releases"] != 0o755 || fs.owner[phpBase+"/releases"] != [2]int{0, 0} || fs.modes[rel+".json"] != 0o644 {
		t.Fatalf("releases/ %o %v, record %o", fs.modes[phpBase+"/releases"], fs.owner[phpBase+"/releases"], fs.modes[rel+".json"])
	}
	var rec ReleaseMeta
	if json.Unmarshal(fs.files[rel+".json"], &rec) != nil || rec.ID != "20261201-110000" || !rec.PHP || rec.Created == 0 {
		t.Fatalf("record %s", fs.files[rel+".json"])
	}
	if fs.links[rel+"/storage"] != "../../data/storage" || fs.links[rel+"/public/storage"] != "../../../data/storage/app/public" || fs.links[phpBase+"/current"] != "releases/20261201-110000" {
		t.Fatalf("%v", fs.links)
	}
	if sp := fs.specs[rel]; sp.UID != 0 || sp.KeepExec {
		t.Fatalf("%+v", sp)
	}
	if sp := fs.specs[phpBase+"/data"]; sp.UID != siteUID {
		t.Fatalf("data/: %+v", sp)
	}
	// A record of a release that names links outside the closed list is not
	// trusted: the site's own settings are used instead.
	fs.files[rel+".json"] = []byte(`{"id":"20261201-110000","php":true,"links":[{"path":"storage","data":"../../../etc"}],"writable":["/etc"]}`)
	for k := range fs.links {
		delete(fs.links, k)
	}
	if err := restoreReleaseLayout(context.Background(), e, s); err != nil {
		t.Fatal(err)
	}
	if fs.links[rel+"/storage"] != "../../data/storage" {
		t.Fatalf("%v", fs.links)
	}
	for at, target := range fs.links {
		if strings.Contains(target, "etc") || strings.Contains(at, "/etc") {
			t.Fatalf("%s -> %s", at, target)
		}
	}
}

func TestOtherFeaturesRefuseAReleaseModeSiteClearly(t *testing.T) {
	e, fs, _ := phpRig(t, laravelSite+`,{"domain":"live.example.com","kind":"php"}`)
	fs.files[phpBase+"/public/wp-config.php"] = []byte("<?php") // planted by the site itself: still not WordPress
	cases := map[*Def]string{
		SiteCodeMode:     `{"domain":"shop.example.com","mode":"readonly"}`,
		WordPressUpdate:  `{"domain":"shop.example.com"}`,
		SiteWPCron:       `{"domain":"shop.example.com","enabled":true}`,
		WPRedis:          `{"domain":"shop.example.com","enabled":true}`,
		WordPressInstall: `{"domain":"shop.example.com","title":"T","admin_user":"admin","admin_password":"Correct-Horse-9-Battery","admin_email":"a@example.com"}`,
		AppInstall:       `{"domain":"shop.example.com","app":"joomla","title":"T","admin_user":"admin","admin_password":"Correct-Horse-9-Battery","admin_email":"a@example.com"}`,
		SiteStage:        `{"domain":"shop.example.com","target":"stg.example.com"}`,
		SiteLink:         `{"domain":"shop.example.com","live":"live.example.com"}`,
		TransferPack:     `{"domain":"shop.example.com"}`,
		SiteSyncPack:     `{"domain":"shop.example.com"}`,
		SitePreset:       `{"domain":"shop.example.com","preset":"plain"}`,
	}
	for d, body := range cases {
		_, err := run(d, e, body)
		if err == nil {
			t.Errorf("%s accepted a release-mode site", d.Name)
			continue
		}
		if msg := err.Error(); !strings.Contains(msg, "release mode") && !strings.Contains(msg, "release settings") {
			t.Errorf("%s: unclear refusal %q", d.Name, msg)
		}
	}
	// Previews and pushes check eligibility the same way.
	if err := stageEligible(e, readSite(t, fs, "shop.example.com")); err == nil || !strings.Contains(err.Error(), "release mode") {
		t.Fatalf("%v", err)
	}
	if _, err := wordPressSite(e, "shop.example.com"); err == nil || !strings.Contains(err.Error(), "release mode") {
		t.Fatalf("%v", err)
	}
}

func mkfifo(p string) error { return unix.Mkfifo(p, 0o644) }

// ---- the real file system: the agent never follows a link a site can plant

type releaseLayout struct {
	www, base, rel, outside string
	fs                      OSFS
	e                       *Env
}

func newReleaseLayout(t *testing.T) releaseLayout {
	t.Helper()
	tmp := t.TempDir()
	l := releaseLayout{www: filepath.Join(tmp, "www"), outside: filepath.Join(tmp, "outside")}
	l.base = filepath.Join(l.www, "shop.example.com")
	l.rel = filepath.Join(l.base, "releases", "20261201-103002")
	for _, d := range []string{l.rel, l.outside, filepath.Join(l.base, "data")} {
		mustT(t, os.MkdirAll(d, 0o755))
	}
	mustT(t, os.WriteFile(filepath.Join(l.outside, "victim"), []byte("keep"), 0o600))
	l.fs = OSFS{Roots: []string{l.www}, NoFollow: []string{l.www}}
	l.e = &Env{Files: l.fs}
	old1, old2 := releaseRootUID, releaseRootGID
	releaseRootUID, releaseRootGID = os.Getuid(), os.Getgid()
	t.Cleanup(func() { releaseRootUID, releaseRootGID = old1, old2 })
	return l
}

func (l releaseLayout) outsideUntouched(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(l.outside)
	if err != nil || len(entries) != 1 {
		t.Fatalf("something was created outside the site: %v %v", entries, err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.outside, "victim")); string(b) != "keep" || permOf(t, filepath.Join(l.outside, "victim")) != 0o600 {
		t.Fatal("a file outside the site was changed")
	}
	if permOf(t, l.outside) != 0o755 {
		t.Fatal("the folder outside the site was changed")
	}
}

func writeTree(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, f)
		mustT(t, os.MkdirAll(filepath.Dir(p), 0o755))
		mustT(t, os.WriteFile(p, []byte("<?php"), 0o755))
	}
}

func TestReleaseLinksAreMadeWithoutFollowingAndNeverFollowedAfterwards(t *testing.T) {
	l := newReleaseLayout(t)
	writeTree(t, l.rel, "public/index.php", "artisan", "vendor/autoload.php", "bootstrap/app.php")
	s := Site{Domain: "shop.example.com", Kind: "php", Preset: "laravel", Releases: true, WebDir: "public", Links: []string{"storage", ".env"}}
	if err := checkPHPBuild(l.e, s, l.rel); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	// The site swaps data/storage for a link to a folder outside: preparing
	// data/ fails instead of creating anything there.
	mustT(t, os.Symlink(l.outside, filepath.Join(l.base, "data", "storage")))
	if err := ensureReleaseDataAt(l.e, l.base, s, uid, gid); err == nil {
		t.Fatal("data/ was prepared through a link")
	}
	l.outsideUntouched(t)
	// The release is prepared anyway (the links name data/storage, they do
	// not go through it): modes set, exec bits dropped, links made with
	// relative targets, owned by the site's user.
	if err := preparePHPRelease(l.e, l.rel, releaseLinksFor(s), []string{"bootstrap/cache"}, uid, gid); err != nil {
		t.Fatal(err)
	}
	l.outsideUntouched(t)
	for at, want := range map[string]string{"storage": "../../data/storage", ".env": "../../data/.env", "public/storage": "../../../data/storage/app/public"} {
		got, err := os.Readlink(filepath.Join(l.rel, at))
		if err != nil || got != want {
			t.Fatalf("%s -> %q %v", at, got, err)
		}
	}
	if permOf(t, filepath.Join(l.rel, "artisan")) != 0o644 || permOf(t, filepath.Join(l.rel, "vendor")) != 0o755 {
		t.Fatal("an execute bit survived")
	}
	if fi, err := os.Lstat(filepath.Join(l.rel, "bootstrap", "cache")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Fatalf("writable folder: %v %v", fi, err)
	}
	// Every later step that touches the release: listing, the modes again,
	// a second hand-over of the writable folder, pruning. None follows a link.
	if entries, _, err := l.fs.ListTree(l.rel, 1000); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range entries {
			if strings.HasPrefix(e.Path, "storage/") {
				t.Fatalf("the listing went through a link: %s", e.Path)
			}
		}
	}
	mustT(t, l.fs.SetTree(l.rel, TreeSpec{UID: uid, GID: gid, DirMode: 0o700, FileMode: 0o600}))
	l.outsideUntouched(t)
	mustT(t, l.fs.SetTree(filepath.Join(l.rel, "bootstrap", "cache"), TreeSpec{UID: uid, GID: gid, DirMode: 0o777, FileMode: 0o666}))
	l.outsideUntouched(t)
	// A build that does it again is refused: the release holds links now.
	if err := checkPHPBuild(l.e, s, l.rel); err == nil {
		t.Fatal("a release with links passed the build check")
	}
	// Pruning removes the release and its links, nothing they point at.
	for i := 0; i < keepReleases+1; i++ {
		mustT(t, os.MkdirAll(filepath.Join(l.base, "releases", fmt.Sprintf("2026120%d-000000", i+2)), 0o755))
	}
	pruneReleases(l.e, l.base, "releases/20261207-000000")
	if _, err := os.Lstat(l.rel); !os.IsNotExist(err) {
		t.Fatalf("the oldest release was not pruned: %v", err)
	}
	l.outsideUntouched(t)
}

func TestAReleasesFolderSwappedForALinkIsNeverUsed(t *testing.T) {
	l := newReleaseLayout(t)
	e := l.e
	mustT(t, lockReleasesDir(e, l.base))
	mustT(t, os.Rename(filepath.Join(l.base, "releases"), filepath.Join(l.base, "releases.real")))
	mustT(t, os.Symlink(l.outside, filepath.Join(l.base, "releases")))
	if err := lockReleasesDir(e, l.base); err == nil {
		t.Fatal("a releases folder that is a link was accepted")
	}
	pruneReleases(e, l.base, "releases/20261201-103002")
	l.outsideUntouched(t)
}

func TestAWritableFolderSwappedForALinkIsNeverHandedOver(t *testing.T) {
	l := newReleaseLayout(t)
	writeTree(t, l.rel, "public/index.php")
	mustT(t, os.MkdirAll(filepath.Join(l.rel, "bootstrap"), 0o755))
	mustT(t, os.Symlink(l.outside, filepath.Join(l.rel, "bootstrap", "cache")))
	if err := preparePHPRelease(l.e, l.rel, nil, []string{"bootstrap/cache"}, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("a writable folder that is a link was handed over")
	}
	l.outsideUntouched(t)
}

func TestADataFolderSwappedForALinkStopsARestore(t *testing.T) {
	l := newReleaseLayout(t)
	mustT(t, os.RemoveAll(filepath.Join(l.base, "data")))
	mustT(t, os.Symlink(l.outside, filepath.Join(l.base, "data")))
	s := Site{Domain: "shop.example.com", Kind: "php", Preset: "laravel", Releases: true, WebDir: "public", Links: []string{"storage", ".env"}}
	if err := ensureReleaseDataAt(l.e, l.base, s, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("data/ was prepared through a link")
	}
	if err := l.fs.SetTree(filepath.Join(l.base, "data"), TreeSpec{UID: os.Getuid(), GID: os.Getgid(), DirMode: 0o777, FileMode: 0o666}); err != nil {
		t.Fatal(err)
	}
	l.outsideUntouched(t)
}

func TestTheBuildCheckSeesLinksPipesAndOddNamesOnDisk(t *testing.T) {
	l := newReleaseLayout(t)
	writeTree(t, l.rel, "public/index.php", "artisan", "vendor/autoload.php")
	s := Site{Domain: "shop.example.com", Kind: "php", Preset: "laravel", Releases: true, WebDir: "public", Links: []string{"storage", ".env"}}
	mustT(t, checkPHPBuild(l.e, s, l.rel))
	// Odd names that stay inside the release are only files.
	writeTree(t, l.rel, "public/a b;c$(x).php", "public/ünïcode.txt", "public/new\nline.php")
	mustT(t, checkPHPBuild(l.e, s, l.rel))
	for name, plant := range map[string]func(){
		"link to a folder": func() { mustT(t, os.Symlink(l.outside, filepath.Join(l.rel, "public", "x"))) },
		"link to a file":   func() { mustT(t, os.Symlink("/etc/passwd", filepath.Join(l.rel, "vendor", "p"))) },
		"pipe":             func() { mustT(t, mkfifo(filepath.Join(l.rel, "public", "p"))) },
		"storage folder":   func() { mustT(t, os.MkdirAll(filepath.Join(l.rel, "storage"), 0o755)) },
		".env file":        func() { mustT(t, os.WriteFile(filepath.Join(l.rel, ".env"), nil, 0o644)) },
		".git deep inside": func() { mustT(t, os.MkdirAll(filepath.Join(l.rel, "vendor", "a", ".git"), 0o755)) },
		"dangling link":    func() { mustT(t, os.Symlink("/nonexistent", filepath.Join(l.rel, "public", "d"))) },
	} {
		plant()
		if err := checkPHPBuild(l.e, s, l.rel); err == nil {
			t.Errorf("%s: accepted", name)
		}
		// Put the release back as it was.
		for _, p := range []string{"public/x", "vendor/p", "public/p", "storage", ".env", "vendor/a", "public/d"} {
			_ = os.RemoveAll(filepath.Join(l.rel, p))
		}
	}
	l.outsideUntouched(t)
	// A hard link is only a regular file to the check. It never gets that far:
	// archives with hard links are refused by the scan (see
	// TestAnArtifactOfAPHPSiteIsActivatedIntoARelease), a Git checkout writes
	// each file itself as an unprivileged user (fs.protected_hardlinks), the
	// site cannot write into a root-owned release, and handing a folder to the
	// site never gives away a file with more than one name that is not already
	// the site's (setTreeAt). This records the limit plainly.
	victim := filepath.Join(l.base, "data", "secret")
	mustT(t, os.WriteFile(victim, []byte("s"), 0o600))
	mustT(t, os.Link(victim, filepath.Join(l.rel, "public", "h")))
	if err := checkPHPBuild(l.e, s, l.rel); err != nil {
		t.Fatalf("a hard link is not visible to the check, yet it refused: %v", err)
	}
}

func TestListTreeNeverFollowsALinkAndReportsKinds(t *testing.T) {
	l := newReleaseLayout(t)
	writeTree(t, l.rel, "a/b.php")
	mustT(t, os.Symlink(l.outside, filepath.Join(l.rel, "a", "out")))
	mustT(t, mkfifo(filepath.Join(l.rel, "fifo")))
	entries, trunc, err := l.fs.ListTree(l.rel, 100)
	if err != nil || trunc {
		t.Fatal(err)
	}
	got := map[string]byte{}
	for _, e := range entries {
		got[e.Path] = e.Kind
	}
	if got["a"] != 'd' || got["a/b.php"] != 'f' || got["a/out"] != 'l' || got["fifo"] != 'o' || len(got) != 4 {
		t.Fatalf("%v", got)
	}
	if _, trunc, _ := l.fs.ListTree(l.rel, 2); !trunc {
		t.Fatal("the limit was not applied")
	}
	// The release itself swapped for a link is refused.
	other := filepath.Join(l.base, "releases", "20261201-110000")
	mustT(t, os.Symlink(l.outside, other))
	if _, _, err := l.fs.ListTree(other, 10); err == nil {
		t.Fatal("a release that is a link was listed")
	}
	// And outside the allowed folders nothing is listed.
	if _, _, err := l.fs.ListTree(l.outside, 10); err == nil {
		t.Fatal("a folder outside the allowed ones was listed")
	}
}

func TestDeployOnPushOfAPHPSiteWarnsAboutMigrations(t *testing.T) {
	e, _, _ := phpRig(t, laravelSite)
	res, err := run(DeployAutoSet, e, `{"domain":"shop.example.com","enabled":true,"repo":"https://github.com/acme/shop.git","ref":"deploy/main"}`)
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := res.(map[string]any)["warning"].(string); !strings.Contains(w, "migrations") {
		t.Fatalf("%v", res)
	}
	if _, err := run(DeployAutoSet, e, `{"domain":"shop.example.com","enabled":true,"repo":"https://github.com/acme/shop.git","ref":"main","dir":"app"}`); err == nil {
		t.Fatal("a folder was accepted for a PHP site")
	}
}
