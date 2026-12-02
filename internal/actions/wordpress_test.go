package actions

import (
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const fakePhar = "pretend this is wp-cli"

func init() {
	s := sha512.Sum512([]byte(fakePhar))
	wpcliSHA512 = hex.EncodeToString(s[:])
}

const wpGoodBody = `{"domain":"%s","title":"My Blog","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`

type wpRunner struct {
	fs       *memFS
	calls    []string
	stdin    []string
	tarball  []byte
	checksum string
	dpkg     string
	failOn   string
}

func (r *wpRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r *wpRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if in != nil {
		r.stdin = append(r.stdin, string(in))
	}
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	if strings.Contains(c, "curl") && strings.Contains(c, "latest.tar.gz.sha1") {
		return []byte(r.checksum + "\n"), nil
	}
	if strings.Contains(c, "curl") && strings.Contains(c, " -o ") {
		for i, a := range args {
			if a == "-o" {
				r.fs.files[args[i+1]] = r.tarball
				if strings.HasSuffix(args[i+1], "wp-cli.phar") {
					r.fs.files[args[i+1]] = []byte(fakePhar)
				}
			}
		}
	}
	if strings.Contains(c, "/usr/bin/tar") {
		for i, a := range args {
			if a == "-C" {
				r.fs.files[args[i+1]+"/wp-settings.php"] = []byte("<?php")
				r.fs.dirs[args[i+1]+"/wp-includes"] = true
			}
		}
	}
	return nil, nil
}

func wpEnv(good bool) (*Env, *memFS, *wpRunner) {
	e, fs, _ := phpEnv(true)
	tar := []byte("pretend this is a tarball")
	sum := sha1.Sum(tar)
	cs := hex.EncodeToString(sum[:])
	if !good {
		cs = strings.Repeat("0", 40)
	}
	r := &wpRunner{fs: fs, tarball: tar, checksum: cs, dpkg: "php-fpm ii  2:8.4\nphp-cli ii  2:8.4\ncurl ii  8.14\nmariadb-server ii  1:11.8\n"}
	e.Run = r
	// A PHP site that is already set up.
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	fs.files["/var/www/blog.example.com/public/index.php"] = []byte("<?php echo 'ready';")
	fs.dirs["/var/www/blog.example.com/public"] = true
	e.LookupUser = func(string) (int, int, error) { return 990, 989, nil }
	return e, fs, r
}

func wp(e *Env, domain string) (any, error) {
	return WordPressInstall.Run(context.Background(), e, json.RawMessage(fmt.Sprintf(wpGoodBody, domain)))
}

func TestWordPressIsVerifiedUnpackedAndConfigured(t *testing.T) {
	e, fs, r := wpEnv(true)
	res, err := wp(e, "blog.example.com")
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]string)
	if m["url"] != "https://blog.example.com/" || m["database"] == "" {
		t.Fatalf("%v", m)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"--proto =https --tlsv1.2", "https://wordpress.org/latest.tar.gz", "https://wordpress.org/latest.tar.gz.sha1",
		"--property=User=65534", "--property=ProtectSystem=strict", "--property=RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX",
		"/usr/bin/tar -xzf /var/www/.josjis-work-blog.example.com/wp.tar.gz --strip-components=1 --no-same-owner --no-same-permissions -C /var/www/.josjis-work-blog.example.com/x",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q\n%s", want, joined)
		}
	}
	// The downloader runs as an unprivileged user and the site's folder is
	// closed to it, so none of its folders may be inside the site's own.
	for _, c := range r.calls {
		if strings.Contains(c, wpcliPath) {
			continue // WP-CLI runs as the site's own user, in the site's folder, on purpose
		}
		if strings.Contains(c, "ReadWritePaths=/var/www/blog.example.com") || strings.Contains(c, "-C /var/www/blog.example.com/") {
			t.Errorf("the downloader was given a path inside the closed site folder: %s", c)
		}
	}
	// Unpacking has no network at all.
	for _, c := range r.calls {
		if strings.Contains(c, "/usr/bin/tar") && !strings.Contains(c, "PrivateNetwork=yes") {
			t.Error("the unpacking step has network access")
		}
	}
	cfg := string(fs.files["/var/www/blog.example.com/public/wp-config.php"])
	for _, want := range []string{"define('DB_NAME', '" + m["database"] + "');", "define('DISALLOW_FILE_EDIT', true);", "define('FORCE_SSL_ADMIN', true);", "require_once ABSPATH . 'wp-settings.php';"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("wp-config lacks %q", want)
		}
	}
	if strings.Count(cfg, "_KEY'")+strings.Count(cfg, "_SALT'") != 8 || strings.Contains(cfg, "put your unique phrase here") {
		t.Error("salts missing")
	}
	if fs.owner["/var/www/blog.example.com/public/**"] != [2]int{990, 989} {
		t.Error("files not handed to the site user")
	}
	if fs.dirs["/var/www/.josjis-work-blog.example.com"] || len(fs.files["/var/www/.josjis-work-blog.example.com/wp.tar.gz"]) != 0 {
		t.Error("the work folder was not cleaned up")
	}
	if !strings.Contains(strings.Join(r.stdin, "\n"), "CREATE DATABASE `"+m["database"]+"`") {
		t.Error("the database was not created")
	}
}

