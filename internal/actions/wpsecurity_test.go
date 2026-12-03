package actions

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"josjis/internal/backupcrypt"
)

func md5hex(s string) string { h := md5.Sum([]byte(s)); return hex.EncodeToString(h[:]) }

type sec struct {
	*Env
	fs *memFS
	r  *secRunner
}

type secRunner struct {
	fs      *memFS
	dpkg    string
	calls   []string
	stdin   []string
	curl    map[string]string // URL substring -> stdout
	failOn  string
	pipes   []string
	piped   map[string]string // what RunPipe read, by command
	tarData string
}

func (r *secRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r *secRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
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
	for k, v := range r.curl {
		if strings.Contains(c, k) {
			return []byte(v), nil
		}
	}
	return nil, nil
}

func (r *secRunner) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	b, _ := io.ReadAll(in)
	if r.piped == nil {
		r.piped = map[string]string{}
	}
	r.piped[c] = string(b)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return errors.New("boom")
	}
	if strings.Contains(c, "--extract") {
		for i, a := range args {
			if a == "-C" {
				r.fs.files[args[i+1]+"/public/wp-config.php"] = []byte("restored")
				r.fs.files[args[i+1]+"/public/index.php"] = []byte("restored index")
			}
		}
	}
	return nil
}

func wpSecEnv() sec {
	e, fs, _ := phpEnv(true)
	r := &secRunner{fs: fs, dpkg: "php-fpm ii  2\nmariadb-server ii  1\ncurl ii  8\n", curl: map[string]string{}}
	e.Run = r
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	pub := "/var/www/blog.example.com/public"
	fs.dirs[pub] = true
	fs.dirs["/var/www/blog.example.com"] = true
	fs.files[pub+"/wp-config.php"] = []byte("<?php\ndefine('DB_NAME', 'wpabc');\ndefine('DB_PASSWORD', 'oldpassword');\ndefine('AUTH_KEY', 'a');\ndefine('SECURE_AUTH_KEY', 'b');\ndefine('LOGGED_IN_KEY', 'c');\ndefine('NONCE_KEY', 'd');\ndefine('AUTH_SALT', 'e');\ndefine('SECURE_AUTH_SALT', 'f');\ndefine('LOGGED_IN_SALT', 'g');\ndefine('NONCE_SALT', 'h');\n")
	fs.files[pub+"/wp-includes/version.php"] = []byte("<?php\n$wp_version = '6.8.1';\n$wp_local_package = 'en_US';\n")
	e.LookupUser = func(n string) (int, int, error) {
		if n == "caddy" {
			return 995, 994, nil
		}
		return 990, 989, nil
	}
	return sec{e, fs, r}
}

