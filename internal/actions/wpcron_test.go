package actions

import (
	"strings"
	"testing"
)

func cronEnv() sec {
	s := wpSecEnv()
	s.r.dpkg += "php-cli ii  8\n"
	return s
}

func TestWPCronMovesSchedulingToATimerRunningAsTheSiteUser(t *testing.T) {
	s := cronEnv()
	pub := "/var/www/blog.example.com/public"
	if _, err := secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":true}`); err != nil {
		t.Fatal(err)
	}
	base := cronUnitBase("blog.example.com")
	svc := string(s.fs.files[unitsDir+"/"+base+".service"])
	u := siteUser("blog.example.com")
	for _, want := range []string{"User=" + u, "Group=" + u, "Type=oneshot", "ExecStart=/usr/bin/php " + pub + "/wp-cron.php",
		"Environment=\"HTTP_HOST=blog.example.com\"", "NoNewPrivileges=yes", "TemporaryFileSystem=/var/www:ro", "BindPaths=/var/www/blog.example.com", "InaccessiblePaths=", "MemoryMax=256M", "CapabilityBoundingSet="} {
		if !strings.Contains(svc, want) {
			t.Errorf("service lacks %q", want)
		}
	}
	if strings.Contains(svc, "User=root") {
		t.Fatal("must not run as root")
	}
	tm := string(s.fs.files[unitsDir+"/"+base+".timer"])
	if !strings.Contains(tm, "OnUnitActiveSec=5min") || !strings.Contains(tm, "Unit="+base+".service") {
		t.Fatalf("timer %s", tm)
	}
	cfg := string(s.fs.files[pub+"/wp-config.php"])
	if !strings.Contains(cfg, "define('DISABLE_WP_CRON', true);") || strings.Index(cfg, "DISABLE_WP_CRON") > strings.Index(cfg, "DB_NAME") {
		t.Fatalf("wp-config %s", cfg)
	}
	if !strings.Contains(strings.Join(s.r.calls, "\n"), "enable --now -- "+base+".timer") {
		t.Fatalf("calls %v", s.r.calls)
	}
	if !strings.Contains(string(s.fs.files[sitesPath]), `"wpcron":true`) {
		t.Fatal("not recorded")
	}
	// Doing it twice does not duplicate the line.
	if _, err := secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":true}`); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(s.fs.files[pub+"/wp-config.php"]), "DISABLE_WP_CRON"); n != 1 {
		t.Fatalf("%d definitions", n)
	}
}

func TestWPCronCanBeTurnedOffAndLeavesNothingBehind(t *testing.T) {
	s := cronEnv()
	pub := "/var/www/blog.example.com/public"
	orig := string(s.fs.files[pub+"/wp-config.php"])
	_, _ = secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":true}`)
	if _, err := secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if string(s.fs.files[pub+"/wp-config.php"]) != orig {
		t.Fatalf("wp-config not restored: %s", s.fs.files[pub+"/wp-config.php"])
	}
	for f := range s.fs.files {
		if strings.Contains(f, "josjis-wpcron") {
			t.Fatalf("left behind: %s", f)
		}
	}
	if !strings.Contains(strings.Join(s.r.calls, "\n"), "disable --now -- "+cronUnitBase("blog.example.com")+".timer") {
		t.Fatal("timer not disabled")
	}
}

func TestWPCronRefusesBadInputAndMissingPHP(t *testing.T) {
	for _, b := range []string{`{"domain":"nosuch.example.com","enabled":true}`, `{"domain":"../x","enabled":true}`, `{"domain":"blog.example.com","enabled":true,"x":1}`, `{"domain":"blog.example.com","enabled":"yes"}`, `{}`} {
		s := cronEnv()
		if _, err := secCall(SiteWPCron, s.Env, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(s.r.calls) != 0 {
			t.Errorf("%s had side effects: %v", b, s.r.calls)
		}
	}
	s := wpSecEnv() // php-cli not installed
	if _, err := secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Fatal("enabled without PHP CLI")
	}
	if len(s.r.calls) != 0 {
		t.Fatalf("calls %v", s.r.calls)
	}
}

func TestWPCronFailureRollsBack(t *testing.T) {
	s := cronEnv()
	s.r.failOn = "enable --now"
	pub := "/var/www/blog.example.com/public"
	orig := string(s.fs.files[pub+"/wp-config.php"])
	if _, err := secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":true}`); err == nil {
		t.Fatal("expected failure")
	}
	if string(s.fs.files[pub+"/wp-config.php"]) != orig {
		t.Fatal("WordPress was left with no cron at all")
	}
	for f := range s.fs.files {
		if strings.Contains(f, "josjis-wpcron") {
			t.Fatalf("unit left behind: %s", f)
		}
	}
}

func TestSettingCronConstantOnlyTouchesItsOwnLine(t *testing.T) {
	cfg := "<?php\n// user comment about cron\ndefine('DISABLE_WP_CRON', false);\n"
	out, _ := setCronConstant(cfg, false)
	if out != cfg {
		t.Fatalf("user's own line was removed: %q", out)
	}
	if _, ok := setCronConstant("no php here", true); ok {
		t.Fatal("edited a file that is not PHP")
	}
}

func TestRemovingASiteRemovesItsCronTimer(t *testing.T) {
	s := cronEnv()
	_, _ = secCall(SiteWPCron, s.Env, `{"domain":"blog.example.com","enabled":true}`)
	removeWPCronUnits(t.Context(), s.Env, "blog.example.com")
	for f := range s.fs.files {
		if strings.Contains(f, "josjis-wpcron") {
			t.Fatalf("left behind: %s", f)
		}
	}
	if SiteWPCron.MinRole != RoleAdmin || !SiteWPCron.Sensitive {
		t.Fatal("role")
	}
}
