package actions

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// A real (tiny) bzip2 stream, so the agent's own decompression runs in the test.
const ncBzip2Hex = "425a6839314159265359ac0f0ebd00000c918040002e65de402000314c00134226d47a8c9a627890a26a1e28b03942ed0a180a949b252c7c5dc914e14242b03c3af4"

// ncRunner wraps the Joomla fake runner: its occ writes config/config.php into
// the staging folder that the sandbox mounts over the public one.
type ncRunner struct {
	*appRunner
}

func (r ncRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

func (r ncRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	out, err := r.appRunner.RunInput(ctx, bin, in, args...)
	if err != nil {
		return out, err
	}
	c := strings.Join(args, " ")
	if strings.Contains(c, "maintenance:install") {
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--property=BindPaths="); ok {
				if stage, _, ok := strings.Cut(v, ":"); ok {
					r.fs.files[stage+"/config/config.php"] = []byte("<?php $CONFIG = array('dbpassword' => 'x');")
					r.fs.dirs[stage+"/config"] = true
				}
			}
		}
	}
	return out, nil
}

func ncEnv(t *testing.T) (*Env, *memFS, *appRunner) {
	t.Helper()
	e, fs, r := appEnvFor(t, true)
	e.Run = ncRunner{r}
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 4194304 kB\nMemAvailable: 3000000 kB\n"}}
	blob, _ := hex.DecodeString(ncBzip2Hex)
	r.tarball = blob
	orig := *oneClicks["nextcloud"]
	n := orig
	sum := sha512.Sum512(blob)
	n.SHA512 = hex.EncodeToString(sum[:])
	oneClicks["nextcloud"] = &n
	t.Cleanup(func() { oneClicks["nextcloud"] = &orig })
	return e, fs, r
}

const ncBody = `{"domain":"cms.example.com","app":"nextcloud","title":"Cloud","admin_user":"webmaster","admin_password":"correct-horse-battery","admin_email":"me@example.com"}`

func siteNamed(t *testing.T, e *Env, d string) Site {
	t.Helper()
	list, err := loadSites(e)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.Domain == d {
			return s
		}
	}
	t.Fatalf("no site %s", d)
	return Site{}
}

