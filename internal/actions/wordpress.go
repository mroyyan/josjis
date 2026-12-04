package actions

import (
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // WordPress publishes SHA-1 checksums; the download is also fetched over HTTPS from the same origin
	"encoding/json"
	"fmt"
	"josjis/internal/validate"
	"regexp"
	"strings"
	"time"
)

const (
	wpTarball = "https://wordpress.org/latest.tar.gz"
	// wpTarballMax is the most the WordPress download may be.
	wpTarballMax int64 = 100_000_000
	wpChecksum         = "https://wordpress.org/latest.tar.gz.sha1"
	curlBin            = "/usr/bin/curl"
	tarBin             = "/usr/bin/tar"
)

// sandboxArgv builds a systemd-run command line for one short task: as the
// unprivileged user, with no capabilities, a read-only system and a single
// writable folder.
func sandboxArgv(writable string, network bool, cmd ...string) []string {
	fam := "AF_UNIX"
	if network {
		fam = "AF_INET AF_INET6 AF_UNIX"
	}
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=65534", "--property=Group=65534",
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=LockPersonality=yes",
		"--property=RestrictAddressFamilies=" + fam,
		"--property=MemoryMax=256M", "--property=TasksMax=64", "--property=TimeoutStartSec=300",
	}
	if writable != "" {
		a = append(a, "--property=ReadWritePaths="+writable)
	}
	if !network {
		a = append(a, "--property=PrivateNetwork=yes")
	} else {
		a = append(a, linkLocalDeny)
	}
	return append(a, cmd...)
}

func randomSecret(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	for i := range b {
		b[i] = alpha[int(b[i])%len(alpha)]
	}
	return string(b), nil
}

// wpConfig is a minimal wp-config.php: database settings, fresh salts, and
// the hardening WordPress recommends.
func wpConfig(db, user, pass string, salts map[string]string) string {
	var b strings.Builder
	b.WriteString("<?php\n")
	fmt.Fprintf(&b, "define('DB_NAME', '%s');\ndefine('DB_USER', '%s');\ndefine('DB_PASSWORD', '%s');\n", db, user, pass)
	b.WriteString("define('DB_HOST', 'localhost');\ndefine('DB_CHARSET', 'utf8mb4');\ndefine('DB_COLLATE', '');\n")
	for _, k := range []string{"AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
		fmt.Fprintf(&b, "define('%s', '%s');\n", k, salts[k])
	}
	b.WriteString("$table_prefix = 'wp_';\ndefine('WP_DEBUG', false);\ndefine('DISALLOW_FILE_EDIT', true);\ndefine('FORCE_SSL_ADMIN', true);\ndefine('DISALLOW_FILE_MODS', is_file(__DIR__ . '/.josjis-readonly'));\ndefine('FS_CHMOD_DIR', 0750);\ndefine('FS_CHMOD_FILE', 0640);\n")
	b.WriteString("if (!defined('ABSPATH')) {\n\tdefine('ABSPATH', __DIR__ . '/');\n}\nrequire_once ABSPATH . 'wp-settings.php';\n")
	return b.String()
}

func wpDBName(domain string) string { return "wp" + strings.TrimPrefix(siteUser(domain), "p")[:8] }

type wpInstallParams struct {
	Domain        string `json:"domain"`
	Title         string `json:"title"`
	AdminUser     string `json:"admin_user"`
	AdminPassword string `json:"admin_password"`
	AdminEmail    string `json:"admin_email"`
}

