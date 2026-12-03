package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// purgeEnv is a site environment where the site's user exists (uid 990) and
// so does its group until groupdel runs.
func purgeEnv(t *testing.T) (*Env, *memFS, *scriptRunner) {
	t.Helper()
	e, fs, r := siteEnv()
	e.LookupUser = func(name string) (int, int, error) {
		if name == siteUser("a.example.com") {
			return 990, 990, nil
		}
		return 0, 0, errors.New("no such user")
	}
	e.LookupGroup = func(name string) (int, error) {
		for _, c := range r.calls {
			if strings.Contains(c, "groupdel -- "+name) || strings.Contains(c, "userdel -- "+name) {
				return 0, errors.New("gone")
			}
		}
		if name == siteUser("a.example.com") {
			return 990, nil
		}
		return 0, errors.New("no such group")
	}
	_ = add(t, e, `{"domain":"a.example.com","kind":"static"}`)
	_ = add(t, e, `{"domain":"b.example.com","kind":"static"}`)
	fs.files["/var/www/.quarantine-a.example.com-20261203-101010/public/index.php"] = []byte("old")
	fs.files["/var/www/.push-old-a.example.com-20261203-101010/x"] = []byte("old")
	fs.files["/var/www/.quarantine-b.example.com-20261203-101010/public/index.php"] = []byte("b's")
	fs.files["/var/www/.quarantine-a.example.com-junk/x"] = []byte("not ours")
	fs.files[cacheDir("a.example.com")+"/0/ab"] = []byte("cached")
	fs.files[cacheDir("b.example.com")+"/0/ab"] = []byte("cached")
	for _, d := range []string{"/var/www/a.example.com", "/var/www/b.example.com", "/var/www/.quarantine-a.example.com-20261203-101010", "/var/www/.push-old-a.example.com-20261203-101010",
		"/var/www/.quarantine-b.example.com-20261203-101010", "/var/www/.quarantine-a.example.com-junk", cacheDir("a.example.com"), cacheDir("b.example.com")} {
		fs.dirs[d] = true
	}
	r.calls = nil
	return e, fs, r
}