func TestAChecksumMismatchDiscardsTheDownloadAndChangesNothing(t *testing.T) {
	e, fs, r := wpEnv(false)
	if _, err := wp(e, "blog.example.com"); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err %v", err)
	}
	if _, ok := fs.files["/var/www/blog.example.com/public/wp-config.php"]; ok {
		t.Fatal("wp-config written after a bad checksum")
	}
	if len(r.stdin) != 0 {
		t.Fatal("a database was created after a bad checksum")
	}
	for _, c := range r.calls {
		if strings.Contains(c, "/usr/bin/tar") {
			t.Fatal("an unverified archive was unpacked")
		}
	}
	if len(fs.files["/var/www/blog.example.com/public/index.php"]) == 0 {
		t.Fatal("the site's page was removed")
	}
}

func TestWordPressRefusesWrongTargets(t *testing.T) {
	// Not a PHP site, unknown site, already installed, not empty, missing prerequisites.
	e, _, _ := wpEnv(true)
	for _, d := range []string{"other.example.com", "../x", ""} {
		if _, err := wp(e, d); err == nil {
			t.Errorf("accepted %q", d)
		}
	}
	e2, fs2, _ := wpEnv(true)
	fs2.dirs["/var/www/blog.example.com/public/wp-includes"] = true
	if _, err := wp(e2, "blog.example.com"); err == nil {
		t.Error("installed over an existing WordPress")
	}
	e3, fs3, _ := wpEnv(true)
	fs3.files["/var/www/blog.example.com/public/mine.php"] = []byte("my code")
	if _, err := wp(e3, "blog.example.com"); err == nil {
		t.Error("installed into a folder with the user's files")
	}
	e4, _, r4 := wpEnv(true)
	r4.dpkg = "php-fpm ii  2:8.4\nphp-cli ii  2:8.4\ncurl ii  8\n"
	if _, err := wp(e4, "blog.example.com"); err == nil || !strings.Contains(err.Error(), "MariaDB") {
		t.Errorf("err %v", err)
	}
	for _, bad := range []string{`{"domain":"blog.example.com","repo":"https://x/y"}`, `{"domain":"blog.example.com","extra":1}`, `{"domain":"blog.example.com"}`, `[]`} {
		e5, _, _ := wpEnv(true)
		if _, err := WordPressInstall.Run(context.Background(), e5, json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if WordPressInstall.MinRole != RoleAdmin || !WordPressInstall.Sensitive {
		t.Error("roles")
	}
}

func TestWordPressSecretsAreRandomAndQuoteSafe(t *testing.T) {
	a, _ := randomSecret(64)
	b, _ := randomSecret(64)
	if a == b || len(a) != 64 || strings.ContainsAny(a, "'\"\\$ ") {
		t.Fatalf("%q", a)
	}
	if wpDBName("blog.example.com") == wpDBName("shop.example.com") || len(wpDBName("blog.example.com")) != 10 {
		t.Fatal("database names")
	}
}

func TestWordPressSetupIsFinishedAsTheSiteUserWithThePasswordOnStdin(t *testing.T) {
	e, _, r := wpEnv(true)
	if _, err := wp(e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	var install string
	for _, c := range r.calls {
		if strings.Contains(c, " core install ") {
			install = c
		}
	}
	if install == "" {
		t.Fatalf("setup was not finished: %v", r.calls)
	}
	for _, want := range []string{
		"--property=User=" + siteUser("blog.example.com"), "--property=PrivateNetwork=yes", "--property=CapabilityBoundingSet=",
		"--property=TemporaryFileSystem=/var/www:ro", "--property=BindPaths=/var/www/blog.example.com", "--property=ReadWritePaths=/var/www/blog.example.com",
		"/usr/bin/php", wpcliPath, "--path=/var/www/blog.example.com/public", "--url=https://blog.example.com", "--title=My Blog",
		"--admin_user=webmaster", "--admin_email=me@example.com", "--skip-email", "--prompt=admin_password",
	} {
		if !strings.Contains(install, want) {
			t.Errorf("missing %q\n%s", want, install)
		}
	}
	for _, c := range r.calls {
		if strings.Contains(c, "correct-horse-battery") {
			t.Fatalf("the admin password is on a command line: %s", c)
		}
	}
	if !strings.Contains(strings.Join(r.stdin, "\n"), "correct-horse-battery\n") {
		t.Fatal("the password never reached WP-CLI")
	}
}

func TestAFailedSetupUndoesTheInstall(t *testing.T) {
	e, fs, r := wpEnv(true)
	r.failOn = " core install "
	if _, err := wp(e, "blog.example.com"); err == nil {
		t.Fatal("expected failure")
	}
	if _, ok := fs.files["/var/www/blog.example.com/public/wp-config.php"]; ok || fs.dirs["/var/www/blog.example.com/public/wp-includes"] {
		t.Fatal("WordPress files were left behind")
	}
	if len(fs.files["/var/www/blog.example.com/public/index.php"]) == 0 {
		t.Fatal("the site's page was not put back")
	}
	if !strings.Contains(strings.Join(r.stdin, "\n"), "DROP DATABASE IF EXISTS") {
		t.Fatal("the database was not dropped")
	}
	if strings.Contains(string(fs.files[databasesJSON]), "wp") {
		t.Fatal("the database is still recorded")
	}
}

func TestWordPressInstallRefusesBadAccountDetails(t *testing.T) {
	bad := []string{
		`{"domain":"blog.example.com","title":"","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`,
		`{"domain":"blog.example.com","title":"x\ny","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`,
		`{"domain":"blog.example.com","title":"T","admin_user":"Web Master","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`,
		`{"domain":"blog.example.com","title":"T","admin_user":"a","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`,
		`{"domain":"blog.example.com","title":"T","admin_user":"webmaster","admin_password":"short","admin_email":"me@example.com"}`,
		`{"domain":"blog.example.com","title":"T","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"not an email"}`,
		`{"domain":"blog.example.com","title":"T","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"a@b.c\nBcc: x@y.z"}`,
	}
	for _, b := range bad {
		e, fs, r := wpEnv(true)
		if _, err := WordPressInstall.Run(context.Background(), e, json.RawMessage(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(r.calls) != 0 || len(r.stdin) != 0 || len(fs.files["/var/www/blog.example.com/public/wp-config.php"]) != 0 {
			t.Errorf("%s had side effects", b)
		}
	}
}

func TestWPCLIIsPinnedAndNeverRunUnverified(t *testing.T) {
	e, fs, r := wpEnv(true)
	delete(fs.files, wpcliPath)
	if err := ensureWPCLI(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if string(fs.files[wpcliPath]) != fakePhar {
		t.Fatal("WP-CLI was not put in place")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "--proto =https --tlsv1.2") || !strings.Contains(strings.Join(r.calls, "\n"), wpcliURL) {
		t.Fatalf("calls %v", r.calls)
	}
	// A file that does not match is replaced, and a download that does not match is refused.
	fs.files[wpcliPath] = []byte("tampered")
	if wpcliOK(e) {
		t.Fatal("a changed WP-CLI was accepted")
	}
	r.tarball = []byte("not the phar") // the fake curl writes this for every file except wp-cli.phar
	old := wpcliSHA512
	wpcliSHA512 = strings.Repeat("0", 128)
	defer func() { wpcliSHA512 = old }()
	if err := ensureWPCLI(context.Background(), e); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err %v", err)
	}
	if string(fs.files[wpcliPath]) == fakePhar {
		t.Fatal("an unverified WP-CLI was installed")
	}
}
