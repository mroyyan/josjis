package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type phpRunner struct {
	dpkg   string
	calls  []string
	failOn string
}

func (r *phpRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte(r.dpkg), nil
	}
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(c, r.failOn) {
		return nil, errors.New("boom")
	}
	return nil, nil
}

func phpEnv(installed bool) (*Env, *memFS, *phpRunner) {
	fs := newMemFS()
	dpkg := ""
	if installed {
		dpkg = "php-fpm ii  2:8.4\n"
		fs.dirs["/etc/php/8.4/fpm/pool.d"] = true
		fs.files["/etc/php/8.4/fpm/pool.d/www.conf"] = []byte("[www]\n")
	}
	r := &phpRunner{dpkg: dpkg}
	e := env(&fakeRunner{})
	e.Run, e.Files = r, fs
	e.WebServer = "caddy"
	e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\nMemAvailable: 1 kB\n"}}
	created := false
	e.LookupUser = func(name string) (int, int, error) {
		if !created {
			return 0, 0, errors.New("no such user")
		}
		return 990, 989, nil
	}
	// useradd "creates" the user.
	orig := e.Run
	e.Run = runnerFunc(func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if bin == systemdRun && strings.Contains(strings.Join(args, " "), "useradd") {
			created = true
		}
		return orig.Run(ctx, bin, args...)
	})
	return e, fs, r
}

type runnerFunc func(ctx context.Context, bin string, args ...string) ([]byte, error)

func (f runnerFunc) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return f(ctx, bin, args...)
}

func addPHP(t *testing.T, e *Env, domain string) error {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"domain": domain, "kind": "php"})
	_, err := SiteAdd.Run(context.Background(), e, b)
	return err
}

func TestPHPSiteGetsItsOwnUserAndPool(t *testing.T) {
	e, fs, r := phpEnv(true)
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	u := siteUser("blog.example.com")
	if !strings.HasPrefix(u, "p") || len(u) != 11 {
		t.Fatalf("user %q", u)
	}
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{"/usr/sbin/useradd --system --user-group --no-create-home --home-dir /var/www/blog.example.com --shell /usr/sbin/nologin " + u, "systemctl reload-or-restart -- php8.4-fpm.service", "systemctl reload -- caddy.service"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	pool := string(fs.files["/etc/php/8.4/fpm/pool.d/"+u+".conf"])
	for _, want := range []string{"[" + u + "]", "user = " + u, "listen = /run/php/" + u + ".sock", "listen.owner = caddy", "pm = ondemand", "pm.max_children = 3", "open_basedir] = /var/www/blog.example.com/\n", "security.limit_extensions = .php"} {
		if !strings.Contains(pool, want) {
			t.Errorf("pool lacks %q\n%s", want, pool)
		}
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/www.conf"]; ok {
		t.Error("the stock pool is still active")
	}
	if fs.owner["/var/www/blog.example.com/public/**"] != [2]int{990, 989} {
		t.Error("the site's files were not given to the site user and the web server's group")
	}
	if fs.modes["/var/www/blog.example.com/public/**"] != 0o750 || fs.modes["/var/www/blog.example.com"] != 0o750 {
		t.Errorf("the site is not closed to other users: %v", fs.modes)
	}
	if fs.owner["/var/www/blog.example.com/tmp/**"] != [2]int{990, 989} || fs.modes["/var/www/blog.example.com/tmp/**"] != 0o700 {
		t.Error("the site's temp folder is not private")
	}
	for _, want := range []string{"sys_temp_dir] = /var/www/blog.example.com/tmp", "session.save_path] = /var/www/blog.example.com/tmp", "disable_functions] = exec,passthru,shell_exec,system,proc_open,popen"} {
		if !strings.Contains(pool, want) {
			t.Errorf("pool lacks %q", want)
		}
	}
	caddy := string(fs.files[caddyfilePath])
	if !strings.Contains(caddy, `@noexec path_regexp ^/(wp-content/uploads|wp-content/cache|wp-content/upgrade|tmp)/.*\.(php|phtml|phar)$`) || !strings.Contains(caddy, "respond @noexec 403") {
		t.Errorf("Caddy does not block PHP in uploads:\n%s", caddy)
	}
	if !strings.Contains(caddy, "root * /var/www/blog.example.com/public\n\tphp_fastcgi unix//run/php/"+u+".sock") {
		t.Errorf("Caddyfile:\n%s", caddy)
	}
}

func TestPHPSiteNeedsPHPInstalled(t *testing.T) {
	e, fs, r := phpEnv(false)
	if err := addPHP(t, e, "blog.example.com"); err == nil || !strings.Contains(err.Error(), "PHP-FPM") {
		t.Fatalf("err %v", err)
	}
	if len(r.calls) != 0 || len(fs.files) != 0 {
		t.Fatalf("side effects: %v %v", r.calls, fs.files)
	}
}

func TestUsersAreDistinctPerSite(t *testing.T) {
	a, b := siteUser("a.example.com"), siteUser("b.example.com")
	if a == b || siteUser("a.example.com") != a {
		t.Fatal("site users are not stable and distinct")
	}
	if !strings.HasPrefix(siteSocket("a.example.com"), "/run/php/p") {
		t.Fatal("socket path")
	}
}

func TestFailedPoolReloadLeavesNoPoolBehind(t *testing.T) {
	e, fs, r := phpEnv(true)
	r.failOn = "reload-or-restart -- php8.4-fpm.service"
	if err := addPHP(t, e, "blog.example.com"); err == nil {
		t.Fatal("expected failure")
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"]; ok {
		t.Fatal("pool left behind")
	}
	if _, ok := fs.files[sitesPath]; ok {
		t.Fatal("site recorded despite failure")
	}
}

func TestRemovingAPHPSiteDropsItsPoolButKeepsFiles(t *testing.T) {
	e, fs, _ := phpEnv(true)
	if err := addPHP(t, e, "blog.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := SiteRemove.Run(context.Background(), e, json.RawMessage(`{"domain":"blog.example.com"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files["/etc/php/8.4/fpm/pool.d/"+siteUser("blog.example.com")+".conf"]; ok {
		t.Fatal("pool still there")
	}
	if len(fs.files["/var/www/blog.example.com/public/index.php"]) == 0 {
		t.Fatal("the site's files were deleted")
	}
}

func TestPHPSitesTakeNoPort(t *testing.T) {
	e, _, _ := phpEnv(true)
	if _, err := SiteAdd.Run(context.Background(), e, json.RawMessage(`{"domain":"blog.example.com","kind":"php","port":3000}`)); err == nil {
		t.Fatal("a php site with a port was accepted")
	}
}
