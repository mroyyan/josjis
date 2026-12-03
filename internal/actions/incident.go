package actions

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"josjis/internal/backupcrypt"
)

// ------------------------------------------------------------ isolate

// SiteIsolate takes a compromised site offline and cuts its network, without
// deleting anything, so it can be examined and restored.
var SiteIsolate = &Def{
	Name: "site.isolate", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		return setIsolated(ctx, env, raw, true)
	},
}

// SiteUnisolate brings an isolated site back.
var SiteUnisolate = &Def{
	Name: "site.unisolate", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		return setIsolated(ctx, env, raw, false)
	},
}

func setIsolated(ctx context.Context, env *Env, raw json.RawMessage, on bool) (any, error) {
	p, err := decodeWP(raw, false, false)
	if err != nil {
		return nil, err
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return nil, err
	}
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	idx := -1
	for i, s := range list {
		if s.Domain == p.Domain {
			idx = i
		}
	}
	if idx < 0 || (list[idx].Kind != "php" && list[idx].Kind != "app") {
		return nil, invalid("only PHP sites and apps can be isolated")
	}
	if list[idx].Isolated == on {
		return map[string]any{"domain": p.Domain, "isolated": on}, nil
	}
	s := list[idx]
	s.Isolated = on
	list[idx] = s
	// Stop or start what runs the site's code first, then the front door.
	switch {
	case on && s.Kind == "php":
		removePHP(ctx, env, s)
	case on && s.Kind == "app":
		_, _ = env.Run.Run(ctx, systemctl, "stop", "--", appUnit(s.Domain))
		stopProcs(ctx, env, s.Domain)
	case !on && s.Kind == "php":
		if err := configurePHP(ctx, env, s, ws); err != nil {
			return nil, err
		}
	case !on && s.Kind == "app":
		if err := startApp(ctx, env, s.Domain); err != nil {
			return nil, err
		}
	}
	if err := ws.Apply(ctx, env, list); err != nil {
		return nil, err
	}
	if err := saveSites(env, list); err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
	}
	enforced, _ := applyEgress(ctx, env, list)
	res := map[string]any{"domain": p.Domain, "isolated": on, "network_cut": enforced}
	if s.Kind == "php" {
		// Its SFTP accounts lose (or get back) their logins and folder mounts.
		if err := suspendSFTP(ctx, env, s.Domain, on); err != nil {
			res["sftp_problem"] = err.Error()
		}
	}
	return res, nil
}

// ------------------------------------------------------------ rotate

var wpDefineRe = func(key string) *regexp.Regexp {
	return regexp.MustCompile(`(define\(\s*'` + key + `'\s*,\s*')[^']*('\s*\);)`)
}

// WordPressRotate gives the site a new database password and new WordPress
// keys and salts. The new salts sign out everyone, including an attacker who
// stole a login. WordPress user passwords are not touched: change those too.
var WordPressRotate = &Def{
	Name: "wordpress.rotate", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodeWP(raw, false, false)
		if err != nil {
			return nil, err
		}
		s, err := wordPressSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if _, ok := installedPackages(ctx, env)["mariadb-server"]; !ok {
			return nil, invalid("install MariaDB from Components first")
		}
		cfgPath := webRoot + "/" + p.Domain + "/public/wp-config.php"
		old, err := env.Files.ReadFile(cfgPath)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
		}
		db := wpDBName(p.Domain)
		oldPass := ""
		if m := regexp.MustCompile(`define\(\s*'DB_PASSWORD'\s*,\s*'([^']*)'`).FindSubmatch(old); m != nil {
			oldPass = string(m[1])
		}
		newPass, err := newPassword()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create a password"}
		}
		text := string(old)
		for _, k := range []string{"DB_PASSWORD", "AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
			v := newPass
			if k != "DB_PASSWORD" {
				if v, err = randomSecret(64); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "could not create secrets"}
				}
			}
			re := wpDefineRe(k)
			if !re.MatchString(text) {
				return nil, invalid("wp-config.php is not in the form JosJis writes; rotate by hand")
			}
			text = re.ReplaceAllString(text, "${1}"+v+"${2}")
		}
		if err := runSQL(ctx, env, "mariadb", fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED BY '%s'; FLUSH PRIVILEGES;", db, newPass)); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database password could not be changed"}
		}
		if err := env.Files.WriteAtomic(cfgPath, []byte(text), 0o640); err != nil {
			if oldPass != "" {
				_ = runSQL(ctx, env, "mariadb", fmt.Sprintf("ALTER USER '%s'@'localhost' IDENTIFIED BY '%s'; FLUSH PRIVILEGES;", db, oldPass))
			}
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be written; nothing was changed"}
		}
		if err := applyCodeMode(ctx, env, s, s.ReadOnlyCode); err != nil {
			return nil, err
		}
		return map[string]any{"domain": p.Domain, "rotated": []string{"database password", "authentication keys and salts"}, "signed_out": true}, nil
	},
}

