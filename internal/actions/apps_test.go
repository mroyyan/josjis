package actions

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type appRunner struct {
	fs       *memFS
	calls    []string
	stdin    []string
	tarball  []byte
	dpkg     string
	failOn   string
	failText string
}

func (r *appRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r *appRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if in != nil {
		r.stdin = append(r.stdin, string(in))
	}
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return []byte(r.failText), errors.New("boom")
	}
	for i, a := range args {
		switch {
		case a == "-o" && strings.Contains(c, curlBin):
			r.fs.files[args[i+1]] = r.tarball
		case a == "-C" && strings.Contains(c, tarBin):
			r.fs.files[args[i+1]+"/index.php"] = []byte("<?php // joomla")
			r.fs.files[args[i+1]+"/installation/joomla.php"] = []byte("<?php // installer")
			r.fs.dirs[args[i+1]+"/installation"] = true
		case strings.HasSuffix(a, "/installation/joomla.php"):
			stage := strings.TrimSuffix(a, "/installation/joomla.php")
			r.fs.files[stage+"/configuration.php"] = []byte("<?php\nclass JConfig {\n\tpublic $log_path = '" + stage + "/administrator/logs';\n\tpublic $tmp_path = '" + stage + "/tmp';\n\tpublic $password = 'x';\n}\n")
			_ = r.fs.RemoveAll(stage + "/installation")
		}
	}
	return nil, nil
}

func appEnvFor(t *testing.T, good bool) (*Env, *memFS, *appRunner) {
	t.Helper()
	e, fs, _ := phpEnv(true)
	tar := []byte("pretend this is the joomla release")
	r := &appRunner{fs: fs, tarball: tar, dpkg: "php-fpm ii  2:8.4\nphp-cli ii  2:8.4\ncurl ii  8.14\nmariadb-server ii  1:11.8\n"}
	e.Run = r
	fs.files[sitesPath] = []byte(`[{"domain":"cms.example.com","kind":"php"}]`)
	fs.files["/var/www/cms.example.com/public/index.php"] = []byte("<?php echo 'ready';")
	fs.dirs["/var/www/cms.example.com/public"] = true
	e.LookupUser = func(string) (int, int, error) { return 990, 989, nil }
	// The pinned checksum is the real one; tests stand in their own file.
	orig := *oneClicks["joomla"]
	sum := sha512.Sum512(tar)
	j := orig
	j.SHA512 = hex.EncodeToString(sum[:])
	if !good {
		j.SHA512 = strings.Repeat("0", 128)
	}
	oneClicks["joomla"] = &j
	t.Cleanup(func() { oneClicks["joomla"] = &orig })
	return e, fs, r
}

const joomlaBody = `{"domain":"cms.example.com","app":"joomla","title":"My Site","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`

