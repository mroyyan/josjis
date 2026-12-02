package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func perfCall(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

// perfEnv is a PHP site blog.example.com on the given web server.
func perfEnv(t *testing.T, server string) (*Env, *memFS, *phpRunner) {
	t.Helper()
	e, fs, r := phpEnv(true)
	e.WebServer = server
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	return e, fs, r
}

func poolOf(fs *memFS, domain string) string {
	return string(fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser(domain)+".conf"])
}

// failOnce makes the first command that contains what fail, and lets the rest through.
func failOnce(e *Env, what string) {
	orig, done := e.Run, false
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		out, err := orig.Run(ctx, bin, args...)
		if !done && strings.Contains(bin+" "+strings.Join(args, " "), what) {
			done = true
			return nil, errors.New("refused")
		}
		return out, err
	})
}

func siteOf(t *testing.T, e *Env, domain string) Site {
	t.Helper()
	list, err := loadSites(e)
	if err != nil {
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

// ---------------------------------------------------------------- php.ini

func TestPHPIniValuesAreAClosedList(t *testing.T) {
	good := []PHPIni{
		{},
		{DisplayErrors: "on", ErrorReporting: "all", MaxInputVars: 1000, MaxInputTime: 10, SessionLifetime: 300, Timezone: "UTC", OPcache: "off"},
		{DisplayErrors: "off", ErrorReporting: "production", MaxInputVars: 100000, MaxInputTime: 600, SessionLifetime: 604800, Timezone: "Asia/Jakarta", OPcache: "on"},
		{Timezone: "America/Argentina/Buenos_Aires"},
	}
	for _, p := range good {
		if err := p.validate(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	long := strings.Repeat("A", 5000)
	bad := []PHPIni{
		{DisplayErrors: "On"}, {DisplayErrors: "1"}, {DisplayErrors: "on\nphp_admin_value[open_basedir] = /"}, {DisplayErrors: "default"},
		{ErrorReporting: "E_ALL"}, {ErrorReporting: "32767"}, {ErrorReporting: "all;"}, {ErrorReporting: long},
		{MaxInputVars: 999}, {MaxInputVars: 100001}, {MaxInputVars: -1},
		{MaxInputTime: 9}, {MaxInputTime: 601}, {MaxInputTime: -5},
		{SessionLifetime: 299}, {SessionLifetime: 604801},
		{Timezone: "Mars/Olympus"}, {Timezone: "utc"}, {Timezone: "../../etc/passwd"}, {Timezone: "UTC\n"},
		{Timezone: "Europe/Berlin\nphp_admin_value[disable_functions] ="}, {Timezone: "Europe/Berlin;x"}, {Timezone: "Europe/Berlin\x00"},
		{Timezone: "${HOME}"}, {Timezone: "%s"}, {Timezone: "Europe/Bérlin"}, {Timezone: long}, {Timezone: "\"UTC\""}, {Timezone: "{UTC}"},
		{OPcache: "yes"}, {OPcache: "on off"},
	}
	for _, p := range bad {
		if err := p.validate(); err == nil {
			t.Errorf("accepted %+v", p)
		}
		if p.lines() != "" {
			t.Errorf("rendered invalid %+v", p)
		}
	}
}

func TestPHPIniLinesAreFixedDirectives(t *testing.T) {
	p := PHPIni{DisplayErrors: "on", ErrorReporting: "production", MaxInputVars: 5000, MaxInputTime: 120, SessionLifetime: 86400, Timezone: "Europe/Paris", OPcache: "off"}
	want := "php_admin_flag[display_errors] = on\nphp_admin_value[error_reporting] = 22527\nphp_admin_value[max_input_vars] = 5000\nphp_admin_value[max_input_time] = 120\nphp_admin_value[session.gc_maxlifetime] = 86400\nphp_admin_value[date.timezone] = Europe/Paris\nphp_admin_flag[opcache.enable] = off\n"
	if got := p.lines(); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if (PHPIni{ErrorReporting: "all"}).lines() != "php_admin_value[error_reporting] = 32767\n" {
		t.Error("all must be E_ALL as a number")
	}
	if (PHPIni{}).lines() != "" {
		t.Error("no settings, no lines")
	}
	// The sandbox lines stay, whatever the site chose.
	s := Site{Domain: "blog.example.com", Kind: "php", PHPIni: p}
	conf := phpSettings(s, serverFacts(env(&fakeRunner{})))
	for _, want := range []string{"php_admin_value[open_basedir] = /var/www/blog.example.com/", "php_admin_value[disable_functions] = exec", "php_admin_value[allow_url_include] = Off", "php_admin_value[date.timezone] = Europe/Paris"} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q in\n%s", want, conf)
		}
	}
	if strings.Count(conf, "open_basedir") != 1 || strings.Count(conf, "disable_functions") != 1 {
		t.Errorf("sandbox directives repeated:\n%s", conf)
	}
}

func TestSitePHPIniAbsentKeepsDefaultResets(t *testing.T) {
	e, fs, r := perfEnv(t, "caddy")
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","display_errors":"off","max_input_vars":3000,"date_timezone":"Asia/Tokyo","opcache_enable":"on"}`); err != nil {
		t.Fatal(err)
	}
	pool := poolOf(fs, "blog.example.com")
	for _, want := range []string{"php_admin_flag[display_errors] = off", "php_admin_value[max_input_vars] = 3000", "php_admin_value[date.timezone] = Asia/Tokyo", "php_admin_flag[opcache.enable] = on"} {
		if !strings.Contains(pool, want) {
			t.Errorf("missing %q in pool:\n%s", want, pool)
		}
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "reload-or-restart -- php8.4-fpm.service") {
		t.Errorf("PHP was not reloaded: %v", r.calls)
	}
	// Absent keeps; "default" and 0 reset.
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","display_errors":"default","max_input_vars":0,"max_input_time":60}`); err != nil {
		t.Fatal(err)
	}
	s := siteOf(t, e, "blog.example.com")
	if s.PHPIni != (PHPIni{MaxInputTime: 60, Timezone: "Asia/Tokyo", OPcache: "on"}) {
		t.Fatalf("%+v", s.PHPIni)
	}
	pool = poolOf(fs, "blog.example.com")
	if strings.Contains(pool, "display_errors") || strings.Contains(pool, "max_input_vars") {
		t.Errorf("reset values still rendered:\n%s", pool)
	}
	// Everything back to default leaves no php_ini in the saved list at all.
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","max_input_time":0,"date_timezone":"default","opcache_enable":"default"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fs.files[sitesPath]), "php_ini") {
		t.Errorf("empty settings are still saved: %s", fs.files[sitesPath])
	}
}

