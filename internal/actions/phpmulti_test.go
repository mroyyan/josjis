package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func withOS(e *Env, codename string) {
	e.Proc = fakeProc{files: map[string]string{
		"/proc/meminfo":   "MemTotal: 524288 kB\nMemAvailable: 1 kB\n",
		"/etc/os-release": "PRETTY_NAME=\"Debian\"\nVERSION_CODENAME=" + codename + "\n",
	}}
}

func TestDefaultPHPIsTheDistributionsEvenWhenANewerOneIsInstalled(t *testing.T) {
	e, fs, _ := phpEnv(true)
	withOS(e, "trixie")
	fs.dirs["/etc/php/8.5/fpm/pool.d"] = true
	if v, _ := phpVersion(e); v != "8.4" {
		t.Fatalf("default %q: installing 8.5 must not move sites that chose nothing", v)
	}
	withOS(e, "")
	if v, _ := phpVersion(e); v != "8.5" {
		t.Fatalf("without a known release the newest is used, got %q", v)
	}
}

func TestASiteMovesToAnotherPHPVersionAndLeavesNothingBehind(t *testing.T) {
	e, fs, r := phpEnv(true)
	withOS(e, "trixie")
	fs.dirs["/etc/php/8.2/fpm/pool.d"] = true
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	u := siteUser("blog.example.com")
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"]; !ok {
		t.Fatal("the site did not start on the default version")
	}
	_, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_version":"8.2"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/php/8.2/fpm/pool.d/"+u+".conf"]; !ok {
		t.Error("no pool on 8.2")
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"]; ok {
		t.Error("the old pool is still on 8.4")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "reload-or-restart -- php8.2-fpm.service") {
		t.Error("php8.2-fpm was not reloaded")
	}
	if phpCLIFor(e, Site{Domain: "blog.example.com", Kind: "php", PHPVersion: "8.2"}) != "/usr/bin/php8.2" {
		t.Error("WP-CLI and cron must use the site's own PHP")
	}
	// Leaving the field out keeps the choice; "default" gives it up.
	if _, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":""}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/php/8.2/fpm/pool.d/"+u+".conf"]; !ok {
		t.Error("an update without php_version changed the version")
	}
	if _, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_version":"default"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"]; !ok {
		t.Error("default did not return to 8.4")
	}
}

func TestPHPVersionMustBeKnownAndInstalled(t *testing.T) {
	e, _, _ := phpEnv(true)
	withOS(e, "trixie")
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"8.3", "7.4", "../../x", "8.2; rm", "default2"} {
		body := `{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_version":"` + v + `"}`
		if _, err := SiteOptions.Run(context.Background(), e, []byte(body)); err == nil {
			t.Errorf("accepted PHP version %q", v)
		}
	}
}

func TestAPHPVersionInUseCannotBeRemoved(t *testing.T) {
	e, fs, _ := phpEnv(true)
	withOS(e, "trixie")
	fs.dirs["/etc/php/8.2/fpm/pool.d"] = true
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_version":"8.2"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := ComponentRemove.Run(context.Background(), e, []byte(`{"id":"php8.2"}`)); err == nil || !strings.Contains(err.Error(), "blog.example.com") {
		t.Fatalf("removing a version that a site runs on: %v", err)
	}
}

