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

// siteUser is the system user a site runs as: one per site, so one site cannot
// read another's files. The name is derived from the domain.
func siteUser(domain string) string {
	sum := sha256.Sum256([]byte(domain))
	return "p" + hex.EncodeToString(sum[:])[:10]
}

func siteSocket(domain string) string { return "/run/php/" + siteUser(domain) + ".sock" }

// phpSocket is where a site's PHP listens: in the shared FPM's folder, or in
// the private folder of its own service.
func phpSocket(s Site) string {
	if s.Isolation == "service" {
		return "/run/josjis-php-" + siteUser(s.Domain) + "/php.sock"
	}
	return siteSocket(s.Domain)
}

func phpUnit(domain string) string { return "josjis-php-" + siteUser(domain) + ".service" }

// distroPHP is the PHP version each supported release ships as "php".
var distroPHP = map[string]string{"bookworm": "8.2", "trixie": "8.4", "noble": "8.3"}

func phpInstalled(env *Env, v string) bool {
	return env.Files.Exists("/etc/php/" + v + "/fpm/pool.d")
}

// phpVersion is the version sites use when they have not chosen one: the one the
// distribution ships, or else the newest that is installed.
func phpVersion(env *Env) (string, error) {
	if v := distroPHP[osCodename(env)]; v != "" && phpInstalled(env, v) {
		return v, nil
	}
	for _, v := range phpVersions {
		if phpInstalled(env, v) {
			return v, nil
		}
	}
	return "", invalid("install PHP-FPM from Components first")
}

// phpVersionFor is the PHP version a site runs on.
func phpVersionFor(env *Env, s Site) (string, error) {
	if s.PHPVersion != "" && phpInstalled(env, s.PHPVersion) {
		return s.PHPVersion, nil
	}
	return phpVersion(env)
}

// phpCLIFor is the command-line PHP that matches a site's PHP-FPM.
func phpCLIFor(env *Env, s Site) string {
	if v, err := phpVersionFor(env, s); err == nil {
		return "/usr/bin/php" + v
	}
	return "/usr/bin/php"
}

// sitesOnPHP lists the PHP sites that have chosen this version.
func sitesOnPHP(env *Env, v string) []string {
	list, err := loadSites(env)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range list {
		if s.Kind == "php" && s.PHPVersion == v {
			out = append(out, s.Domain)
		}
	}
	return out
}

// dropOtherVersions removes a site's pool and private-service configuration
// from every PHP version but keep, so moving a site to another version leaves
// nothing behind.
func dropOtherVersions(ctx context.Context, env *Env, s Site, keep string) {
	u := siteUser(s.Domain)
	for _, v := range phpVersions {
		if v == keep {
			continue
		}
		pool := "/etc/php/" + v + "/fpm/pool.d/" + u + ".conf"
		if env.Files.Exists(pool) {
			_ = env.Files.Remove(pool)
			_ = refreshSharedFPM(ctx, env, v)
		}
		_ = env.Files.Remove("/etc/php/" + v + "/fpm/josjis/" + u + ".conf")
	}
}

func phpService(v string) string { return serviceUnits["php"+v+"-fpm"] }

// execFunctions are the PHP functions that run shell commands. A webshell
// needs one of them to do anything beyond PHP itself, and WordPress itself
// does not.
const execFunctions = "exec,passthru,shell_exec,system,proc_open,popen,pcntl_exec,pcntl_fork,pcntl_signal,pcntl_alarm,dl,show_source,posix_kill,posix_mkfifo,posix_setuid,posix_setgid,posix_setsid,symlink,link,proc_nice,proc_terminate,proc_get_status"