func TestSitePHPIniRefusesHostileInputAndChangesNothing(t *testing.T) {
	e, fs, r := perfEnv(t, "caddy")
	before := snapshotFS(fs)
	long := strings.Repeat("x", 3000)
	bodies := []string{
		`{"domain":"blog.example.com","disable_functions":""}`,
		`{"domain":"blog.example.com","open_basedir":"/"}`,
		`{"domain":"blog.example.com","auto_prepend_file":"/tmp/x.php"}`,
		`{"domain":"blog.example.com","allow_url_include":"on"}`,
		`{"domain":"blog.example.com","opcache.memory_consumption":512}`,
		`{"domain":"blog.example.com","opcache_memory_consumption":512}`,
		`{"domain":"blog.example.com","display_errors":"on\nphp_admin_value[open_basedir]=/"}`,
		`{"domain":"blog.example.com","display_errors":"on;"}`,
		`{"domain":"blog.example.com","error_reporting":"E_ALL & ~E_NOTICE"}`,
		`{"domain":"blog.example.com","error_reporting":"$(id)"}`,
		`{"domain":"blog.example.com","max_input_vars":"1000"}`,
		`{"domain":"blog.example.com","max_input_vars":1e9}`,
		`{"domain":"blog.example.com","max_input_vars":999}`,
		`{"domain":"blog.example.com","max_input_time":601}`,
		`{"domain":"blog.example.com","session_gc_maxlifetime":10}`,
		`{"domain":"blog.example.com","date_timezone":"../../../etc/localtime"}`,
		`{"domain":"blog.example.com","date_timezone":"Europe/Berlin\u0000"}`,
		`{"domain":"blog.example.com","date_timezone":"Europe/Berlin\r\nx"}`,
		`{"domain":"blog.example.com","date_timezone":"{Europe/Berlin}"}`,
		`{"domain":"blog.example.com","date_timezone":"%n%n%n"}`,
		`{"domain":"blog.example.com","date_timezone":"` + long + `"}`,
		`{"domain":"blog.example.com","date_timezone":"Евро/Берлин"}`,
		`{"domain":"blog.example.com","opcache_enable":"\"on\""}`,
		`{"domain":"../etc","display_errors":"on"}`,
		`{"domain":"blog.example.com;rm","display_errors":"on"}`,
		`{"domain":"other.example.com","display_errors":"on"}`,
		`{"domain":"blog.example.com","display_errors":"on"} {}`,
	}
	for _, b := range bodies {
		if _, err := perfCall(SitePHPIni, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if snapshotFS(fs) != before {
		t.Error("a refused request changed files")
	}
	if len(r.calls) != 0 {
		t.Errorf("a refused request ran commands: %v", r.calls)
	}
}

func TestSitePHPIniOnlyForPHPSites(t *testing.T) {
	e, fs, _ := siteEnv()
	if err := add(t, e, `{"domain":"static.example.com","kind":"static"}`); err != nil {
		t.Fatal(err)
	}
	before := snapshotFS(fs)
	if _, err := perfCall(SitePHPIni, e, `{"domain":"static.example.com","display_errors":"on"}`); err == nil {
		t.Fatal("a static site got PHP settings")
	}
	if snapshotFS(fs) != before {
		t.Error("files changed")
	}
	// A hand-edited site list cannot give a static site PHP settings either.
	if err := (Site{Domain: "static.example.com", Kind: "static", PHPIni: PHPIni{OPcache: "on"}}).validate(); err == nil {
		t.Error("validate accepted PHP settings on a static site")
	}
}

func TestSitePHPIniRollsBackWhenPHPRefuses(t *testing.T) {
	e, fs, r := perfEnv(t, "caddy")
	old := poolOf(fs, "blog.example.com")
	oldList := string(fs.files[sitesPath])
	// PHP refuses the new pool once; the old one is accepted again.
	failOnce(e, "reload-or-restart -- php8.4-fpm.service")
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","max_input_vars":5000}`); err == nil {
		t.Fatal("expected a failure")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "reload-or-restart") {
		t.Error("PHP was never asked")
	}
	if string(fs.files[sitesPath]) != oldList {
		t.Error("the site list was changed although PHP refused")
	}
	if got := poolOf(fs, "blog.example.com"); got != old {
		t.Errorf("the pool was not put back:\n%s", got)
	}
}

func TestSitePHPIniRollsBackWhenTheWebServerRefuses(t *testing.T) {
	e, fs, r := perfEnv(t, "nginx")
	old := poolOf(fs, "blog.example.com")
	oldList := string(fs.files[sitesPath])
	r.failOn = nginxBin + " -t"
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","date_timezone":"UTC"}`); err == nil {
		t.Fatal("expected a failure")
	}
	if string(fs.files[sitesPath]) != oldList || poolOf(fs, "blog.example.com") != old {
		t.Error("not rolled back")
	}
}