func TestSuryRepositoryIsAddedWithTheBuiltInKeyAndALowPriority(t *testing.T) {
	sum := sha256.Sum256(suryKey)
	if hex.EncodeToString(sum[:]) != "b486fd5488185c4c46467960fa69c53d5085fec492cf76b9eaf3db33561c9d7c" {
		t.Fatal("the built-in Sury key changed; check its fingerprint (1505 8500 A023 5D97 F5D1 0063 B188 E2B6 95BD 4743) before updating this test")
	}
	e, fs, r := phpEnv(true)
	withOS(e, "trixie")
	if _, err := RepoSuryEnable.Run(context.Background(), e, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if string(fs.files[suryStage+"/key.gpg"]) != string(suryKey) {
		t.Error("the key that is installed is not the built-in one")
	}
	list := string(fs.files[suryStage+"/sury.list"])
	if list != "deb [signed-by=/usr/share/keyrings/josjis-sury.gpg] https://packages.sury.org/php/ trixie main\n" {
		t.Errorf("source line %q", list)
	}
	pref := string(fs.files[suryStage+"/sury.pref"])
	if !strings.Contains(pref, "Package: *\nPin: origin packages.sury.org\nPin-Priority: 100") || !strings.Contains(pref, "Package: php-common\nPin: origin packages.sury.org\nPin-Priority: 600") {
		t.Errorf("priorities: %s", pref)
	}
	calls := strings.Join(r.calls, "\n")
	for _, want := range []string{"/usr/bin/install -m 0644 -- " + suryStage + "/key.gpg " + suryKeyring, suryList, "apt-get update"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	// A release the repository is not known to serve is refused.
	e2, _, _ := phpEnv(true)
	withOS(e2, "bullseye")
	if _, err := RepoSuryEnable.Run(context.Background(), e2, []byte(`{}`)); err == nil {
		t.Error("added the repository on an unsupported release")
	}
	if _, err := RepoSuryEnable.Run(context.Background(), e, []byte(`{"url":"http://evil"}`)); err == nil {
		t.Error("accepted a parameter")
	}
	if !RepoSuryEnable.Sensitive || !RepoSuryDisable.Sensitive || RepoSuryEnable.MinRole != RoleAdmin {
		t.Error("role or second factor")
	}
}

func TestAPHPVersionTheDistroLacksNeedsTheRepositoryFirst(t *testing.T) {
	e, _, _ := phpEnv(true)
	withOS(e, "trixie")
	if _, err := ComponentInstall.Run(context.Background(), e, []byte(`{"id":"php8.1"}`)); err == nil || !strings.Contains(err.Error(), "Sury") {
		t.Fatalf("installing PHP 8.1 without the repository: %v", err)
	}
}

func TestPHPExtensionsAreAClosedList(t *testing.T) {
	e, _, r := phpEnv(true)
	withOS(e, "trixie")
	ctx := context.Background()
	base := e.Run
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		for i, a := range args {
			if a == "madison" { // the repositories have every package that is asked for
				var out strings.Builder
				for _, p := range args[i+2:] {
					out.WriteString(p + " | 1.0 | http://example/ trixie/main amd64 Packages\n")
				}
				return []byte(out.String()), nil
			}
		}
		return base.Run(ctx, bin, args...)
	})
	if _, err := PHPExtInstall.Run(ctx, e, []byte(`{"version":"8.4","ext":"redis"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold -- php8.4-redis") {
		t.Errorf("calls:\n%s", strings.Join(r.calls, "\n"))
	}
	bad := []string{
		`{"version":"8.4","ext":"redis; rm -rf /"}`, `{"version":"8.4","ext":"../x"}`, `{"version":"8.4","ext":"fpm"}`,
		`{"version":"8.4","ext":"-oAPT::Foo"}`, `{"version":"9.9","ext":"redis"}`, `{"version":"8.4"}`, `{"ext":"redis"}`,
		`{"version":"8.4","ext":"redis","x":1}`, `{"version":"8.2","ext":"redis"}`, // 8.2 is not installed here
	}
	for _, b := range bad {
		if _, err := PHPExtInstall.Run(ctx, e, []byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
		if _, err := PHPExtRemove.Run(ctx, e, []byte(b)); err == nil {
			t.Errorf("remove accepted %s", b)
		}
	}
	if !PHPExtInstall.Sensitive || !PHPExtRemove.Sensitive || PHPExtInstall.MinRole != RoleAdmin {
		t.Error("role or second factor")
	}
	if PHPExtList.Sensitive {
		t.Error("listing needs no second factor")
	}
	if _, err := PHPExtRemove.Run(ctx, e, []byte(`{"version":"8.4","ext":"redis"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "apt-get remove -y -- php8.4-redis") {
		t.Error("not removed")
	}
}

func TestPHPLimitsReachThePoolAndNginx(t *testing.T) {
	e, fs, _ := phpEnv(true)
	withOS(e, "trixie")
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	u := siteUser("blog.example.com")
	pool := func() string { return string(fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"]) }
	if !strings.Contains(pool(), "memory_limit] = 96M") || strings.Contains(pool(), "max_execution_time") || strings.Contains(pool(), "upload_max_filesize") {
		t.Errorf("the defaults must stay when nothing is set:\n%s", pool())
	}
	body := `{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_memory":256,"php_upload":64,"php_time":120}`
	if _, err := SiteOptions.Run(context.Background(), e, []byte(body)); err != nil {
		t.Fatal(err)
	}
	if strings.Count(pool(), "memory_limit") != 1 {
		t.Error("memory_limit is set twice")
	}
	for _, want := range []string{"php_admin_value[memory_limit] = 256M", "php_admin_value[upload_max_filesize] = 64M", "php_admin_value[post_max_size] = 65M", "php_admin_value[max_execution_time] = 120"} {
		if !strings.Contains(pool(), want) {
			t.Errorf("pool lacks %q", want)
		}
	}
	// An update that leaves them out keeps them; 0 gives them up.
	if _, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":""}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pool(), "memory_limit] = 256M") {
		t.Error("an update without limits dropped them")
	}
	if _, err := SiteOptions.Run(context.Background(), e, []byte(`{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_memory":0,"php_upload":0,"php_time":0}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pool(), "memory_limit] = 96M") || strings.Contains(pool(), "max_execution_time") {
		t.Error("0 must return to PHP's defaults")
	}
	for _, b := range []string{`"php_memory":8`, `"php_memory":99999`, `"php_upload":0,"php_upload":2000`, `"php_upload":-1`, `"php_time":1`, `"php_time":9999`} {
		body := `{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"",` + b + `}`
		if _, err := SiteOptions.Run(context.Background(), e, []byte(body)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	site := Site{Domain: "blog.example.com", Kind: "php", PHPUpload: 64, PHPTime: 120}
	if got := nginxPHPTimeout(site); got != "\t\tfastcgi_read_timeout 125s;\n" {
		t.Errorf("timeout %q", got)
	}
}

func TestANewSiteCanChooseItsPHPVersion(t *testing.T) {
	e, fs, _ := phpEnv(true)
	withOS(e, "trixie")
	fs.dirs["/etc/php/8.2/fpm/pool.d"] = true
	b := []byte(`{"domain":"blog.example.com","kind":"php","php_version":"8.2"}`)
	if _, err := SiteAdd.Run(context.Background(), e, b); err != nil {
		t.Fatal(err)
	}
	u := siteUser("blog.example.com")
	if _, ok := fs.files["/etc/php/8.2/fpm/pool.d/"+u+".conf"]; !ok {
		t.Error("the site did not start on 8.2")
	}
	if _, err := SiteAdd.Run(context.Background(), e, []byte(`{"domain":"b2.example.com","kind":"php","php_version":"8.1"}`)); err == nil {
		t.Error("a version that is not installed was accepted")
	}
	if _, err := SiteAdd.Run(context.Background(), e, []byte(`{"domain":"s.example.com","kind":"static","php_version":"8.2"}`)); err == nil {
		t.Error("a static site got a PHP version")
	}
}