var (
	wpUserRe  = regexp.MustCompile(`^[a-z][a-z0-9_]{2,31}$`)
	wpEmailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}\.[A-Za-z]{2,24}$`)
)

func (p wpInstallParams) validate() error {
	t := strings.TrimSpace(p.Title)
	if t == "" || len(t) > 100 || strings.ContainsAny(t, "\x00\r\n") {
		return invalid("the site title must be 1 to 100 characters on one line")
	}
	if !wpUserRe.MatchString(p.AdminUser) {
		return invalid("the admin user name must be 3 to 32 lower case letters, digits or underscores, starting with a letter")
	}
	if len(p.AdminPassword) < 12 || len(p.AdminPassword) > 128 || strings.ContainsAny(p.AdminPassword, "\x00\r\n") {
		return invalid("the admin password must be 12 to 128 characters")
	}
	if !wpEmailRe.MatchString(p.AdminEmail) {
		return invalid("the admin email address is not valid")
	}
	return nil
}

// removeDatabase drops a database the panel made and forgets it, so a failed
// install leaves nothing behind.
func removeDatabase(ctx context.Context, env *Env, engine, name string) {
	dbMu.Lock()
	defer dbMu.Unlock()
	for _, d := range dropSQL(engine, name) {
		_ = runSQL(ctx, env, engine, d)
	}
	if cur, err := loadDBs(env); err == nil {
		next := cur[:0]
		for _, d := range cur {
			if !(d.Engine == engine && d.Name == name) {
				next = append(next, d)
			}
		}
		_ = saveDBs(env, next)
	}
}

// WordPressInstall puts WordPress into an empty PHP site and finishes its
// setup in the same step, with the admin account the caller chose, so there
// is never a moment when the site can be claimed by whoever opens it first.
var WordPressInstall = &Def{
	Name: "wordpress.install", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p wpInstallParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := validate.Domain(p.Domain); err != nil {
			return nil, invalid("the domain is not valid")
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		base := webRoot + "/" + p.Domain
		// It must be a PHP site the panel manages, with nothing of the user's in it.
		sitesMu.Lock()
		list, lerr := loadSites(env)
		sitesMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		isPHP := false
		for _, s := range list {
			if s.Domain == p.Domain && s.Kind == "php" {
				isPHP = true
				if err := releaseModeRefusal(s, "Installing WordPress"); err != nil {
					return nil, err
				}
			}
		}
		if !isPHP {
			return nil, invalid("WordPress is installed into a PHP site the panel manages")
		}
		pub := base + "/public"
		if env.Files.Exists(pub+"/wp-config.php") || env.Files.Exists(pub+"/wp-includes") {
			return nil, invalid("WordPress is already installed here")
		}
		if names, _ := env.Files.ReadDir(pub); len(names) > 1 {
			return nil, invalid("the site folder is not empty")
		}
		have := installedPackages(ctx, env)
		if _, ok := have["curl"]; !ok {
			return nil, invalid("install PHP-FPM from Components first (it brings curl)")
		}
		if _, ok := have["php-cli"]; !ok {
			return nil, invalid("install PHP-FPM from Components first (it brings the command line PHP)")
		}
		if _, ok := have["mariadb-server"]; !ok {
			return nil, invalid("install MariaDB from Components first")
		}
		uid, _, err := lookupUser(env, siteUser(p.Domain))
		if err != nil {
			return nil, invalid("the site has no user yet")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		_, webGID, err := lookupUser(env, ws.User())
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
		}
		// Fail early, before anything is created.
		if err := ensureWPCLI(ctx, env); err != nil {
			return nil, err
		}
		if err := wpFetchAndUnpack(ctx, env, base, false); err != nil {
			return nil, err
		}

		db := wpDBName(p.Domain)
		undo := func() {
			_ = env.Files.RemoveAll(pub)
			if env.Files.MkdirAll(pub, 0o750) == nil {
				_ = env.Files.WriteAtomic(pub+"/index.php", []byte("<?php echo 'This site is ready.';\n"), 0o640)
				_ = env.Files.ChownTreeMode(pub, uid, webGID, 0o750, 0o640)
			}
			removeDatabase(ctx, env, "mariadb", db)
		}
		pass, err := createDatabase(ctx, env, "mariadb", db)
		if err != nil {
			undo()
			return nil, err
		}
		salts := map[string]string{}
		for _, k := range []string{"AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
			v, err := randomSecret(64)
			if err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "could not create secrets"}
			}
			salts[k] = v
		}
		if err := env.Files.WriteAtomic(pub+"/wp-config.php", []byte(wpConfig(db, db, pass, salts)), 0o640); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be written"}
		}
		// The site user owns its files; the web server's group may read them;
		// nobody else may even look.
		if err := env.Files.ChownTreeMode(pub, uid, webGID, 0o750, 0o640); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site files could not be handed to the site user"}
		}
		// Finish the setup now, as the site user, with the password on stdin.
		if out, err := runWPCLI(ctx, env, p.Domain, p.AdminPassword+"\n", false, "core", "install",
			"--url=https://"+p.Domain, "--title="+strings.TrimSpace(p.Title), "--admin_user="+p.AdminUser, "--admin_email="+p.AdminEmail,
			"--skip-email", "--prompt=admin_password"); err != nil {
			undo()
			msg := "WordPress was unpacked but its setup failed, so everything was undone"
			if l := oneLine(redact(out, p.AdminPassword)); l != "" {
				msg += ": " + l
			}
			return nil, &Error{Code: CodeFailed, Message: msg}
		}
		if err := setSiteProduct(env, p.Domain, productWordPress); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site record could not be saved, so everything was undone"}
		}
		return map[string]string{"domain": p.Domain, "url": "https://" + p.Domain + "/", "login": "https://" + p.Domain + "/wp-admin/", "database": db, "admin_user": p.AdminUser}, nil
	},
}

// wpFetchAndUnpack downloads the current WordPress release from wordpress.org,
// checks it against the published checksum, and unpacks it into the site's
// public folder as the unprivileged user, with no network. keepContent leaves
// an existing wp-content alone (for an update). Links in the result are
// removed, except under wp-content, which belongs to the site.
func wpFetchAndUnpack(ctx context.Context, env *Env, base string, keepContent bool) error {
	pub := base + "/public"
	// The work happens beside the site, not in it: the site's folder is closed
	// to everyone but its owner, and the downloader runs as an unprivileged user.
	work := webRoot + "/.josjis-work-" + strings.TrimPrefix(base, webRoot+"/")
	extract := work + "/x"
	_ = env.Files.RemoveAll(work)
	if err := env.Files.MkdirAll(extract, 0o755); err != nil {
		return &Error{Code: CodeFailed, Message: "the work folder could not be created"}
	}
	defer env.Files.RemoveAll(work)
	if err := env.Files.Chown(work, unprivileged, unprivileged); err != nil {
		return &Error{Code: CodeFailed, Message: "the work folder could not be prepared"}
	}
	if err := env.Files.Chown(extract, unprivileged, unprivileged); err != nil {
		return &Error{Code: CodeFailed, Message: "the work folder could not be prepared"}
	}
	curl := func(url, out string) ([]byte, error) {
		args := []string{curlBin, "--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--tlsv1.2", "--max-filesize", itoa64(wpTarballMax)}
		if out != "" {
			args = append(args, "-o", out)
		}
		return env.Run.Run(ctx, systemdRun, sandboxArgv(work, true, append(args, url)...)...)
	}
	tarball := work + "/wp.tar.gz"
	if _, err := curl(wpTarball, tarball); err != nil {
		return &Error{Code: CodeFailed, Message: "WordPress could not be downloaded"}
	}
	sum, err := curl(wpChecksum, "")
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the WordPress checksum could not be downloaded"}
	}
	// WordPress publishes only a SHA-1 for its download, so that is what is
	// checked. The file is streamed (up to 100 MB; the agent has 64 MB).
	got, err := hashFileStream(env, tarball, sha1.New(), wpTarballMax) //nolint:gosec
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the downloaded file could not be read"}
	}
	want := strings.ToLower(strings.TrimSpace(string(sum)))
	if f := strings.Fields(want); len(f) > 0 {
		want = f[0]
	}
	if want != got {
		return &Error{Code: CodeFailed, Message: "the WordPress download did not match its published checksum, so it was discarded"}
	}
	args := []string{tarBin, "-xzf", tarball, "--strip-components=1", "--no-same-owner", "--no-same-permissions", "-C", extract}
	if keepContent {
		args = append(args, "--exclude=wordpress/wp-content")
	}
	if _, err := env.Run.Run(ctx, systemdRun, sandboxArgv(work, false, args...)...); err != nil {
		return &Error{Code: CodeFailed, Message: "WordPress could not be unpacked"}
	}
	// Links in the unpacked tree would be followed by the web server.
	if _, err := env.Files.StripSymlinks(extract); err != nil {
		return &Error{Code: CodeFailed, Message: "the unpacked files could not be checked"}
	}
	if !keepContent {
		// A fresh install replaces the placeholder page.
		if err := env.Files.RemoveAll(pub); err != nil {
			return &Error{Code: CodeFailed, Message: "the site folder could not be prepared"}
		}
		if err := env.Files.Rename(extract, pub); err != nil {
			return &Error{Code: CodeFailed, Message: "WordPress could not be put in place"}
		}
		return nil
	}
	// An update replaces WordPress's own files and leaves wp-content and wp-config alone.
	names, err := env.Files.ReadDir(extract)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the unpacked files could not be read"}
	}
	for _, n := range names {
		if n == "wp-content" || n == "wp-config.php" {
			continue
		}
		if err := env.Files.RemoveAll(pub + "/" + n); err != nil {
			return &Error{Code: CodeFailed, Message: "the old WordPress files could not be removed"}
		}
		if err := env.Files.Rename(extract+"/"+n, pub+"/"+n); err != nil {
			return &Error{Code: CodeFailed, Message: "the new WordPress files could not be put in place"}
		}
	}
	return nil
}