func TestNextcloudIsInstalledWithItsDataOutsideTheWebRootAndItsOwnRules(t *testing.T) {
	e, fs, r := ncEnv(t)
	res, err := AppInstall.Run(context.Background(), e, []byte(ncBody))
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]string)
	if out["version"] != "35.0.3" || out["login"] != "https://cms.example.com/index.php/login" {
		t.Errorf("result %v", out)
	}
	base := "/var/www/cms.example.com"
	if !fs.Exists(base + "/public/config/config.php") {
		t.Error("config.php is not in the public folder")
	}
	if !fs.dirs[base+"/nextcloud-data"] || fs.modes[base+"/nextcloud-data"] != 0o750 || fs.owner[base+"/nextcloud-data"][0] != 990 {
		t.Errorf("data folder: %v %o %v", fs.dirs[base+"/nextcloud-data"], fs.modes[base+"/nextcloud-data"], fs.owner[base+"/nextcloud-data"])
	}
	if fs.modes[base+"/.josjis-app/config/config.php"] != 0o600 {
		t.Errorf("config.php is %o", fs.modes[base+"/.josjis-app/config/config.php"])
	}
	// Its same-folder links (x.js.map.license -> x.js.license) are copied,
	// before every other link is removed (found on a real server, 2026-12-03).
	if len(fs.copiedLinks) != 1 || fs.copiedLinks[0] != "/var/www/.josjis-work-cms.example.com/x" {
		t.Errorf("links copied in %v", fs.copiedLinks)
	}
	if s := siteNamed(t, e, "cms.example.com"); s.Preset != "nextcloud" {
		t.Errorf("preset %q", s.Preset)
	}
	all := strings.Join(r.calls, "\n")
	// Downloaded pinned and sandboxed; the bzip2 was undone by the agent and
	// tar unpacked a plain tar with no network, dropping nextcloud/.
	for _, want := range []string{"--proto =https --proto-redir =https", oneClicks["nextcloud"].URL, "--property=PrivateNetwork=yes " + tarBin + " -xf /var/www/.josjis-work-cms.example.com/release.tar --strip-components=1"} {
		if !strings.Contains(all, want) {
			t.Errorf("calls lack %q\n%s", want, all)
		}
	}
	if strings.Contains(all, "bzip2") || strings.Contains(all, "-xjf") {
		t.Error("an outside bzip2 program was used")
	}
	var inst string
	sets := 0
	for _, c := range r.calls {
		if strings.Contains(c, "maintenance:install") {
			inst = c
		}
		if strings.Contains(c, "config:system:set") {
			sets++
			if !strings.Contains(c, "--property=BindPaths="+base+"/.josjis-app:"+base+"/public") {
				t.Errorf("occ ran without the staging folder at the public path: %s", c)
			}
		}
	}
	for _, want := range []string{"--property=User=" + siteUser("cms.example.com"), "--property=PrivateNetwork=yes", "--setenv=SHELL_INTERACTIVE=1",
		"--property=BindPaths=" + base + "/.josjis-app:" + base + "/public", base + "/public/occ maintenance:install",
		"--database=mysql", "--database-host=localhost", "--admin-user=webmaster", "--admin-email=me@example.com", "--data-dir=" + base + "/nextcloud-data"} {
		if !strings.Contains(inst, want) {
			t.Errorf("installer lacks %q\n%s", want, inst)
		}
	}
	if sets != 2 || !strings.Contains(all, "trusted_domains 0 --value=cms.example.com") || !strings.Contains(all, "overwrite.cli.url --value=https://cms.example.com") {
		t.Errorf("trusted domain and address not set:\n%s", all)
	}
	if strings.Contains(all, "correct-horse-battery") || strings.Contains(inst, "--admin-pass") || strings.Contains(inst, "--database-pass") {
		t.Error("a password reached a command line")
	}
	// The database password is asked first, then the admin's.
	var first string
	for _, in := range r.stdin {
		if strings.Contains(in, "correct-horse-battery") {
			first = in
		}
	}
	if parts := strings.Split(first, "\n"); len(parts) != 3 || parts[1] != "correct-horse-battery" || parts[0] == "" {
		t.Errorf("stdin %q", first)
	}
	if fs.Exists("/var/www/.josjis-work-cms.example.com") || fs.Exists(base+"/.josjis-app/occ") {
		t.Error("work folders were left behind")
	}
	if _, err := AppInstall.Run(context.Background(), e, []byte(ncBody)); err == nil {
		t.Error("installed twice")
	}
}

func TestAFailedNextcloudSetupIsUndoneWithItsDataAndRules(t *testing.T) {
	e, fs, r := ncEnv(t)
	r.failOn = "maintenance:install"
	r.failText = "Error while trying to create admin user: correct-horse-battery"
	_, err := AppInstall.Run(context.Background(), e, []byte(ncBody))
	if err == nil || strings.Contains(err.Error(), "correct-horse-battery") {
		t.Fatalf("err %v", err)
	}
	base := "/var/www/cms.example.com"
	if fs.Exists(base+"/nextcloud-data") || fs.Exists(base+"/.josjis-app") || fs.Exists(base+"/public/config/config.php") {
		t.Error("half-made files were left")
	}
	if string(fs.files[base+"/public/index.php"]) != "<?php echo 'ready';" {
		t.Error("the placeholder was lost")
	}
	if s := siteNamed(t, e, "cms.example.com"); s.Preset != "" {
		t.Errorf("the preset changed: %q", s.Preset)
	}
	_ = fs
	if dbs, _ := loadDBs(e); len(dbs) != 0 {
		t.Errorf("the database was kept: %v", dbs)
	}
	// A failure after the preset went in puts the old one back.
	e2, fs2, r2 := ncEnv(t)
	_ = r2
	e2.Files = renameFailFS{fs2, base + "/.josjis-app"}
	if _, err := AppInstall.Run(context.Background(), e2, []byte(ncBody)); err == nil {
		t.Fatal("a failed swap was reported as done")
	}
	if s := siteNamed(t, e2, "cms.example.com"); s.Preset != "" {
		t.Errorf("the preset stayed after a failed swap: %q", s.Preset)
	}
	if fs2.Exists(base+"/nextcloud-data") || string(fs2.files[base+"/public/index.php"]) != "<?php echo 'ready';" {
		t.Error("the failed swap was not undone")
	}
}