func secCall(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

func TestReadOnlyCodeBelongsToRootAndOnlyUploadsAreWritable(t *testing.T) {
	s := wpSecEnv()
	if _, err := secCall(SiteCodeMode, s.Env, `{"domain":"blog.example.com","mode":"readonly"}`); err != nil {
		t.Fatal(err)
	}
	pub := "/var/www/blog.example.com/public"
	if s.fs.owner[pub+"/**"] != [2]int{990, 994} && s.fs.owner[pub+"/**"] != [2]int{0, 0} {
		t.Fatalf("owner %v", s.fs.owner)
	}
	if s.fs.modes[pub+"/**"] != 0o750 && s.fs.modes[pub+"/**"] != 0o755 {
		t.Fatalf("modes %v", s.fs.modes)
	}
	if s.fs.owner[pub+"/wp-config.php"] != [2]int{0, 989} || s.fs.modes[pub+"/wp-config.php"] != 0o640 {
		t.Fatalf("wp-config: %v %v", s.fs.owner[pub+"/wp-config.php"], s.fs.modes[pub+"/wp-config.php"])
	}
	for _, d := range []string{"uploads", "cache", "upgrade"} {
		if s.fs.owner[pub+"/wp-content/"+d+"/**"] != [2]int{990, 994} {
			t.Errorf("wp-content/%s is not the site's to write: %v", d, s.fs.owner[pub+"/wp-content/"+d+"/**"])
		}
	}
	if _, ok := s.fs.files[pub+"/.josjis-readonly"]; !ok {
		t.Fatal("marker missing")
	}
	if !strings.Contains(string(s.fs.files[sitesPath]), `"readonly_code":true`) {
		t.Fatal("not recorded")
	}
	if _, err := secCall(SiteCodeMode, s.Env, `{"domain":"blog.example.com","mode":"writable"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.fs.files[pub+"/.josjis-readonly"]; ok {
		t.Fatal("marker not removed")
	}
	if s.fs.owner[pub+"/**"] != [2]int{990, 994} {
		t.Fatalf("writable owner %v", s.fs.owner[pub+"/**"])
	}
	for _, b := range []string{`{"domain":"blog.example.com","mode":"rw"}`, `{"domain":"nosuch.example.com","mode":"readonly"}`, `{"domain":"blog.example.com","mode":"readonly","x":1}`, `{"domain":"blog.example.com"}`} {
		if _, err := secCall(SiteCodeMode, s.Env, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}

func TestVerifyFindsChangedMissingUnknownAndPlantedFiles(t *testing.T) {
	s := wpSecEnv()
	pub := "/var/www/blog.example.com/public"
	s.fs.files[pub+"/wp-login.php"] = []byte("good login")
	s.fs.files[pub+"/wp-load.php"] = []byte("TAMPERED")
	s.fs.files[pub+"/wp-includes/evil.php"] = []byte("<?php evil")
	s.fs.files[pub+"/shell.php"] = []byte("<?php shell")
	s.fs.files[pub+"/wp-content/uploads/2026/x.php"] = []byte("<?php x")
	s.fs.files[pub+"/wp-content/plugins/mine/p.php"] = []byte("plugin code is the site's own business")
	s.fs.files[pub+"/robots.txt"] = []byte("ok")
	sums, _ := json.Marshal(map[string]any{"checksums": map[string]string{
		"wp-login.php": md5hex("good login"), "wp-load.php": md5hex("original"), "wp-settings.php": md5hex("settings"),
		"wp-includes/version.php": md5hex("<?php\n$wp_version = '6.8.1';\n$wp_local_package = 'en_US';\n"), "wp-content/plugins/akismet/akismet.php": "x",
	}})
	s.r.curl["checksums/1.0/?version=6.8.1&locale=en_US"] = string(sums)
	res, err := secCall(WordPressVerify, s.Env, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	out := string(b)
	for _, want := range []string{`"clean":false`, `"version":"6.8.1"`, `"path":"wp-load.php","why":"changed from the official file"`, `"path":"wp-settings.php","why":"missing"`,
		`"path":"wp-includes/evil.php"`, `"path":"shell.php"`, `"path":"wp-content/uploads/2026/x.php","why":"PHP in uploads"`} {
		if !strings.Contains(out, want) {
			t.Errorf("verify lacks %s\n%s", want, out)
		}
	}
	for _, not := range []string{`"path":"wp-login.php"`, `"path":"robots.txt"`, "plugins/mine", "akismet"} {
		if strings.Contains(out, not) {
			t.Errorf("verify wrongly reports %s", not)
		}
	}
	// The checksum URL is built from validated parts only.
	if !strings.Contains(strings.Join(s.r.calls, "\n"), "--proto =https") {
		t.Fatal("checksums were not fetched over https only")
	}
	s.fs.files[pub+"/wp-includes/version.php"] = []byte("$wp_version = '6.8.1&x=$(id)';")
	if _, err := secCall(WordPressVerify, s.Env, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("an odd version string was accepted")
	}
}

func TestPluginsAreComparedWithWordPressOrg(t *testing.T) {
	s := wpSecEnv()
	pub := "/var/www/blog.example.com/public/wp-content/plugins"
	s.fs.files[pub+"/akismet/akismet.php"] = []byte("<?php\n/*\nPlugin Name: Akismet\nVersion: 5.0\n*/")
	s.fs.files[pub+"/current-one/current-one.php"] = []byte("<?php\n/* Version: 2.1.0 */")
	s.fs.files[pub+"/nulled-pro/nulled-pro.php"] = []byte("<?php\n/* Version: 1.0 */")
	s.fs.files[pub+"/Bad Name/x.php"] = []byte("<?php")
	s.r.curl["plugins/info/1.0/akismet.json"] = `{"version":"5.3"}`
	s.r.curl["plugins/info/1.0/current-one.json"] = `{"version":"2.1.0"}`
	res, err := secCall(WordPressPlugins, s.Env, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	out := string(b)
	for _, want := range []string{`{"slug":"akismet","version":"5.0","latest":"5.3","status":"outdated"}`, `"slug":"current-one","version":"2.1.0","latest":"2.1.0","status":"current"`, `"slug":"nulled-pro","version":"1.0","latest":"","status":"unlisted"`} {
		if !strings.Contains(out, want) {
			t.Errorf("plugins lack %s\n%s", want, out)
		}
	}
	if strings.Contains(out, "Bad Name") {
		t.Error("an odd folder name was queried")
	}
	for _, c := range s.r.calls {
		if strings.Contains(c, "Bad") || strings.Contains(c, " ") && strings.Contains(c, "plugins/info") && strings.Count(c, "plugins/info") > 1 {
			t.Errorf("odd call %s", c)
		}
	}
}

func TestBuiltinScannerFindsCommonWebshells(t *testing.T) {
	s := wpSecEnv()
	root := "/var/www/blog.example.com"
	s.fs.files[root+"/public/index.php"] = []byte("<?php require 'wp-blog-header.php';")
	s.fs.files[root+"/public/wp-content/themes/t/functions.php"] = []byte("<?php eval(base64_decode('ZWNobyAxOw=='));")
	s.fs.files[root+"/public/wp-content/plugins/p/p.php"] = []byte("<?php system($_GET['cmd']);")
	s.fs.files[root+"/public/wp-content/plugins/p/q.php"] = []byte("<?php $_POST['f']($_POST['x']);")
	s.fs.files[root+"/public/wp-content/uploads/2026/logo.ico"] = []byte("\x00\x00<?php @eval($_REQUEST['a']); ?>")
	s.fs.files[root+"/public/wp-content/uploads/2026/real.png"] = []byte("\x89PNG real image bytes")
	s.fs.files[root+"/public/wp-content/plugins/ok/ok.php"] = []byte("<?php function hello() { return 'system status'; }")
	s.fs.files[root+"/tmp/sess"] = []byte("<?php eval(base64_decode('x'));")
	res, err := secCall(SiteScan, s.Env, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	out := string(b)
	for _, want := range []string{`"clean":false`, `functions.php","rule":"eval of encoded data","severity":"high"`, `p.php","rule":"shell command from request"`, `q.php","rule":"request value called as a function"`, `logo.ico","rule":"PHP code inside a file that looks like data"`} {
		if !strings.Contains(out, want) {
			t.Errorf("scan lacks %s\n%s", want, out)
		}
	}
	for _, not := range []string{"real.png", "ok.php", "public/index.php", "tmp/sess"} {
		if strings.Contains(out, not) {
			t.Errorf("scan wrongly flags %s", not)
		}
	}
	if !strings.Contains(out, "not proof") {
		t.Error("the scanner must say a clean result is not proof")
	}
}

func TestClamAVIsOnlyUsedIfInstalledAndEnoughMemory(t *testing.T) {
	s := wpSecEnv()
	if _, err := secCall(SiteScan, s.Env, `{"domain":"blog.example.com","engine":"clamav"}`); err == nil || !strings.Contains(err.Error(), "install ClamAV") {
		t.Fatalf("err %v", err)
	}
	s.r.dpkg += "clamav ii  1\n"
	s.Env.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\nMemAvailable: 300000 kB\n"}}
	if _, err := secCall(SiteScan, s.Env, `{"domain":"blog.example.com","engine":"clamav"}`); err == nil || !strings.Contains(err.Error(), "1.2 GB") {
		t.Fatalf("a small server was allowed to run ClamAV: %v", err)
	}
	s.Env.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 4194304 kB\nMemAvailable: 3000000 kB\n"}}
	s.r.curl["clamscan"] = "/var/www/blog.example.com/public/x.php: Php.Trojan.Agent FOUND\n"
	res, err := secCall(SiteScan, s.Env, `{"domain":"blog.example.com","engine":"clamav"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"path":"public/x.php","rule":"Php.Trojan.Agent"`) {
		t.Fatalf("%s", b)
	}
	if _, err := secCall(SiteScan, s.Env, `{"domain":"blog.example.com","engine":"rm -rf"}`); err == nil {
		t.Fatal("an unknown engine was accepted")
	}
}

func TestRotationChangesThePasswordAndAllKeysAndRestoresOnFailure(t *testing.T) {
	s := wpSecEnv()
	pub := "/var/www/blog.example.com/public"
	before := string(s.fs.files[pub+"/wp-config.php"])
	db := wpDBName("blog.example.com")
	if _, err := secCall(WordPressRotate, s.Env, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	after := string(s.fs.files[pub+"/wp-config.php"])
	if after == before || strings.Contains(after, "oldpassword") {
		t.Fatal("the password was not changed")
	}
	for _, k := range []string{"AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
		if !strings.Contains(after, "define('"+k+"', '") || strings.Contains(after, "define('"+k+"', 'a');") {
			t.Errorf("%s was not rotated", k)
		}
	}
	if !strings.Contains(after, "define('DB_NAME', 'wpabc');") {
		t.Error("other settings must be left alone")
	}
	if !strings.Contains(strings.Join(s.r.stdin, "\n"), "ALTER USER '"+db+"'@'localhost' IDENTIFIED BY '") {
		t.Fatal("the database password was not changed")
	}
	// A failed database change leaves the file as it was.
	s2 := wpSecEnv()
	s2.r.failOn = "mariadb"
	b2 := string(s2.fs.files[pub+"/wp-config.php"])
	if _, err := secCall(WordPressRotate, s2.Env, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("expected failure")
	}
	if string(s2.fs.files[pub+"/wp-config.php"]) != b2 {
		t.Fatal("wp-config.php changed although the database was not")
	}
	// A config JosJis did not write is refused rather than guessed at.
	s3 := wpSecEnv()
	s3.fs.files[pub+"/wp-config.php"] = []byte("<?php // custom\n")
	if _, err := secCall(WordPressRotate, s3.Env, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("rotated a config in an unknown form")
	}
	if len(s3.r.stdin) != 0 {
		t.Fatal("the database was touched")
	}
}

func TestIsolationTakesTheSiteOfflineAndCutsItsNetwork(t *testing.T) {
	s := wpSecEnv()
	s.r.dpkg += "nftables ii  1\n"
	if _, err := secCall(SiteIsolate, s.Env, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	caddy := string(s.fs.files[caddyfilePath])
	if !strings.Contains(caddy, `respond "This site is offline for maintenance." 503`) || strings.Contains(caddy, "php_fastcgi") {
		t.Fatalf("Caddyfile:\n%s", caddy)
	}
	eg := string(s.fs.files[egressRuleset])
	if !strings.Contains(eg, "meta skuid 990 reject with icmpx type admin-prohibited") {
		t.Fatalf("egress:\n%s", eg)
	}
	if !strings.Contains(string(s.fs.files[sitesPath]), `"isolated":true`) {
		t.Fatal("not recorded")
	}
	if _, ok := s.fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"]; ok {
		t.Fatal("the PHP pool is still running the site's code")
	}
	// Bringing it back.
	if _, err := secCall(SiteUnisolate, s.Env, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(s.fs.files[caddyfilePath]), "php_fastcgi") {
		t.Fatal("the site is still offline")
	}
	if _, ok := s.fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"]; !ok {
		t.Fatal("the pool was not restored")
	}
	if _, err := secCall(SiteIsolate, s.Env, `{"domain":"nosuch.example.com"}`); err == nil {
		t.Fatal("isolated a site that does not exist")
	}
	for _, d := range []*Def{SiteIsolate, SiteUnisolate, WordPressRotate, SiteCodeMode, WordPressUpdate, BackupRestore} {
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s must be admin only and need a second factor", d.Name)
		}
	}
}

func TestIsolatedSitesGetAMaintenanceAnswerOnNginxAndApacheToo(t *testing.T) {
	n := RenderNginxSite(Site{Domain: "a.example.com", Kind: "php", Isolated: true})
	if !strings.Contains(n, `return 503 "This site is offline for maintenance.\n";`) || strings.Contains(n, "fastcgi_pass") {
		t.Fatalf("nginx:\n%s", n)
	}
	a := RenderApacheSite(Site{Domain: "a.example.com", Kind: "php", Isolated: true})
	if !strings.Contains(a, "RewriteRule ^ - [R=503,L]") || strings.Contains(a, "SetHandler") {
		t.Fatalf("apache:\n%s", a)
	}
}

// sealed returns a backup file's bytes for a payload.
func sealed(t *testing.T, e *Env, payload string) []byte {
	t.Helper()
	key, err := backupKey(e, true)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	enc, _ := backupcrypt.NewWriter(&buf, key)
	gz := gzip.NewWriter(enc)
	_, _ = gz.Write([]byte(payload))
	_ = gz.Close()
	_ = enc.Close()
	return buf.Bytes()
}

func TestRestoringASiteKeepsTheCurrentFilesAside(t *testing.T) {
	s := wpSecEnv()
	file := "site-blog.example.com-20261201-030000.tar.gz.jjbk"
	s.fs.files[backupDir+"/"+file] = sealed(t, s.Env, "tar bytes")
	live := "/var/www/blog.example.com"
	s.fs.files[live+"/public/wp-config.php"] = []byte("compromised")
	res, err := secCall(BackupRestore, s.Env, `{"file":"`+file+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]string)
	if !strings.HasPrefix(m["previous_files_kept_at"], ".quarantine-blog.example.com-") {
		t.Fatalf("%v", m)
	}
	if string(s.fs.files[live+"/public/wp-config.php"]) != "restored" {
		t.Fatalf("the restored files are not in place: %q", s.fs.files[live+"/public/wp-config.php"])
	}
	if string(s.fs.files["/var/www/"+m["previous_files_kept_at"]+"/public/wp-config.php"]) != "compromised" {
		t.Fatal("the old files were not kept")
	}
	var tarCall string
	for c, in := range s.r.piped {
		if strings.Contains(c, "--extract") {
			tarCall = c
			if in != "tar bytes" {
				t.Errorf("tar read %q", in)
			}
		}
	}
	if !strings.Contains(tarCall, "-C /var/www/.restore-blog.example.com") {
		t.Fatalf("tar call %q", tarCall)
	}
}

func TestADamagedBackupChangesNothingOnRestore(t *testing.T) {
	s := wpSecEnv()
	file := "site-blog.example.com-20261201-030000.tar.gz.jjbk"
	good := sealed(t, s.Env, strings.Repeat("data ", 10000))
	good[len(good)/2] ^= 1
	s.fs.files[backupDir+"/"+file] = good
	live := "/var/www/blog.example.com/public/wp-config.php"
	orig := string(s.fs.files[live])
	if _, err := secCall(BackupRestore, s.Env, `{"file":"`+file+`"}`); err == nil {
		t.Fatal("restored a damaged backup")
	}
	if string(s.fs.files[live]) != orig {
		t.Fatal("the live site changed")
	}
	for c := range s.r.piped {
		if strings.Contains(c, "--extract") {
			t.Fatal("tar ran for a damaged backup")
		}
	}
}

func TestRestoringADatabaseNeedsAPanelCreatedOne(t *testing.T) {
	s := wpSecEnv()
	file := "db-mariadb-shopdb-20261201-030000.sql.gz.jjbk"
	s.fs.files[backupDir+"/"+file] = sealed(t, s.Env, "SELECT 1;")
	if _, err := secCall(BackupRestore, s.Env, `{"file":"`+file+`"}`); err == nil {
		t.Fatal("restored into a database the panel did not create")
	}
	s.fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"shopdb","user":"shopdb"}]`)
	if _, err := secCall(BackupRestore, s.Env, `{"file":"`+file+`"}`); err != nil {
		t.Fatal(err)
	}
	// Loaded as a throwaway user of that one database, never as root.
	got := ""
	for c, in := range s.r.piped {
		if strings.HasPrefix(c, "/usr/bin/mariadb --defaults-extra-file="+dbImportDir+"/jjimp_") && strings.Contains(c, " --user=jjimp_") && strings.HasSuffix(c, " --binary-mode --local-infile=0 shopdb") {
			got = in
		}
	}
	if got != "SELECT 1;" {
		t.Fatalf("piped %v", s.r.piped)
	}
	for _, bad := range []string{`{"file":"../etc/passwd"}`, `{"file":"sites-20261201-030000.tar.gz.jjbk"}`, `{"file":"x"}`, `{"file":"` + file + `","extra":1}`} {
		if _, err := secCall(BackupRestore, s.Env, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestSiteBackupScopeAndNames(t *testing.T) {
	e, fs, r := backupEnv()
	fs.dirs["/var/www/blog.example.com"] = true
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	res, err := bcall(BackupCreate, e, `{"scope":"site","name":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	name := res.(map[string]any)["file"].(string)
	if name != "site-blog.example.com-20261201-030000.tar.gz.jjbk" {
		t.Fatalf("name %q", name)
	}
	if !strings.HasPrefix(r.calls[0], systemdRun+" ") || !strings.HasSuffix(r.calls[0], "--exclude=.josjis-tmp --exclude=./acme --exclude=./shared --warning=no-file-changed -C /var/www/blog.example.com .") {
		t.Fatalf("argv %s", r.calls[0])
	}
	for _, bad := range []string{`{"scope":"site","name":"../etc"}`, `{"scope":"site","name":"nosuch.example.com"}`, `{"scope":"site"}`, `{"scope":"site","name":"blog.example.com","engine":"mariadb"}`} {
		if _, err := bcall(BackupCreate, e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