// ------------------------------------------------------------ scan

type scanRule struct {
	Name string
	Re   *regexp.Regexp
	High bool
}

// The built-in scanner looks for the patterns webshells and injected code
// share. It is a set of well-known signs, not a guarantee: a clean result does
// not prove a site is clean.
var scanRules = []scanRule{
	{"eval of encoded data", regexp.MustCompile(`(?i)eval\s*\(\s*(base64_decode|gzinflate|gzuncompress|str_rot13|rawurldecode)\s*\(`), true},
	{"shell command from request", regexp.MustCompile(`(?i)\b(system|shell_exec|passthru|exec|popen|proc_open)\s*\(\s*\$_(GET|POST|REQUEST|COOKIE|SERVER)`), true},
	{"code run from request", regexp.MustCompile(`(?i)\b(assert|create_function)\s*\(\s*\$_(GET|POST|REQUEST|COOKIE)`), true},
	{"request value called as a function", regexp.MustCompile(`\$_(GET|POST|REQUEST|COOKIE)\s*\[[^\]]{1,40}\]\s*\(`), true},
	{"preg_replace with the /e modifier", regexp.MustCompile(`(?i)preg_replace\s*\(\s*['"][^'"]*/[a-z]*e[a-z]*['"]`), true},
	{"known webshell", regexp.MustCompile(`(?i)(c99shell|r57shell|b374k|FilesMan|IndoXploit|wso\s*shell|Mini\s*Shell|WebShell by)`), true},
	{"very long encoded string", regexp.MustCompile(`base64_decode\s*\(\s*['"][A-Za-z0-9+/=]{300,}`), false},
	{"hidden include of a data file", regexp.MustCompile(`(?i)include(_once)?\s*\(?\s*['"][^'"]*\.(ico|jpg|jpeg|png|gif|txt)['"]`), false},
}

var phpOpenTag = regexp.MustCompile(`<\?(php|=)`)

var scanExts = []string{".php", ".phtml", ".phar", ".php5", ".php7", ".inc", ".module", ".suspected"}

func scanCandidate(rel string) (scan bool, imageLike bool) {
	l := strings.ToLower(rel)
	for _, e := range scanExts {
		if strings.HasSuffix(l, e) {
			return true, false
		}
	}
	if strings.Contains(l, "uploads/") {
		for _, e := range []string{".ico", ".jpg", ".jpeg", ".png", ".gif", ".svg", ".txt", ".css", ".js"} {
			if strings.HasSuffix(l, e) {
				return true, true
			}
		}
	}
	return false, false
}

type scanFinding struct {
	Path     string `json:"path"`
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
}

// SiteScan looks through a site's files. The built-in scanner needs nothing
// installed. ClamAV is used only if you installed it yourself.
var SiteScan = &Def{
	Name: "site.scan", MinRole: RoleOperator, Timeout: 20 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodeWP(raw, false, true)
		if err != nil {
			return nil, err
		}
		if p.Engine == "" {
			p.Engine = "builtin"
		}
		root := webRoot + "/" + p.Domain
		if !env.Files.Exists(root) {
			return nil, invalid("no such site")
		}
		switch p.Engine {
		case "builtin":
			return builtinScan(env, root)
		case "clamav":
			return clamScan(ctx, env, root)
		}
		return nil, invalid("the engine must be builtin or clamav")
	},
}

func builtinScan(env *Env, root string) (any, error) {
	files, truncated, err := env.Files.ListFiles(root, 100000)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the site's files could not be listed"}
	}
	findings := []scanFinding{}
	scanned := 0
	for _, f := range files {
		if strings.HasPrefix(f, "tmp/") {
			continue
		}
		ok, image := scanCandidate(f)
		if !ok {
			continue
		}
		in, err := env.Files.Open(root + "/" + f)
		if err != nil {
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(in, 512<<10))
		in.Close()
		scanned++
		if image && phpOpenTag.Match(data) {
			findings = append(findings, scanFinding{f, "PHP code inside a file that looks like data", "high"})
			continue
		}
		if image {
			continue
		}
		for _, r := range scanRules {
			if r.Re.Match(data) {
				sev := "medium"
				if r.High {
					sev = "high"
				}
				findings = append(findings, scanFinding{f, r.Name, sev})
			}
		}
		if len(findings) >= maxFindings {
			break
		}
	}
	return map[string]any{"engine": "builtin", "scanned": scanned, "truncated": truncated, "findings": findings, "clean": len(findings) == 0,
		"note": "A clean result is not proof: the scanner knows common signs only."}, nil
}