// phpSettings are the directives shared by a pool and a private service. The
// site's own folder and temp space are all PHP may touch.
func phpSettings(s Site, srv tuning.Server) string {
	var b strings.Builder
	for _, x := range tuning.PHPPool(srv) {
		if x.Key == "php_admin_value[memory_limit]" && s.PHPMemory > 0 {
			continue // the site's own limit replaces the one sized for this server
		}
		fmt.Fprintf(&b, "%s = %s\n", x.Key, x.Value)
	}
	root := webRoot + "/" + s.Domain
	fmt.Fprintf(&b, "php_admin_value[open_basedir] = %s/\n", root)
	fmt.Fprintf(&b, "php_admin_value[sys_temp_dir] = %s/tmp\nphp_admin_value[upload_tmp_dir] = %s/tmp\nphp_admin_value[session.save_path] = %s/tmp\n", root, root, root)
	b.WriteString("php_admin_value[expose_php] = Off\nphp_admin_value[allow_url_include] = Off\nphp_admin_value[session.use_strict_mode] = 1\nphp_admin_value[session.cookie_httponly] = 1\n")
	if s.PHPMemory > 0 {
		fmt.Fprintf(&b, "php_admin_value[memory_limit] = %dM\n", s.PHPMemory)
	}
	if s.PHPUpload > 0 {
		fmt.Fprintf(&b, "php_admin_value[upload_max_filesize] = %dM\nphp_admin_value[post_max_size] = %dM\n", s.PHPUpload, s.PHPUpload+1)
	}
	if s.PHPTime > 0 {
		fmt.Fprintf(&b, "php_admin_value[max_execution_time] = %d\n", s.PHPTime)
	}
	// The site's own php.ini choices, from a closed list (perf.go).
	b.WriteString(s.PHPIni.lines())
	if !s.AllowExec {
		fmt.Fprintf(&b, "php_admin_value[disable_functions] = %s\n", execFunctions)
	}
	b.WriteString("security.limit_extensions = .php\ncatch_workers_output = no\n")
	return b.String()
}

// poolConfig is a site's pool in the shared PHP-FPM.
func poolConfig(s Site, srv tuning.Server, webUser string) string {
	u := siteUser(s.Domain)
	var b strings.Builder
	b.WriteString(phpMarker)
	fmt.Fprintf(&b, "[%s]\nuser = %s\ngroup = %s\n", u, u, u)
	fmt.Fprintf(&b, "listen = %s\nlisten.owner = %s\nlisten.group = %s\nlisten.mode = 0660\n", phpSocket(s), webUser, webUser)
	b.WriteString(phpSettings(s, srv))
	return b.String()
}

// serviceConfig is the whole php-fpm configuration of a private service.
func serviceConfig(s Site, srv tuning.Server) string {
	u := siteUser(s.Domain)
	var b strings.Builder
	b.WriteString(phpMarker)
	fmt.Fprintf(&b, "[global]\npid = /run/josjis-php-%s/php-fpm.pid\nerror_log = syslog\nsyslog.ident = josjis-php-%s\ndaemonize = no\n\n", u, u)
	fmt.Fprintf(&b, "[%s]\nlisten = %s\nlisten.mode = 0660\n", u, phpSocket(s))
	b.WriteString(phpSettings(s, srv))
	return b.String()
}