func TestJoomlaIsInstalledFromThePinnedReleaseWithoutAWebInstaller(t *testing.T) {
	e, fs, r := appEnvFor(t, true)
	res, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody))
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]string)
	if out["login"] != "https://cms.example.com/administrator/" || out["version"] != "6.2.2" {
		t.Errorf("result %v", out)
	}
	pub := "/var/www/cms.example.com/public"
	cfg := string(fs.files[pub+"/configuration.php"])
	if !strings.Contains(cfg, "'"+pub+"/tmp'") || !strings.Contains(cfg, "'"+pub+"/administrator/logs'") || strings.Contains(cfg, ".josjis-app") {
		t.Errorf("configuration.php still names the staging folder:\n%s", cfg)
	}
	if fs.Exists(pub+"/installation") || fs.Exists(pub+"/installation/joomla.php") {
		t.Error("the web installer is still there")
	}
	if fs.Exists("/var/www/cms.example.com/.josjis-app") || fs.Exists("/var/www/.josjis-work-cms.example.com") || fs.Exists("/var/www/cms.example.com/.josjis-placeholder/index.php") {
		t.Error("work folders were left behind")
	}
	// (The fake file system records modes under the staging path, where they were set.)
	staged := "/var/www/cms.example.com/.josjis-app/configuration.php"
	if fs.modes[staged] != 0o600 {
		t.Errorf("configuration.php is %o", fs.modes[staged])
	}
	all := strings.Join(r.calls, "\n")
	// Root never walks a tree the site user can still change by path: the tree is taken
	// from the user with fd-based tools, worked on, and only then handed back.
	stage := "/var/www/cms.example.com/.josjis-app"
	order := []string{
		"/usr/bin/chown -R -h root:root -- " + stage,
		"/usr/bin/chmod -R u=rwX,g=,o= -- " + stage,
		"/usr/bin/chmod -R u=rwX,g=rX,o= -- " + stage,
		"/usr/bin/chown -R -h 990:989 -- " + stage,
		"/usr/bin/chown -h 990:",
	}
	at := 0
	for _, want := range order {
		i := strings.Index(all[at:], want)
		if i < 0 {
			t.Fatalf("missing or out of order: %q\n%s", want, all)
		}
		at += i + len(want)
	}
	if i, j := strings.Index(all, "joomla.php install"), strings.Index(all, "chown -R -h root:root"); i < 0 || j < i {
		t.Error("the tree must be locked only after the installer ran")
	}
	// The download is pinned, https only and sandboxed; unpacking has no network.
	for _, want := range []string{"--proto =https --proto-redir =https", oneClicks["joomla"].URL, "--property=User=65534", "--property=PrivateNetwork=yes " + tarBin} {
		if !strings.Contains(all, want) {
			t.Errorf("calls lack %q\n%s", want, all)
		}
	}
	// The installer runs as the site's user in its sandbox; passwords only on stdin.
	var inst string
	for _, c := range r.calls {
		if strings.Contains(c, "joomla.php install") {
			inst = c
		}
	}
	u := siteUser("cms.example.com")
	for _, want := range []string{"--property=User=" + u, "--property=PrivateNetwork=yes", "--property=TemporaryFileSystem=/var/www:ro", "--setenv=SHELL_INTERACTIVE=1",
		"--admin-username=webmaster", "--admin-email=me@example.com", "--db-type=mysqli", "--db-encryption=0", "--public-folder=", "/var/www/cms.example.com/.josjis-app/installation/joomla.php"} {
		if !strings.Contains(inst, want) {
			t.Errorf("installer lacks %q\n%s", want, inst)
		}
	}
	if strings.Contains(all, "correct-horse-battery") || strings.Contains(inst, "--admin-password") || strings.Contains(inst, "--db-pass") {
		t.Error("a password reached a command line")
	}
	last := r.stdin[len(r.stdin)-1]
	if !strings.HasPrefix(last, "correct-horse-battery\n") || strings.Count(last, "\n") != 2 {
		t.Errorf("stdin %q", r.stdin)
	}
	// A second install is refused.
	if _, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody)); err == nil {
		t.Error("installed twice")
	}
}

func TestAChangedJoomlaDownloadIsDiscardedBeforeAnythingIsMade(t *testing.T) {
	e, fs, r := appEnvFor(t, false)
	_, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody))
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err %v", err)
	}
	all := strings.Join(r.calls, "\n")
	if strings.Contains(all, tarBin) || strings.Contains(all, "CREATE") || strings.Contains(all, "joomla.php") {
		t.Errorf("work went on after a bad checksum:\n%s", all)
	}
	if string(fs.files["/var/www/cms.example.com/public/index.php"]) != "<?php echo 'ready';" {
		t.Error("the site was touched")
	}
}

func TestAFailedJoomlaSetupIsUndone(t *testing.T) {
	e, fs, r := appEnvFor(t, true)
	r.failOn = "joomla.php install"
	r.failText = "Error: password correct-horse-battery is wrong"
	_, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody))
	if err == nil {
		t.Fatal("a failed setup was reported as done")
	}
	if strings.Contains(err.Error(), "correct-horse-battery") {
		t.Error("the error message holds the password")
	}
	if fs.Exists("/var/www/cms.example.com/.josjis-app") || fs.Exists("/var/www/cms.example.com/public/configuration.php") {
		t.Error("the staged files were left")
	}
	if string(fs.files["/var/www/cms.example.com/public/index.php"]) != "<?php echo 'ready';" {
		t.Error("the placeholder was lost")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "mariadb") {
		t.Error("no database calls at all")
	}
	if dbs, _ := loadDBs(e); len(dbs) != 0 {
		t.Errorf("the database was kept: %v", dbs)
	}
}