func TestNextcloudIsRefusedOnASmallServerOrOverExistingData(t *testing.T) {
	e, fs, r := ncEnv(t)
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\nMemAvailable: 400000 kB\n"}}
	if _, err := AppInstall.Run(context.Background(), e, []byte(ncBody)); err == nil || !strings.Contains(err.Error(), "not enough memory") {
		t.Errorf("512 MB server: %v", err)
	}
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 4194304 kB\n"}}
	fs.dirs["/var/www/cms.example.com/nextcloud-data"] = true
	if _, err := AppInstall.Run(context.Background(), e, []byte(ncBody)); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing data: %v", err)
	}
	if !fs.dirs["/var/www/cms.example.com/nextcloud-data"] {
		t.Error("existing data was removed")
	}
	if strings.Contains(strings.Join(r.calls, "\n"), curlBin) {
		t.Error("downloaded for a server that cannot take it")
	}
}

func TestAnUnpinnedAppIsNeverDownloaded(t *testing.T) {
	e, _, r := ncEnv(t)
	n := *oneClicks["nextcloud"]
	n.SHA512 = pinPending
	oneClicks["nextcloud"] = &n
	if _, err := AppInstall.Run(context.Background(), e, []byte(ncBody)); err == nil || !strings.Contains(err.Error(), "TODO-PIN") {
		t.Errorf("err %v", err)
	}
	n.SHA512, n.SHA256 = strings.Repeat("a", 128), strings.Repeat("b", 64)
	if n.pinned() {
		t.Error("two checksums count as pinned")
	}
	if strings.Contains(strings.Join(r.calls, "\n"), curlBin) {
		t.Error("an unpinned release was downloaded")
	}
}