func removeSiteBody(t *testing.T, e *Env, body string) map[string]any {
	t.Helper()
	res, err := SiteRemove.Run(context.Background(), e, json.RawMessage(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func ran(r *scriptRunner, part string) bool {
	for _, c := range r.calls {
		if strings.Contains(c, part) {
			return true
		}
	}
	return false
}

// Unticked (the default), the removal is today's: nothing of the site's files,
// user or logs is touched and the answer has no "files".
func TestRemoveWithoutDeleteFilesLeavesEverything(t *testing.T) {
	for _, body := range []string{`{"domain":"a.example.com"}`, `{"domain":"a.example.com","delete_files":false}`} {
		e, fs, r := purgeEnv(t)
		out := removeSiteBody(t, e, body)
		if _, ok := out["files"]; ok {
			t.Fatalf("%s: answer %v", body, out)
		}
		for _, bin := range []string{userdelBin, groupdelBin, findBin, pkillBin} {
			if ran(r, bin) {
				t.Fatalf("%s: %s ran", body, bin)
			}
		}
		for _, p := range []string{"/var/www/a.example.com/releases/initial/index.html", "/var/www/.quarantine-a.example.com-20261203-101010/public/index.php", cacheDir("a.example.com") + "/0/ab"} {
			if _, ok := fs.files[p]; !ok {
				t.Fatalf("%s: %s was deleted", body, p)
			}
		}
	}
}

func TestRemoveWithDeleteFilesDeletesWhatTheSiteLeft(t *testing.T) {
	e, fs, r := purgeEnv(t)
	out := removeSiteBody(t, e, `{"domain":"a.example.com","delete_files":true}`)
	files, _ := out["files"].(map[string]any)
	want := map[string]string{"folder": "deleted", "set_aside": "deleted (2 folder(s))", "user": "deleted", "logs": "deleted", "page_cache": "deleted"}
	for k, v := range want {
		if files[k] != v {
			t.Errorf("%s: %v, want %q", k, files[k], v)
		}
	}
	if out["result"] != "removed" || !strings.Contains(fmt.Sprint(out["not_deleted"]), "backups") {
		t.Errorf("answer %v", out)
	}
	for p := range fs.files {
		if strings.HasPrefix(p, "/var/www/a.example.com/") || strings.Contains(p, "-a.example.com-2026") || strings.HasPrefix(p, cacheDir("a.example.com")+"/") {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range []string{"/var/www/b.example.com/releases/initial/index.html", "/var/www/.quarantine-b.example.com-20261203-101010/public/index.php", "/var/www/.quarantine-a.example.com-junk/x", cacheDir("b.example.com") + "/0/ab"} {
		if _, ok := fs.files[p]; !ok {
			t.Errorf("%s (not the removed site's) was deleted", p)
		}
	}
	u := siteUser("a.example.com")
	for _, c := range []string{pkillBin + " --signal KILL --uid 990", pkillBin + " --signal KILL --euid 990", userdelBin + " -- " + u} {
		if !ran(r, c) {
			t.Errorf("did not run %q: %v", c, r.calls)
		}
	}
	if ran(r, groupdelBin) {
		t.Error("groupdel ran although userdel removed the group")
	}
	// The processes end before the files go, and the user goes after them.
	idx := func(part string) int {
		for i, c := range r.calls {
			if strings.Contains(c, part) {
				return i
			}
		}
		return -1
	}
	if !(idx(pkillBin) < idx(userdelBin)) {
		t.Errorf("order: %v", r.calls)
	}
	var find string
	for _, c := range r.calls {
		if strings.Contains(c, findBin) {
			find = c
		}
	}
	if !strings.Contains(find, "/var/log -mindepth 2 -maxdepth 2") || !strings.Contains(find, "-delete") || strings.Contains(find, "-L") || strings.ContainsAny(find, "$%") {
		t.Errorf("find: %s", find)
	}
}

// Refused params change nothing: the site stays.
func TestRemoveRefusesBadDeleteFiles(t *testing.T) {
	e, fs, r := purgeEnv(t)
	for _, body := range []string{
		`{"domain":"a.example.com","delete_files":"yes"}`,
		`{"domain":"a.example.com","delete_files":1}`,
		`{"domain":"a.example.com","delete_files":true,"also":"x"}`,
		`{"domain":"a.example.com","deleteFiles":true}`,
	} {
		if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(body)); err == nil {
			t.Errorf("%s accepted", body)
		}
	}
	if len(r.calls) != 0 || !strings.Contains(string(fs.files[caddyfilePath]), "a.example.com") {
		t.Fatal("a refused call changed something")
	}
}

func TestRemoveHostileDomainsNeverReachTheDeletion(t *testing.T) {
	for _, d := range []string{"../etc", "a/b", "a.example.com/../../etc", "a\x00.example.com", "A.EXAMPLE.COM", "", ".", "..", "/etc", "example..com", "*.example.com", "a.example.com\n"} {
		e, _, r := purgeEnv(t)
		body, _ := json.Marshal(map[string]any{"domain": d, "delete_files": true})
		if _, err := SiteRemove.Run(context.Background(), e, body); err == nil {
			t.Errorf("%q accepted", d)
		}
		if len(r.calls) != 0 {
			t.Errorf("%q: ran %v", d, r.calls)
		}
		// The deletion steps check again on their own.
		f, s := purgeSiteFolders(newMemFS(), "/var/www", d)
		if !strings.HasPrefix(f, "kept") || !strings.HasPrefix(s, "kept") {
			t.Errorf("%q: folders %q %q", d, f, s)
		}
		if l := purgeLogs(context.Background(), e, d); !strings.HasPrefix(l, "kept") || len(r.calls) != 0 {
			t.Errorf("%q: logs %q", d, l)
		}
	}
}

// A site that is still in the list keeps its folder and user: nothing is deleted.
func TestPurgeRefusesWhileAnotherSiteUsesTheFolder(t *testing.T) {
	e, fs, r := purgeEnv(t)
	got := purgeSite(context.Background(), e, "a.example.com", []Site{{Domain: "b.example.com"}, {Domain: "a.example.com"}})
	for _, k := range []string{"folder", "set_aside", "user", "logs", "page_cache"} {
		if !strings.HasPrefix(got[k], "kept: another site") {
			t.Errorf("%s: %q", k, got[k])
		}
	}
	if len(r.calls) != 0 {
		t.Fatalf("ran %v", r.calls)
	}
	if _, ok := fs.files["/var/www/a.example.com/releases/initial/index.html"]; !ok {
		t.Fatal("the folder was deleted")
	}
}

// Only a site user (the exact name siteUser makes, a system user's ID) is ever
// given to userdel or pkill.
func TestPurgeNeverDeletesAUserThatIsNotASiteUser(t *testing.T) {
	for _, uid := range []int{0, 1, 33, 99} {
		e, _, r := purgeEnv(t)
		e.LookupUser = func(string) (int, int, error) { return uid, uid, nil }
		got := purgeSite(context.Background(), e, "a.example.com", nil)
		if !strings.HasPrefix(got["user"], "kept") || ran(r, userdelBin) || ran(r, pkillBin) || ran(r, groupdelBin) {
			t.Errorf("uid %d: %q %v", uid, got["user"], r.calls)
		}
	}
	for _, n := range []string{"root", "www-data", "p0123", "p0123456789a", "P0123456789", "sf0123456789", "p0123456789\n"} {
		if siteUserRe.MatchString(n) {
			t.Errorf("%q passes as a site user", n)
		}
	}
	if !siteUserRe.MatchString(siteUser("a.example.com")) {
		t.Fatal("siteUser's own names must pass")
	}
	// No user: nothing to delete, and no userdel.
	e, _, r := purgeEnv(t)
	e.LookupUser = func(string) (int, int, error) { return 0, 0, errors.New("none") }
	e.LookupGroup = func(string) (int, error) { return 0, errors.New("none") }
	if got := purgeSite(context.Background(), e, "a.example.com", nil); got["user"] != partNone || ran(r, userdelBin) || ran(r, pkillBin) {
		t.Errorf("%q %v", got["user"], r.calls)
	}
}

type failRemoveFS struct {
	*memFS
	fail string
}

func (f failRemoveFS) RemoveAll(p string) error {
	if p == f.fail {
		return errors.New("busy")
	}
	return f.memFS.RemoveAll(p)
}

// A failed part is reported and the rest goes on; the removal itself succeeds.
func TestPurgeReportsPartialFailures(t *testing.T) {
	e, _, r := purgeEnv(t)
	r.failOn = userdelBin
	out := removeSiteBody(t, e, `{"domain":"a.example.com","delete_files":true}`)
	files := out["files"].(map[string]any)
	if !strings.HasPrefix(fmt.Sprint(files["user"]), "kept: userdel failed") || files["folder"] != "deleted" || files["logs"] != "deleted" || files["page_cache"] != "deleted" {
		t.Errorf("%v", files)
	}

	e, _, r = purgeEnv(t)
	r.failOn = findBin
	files = removeSiteBody(t, e, `{"domain":"a.example.com","delete_files":true}`)["files"].(map[string]any)
	if !strings.HasPrefix(fmt.Sprint(files["logs"]), "kept") || files["user"] != "deleted" {
		t.Errorf("%v", files)
	}

	e, _, r = purgeEnv(t)
	r.failOn = groupdelBin
	e.LookupGroup = func(string) (int, error) { return 990, nil } // userdel left the group
	files = removeSiteBody(t, e, `{"domain":"a.example.com","delete_files":true}`)["files"].(map[string]any)
	if !strings.Contains(fmt.Sprint(files["user"]), "its group") {
		t.Errorf("%v", files)
	}

	// The folder could not be deleted: the user stays too, so the files that
	// are left never pass to a new user given the same ID.
	e, fs, r := purgeEnv(t)
	e.Files = failRemoveFS{fs, "/var/www/a.example.com"}
	files = removeSiteBody(t, e, `{"domain":"a.example.com","delete_files":true}`)["files"].(map[string]any)
	if !strings.HasPrefix(fmt.Sprint(files["folder"]), "kept") || !strings.HasPrefix(fmt.Sprint(files["user"]), "kept: some of the site's files") || ran(r, userdelBin) {
		t.Errorf("%v %v", files, r.calls)
	}
	if files["page_cache"] != "deleted" || files["logs"] != "deleted" {
		t.Errorf("%v", files)
	}
}

func TestRemoveTargetSaysWhenFilesGo(t *testing.T) {
	if got := siteRemoveTarget(json.RawMessage(`{"domain":"a.example.com","delete_files":true}`)); got != "a.example.com (and its files)" {
		t.Error(got)
	}
	if got := siteRemoveTarget(json.RawMessage(`{"domain":"a.example.com"}`)); got != "a.example.com" {
		t.Error(got)
	}
	if got := siteRemoveTarget(json.RawMessage(`{"domain":"../x","delete_files":true}`)); got != "invalid" {
		t.Error(got)
	}
}

func TestSiteLogPatternMatchesOnlyTheSitesOwnLogs(t *testing.T) {
	re := regexp.MustCompile(`^(?:` + siteLogRe("a.com") + `)$`)
	yes := []string{
		"/var/log/nginx/josjis-a.com.access.log", "/var/log/nginx/josjis-a.com.error.log", "/var/log/nginx/josjis-a.com.filter.log",
		"/var/log/nginx/josjis-a.com.access.log.1", "/var/log/nginx/josjis-a.com.access.log.12.gz",
		"/var/log/apache2/josjis-a.com.error.log.2.gz",
		"/var/log/caddy/a.com.access.log", "/var/log/caddy/a.com.access-2026-12-03T10-00-00.000.log", "/var/log/caddy/a.com.access-2026-12-03T10-00-00.000.log.gz",
	}
	no := []string{
		"/var/log/nginx/josjis-b.a.com.access.log", "/var/log/nginx/josjis-a.com.evil.access.log", "/var/log/nginx/josjis-axcom.access.log",
		"/var/log/nginx/josjis-a.com.access.log.x.access.log", "/var/log/nginx/josjis-a.com.access.log.1.gz.bak", "/var/log/nginx/sub/josjis-a.com.access.log",
		"/var/log/josjis-a.com.access.log", "/var/log/nginx/access.log", "/var/log/nginx/error.log", "/var/log/caddy/b.a.com.access.log",
		"/var/log/caddy/a.com.error.log", "/var/log/caddy/a.com.access-x.log", "/var/log/syslog", "/etc/passwd",
		"/var/log/nginx/josjis-a.com-2026.access.log", "/var/log/caddy/a.com.access.log.1",
	}
	for _, p := range yes {
		if !re.MatchString(p) {
			t.Errorf("%s not matched", p)
		}
	}
	for _, p := range no {
		if re.MatchString(p) {
			t.Errorf("%s matched", p)
		}
	}
	if strings.ContainsAny(siteLogRe("a-b.example.com"), "$%") {
		t.Error("systemd-run would expand the pattern")
	}
}

func TestLeftoverPatternMatchesOnlyTheSitesOwnFolders(t *testing.T) {
	re := leftoverRe("a.com")
	for _, n := range []string{".quarantine-a.com-20261203-101010", ".push-old-a.com-20261203-101010", ".push-failed-a.com-20261203-101010", ".push-undone-a.com-20261203-101010", ".push-prev-a.com", ".restore-a.com", ".stage-a.com"} {
		if !re.MatchString(n) {
			t.Errorf("%s not matched", n)
		}
	}
	for _, n := range []string{"a.com", ".quarantine-b.a.com-20261203-101010", ".quarantine-a.com-x-20261203-101010", ".quarantine-a.com-20261203-101010-1", ".quarantine-a.com", ".push-a.com", ".push-prev-b.a.com", ".stage-a.comx", ".josjis-work-a.com", ".josjis-update", "..", ".quarantine-axcom-20261203-101010"} {
		if re.MatchString(n) {
			t.Errorf("%s matched", n)
		}
	}
}

// ------------------------------------------------- on the real file system

func purgeLayout(t *testing.T) (www, outside string, fs OSFS) {
	t.Helper()
	base := t.TempDir()
	www, outside = filepath.Join(base, "www"), filepath.Join(base, "etc")
	mustT(t, os.MkdirAll(www, 0o755))
	mustT(t, os.MkdirAll(outside, 0o755))
	for _, n := range []string{"passwd", "shadow"} {
		mustT(t, os.WriteFile(filepath.Join(outside, n), []byte("root:x:0:0"), 0o644))
	}
	return www, outside, OSFS{Roots: []string{www}, NoFollow: []string{www}}
}

func intact(t *testing.T, outside string) {
	t.Helper()
	for _, n := range []string{"passwd", "shadow"} {
		if b, err := os.ReadFile(filepath.Join(outside, n)); err != nil || string(b) != "root:x:0:0" {
			t.Fatalf("%s outside the site was touched: %v", n, err)
		}
	}
}

// The site's folder is a link (to /etc, say): it is refused, the link stays,
// and nothing it points at is touched.
func TestPurgeRefusesASiteFolderThatIsALink(t *testing.T) {
	www, outside, fs := purgeLayout(t)
	link := filepath.Join(www, "a.example.com")
	mustT(t, os.Symlink(outside, link))
	mustT(t, os.Symlink(outside, filepath.Join(www, ".quarantine-a.example.com-20261203-101010")))
	folder, _ := purgeSiteFolders(fs, www, "a.example.com")
	if !strings.HasPrefix(folder, "kept") || !strings.Contains(folder, "link") {
		t.Errorf("folder: %q", folder)
	}
	if _, err := os.Readlink(link); err != nil {
		t.Error("the link was removed")
	}
	intact(t, outside)
}

// Links inside the folder point outside: they are removed as links, and what
// they point at stays.
func TestPurgeDeletesLinksInsideTheFolderNotTheirTargets(t *testing.T) {
	www, outside, fs := purgeLayout(t)
	site := filepath.Join(www, "a.example.com")
	mustT(t, os.MkdirAll(filepath.Join(site, "public", "deep"), 0o755))
	mustT(t, os.WriteFile(filepath.Join(site, "public", "index.php"), []byte("x"), 0o644))
	mustT(t, os.Symlink(outside, filepath.Join(site, "public", "etc")))
	mustT(t, os.Symlink(filepath.Join(outside, "passwd"), filepath.Join(site, "public", "deep", "passwd")))
	mustT(t, os.Symlink("../../..", filepath.Join(site, "public", "deep", "up")))
	q := filepath.Join(www, ".quarantine-a.example.com-20261203-101010")
	mustT(t, os.MkdirAll(q, 0o755))
	mustT(t, os.Symlink(outside, filepath.Join(q, "etc")))
	other := filepath.Join(www, ".quarantine-b.example.com-20261203-101010")
	mustT(t, os.MkdirAll(other, 0o755))
	bsite := filepath.Join(www, "b.example.com")
	mustT(t, os.MkdirAll(bsite, 0o755))

	folder, setAside := purgeSiteFolders(fs, www, "a.example.com")
	if folder != partDeleted || setAside != "deleted (1 folder(s))" {
		t.Fatalf("%q %q", folder, setAside)
	}
	for _, p := range []string{site, q} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range []string{other, bsite} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s (another site's) was deleted", p)
		}
	}
	intact(t, outside)
}

// While the deletion runs, the site's code (which may still have been
// running at that moment in a real attack) keeps swapping a folder for a link
// to outside. Whatever the outcome for the site's folder, nothing outside it
// is deleted.
func TestPurgeIsNotRedirectedByALinkPlantedWhileDeleting(t *testing.T) {
	www, outside, fs := purgeLayout(t)
	const n = 1500
	for i := 0; i < n; i++ {
		mustT(t, os.WriteFile(filepath.Join(outside, fmt.Sprintf("f%05d", i)), []byte("keep"), 0o644))
	}
	deadline := time.Now().Add(raceBudget)
	for round := 0; time.Now().Before(deadline); round++ {
		site := filepath.Join(www, "a.example.com")
		a := filepath.Join(site, "public", "a")
		mustT(t, os.MkdirAll(a, 0o755))
		for i := 0; i < n; i++ {
			mustT(t, os.WriteFile(filepath.Join(a, fmt.Sprintf("f%05d", i)), nil, 0o644))
		}
		var stop atomic.Bool
		done := make(chan struct{})
		go func() {
			defer close(done)
			for !stop.Load() {
				_ = os.Rename(a, a+".real")
				_ = os.Symlink(outside, a)
				_ = os.Symlink(outside, filepath.Join(site, "public", "planted"))
				_ = os.Remove(a)
				_ = os.Rename(a+".real", a)
			}
		}()
		_, _ = purgeSiteFolders(fs, www, "a.example.com")
		stop.Store(true)
		<-done
		for i := 0; i < n; i++ {
			if _, err := os.Stat(filepath.Join(outside, fmt.Sprintf("f%05d", i))); err != nil {
				t.Fatalf("round %d: a file outside the site was deleted", round)
			}
		}
		intact(t, outside)
		_ = os.RemoveAll(site) // the test's own clean-up, by Go's link-safe RemoveAll
	}
}