// serviceUnit is the systemd unit of a private PHP service. It runs as the
// site's user, sees only the site's own folder under /var/www, has its own
// temp space and no capabilities.
func serviceUnit(s Site, ver, webGroup string, srv tuning.Server) string {
	u := siteUser(s.Domain)
	root := webRoot + "/" + s.Domain
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=JosJis PHP for %s\nAfter=network.target\n\n[Service]\nType=simple\n", s.Domain)
	// The web server's group owns the socket; the site's own group is added so it can
	// still read files that belong to root:<site> (the read-only code mode).
	fmt.Fprintf(&b, "User=%s\nGroup=%s\nSupplementaryGroups=%s\nUMask=0007\nRuntimeDirectory=josjis-php-%s\nRuntimeDirectoryMode=0750\n", u, webGroup, u, u)
	fmt.Fprintf(&b, "ExecStart=/usr/sbin/php-fpm%s --nodaemonize --fpm-config /etc/php/%s/fpm/josjis/%s.conf\nExecReload=/bin/kill -USR2 $MAINPID\nRestart=on-failure\nRestartSec=2s\n\n", ver, ver, u)
	b.WriteString("NoNewPrivileges=yes\nCapabilityBoundingSet=\nProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nPrivateDevices=yes\n")
	b.WriteString("ProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectControlGroups=yes\nProtectClock=yes\nProtectHostname=yes\nProtectProc=invisible\nProcSubset=pid\n")
	b.WriteString("RestrictNamespaces=yes\nRestrictRealtime=yes\nRestrictSUIDSGID=yes\nLockPersonality=yes\nSystemCallArchitectures=native\nSystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n")
	b.WriteString("RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6\n")
	// Every other site, and the panel's own data, simply do not exist for this service.
	fmt.Fprintf(&b, "TemporaryFileSystem=/var/www:ro\nBindPaths=%s\nReadWritePaths=%s\n", root, root)
	b.WriteString("InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh\n")
	fmt.Fprintf(&b, "MemoryMax=%dM\nTasksMax=64\n\n[Install]\nWantedBy=multi-user.target\n", tuning.AppMemoryMax(srv))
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

// lockSiteRoot closes /var/www/<domain> to everyone but the owner and the web
// server's group, so no other site's code can even list it.
func lockSiteRoot(env *Env, domain string, ownerUID, webGID int) error {
	root := webRoot + "/" + domain
	if err := env.Files.Chown(root, ownerUID, webGID); err != nil {
		return err
	}
	return env.Files.Chmod(root, 0o750)
}

// preparePHPSite creates the user, the folders and the PHP side of a site.
func preparePHPSite(ctx context.Context, env *Env, s Site) error {
	if _, err := phpVersionFor(env, s); err != nil {
		return err
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	uid, ugid, err := ensureSiteUser(ctx, env, s.Domain)
	if err != nil {
		return err
	}
	_, webGID, err := lookupUser(env, ws.User())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	root := webRoot + "/" + s.Domain
	pub := root + "/public"
	if err := env.Files.MkdirAll(pub, 0o750); err != nil {
		return &Error{Code: CodeFailed, Message: "the site folder could not be created"}
	}
	if err := env.Files.MkdirAll(root+"/tmp", 0o700); err != nil {
		return &Error{Code: CodeFailed, Message: "the site's temp folder could not be created"}
	}
	if idx := pub + "/index.php"; !env.Files.Exists(idx) {
		if err := env.Files.WriteAtomic(idx, []byte("<?php echo 'This site is ready.';\n"), 0o640); err != nil {
			return &Error{Code: CodeFailed, Message: "the site folder could not be written"}
		}
	}
	// The site's code is readable by the web server's group and nobody else.
	if err := env.Files.ChownTreeMode(pub, uid, webGID, 0o750, 0o640); err != nil {
		return &Error{Code: CodeFailed, Message: "the site folder could not be prepared"}
	}
	if err := env.Files.ChownTreeMode(root+"/tmp", uid, ugid, 0o700, 0o600); err != nil {
		return &Error{Code: CodeFailed, Message: "the site's temp folder could not be prepared"}
	}
	if err := lockSiteRoot(env, s.Domain, uid, webGID); err != nil {
		return &Error{Code: CodeFailed, Message: "the site folder could not be locked down"}
	}
	return configurePHP(ctx, env, s, ws)
}

// configurePHP writes the pool or the private service for the site's current
// settings and removes the other form, so changing a setting is one call.
func configurePHP(ctx context.Context, env *Env, s Site, ws webServer) error {
	ver, err := phpVersionFor(env, s)
	if err != nil {
		return err
	}
	dropOtherVersions(ctx, env, s, ver)
	srv := serverFacts(env)
	u := siteUser(s.Domain)
	pool := "/etc/php/" + ver + "/fpm/pool.d/" + u + ".conf"
	// The stock pool would keep idle workers running for nothing.
	if def := "/etc/php/" + ver + "/fpm/pool.d/www.conf"; env.Files.Exists(def) {
		if b, err := env.Files.ReadFile(def); err == nil && env.Files.WriteAtomic(def+".josjis-disabled", b, 0o644) == nil {
			_ = env.Files.Remove(def)
		}
	}
	if s.Isolation == "service" {
		cfgDir := "/etc/php/" + ver + "/fpm/josjis"
		if err := env.Files.MkdirAll(cfgDir, 0o755); err != nil {
			return &Error{Code: CodeFailed, Message: "the PHP service folder could not be created"}
		}
		_, webGID, _ := lookupUser(env, ws.User())
		group := ws.User()
		_ = webGID
		if err := env.Files.WriteAtomic(cfgDir+"/"+u+".conf", []byte(serviceConfig(s, srv)), 0o644); err != nil {
			return &Error{Code: CodeFailed, Message: "the PHP configuration could not be written"}
		}
		if err := env.Files.WriteAtomic(unitsDir+"/"+phpUnit(s.Domain), []byte(serviceUnit(s, ver, group, srv)), 0o644); err != nil {
			return &Error{Code: CodeFailed, Message: "the PHP service could not be written"}
		}
		if env.Files.Exists(pool) { // leaving the shared pool
			_ = env.Files.Remove(pool)
			_ = refreshSharedFPM(ctx, env, ver)
		}
		if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
			return &Error{Code: CodeFailed, Message: "systemd did not accept the PHP service"}
		}
		if _, err := env.Run.Run(ctx, systemctl, "enable", "--", phpUnit(s.Domain)); err != nil {
			return &Error{Code: CodeFailed, Message: "the PHP service could not be enabled"}
		}
		if _, err := env.Run.Run(ctx, systemctl, "restart", "--", phpUnit(s.Domain)); err != nil {
			return &Error{Code: CodeFailed, Message: "the PHP service did not start"}
		}
		return nil
	}
	if env.Files.Exists(unitsDir + "/" + phpUnit(s.Domain)) { // leaving a private service
		_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", phpUnit(s.Domain))
		_ = env.Files.Remove(unitsDir + "/" + phpUnit(s.Domain))
		_ = env.Files.Remove("/etc/php/" + ver + "/fpm/josjis/" + u + ".conf")
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	}
	if err := env.Files.WriteAtomic(pool, []byte(poolConfig(s, srv, ws.User())), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the PHP pool could not be written"}
	}
	if err := refreshSharedFPM(ctx, env, ver); err != nil {
		_ = env.Files.Remove(pool)
		_ = refreshSharedFPM(ctx, env, ver)
		return &Error{Code: CodeFailed, Message: "PHP-FPM did not accept the new pool"}
	}
	return nil
}

// removePHP drops a site's pool or service. Its files and user are kept.
func removePHP(ctx context.Context, env *Env, s Site) {
	removeWPCronUnits(ctx, env, s.Domain)
	removeCronJobs(ctx, env, s.Domain)
	stopProcs(ctx, env, s.Domain) // its long-running processes stop too (site.remove then forgets them)
	if env.Files.Exists(unitsDir + "/" + phpUnit(s.Domain)) {
		_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", phpUnit(s.Domain))
		_ = env.Files.Remove(unitsDir + "/" + phpUnit(s.Domain))
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	}
	dropOtherVersions(ctx, env, s, "")
}

// refreshSharedFPM makes the shared PHP-FPM match the pools on disk. It has to
// have at least one pool to run at all, so when the last one is gone it is
// stopped (which also frees its memory); otherwise it is reloaded, or started
// if it was not running.
func refreshSharedFPM(ctx context.Context, env *Env, ver string) error {
	names, _ := env.Files.ReadDir("/etc/php/" + ver + "/fpm/pool.d")
	pools := 0
	for _, n := range names {
		if strings.HasSuffix(n, ".conf") {
			pools++
		}
	}
	if pools == 0 {
		_, _ = env.Run.Run(ctx, systemctl, "stop", "--", phpService(ver))
		return nil
	}
	_, err := env.Run.Run(ctx, systemctl, "reload-or-restart", "--", phpService(ver))
	return err
}
