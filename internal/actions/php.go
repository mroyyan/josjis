package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/user"
	"strconv"
	"strings"

	"josjis/internal/tuning"
)

// phpVersions are the PHP-FPM versions the agent knows how to reload, newest first.
var phpVersions = []string{"8.5", "8.4", "8.3", "8.2", "8.1"}

const phpMarker = "; Managed by JosJis. Changes made here are overwritten.\n"

// siteUser is the system user a PHP site runs as: one per site, so one site
// cannot read another's files. The name is derived from the domain.
func siteUser(domain string) string {
	sum := sha256.Sum256([]byte(domain))
	return "p" + hex.EncodeToString(sum[:])[:10]
}

func siteSocket(domain string) string { return "/run/php/" + siteUser(domain) + ".sock" }

// phpVersion finds the installed PHP-FPM version from /etc/php.
func phpVersion(env *Env) (string, error) {
	names, _ := env.Files.ReadDir("/etc/php")
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, v := range phpVersions {
		if have[v] && env.Files.Exists("/etc/php/"+v+"/fpm/pool.d") {
			return v, nil
		}
	}
	return "", invalid("install PHP-FPM from Components first")
}

func phpService(v string) string { return serviceUnits["php"+v+"-fpm"] }

// poolConfig is one site's PHP-FPM pool.
func poolConfig(domain string, srv tuning.Server, webUser string) string {
	u := siteUser(domain)
	var b strings.Builder
	b.WriteString(phpMarker)
	fmt.Fprintf(&b, "[%s]\nuser = %s\ngroup = %s\n", u, u, u)
	fmt.Fprintf(&b, "listen = /run/php/%s.sock\nlisten.owner = %s\nlisten.group = %s\nlisten.mode = 0660\n", u, webUser, webUser)
	for _, s := range tuning.PHPPool(srv) {
		fmt.Fprintf(&b, "%s = %s\n", s.Key, s.Value)
	}
	// The site's own folder and temp space, nothing else.
	fmt.Fprintf(&b, "php_admin_value[open_basedir] = /var/www/%s/:/tmp/\n", domain)
	b.WriteString("php_admin_value[expose_php] = Off\nsecurity.limit_extensions = .php\ncatch_workers_output = no\n")
	return b.String()
}

func lookupUser(env *Env, name string) (int, int, error) {
	if env.LookupUser != nil {
		return env.LookupUser(name)
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("bad ids for %s", name)
	}
	return uid, gid, nil
}

// ensureSiteUser creates the site's system user if it does not exist. useradd
// writes /etc/passwd, which the agent's sandbox forbids, so it runs in a
// throwaway unit.
func ensureSiteUser(ctx context.Context, env *Env, domain string) (int, int, error) {
	name := siteUser(domain)
	if uid, gid, err := lookupUser(env, name); err == nil {
		return uid, gid, nil
	}
	_, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect",
		"/usr/sbin/useradd", "--system", "--user-group", "--no-create-home",
		"--home-dir", webRoot+"/"+domain, "--shell", "/usr/sbin/nologin", name)
	if err != nil {
		return 0, 0, &Error{Code: CodeFailed, Message: "the site user could not be created"}
	}
	uid, gid, err := lookupUser(env, name)
	if err != nil {
		return 0, 0, &Error{Code: CodeFailed, Message: "the site user could not be created"}
	}
	return uid, gid, nil
}

// preparePHPSite creates the user, the folder and the pool for a PHP site.
func preparePHPSite(ctx context.Context, env *Env, domain string) error {
	if _, ok := installedPackages(ctx, env)["php-fpm"]; !ok {
		return invalid("install PHP-FPM from Components first")
	}
	ver, err := phpVersion(env)
	if err != nil {
		return err
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	uid, gid, err := ensureSiteUser(ctx, env, domain)
	if err != nil {
		return err
	}
	pub := webRoot + "/" + domain + "/public"
	if err := env.Files.MkdirAll(pub, 0o755); err != nil {
		return &Error{Code: CodeFailed, Message: "the site folder could not be created"}
	}
	if idx := pub + "/index.php"; !env.Files.Exists(idx) {
		page := "<?php echo 'This site is ready.';\n"
		if err := env.Files.WriteAtomic(idx, []byte(page), 0o644); err != nil {
			return &Error{Code: CodeFailed, Message: "the site folder could not be written"}
		}
	}
	if err := env.Files.ChownTree(webRoot+"/"+domain, uid, gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the site folder could not be prepared"}
	}
	// The stock pool would keep idle workers running for nothing.
	if def := "/etc/php/" + ver + "/fpm/pool.d/www.conf"; env.Files.Exists(def) {
		if b, err := env.Files.ReadFile(def); err == nil && env.Files.WriteAtomic(def+".josjis-disabled", b, 0o644) == nil {
			_ = env.Files.Remove(def)
		}
	}
	pool := "/etc/php/" + ver + "/fpm/pool.d/" + siteUser(domain) + ".conf"
	if err := env.Files.WriteAtomic(pool, []byte(poolConfig(domain, serverFacts(env), ws.User())), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the PHP pool could not be written"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "reload", "--", phpService(ver)); err != nil {
		_ = env.Files.Remove(pool)
		return &Error{Code: CodeFailed, Message: "PHP-FPM did not accept the new pool"}
	}
	return nil
}

// removePHPPool drops a site's pool. Its files and user are kept.
func removePHPPool(ctx context.Context, env *Env, domain string) {
	ver, err := phpVersion(env)
	if err != nil {
		return
	}
	pool := "/etc/php/" + ver + "/fpm/pool.d/" + siteUser(domain) + ".conf"
	if env.Files.Exists(pool) {
		_ = env.Files.Remove(pool)
		_, _ = env.Run.Run(ctx, systemctl, "reload", "--", phpService(ver))
	}
}