func clamScan(ctx context.Context, env *Env, root string) (any, error) {
	if _, ok := installedPackages(ctx, env)["clamav"]; !ok {
		return nil, invalid("install ClamAV from Components first")
	}
	// ClamAV loads its whole signature set into memory.
	if b, err := env.Proc.ReadFile("/proc/meminfo"); err == nil {
		if avail := parseMeminfo(b)["MemAvailable"]; avail > 0 && avail < 1200*1024 {
			return nil, invalid("ClamAV needs about 1.2 GB of free memory; this server has less, so use the built-in scanner")
		}
	}
	out, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", "--property=MemoryMax=2G", "--property=TimeoutStartSec=1100",
		"--property=NoNewPrivileges=yes", "--property=PrivateTmp=yes", "--property=PrivateNetwork=yes", "--property=ProtectHome=yes",
		"/usr/bin/clamscan", "--recursive", "--infected", "--no-summary", "--max-filesize=20M", "--max-scansize=40M", root)
	findings := []scanFinding{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if i := strings.LastIndex(line, ": "); i > 0 && strings.HasSuffix(line, " FOUND") {
			findings = append(findings, scanFinding{strings.TrimPrefix(line[:i], root+"/"), strings.TrimSuffix(line[i+2:], " FOUND"), "high"})
		}
	}
	// clamscan exits 1 when it finds something; that is not a failure.
	if err != nil && len(findings) == 0 {
		return nil, &Error{Code: CodeFailed, Message: "ClamAV could not scan; its signatures may not be downloaded yet"}
	}
	return map[string]any{"engine": "clamav", "findings": findings, "clean": len(findings) == 0}, nil
}

// ------------------------------------------------------------ restore

type restoreParams struct {
	File string `json:"file"`
}

func restoreTarget(raw json.RawMessage) string {
	var p restoreParams
	if json.Unmarshal(raw, &p) != nil || !backupNameRe.MatchString(p.File) {
		return "invalid"
	}
	return p.File
}

func openBackup(env *Env, file string) (io.Reader, io.Closer, error) {
	key, err := backupKey(env, false)
	if err != nil {
		return nil, nil, &Error{Code: CodeFailed, Message: "there is no backup key"}
	}
	in, err := env.Files.Open(backupDir + "/" + file)
	if err != nil {
		return nil, nil, invalid("no such backup")
	}
	dec, err := backupcrypt.NewReader(in, key)
	if err != nil {
		in.Close()
		return nil, nil, &Error{Code: CodeFailed, Message: "this is not a readable backup"}
	}
	gz, err := gzip.NewReader(dec)
	if err != nil {
		in.Close()
		return nil, nil, &Error{Code: CodeFailed, Message: "the backup is damaged or the key is wrong"}
	}
	return gz, in, nil
}

// BackupRestore puts a backup back: a website's files (the current ones are
// kept aside, never deleted) or a database. The whole backup is verified
// first, so a damaged one changes nothing.
var BackupRestore = &Def{
	Name: "backup.restore", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Minute, Target: restoreTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p restoreParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		m := backupNameRe.FindStringSubmatch(p.File)
		if m == nil {
			return nil, invalid("that is not a backup file name")
		}
		pr, ok := env.Run.(PipeRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "restoring is not available here"}
		}
		backupMu.Lock()
		defer backupMu.Unlock()
		// Verify the whole file before touching anything.
		r, c, err := openBackup(env, p.File)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(io.Discard, r); err != nil {
			c.Close()
			return nil, &Error{Code: CodeFailed, Message: "the backup is damaged or the key is wrong; nothing was changed"}
		}
		c.Close()
		r, c, err = openBackup(env, p.File)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		scope := m[1]
		switch {
		case strings.HasPrefix(scope, "db-"):
			parts := strings.SplitN(strings.TrimPrefix(scope, "db-"), "-", 2)
			if len(parts) != 2 {
				return nil, invalid("that is not a database backup")
			}
			dbMu.Lock()
			list, _ := loadDBs(env)
			dbMu.Unlock()
			found := false
			for _, d := range list {
				if d.Engine == parts[0] && d.Name == parts[1] {
					found = true
				}
			}
			if !found {
				return nil, invalid("that database was not created by the panel")
			}
			// A MongoDB archive goes to mongorestore only, and SQL never does.
			if (parts[0] == "mongodb") != (m[4] == "archive") {
				return nil, invalid("that backup does not match its database engine")
			}
			if parts[0] == "mongodb" {
				if rerr := mongoRestore(ctx, env, pr, parts[1], r); rerr != nil {
					var ae *Error
					if errors.As(rerr, &ae) {
						return nil, ae
					}
					return nil, &Error{Code: CodeFailed, Message: "the database could not be restored"}
				}
				return map[string]string{"restored": scope}, nil
			}
			// The backup was written from what the database's own account put
			// in it, so it is loaded with that account's rights and no more
			// (dbimport.go), never as the MariaDB root or the postgres superuser.
			if rerr := importDump(ctx, env, pr, parts[0], parts[1], r, ""); rerr != nil {
				return nil, dumpError(rerr, "the database could not be restored")
			}
			return map[string]string{"restored": scope}, nil
		case strings.HasPrefix(scope, "site-"):
			domain := strings.TrimPrefix(scope, "site-")
			s, err := wordPressOrPHP(env, domain)
			if err != nil {
				return nil, err
			}
			quarantine, err := restoreSiteTree(ctx, env, pr, s, r, true)
			if err != nil {
				return nil, err
			}
			return map[string]string{"restored": scope, "previous_files_kept_at": strings.TrimPrefix(quarantine, webRoot+"/")}, nil
		}
		return nil, invalid("only a website's files or a database can be restored")
	},
}