func TestNextcloudInstallRefusesHostileInput(t *testing.T) {
	e, _, r := ncEnv(t)
	for _, b := range []string{
		strings.Replace(ncBody, `"admin_user":"webmaster"`, `"admin_user":"--data-dir=/etc"`, 1),
		strings.Replace(ncBody, `"admin_email":"me@example.com"`, `"admin_email":"me@example.com --database-host=evil"`, 1),
		strings.Replace(ncBody, `"admin_password":"correct-horse-battery"`, `"admin_password":"correct-horse\nbattery"`, 1),
		strings.Replace(ncBody, `"domain"`, `"data_dir":"/etc","domain"`, 1),
		strings.Replace(ncBody, `"domain"`, `"preset":"plain","domain"`, 1),
		strings.Replace(ncBody, `"app":"nextcloud"`, `"app":"Nextcloud"`, 1),
	} {
		if _, err := AppInstall.Run(context.Background(), e, []byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if strings.Contains(strings.Join(r.calls, "\n"), curlBin) {
		t.Error("hostile input reached the system")
	}
}

func TestNextcloudPresetRulesOnEveryWebServer(t *testing.T) {
	s := Site{Domain: "cloud.example.com", Kind: "php", Preset: "nextcloud"}
	if err := s.validate(); err != nil {
		t.Fatal(err)
	}
	ng := RenderNginxSite(s)
	for _, want := range []string{
		"location = /.well-known/carddav {\n\t\treturn 301 /remote.php/dav/;",
		"location = /.well-known/caldav {",
		"location ~* ^/(build|tests|config|lib|3rdparty|templates|data)(/|$)|^/(autotest|occ|issue|indie|db_|console) {\n\t\treturn 404;",
		"location ~ ^/(index|remote|public|cron|status|core/ajax/update|ocs/v[12]|ocs-provider/index|updater/index)\\.php(/|$) {",
		"fastcgi_param PATH_INFO $jj_path_info;",
		"location ~* \\.(php|phtml|phar)(/|$) {\n\t\treturn 404;",
		"client_max_body_size 512m;",
		"location ^~ /.well-known/acme-challenge/",
		// A folder's index.php answers (/ocs-provider/), as Nextcloud's setup check wants.
		"location / {\n\t\ttry_files $uri $uri/ /index.php$request_uri;",
		// The two headers Nextcloud's setup check wants that the Access tab cannot set.
		"add_header X-Robots-Tag \"noindex, nofollow\" always;", "add_header X-Permitted-Cross-Domain-Policies \"none\" always;",
	} {
		if !strings.Contains(ng, want) {
			t.Errorf("nginx lacks %q\n%s", want, ng)
		}
	}
	// The deny rule comes before the PHP location (regex locations: first match wins).
	if strings.Index(ng, "3rdparty") > strings.Index(ng, "fastcgi_pass") {
		t.Error("nginx: the deny rule is after PHP")
	}
	ap := RenderApacheSite(s)
	for _, want := range []string{"RewriteRule ^/\\.well-known/carddav$ /remote.php/dav/ [R=301,L]", "- [NC,R=404,L]", "<FilesMatch \"\\.(php|phtml|phar)$\">\n\t\tRequire all denied",
		"<LocationMatch \"^/(index|remote|", "AcceptPathInfo On", "LimitRequestBody 536870912",
		"Header always set X-Permitted-Cross-Domain-Policies \"none\""} {
		if !strings.Contains(ap, want) {
			t.Errorf("apache lacks %q\n%s", want, ap)
		}
	}
	cd := RenderCaddyfile([]Site{s})
	for _, want := range []string{"redir /.well-known/carddav /remote.php/dav/ 301", "@jjdeny path_regexp (?i)^/(build|", "respond @jjdeny 404", "not path_regexp ^/(index|remote|", "max_size 512MB", "header X-Robots-Tag \"noindex, nofollow\""} {
		if !strings.Contains(cd, want) {
			t.Errorf("caddy lacks %q\n%s", want, cd)
		}
	}
	// The patterns are RE2 (Caddy) and avoid what RE2 and PCRE disagree on.
	for _, r := range phpAppPresets {
		for _, p := range []string{r.Deny, r.scriptRe()} {
			if _, err := regexp.Compile(p); err != nil {
				t.Errorf("%s: %v", p, err)
			}
			if strings.Contains(p, "(?=") || strings.Contains(p, "(?!") || strings.Contains(p, "(?<") || strings.ContainsAny(p, "\"\n;{} ") {
				t.Errorf("%s uses look-around or a character that ends a directive", p)
			}
		}
		deny := regexp.MustCompile("(?i)" + r.Deny)
		for _, path := range []string{"/config/config.php", "/3rdparty/x.js", "/lib/base.php", "/occ", "/DATA/x", "/console.php"} {
			if !deny.MatchString(path) {
				t.Errorf("%s is served", path)
			}
		}
		for _, path := range []string{"/index.php", "/remote.php/dav/files/a", "/core/js/x.js", "/apps/files/"} {
			if deny.MatchString(path) {
				t.Errorf("%s is refused", path)
			}
		}
		scripts := regexp.MustCompile(r.scriptRe())
		for _, path := range []string{"/index.php", "/index.php/apps/files", "/remote.php/dav/", "/ocs/v2.php/cloud"} {
			if !scripts.MatchString(path) {
				t.Errorf("%s does not run", path)
			}
		}
		for _, path := range []string{"/config/config.php", "/data/x.php", "/index.phpx", "/apps/x/evil.php", "/xindex.php"} {
			if scripts.MatchString(path) {
				t.Errorf("%s runs", path)
			}
		}
	}
	// WebDAV needs other methods, and a shared page cache has no place here.
	s.Filter = &SiteFilter{Mode: "block", Groups: []string{"methods"}}
	if err := s.validate(); err == nil {
		t.Error("the methods filter was accepted for Nextcloud")
	}
	s.Filter = nil
	s.PageCache = true
	if err := s.validate(); err == nil {
		t.Error("the page cache was accepted for Nextcloud")
	}
	for _, g := range filterDefaults(Site{Domain: "x.example.com", Kind: "php", Preset: "nextcloud"}) {
		if g == "methods" {
			t.Error("the methods group is a default for Nextcloud")
		}
	}
}

// renameFailFS fails the rename of one folder (the swap of the staged app).
type renameFailFS struct {
	*memFS
	from string
}

func (f renameFailFS) Rename(from, to string) error {
	if from == f.from {
		return errors.New("no")
	}
	return f.memFS.Rename(from, to)
}