func TestJoomlaNeedsANewEnoughPHPAndAnEmptyPHPSite(t *testing.T) {
	e, fs, r := appEnvFor(t, true)
	fs.files[sitesPath] = []byte(`[{"domain":"cms.example.com","kind":"php","php_version":"8.2"}]`)
	fs.dirs["/etc/php/8.2/fpm/pool.d"] = true
	if _, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody)); err == nil || !strings.Contains(err.Error(), "PHP 8.3") {
		t.Errorf("PHP 8.2: %v", err)
	}
	fs.files[sitesPath] = []byte(`[{"domain":"cms.example.com","kind":"php"}]`)
	fs.files["/var/www/cms.example.com/public/other.php"] = []byte("x")
	if _, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody)); err == nil {
		t.Error("a site with files was accepted")
	}
	fs.files[sitesPath] = []byte(`[{"domain":"cms.example.com","kind":"static"}]`)
	if _, err := AppInstall.Run(context.Background(), e, []byte(joomlaBody)); err == nil {
		t.Error("a static site was accepted")
	}
	if strings.Contains(strings.Join(r.calls, "\n"), curlBin) {
		t.Error("downloaded for a site that cannot take it")
	}
}

func TestOneClickInstallRefusesHostileInput(t *testing.T) {
	e, fs, r := appEnvFor(t, true)
	mut := func(field, value string) string {
		return strings.Replace(joomlaBody, field, value, 1)
	}
	bad := []string{
		mut(`"app":"joomla"`, `"app":"../joomla"`),
		mut(`"app":"joomla"`, `"app":"wordpress"`),
		mut(`"app":"joomla"`, `"app":""`),
		mut(`"title":"My Site"`, `"title":"a\nb"`),
		mut(`"title":"My Site"`, `"title":"a\u0000b"`),
		mut(`"title":"My Site"`, `"title":"$(id)"`),
		mut(`"title":"My Site"`, `"title":"100%n"`),
		mut(`"title":"My Site"`, `"title":"a;b"`),
		mut(`"title":"My Site"`, `"title":"a\"b"`),
		mut(`"title":"My Site"`, `"title":" lead"`),
		mut(`"title":"My Site"`, `"title":"`+strings.Repeat("x", 101)+`"`),
		mut(`"admin_user":"webmaster"`, `"admin_user":"Admin;rm"`),
		mut(`"admin_user":"webmaster"`, `"admin_user":"--db-host=evil"`),
		mut(`"admin_password":"correct-horse-battery"`, `"admin_password":"short"`),
		mut(`"admin_password":"correct-horse-battery"`, `"admin_password":"correct-horse\nbattery"`),
		mut(`"admin_password":"correct-horse-battery"`, `"admin_password":"correct-horse-battery\n--db-pass"`),
		mut(`"admin_password":"correct-horse-battery"`, `"admin_password":" correct-horse-battery"`),
		mut(`"admin_password":"correct-horse-battery"`, `"admin_password":"`+strings.Repeat("x", 129)+`"`),
		mut(`"admin_email":"me@example.com"`, `"admin_email":"me@example.com --db-host=x"`),
		mut(`"admin_email":"me@example.com"`, `"admin_email":"x"`),
		mut(`"domain":"cms.example.com"`, `"domain":"../../etc"`),
		mut(`"domain":"cms.example.com"`, `"domain":"other.example.com"`),
		mut(`"domain"`, `"url":"https://evil.example/x.tar.gz","domain"`),
		mut(`"domain"`, `"sha512":"00","domain"`),
	}
	for _, b := range bad {
		if _, err := AppInstall.Run(context.Background(), e, []byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if len(r.calls) != 0 && strings.Contains(strings.Join(r.calls, "\n"), curlBin) {
		t.Errorf("hostile input reached the system:\n%s", strings.Join(r.calls, "\n"))
	}
	if fs.Exists("/var/www/cms.example.com/public/configuration.php") {
		t.Error("installed")
	}
	if AppInstall.MinRole != RoleAdmin || !AppInstall.Sensitive {
		t.Error("installing an app is for administrators with a fresh second factor")
	}
}

func TestPinnedReleasesAreHTTPSAndSHA512(t *testing.T) {
	for id, a := range oneClicks {
		if !strings.HasPrefix(a.URL, "https://") || len(a.SHA512) != 128 || strings.Trim(a.SHA512, "0123456789abcdef") != "" {
			t.Errorf("%s: %s %s", id, a.URL, a.SHA512)
		}
	}
	if fmt.Sprint(versionAtLeast("8.4", "8.3"), versionAtLeast("8.2", "8.3"), versionAtLeast("8.3", "8.3"), versionAtLeast("10.0", "8.3"), versionAtLeast("8.10", "8.3")) != "true false true true true" {
		t.Error("version compare")
	}
}
