package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func phpSite(t *testing.T, extra string) (*Env, *memFS, *phpRunner) {
	t.Helper()
	e, fs, r := phpEnv(true)
	body := `{"domain":"blog.example.com","kind":"php"` + extra + `}`
	if err := addSite(t, e, body); err != nil {
		t.Fatal(err)
	}
	return e, fs, r
}

func TestExecFunctionsAreBlockedUnlessAllowed(t *testing.T) {
	_, fs, _ := phpSite(t, "")
	pool := string(fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"])
	if !strings.Contains(pool, "disable_functions] = exec,passthru,shell_exec,system,proc_open,popen") {
		t.Fatalf("pool:\n%s", pool)
	}
	_, fs2, _ := phpSite(t, `,"allow_exec":true`)
	pool2 := string(fs2.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"])
	if strings.Contains(pool2, "disable_functions") {
		t.Fatal("exec functions are blocked although the site was allowed them")
	}
	for _, f := range []string{"exec", "shell_exec", "system", "passthru", "proc_open", "popen"} {
		if !strings.Contains(execFunctions, f) {
			t.Errorf("%s is not blocked", f)
		}
	}
}

func TestAPrivateServiceSeesOnlyItsOwnSite(t *testing.T) {
	e, fs, r := phpSite(t, `,"isolation":"service"`)
	u := siteUser("blog.example.com")
	unit := string(fs.files["/etc/systemd/system/josjis-php-"+u+".service"])
	for _, want := range []string{
		"User=" + u, "Group=caddy", "SupplementaryGroups=" + u, "UMask=0007", "RuntimeDirectory=josjis-php-" + u,
		"ExecStart=/usr/sbin/php-fpm8.4 --nodaemonize --fpm-config /etc/php/8.4/fpm/josjis/" + u + ".conf",
		"TemporaryFileSystem=/var/www:ro", "BindPaths=/var/www/blog.example.com", "ReadWritePaths=/var/www/blog.example.com",
		"InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh",
		"NoNewPrivileges=yes", "CapabilityBoundingSet=", "PrivateTmp=yes", "ProtectSystem=strict", "SystemCallFilter=~@privileged @resources",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q\n%s", want, unit)
		}
	}
	cfg := string(fs.files["/etc/php/8.4/fpm/josjis/"+u+".conf"])
	for _, want := range []string{"daemonize = no", "error_log = syslog", "listen = /run/josjis-php-" + u + "/php.sock", "listen.mode = 0660", "open_basedir] = /var/www/blog.example.com/"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config lacks %q\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "\nuser =") || strings.Contains(cfg, "listen.owner") {
		t.Error("a service that does not run as root cannot set these")
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"]; ok {
		t.Error("the shared pool was also written")
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "systemctl enable -- josjis-php-"+u+".service") || !strings.Contains(joined, "systemctl restart -- josjis-php-"+u+".service") {
		t.Fatalf("the service was not started:\n%s", joined)
	}
	// The web server points at the private socket.
	if !strings.Contains(string(fs.files[caddyfilePath]), "php_fastcgi unix//run/josjis-php-"+u+"/php.sock") {
		t.Fatalf("Caddyfile: %s", fs.files[caddyfilePath])
	}
	_ = e
}

func TestSwitchingIsolationMovesTheSiteBetweenPoolAndService(t *testing.T) {
	e, fs, r := phpSite(t, "")
	u := siteUser("blog.example.com")
	call := func(body string) error {
		_, err := SiteOptions.Run(context.Background(), e, json.RawMessage(body))
		return err
	}
	if err := call(`{"domain":"blog.example.com","isolation":"service","allow_exec":false,"egress":"smtp"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"]; ok {
		t.Fatal("the shared pool remained")
	}
	if _, ok := fs.files["/etc/systemd/system/josjis-php-"+u+".service"]; !ok {
		t.Fatal("the service was not created")
	}
	if !strings.Contains(string(fs.files[caddyfilePath]), "josjis-php-"+u) {
		t.Fatal("the web server was not repointed")
	}
	if err := call(`{"domain":"blog.example.com","isolation":"pool","allow_exec":true,"egress":"off"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/systemd/system/josjis-php-"+u+".service"]; ok {
		t.Fatal("the service remained")
	}
	pool := string(fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"])
	if pool == "" || strings.Contains(pool, "disable_functions") {
		t.Fatalf("pool:\n%s", pool)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "disable --now -- josjis-php-"+u+".service") {
		t.Fatal("the old service was not stopped")
	}
	if !strings.Contains(string(fs.files[sitesPath]), `"allow_exec":true`) {
		t.Fatal("the choice was not saved")
	}
}

func TestSiteOptionsRefuseBadValues(t *testing.T) {
	e, fs, _ := phpSite(t, "")
	before := string(fs.files[sitesPath])
	for _, b := range []string{
		`{"domain":"blog.example.com","isolation":"vm","allow_exec":false,"egress":"smtp"}`,
		`{"domain":"blog.example.com","isolation":"pool","allow_exec":false,"egress":"all"}`,
		`{"domain":"nosuch.example.com","isolation":"pool","allow_exec":false,"egress":"smtp"}`,
		`{"domain":"blog.example.com","kind":"static","isolation":"pool"}`, `{"domain":"blog.example.com","port":80}`,
		`{"domain":"../x","isolation":"pool"}`, `{"domain":"blog.example.com","extra":1}`,
	} {
		if _, err := SiteOptions.Run(context.Background(), e, json.RawMessage(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if string(fs.files[sitesPath]) != before {
		t.Fatal("a refused change altered the site list")
	}
	// Only PHP sites have a private service or exec functions.
	e2, _, _ := wsEnv("caddy", "")
	fsx := e2.Files.(*memFS)
	fsx.files[sitesPath] = []byte(`[{"domain":"s.example.com","kind":"static"}]`)
	if _, err := SiteOptions.Run(context.Background(), e2, json.RawMessage(`{"domain":"s.example.com","isolation":"service","allow_exec":false,"egress":""}`)); err == nil {
		t.Fatal("a static site got a PHP service")
	}
	if SiteOptions.MinRole != RoleAdmin || !SiteOptions.Sensitive {
		t.Error("roles")
	}
}

func TestEgressRulesFollowTheSiteUsersAndOnlyTheirs(t *testing.T) {
	uids := map[string]int{siteUser("a.example.com"): 990, siteUser("b.example.com"): 991, siteUser("c.example.com"): 992}
	of := func(n string) (int, bool) { u, ok := uids[n]; return u, ok }
	out := renderEgress([]Site{
		{Domain: "a.example.com", Kind: "php"},
		{Domain: "b.example.com", Kind: "app", Port: 3000, Runtime: "go", Egress: "strict"},
		{Domain: "c.example.com", Kind: "php", Egress: "off"},
		{Domain: "s.example.com", Kind: "static"},
	}, of)
	for _, want := range []string{
		"table inet josjis_egress\ndelete table inet josjis_egress\ntable inet josjis_egress {", "policy accept",
		"meta skuid 990 tcp dport { 25, 465, 587, 2525 } reject with tcp reset",
		`meta skuid 991 oifname "lo" accept`, "meta skuid 991 udp dport 53 accept", "meta skuid 991 tcp dport { 53, 80, 443 } accept", "meta skuid 991 reject with icmpx type admin-prohibited",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("egress lacks %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "skuid 992") {
		t.Error("a site with egress off got rules")
	}
	if strings.Contains(out, "flush ruleset") || strings.Contains(out, "table inet josjis {") {
		t.Error("another table would be touched")
	}
	empty := renderEgress(nil, of)
	if strings.Contains(empty, "chain") {
		t.Fatalf("no sites should leave no rules:\n%s", empty)
	}
}

func TestEgressNeedsNftablesAndIsReportedHonestly(t *testing.T) {
	e, fs, r := phpEnv(true)
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[egressRuleset]; ok {
		t.Fatal("rules were written although nftables is not installed")
	}
	// With nftables installed they are written, checked, applied and enabled at boot.
	r.dpkg += "nftables ii  1.1\n"
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{"nft -c -f /var/lib/josjis-agent/egress.nft", "nft -f /var/lib/josjis-agent/egress.nft", "systemctl enable -- josjis-egress.service"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q\n%s", want, joined)
		}
	}
	if !strings.Contains(string(fs.files[egressRuleset]), "delete table inet josjis_egress") {
		t.Fatal("rules not written")
	}
}

func TestTheSharedPHPStopsWhenItsLastPoolIsGoneAndStartsAgain(t *testing.T) {
	e, fs, r := phpEnv(true)
	// Remove the stock pool the way the agent does, so only the site's pool counts.
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "systemctl stop -- php8.4-fpm.service") || strings.Contains(joined, "reload-or-restart -- php8.4-fpm") {
		t.Fatalf("an FPM with no pool would fail to run, so it must be stopped:\n%s", joined)
	}
	// Adding a site again starts it, even though it is not running.
	r.calls = nil
	if err := addPHP(t, e, "other.example.com"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "systemctl reload-or-restart -- php8.4-fpm.service") {
		t.Fatal("the shared PHP was not started for the new site")
	}
	_ = fs
}