// site.options keeps working as before and leaves the php.ini settings alone.
func TestSiteOptionsKeepsPHPIniAndRefusesItsFields(t *testing.T) {
	e, fs, _ := perfEnv(t, "caddy")
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","date_timezone":"Europe/Rome"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := perfCall(SiteOptions, e, `{"domain":"blog.example.com","isolation":"service","allow_exec":false,"egress":"","php_memory":256}`); err != nil {
		t.Fatal(err)
	}
	s := siteOf(t, e, "blog.example.com")
	if s.PHPIni.Timezone != "Europe/Rome" || s.Isolation != "service" || s.PHPMemory != 256 {
		t.Fatalf("%+v", s)
	}
	svc := string(fs.files["/etc/php/8.4/fpm/josjis/"+siteUser("blog.example.com")+".conf"])
	if !strings.Contains(svc, "php_admin_value[date.timezone] = Europe/Rome") || !strings.Contains(svc, "php_admin_value[memory_limit] = 256M") {
		t.Errorf("the private service lost a setting:\n%s", svc)
	}
	if _, err := perfCall(SiteOptions, e, `{"domain":"blog.example.com","isolation":"","allow_exec":false,"egress":"","php_ini":{"display_errors":"on"}}`); err == nil {
		t.Error("site.options accepted php_ini")
	}
}

// ---------------------------------------------------------------- roles

func TestPerfActionsRolesAndSecondFactor(t *testing.T) {
	r := Default()
	for _, n := range []string{"site.phpini", "site.preset", "site.cache", "site.cache.purge", "wp.redis"} {
		d, ok := r.Get(n)
		if !ok {
			t.Fatalf("%s is not registered", n)
		}
		if d.MinRole != RoleAdmin || !d.Sensitive {
			t.Errorf("%s must be admin-only with a fresh second factor", n)
		}
		if d.Timeout > 3600e9 {
			t.Errorf("%s timeout too long", n)
		}
		if d.Target(json.RawMessage(`{"domain":"blog.example.com"}`)) != "blog.example.com" || d.Target(json.RawMessage(`{"domain":"x\ny"}`)) != "invalid" {
			t.Errorf("%s target", n)
		}
	}
	d, ok := r.Get("site.perf")
	if !ok || d.MinRole != RoleOperator || d.Sensitive {
		t.Error("site.perf is a read for operators")
	}
}

func TestSitePerfReportsTheSettings(t *testing.T) {
	e, fs, r := perfEnv(t, "nginx")
	r.dpkg += "redis-server ii  5:7.0\n"
	fs.files["/var/www/blog.example.com/public/wp-config.php"] = []byte("<?php")
	if _, err := perfCall(SitePHPIni, e, `{"domain":"blog.example.com","opcache_enable":"on"}`); err != nil {
		t.Fatal(err)
	}
	res, err := perfCall(SitePerf, e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	for _, want := range []string{`"webserver":"nginx"`, `"cache_available":true`, `"redis_installed":true`, `"wordpress":true`, `"opcache_enable":"on"`, `"Asia/Jakarta"`, `"laravel"`, `"cache_ttl":600`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
	if _, err := perfCall(SitePerf, e, `{"domain":"nope.example.com"}`); err == nil {
		t.Error("unknown site")
	}
	if _, err := perfCall(SitePerf, e, `{"domain":"blog.example.com","x":1}`); err == nil {
		t.Error("unknown field")
	}
}