// restoreSiteTree unpacks a site's files from a tar stream into a staging
// folder, checks them, and swaps them in. With keep the current files are set
// aside (never deleted); without it they are removed (a site that was just
// created holds only a placeholder). It returns where the old files went.
func restoreSiteTree(ctx context.Context, env *Env, pr PipeRunner, s Site, r io.Reader, keep bool) (string, error) {
	domain := s.Domain
	ts := stamp(env)
	staging := webRoot + "/.restore-" + domain
	quarantine := webRoot + "/.quarantine-" + domain + "-" + ts
	_ = env.Files.RemoveAll(staging)
	if err := env.Files.MkdirAll(staging, 0o700); err != nil {
		return "", &Error{Code: CodeFailed, Message: "the staging folder could not be created"}
	}
	// The stream is capped by what the disk can take (see tarcap.go).
	in, stop := guardTarStream(r, staging)
	err := pr.RunPipe(ctx, tarBinary, in, "--extract", "--file", "-", "-C", staging, "--no-overwrite-dir", "--no-same-owner", "--no-same-permissions")
	_ = stop()
	if err != nil {
		_ = env.Files.RemoveAll(staging)
		return "", &Error{Code: CodeFailed, Message: "the backup could not be unpacked; nothing was changed"}
	}
	// Links inside a site's code would be followed by the web server.
	if _, err := env.Files.StripSymlinks(staging); err != nil {
		_ = env.Files.RemoveAll(staging)
		return "", &Error{Code: CodeFailed, Message: "the unpacked files could not be checked"}
	}
	// A site in release mode is restored only from a backup that holds a
	// release; one of the old layout would leave it with nothing to serve.
	if s.Kind == "php" && s.Releases && len(releaseIDs(env, staging)) == 0 {
		_ = env.Files.RemoveAll(staging)
		return "", invalid("this backup holds no release of the site (it was made before release mode); nothing was changed")
	}
	live := webRoot + "/" + domain
	if err := env.Files.Rename(live, quarantine); err != nil {
		_ = env.Files.RemoveAll(staging)
		return "", &Error{Code: CodeFailed, Message: "the current files could not be set aside"}
	}
	if err := env.Files.Rename(staging, live); err != nil {
		_ = env.Files.Rename(quarantine, live)
		return "", &Error{Code: CodeFailed, Message: "the backup could not be put in place; the current files were kept"}
	}
	// The folder was swapped: SFTP bind mounts still show the old one.
	restartSFTPMounts(ctx, env, domain)
	if s.Kind == "php" && s.Releases {
		// Releases root's and read-only again, writable folders and data/ the
		// site's, the links made again from each release's record, and the web
		// server and current on the live release.
		if err := restoreReleaseLayout(ctx, env, s); err != nil {
			return "", err
		}
	} else if err := applyCodeMode(ctx, env, s, s.ReadOnlyCode); err != nil {
		return "", err
	}
	ws, _ := activeServer(ctx, env)
	uid, _, _ := lookupUser(env, siteUser(domain))
	_, webGID, _ := lookupUser(env, ws.User())
	_ = lockSiteRoot(env, domain, uid, webGID)
	if !keep {
		_ = env.Files.RemoveAll(quarantine)
		return "", nil
	}
	return quarantine, nil
}

func wordPressOrPHP(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain && s.Kind == "php" {
			return s, nil
		}
	}
	return Site{}, invalid("restoring files is supported for PHP sites")
}
