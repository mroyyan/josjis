package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"josjis/internal/validate"
)

// Phase 2 of docs/php-deploy-design.md: prepared releases, release commands
// and the switch.
//
// The project's rule is "nothing from a build or a repository runs as part of
// a deploy". A deploy (Git or a build from CI) can stop before the switch and
// leave a PREPARED release: checked, root's, linked, recorded, not live. Then,
// as separate actions, an administrator with a fresh second factor may run one
// command from a closed list on it as the site's user (release.run: framework
// migrations and caches; a migration only after a backup of a database the
// site uses) and put it live (release.switch: the FastCGI check, the switch,
// the HTTP check and the put-back). A webhook deploy never prepares and never
// runs a command; nothing stores "run this on every deploy".

const (
	// maxPrepared is how many prepared releases a site may have at once.
	maxPrepared = 3
	// preparedTTL is how long a prepared release may wait for its switch.
	preparedTTL = 24 * time.Hour
	// releaseRunLimit is how long one release command may run (RuntimeMaxSec).
	releaseRunLimit = 600 * time.Second
	// releaseRunShow is how much of a command's output the result keeps: the
	// first releaseRunHead bytes and the last releaseRunShow-releaseRunHead.
	releaseRunShow = 8 << 10
	releaseRunHead = 2 << 10
	// maxCommandLog is how many commands a release's record remembers.
	maxCommandLog = 20
)

// ReleaseCommand is one command run on a release, as its record keeps it.
type ReleaseCommand struct {
	ID       string `json:"id"`
	At       int64  `json:"at"`
	Exit     int    `json:"exit"`
	Database string `json:"database,omitempty"`
	Backup   string `json:"backup,omitempty"`
}

// releaseCmd is one entry of the closed list. Argv follows the PHP binary;
// its first word is the framework's entry point, relative to the release.
type releaseCmd struct {
	ID      string
	Argv    []string
	Migrate bool
}

// releaseCmds is the closed list, per preset. Nothing a caller sends is ever
// added to an argument vector: the caller names an id, and the vector is
// this constant. A plain PHP site has none. storage:link is left out on
// purpose: the agent makes public/storage itself, and a release is read-only.
var releaseCmds = map[string][]releaseCmd{
	"laravel": {
		{ID: "migrate", Argv: []string{"artisan", "migrate", "--force"}, Migrate: true},
		{ID: "config-cache", Argv: []string{"artisan", "config:cache"}},
		{ID: "route-cache", Argv: []string{"artisan", "route:cache"}},
		{ID: "view-cache", Argv: []string{"artisan", "view:cache"}},
		{ID: "event-cache", Argv: []string{"artisan", "event:cache"}},
		{ID: "optimize", Argv: []string{"artisan", "optimize"}},
		{ID: "optimize-clear", Argv: []string{"artisan", "optimize:clear"}},
	},
	"front-controller": {
		{ID: "doctrine-migrate", Argv: []string{"bin/console", "doctrine:migrations:migrate", "--no-interaction", "--allow-no-migration", "--env=prod"}, Migrate: true},
		{ID: "cache-clear", Argv: []string{"bin/console", "cache:clear", "--no-interaction", "--env=prod"}},
		{ID: "cache-warmup", Argv: []string{"bin/console", "cache:warmup", "--no-interaction", "--env=prod"}},
	},
}

// findReleaseCmd looks an id up in the closed list of a preset.
func findReleaseCmd(preset, id string) (releaseCmd, bool) {
	for _, c := range releaseCmds[preset] {
		if c.ID == id {
			return c, true
		}
	}
	return releaseCmd{}, false
}

// releaseCmdList describes a preset's commands for the panel.
func releaseCmdList(preset string) []map[string]any {
	out := []map[string]any{}
	for _, c := range releaseCmds[preset] {
		out = append(out, map[string]any{"id": c.ID, "runs": "php " + strings.Join(c.Argv, " "), "migration": c.Migrate})
	}
	return out
}

// ---------------------------------------------------------------- busy sites

// releaseBusy names the sites a release command is running for. It is read
// and changed under phpReleaseMu; a command itself runs without holding that
// lock (it may take ten minutes), and every other release action on the same
// site refuses while the name is here, so two never overlap on one site.
var releaseBusy = map[string]bool{}

// releaseNotBusy refuses while a release command runs for the site. The caller
// holds phpReleaseMu.
func releaseNotBusy(domain string) error {
	if releaseBusy[domain] {
		return invalid("a release command is running for this site; try again when it has finished")
	}
	return nil
}

// ---------------------------------------------------------------- prepared releases

// preparedRoom refuses a prepare for a site that cannot take one: only a PHP
// site in release mode prepares, and at most maxPrepared at once.
func preparedRoom(env *Env, s Site) error {
	if s.Kind != "php" || !s.Releases {
		return invalid("only a PHP site in release mode can prepare a release")
	}
	phpReleaseMu.Lock()
	defer phpReleaseMu.Unlock()
	base := webRoot + "/" + s.Domain
	dropExpiredPrepared(env, base, s.Release)
	if n := len(preparedIDs(env, base)); n >= maxPrepared {
		return invalid("there are already %d prepared releases for this site: switch to one or discard one first", n)
	}
	return nil
}

// readReleaseMeta reads a release's record.
func readReleaseMeta(env *Env, base, id string) (ReleaseMeta, error) {
	var m ReleaseMeta
	b, err := env.Files.ReadFile(base + "/releases/" + id + ".json")
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, err
	}
	m.ID = id
	return m, nil
}

// writeReleaseMeta writes a release's record, readable by the site's backup.
func writeReleaseMeta(env *Env, base string, m ReleaseMeta) error {
	b, _ := json.Marshal(m)
	return env.Files.WriteAtomic(base+"/releases/"+m.ID+".json", b, 0o644)
}

// preparedIDs lists the prepared releases of a site that may still be
// switched to, newest first.
func preparedIDs(env *Env, base string) []string {
	now := nowOf(env).Unix()
	var out []string
	for _, id := range releaseIDs(env, base) {
		if m, err := readReleaseMeta(env, base, id); err == nil && m.PHP && m.Prepared && m.PreparedUntil > now {
			out = append(out, id)
		}
	}
	return out
}

// dropExpiredPrepared removes the prepared releases whose time is over.
func dropExpiredPrepared(env *Env, base, live string) {
	now := nowOf(env).Unix()
	for _, id := range releaseIDs(env, base) {
		if id == live {
			continue
		}
		if m, err := readReleaseMeta(env, base, id); err == nil && m.Prepared && m.PreparedUntil <= now {
			_ = env.Files.RemoveAll(base + "/releases/" + id)
			_ = env.Files.Remove(base + "/releases/" + id + ".json")
		}
	}
}

// releaseFolderOK checks that a release is a real folder of this site, not a
// link the site put there (releases/ is root's, but the site owns the folder
// above it and could rename releases/ aside and make its own). Every later
// step works by descriptor and refuses a link on the way as well.
func releaseFolderOK(env *Env, dir string) error {
	if _, err := env.Files.Readlink(dir); err == nil {
		return invalid("that release is a link, not a folder; it is never used")
	}
	if !env.Files.Exists(dir) {
		return invalid("no such release")
	}
	if _, _, err := env.Files.ListTree(dir, 1); err != nil {
		return invalid("that release could not be opened as a folder of this site")
	}
	return nil
}

// releaseFor reads the site and one of its releases for a phase 2 action:
// the site in release mode, releases/ root's again, the release a real folder
// with a PHP record made for the site's current web folder. The caller holds
// phpReleaseMu.
func releaseFor(env *Env, domain, id string) (Site, ReleaseMeta, error) {
	s, err := phpReleaseSite(env, domain)
	if err != nil {
		return Site{}, ReleaseMeta{}, err
	}
	if !releaseIDRe.MatchString(id) || id == "initial" {
		return Site{}, ReleaseMeta{}, invalid("the release is not valid")
	}
	base := webRoot + "/" + domain
	if err := lockReleasesDir(env, base); err != nil {
		return Site{}, ReleaseMeta{}, err
	}
	if err := releaseFolderOK(env, base+"/releases/"+id); err != nil {
		return Site{}, ReleaseMeta{}, err
	}
	m, err := readReleaseMeta(env, base, id)
	if err != nil || !m.PHP || m.WebDir != s.WebDir || !metaLinksOK(m.Links, m.Writable) {
		return Site{}, ReleaseMeta{}, invalid("that release was not made for this site's current settings")
	}
	return s, m, nil
}

// tidyWritable makes the writable folders of a release plain again after
// something ran as the site: no link left in them (PHP's command line can
// make links), everything the site's user's, no execute bit.
func tidyWritable(env *Env, dest string, writable []string, uid, webGID int) error {
	for _, w := range writable {
		dir := dest + "/" + w
		if _, err := env.Files.StripSymlinks(dir); err != nil {
			return &Error{Code: CodeFailed, Message: "the writable folder " + w + " of the release could not be checked (it may have been replaced by a link, which is never followed)"}
		}
		if err := env.Files.SetTree(dir, TreeSpec{UID: uid, GID: webGID, DirMode: 0o750, FileMode: 0o640}); err != nil {
			return &Error{Code: CodeFailed, Message: "the writable folder " + w + " of the release could not be checked (it may have been replaced by a link, which is never followed)"}
		}
	}
	return nil
}

type releaseIDParams struct {
	Domain  string `json:"domain"`
	Release string `json:"release"`
}

func (p releaseIDParams) check() error {
	if validate.Domain(p.Domain) != nil {
		return invalid("the domain is not valid")
	}
	if !releaseIDRe.MatchString(p.Release) || p.Release == "initial" {
		return invalid("the release is not valid")
	}
	return nil
}

func releaseTarget(raw json.RawMessage) string {
	var p struct {
		Domain   string `json:"domain"`
		Release  string `json:"release"`
		Command  string `json:"command"`
		Database *struct {
			Engine string `json:"engine"`
			Name   string `json:"name"`
		} `json:"backup_database"`
	}
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	t := p.Domain
	if releaseIDRe.MatchString(p.Release) {
		t += " release " + p.Release
	}
	if p.Command != "" {
		known := false
		for _, l := range releaseCmds {
			for _, c := range l {
				known = known || c.ID == p.Command
			}
		}
		if known {
			t += " command " + p.Command
		} else {
			t += " command (not in the list)"
		}
	}
	if p.Database != nil {
		dp := dbParams{Engine: p.Database.Engine, Name: p.Database.Name}
		if dp.validateAny() == nil {
			t += " database " + dp.Engine + ":" + dp.Name
		}
	}
	return t
}

// ReleaseSwitch puts a prepared release live: its writable folders tidied,
// the check straight to PHP-FPM, the switch, the HTTP check, and the previous
// release put back when that fails.
var ReleaseSwitch = &Def{
	Name: "release.switch", MinRole: RoleAdmin, Sensitive: true, Timeout: 3 * time.Minute, Target: releaseTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p releaseIDParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.check(); err != nil {
			return nil, err
		}
		phpReleaseMu.Lock()
		defer phpReleaseMu.Unlock()
		if err := releaseNotBusy(p.Domain); err != nil {
			return nil, err
		}
		s, m, err := releaseFor(env, p.Domain, p.Release)
		if err != nil {
			return nil, err
		}
		if !m.Prepared {
			return nil, invalid("that release was not prepared; to go back to it, roll back")
		}
		if m.PreparedUntil <= nowOf(env).Unix() {
			return nil, invalid("that prepared release has expired; prepare the build again")
		}
		uid, webGID, err := phpSiteOwners(ctx, env, s)
		if err != nil {
			return nil, err
		}
		base := webRoot + "/" + s.Domain
		if err := ensureReleaseData(env, s, uid, webGID); err != nil {
			return nil, err
		}
		if err := tidyWritable(env, base+"/releases/"+p.Release, m.Writable, uid, webGID); err != nil {
			return nil, err
		}
		res, err := goLive(ctx, env, s, p.Release, true)
		if err != nil {
			return nil, err
		}
		if len(m.Commands) > 0 {
			res["commands"] = m.Commands
		}
		return res, nil
	},
}

// ReleaseDiscard removes a prepared release that never went live.
var ReleaseDiscard = &Def{
	Name: "release.discard", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: releaseTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p releaseIDParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.check(); err != nil {
			return nil, err
		}
		phpReleaseMu.Lock()
		defer phpReleaseMu.Unlock()
		if err := releaseNotBusy(p.Domain); err != nil {
			return nil, err
		}
		s, m, err := releaseFor(env, p.Domain, p.Release)
		if err != nil {
			return nil, err
		}
		if !m.Prepared || p.Release == s.Release {
			return nil, invalid("only a prepared release that is not live can be discarded")
		}
		base := webRoot + "/" + s.Domain
		if err := env.Files.RemoveAll(base + "/releases/" + p.Release); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the release could not be removed"}
		}
		_ = env.Files.Remove(base + "/releases/" + p.Release + ".json")
		res := map[string]any{"release": p.Release, "result": "discarded"}
		for _, c := range m.Commands {
			if c.Database != "" {
				res["warning"] = "a migration ran on this release: the database keeps what it did (the backup taken before it is the way back)"
			}
		}
		return res, nil
	},
}

// ---------------------------------------------------------------- release commands

type releaseRunParams struct {
	Domain  string `json:"domain"`
	Release string `json:"release"`
	// Command is an id of the closed list (releaseCmds), never a command line.
	Command string `json:"command"`
	// Live must be set to run on the live release (the default is a prepared one).
	Live bool `json:"live"`
	// BackupDatabase is the database a migration is backed up from first.
	BackupDatabase *struct {
		Engine string `json:"engine"`
		Name   string `json:"name"`
	} `json:"backup_database"`
}

// releaseRunResult is what a release command did. It is the job's result in
// the panel; the audit logs get only AuditDetail, never the output.
type releaseRunResult struct {
	Domain    string `json:"domain"`
	Release   string `json:"release"`
	Live      bool   `json:"live"`
	Command   string `json:"command"`
	Runs      string `json:"runs"`
	ExitCode  int    `json:"exit_code"`
	OK        bool   `json:"ok"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Output    string `json:"output"`
	OutputCut bool   `json:"output_cut,omitempty"`
	Database  string `json:"database,omitempty"`
	Backup    string `json:"backup,omitempty"`
	Note      string `json:"note,omitempty"`
}

// AuditDetail is what the agent's audit log keeps of a command: its exit code
// and the database backed up first. Never its output (it can carry SQL,
// paths and values).
func (r releaseRunResult) AuditDetail() string {
	d := "exit=" + strconv.Itoa(r.ExitCode)
	if r.TimedOut {
		d += " timed-out"
	}
	if r.Database != "" {
		d += " database=" + r.Database + " backup=" + r.Backup
	}
	return d
}

// releaseRunArgv is the whole command line of a release command: a throwaway
// unit as the site's user, with the sandbox of the site's processes (no
// privileges, read-only system, only the site's own folder under /var/www,
// the panel's and agent's data hidden, no listening socket, the site's
// outgoing-network rules, which follow its user), the release read-only but
// for its writable folders, data/ and tmp/ writable, the release itself as
// the working folder (so the framework's base path is the path the web
// server will use), a memory and a time limit, and the whole control group
// killed at the limit.
func releaseRunArgv(s Site, php, dest string, writable []string, argv []string) []string {
	root := webRoot + "/" + s.Domain
	u := siteUser(s.Domain)
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=" + u, "--property=Group=" + u, "--property=UMask=0027",
		"--property=WorkingDirectory=" + dest,
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=PrivateDevices=yes",
		"--property=ProtectKernelTunables=yes", "--property=ProtectKernelModules=yes", "--property=ProtectKernelLogs=yes",
		"--property=ProtectControlGroups=yes", "--property=ProtectClock=yes", "--property=ProtectHostname=yes",
		"--property=ProtectProc=invisible", "--property=ProcSubset=pid",
		"--property=RestrictNamespaces=yes", "--property=RestrictRealtime=yes", "--property=RestrictSUIDSGID=yes", "--property=LockPersonality=yes",
		"--property=SystemCallArchitectures=native", "--property=SystemCallFilter=@system-service", "--property=SystemCallFilter=~@privileged @resources",
		"--property=RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6", "--property=SocketBindDeny=any", linkLocalDeny,
		"--property=TemporaryFileSystem=/var/www:ro", "--property=BindReadOnlyPaths=" + root,
		"--property=ReadWritePaths=" + root + "/data", "--property=ReadWritePaths=-" + root + "/tmp",
	}
	for _, w := range writable {
		a = append(a, "--property=ReadWritePaths="+dest+"/"+w)
	}
	a = append(a,
		"--property=InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh",
		"--property=MemoryMax=512M", "--property=TasksMax=64",
		"--property=RuntimeMaxSec="+strconv.Itoa(int(releaseRunLimit.Seconds())), "--property=KillMode=control-group", "--property=TimeoutStopSec=10s",
		"--setenv=HOME=/tmp", "--setenv=HTTP_HOST="+s.Domain, "--setenv=SERVER_NAME="+s.Domain,
		php, dest+"/"+argv[0])
	return append(a, argv[1:]...)
}

// releaseRunNow is the clock that measures a command; a variable for tests.
var releaseRunNow = time.Now

// secretKeyRe names the keys of an env file whose values are secret by name.
var secretKeyRe = regexp.MustCompile(`(?i)(PASS|SECRET|KEY|TOKEN|PRIVATE|SALT|CREDENTIAL|AUTH|DSN)`)

// envLines reads KEY=VALUE pairs of a dotenv file: no expansion, quotes taken
// off, comments and anything else skipped. At most 64 KiB is read, never
// through a link (the site's folder is opened by descriptor).
func envLines(env *Env, p string) map[string]string {
	out := map[string]string{}
	b, err := env.Files.ReadChunk(p, 0, 64<<10)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(k, "#") {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if k != "" && len(v) <= 4096 {
			out[k] = v
		}
	}
	return out
}

// runEnvFiles are the files a release command's secrets are known from: the
// site's own env files in data/, the release's own .env (Symfony keeps
// defaults there) and the panel's environment file of the site.
func runEnvFiles(s Site, dest string) []string {
	root := webRoot + "/" + s.Domain
	return []string{root + "/data/.env", root + "/data/.env.local", dest + "/.env", root + "/shared/.env"}
}

// knownSecrets are the values to filter out of a command's output: every
// value of a key named like a secret, every long value, and the password of
// any URL among them.
func knownSecrets(env *Env, files []string) []string {
	seen := map[string]bool{}
	for _, f := range files {
		for k, v := range envLines(env, f) {
			if (secretKeyRe.MatchString(k) && len(v) >= 4) || len(v) >= 12 {
				seen[v] = true
			}
			if u, err := url.Parse(v); err == nil && u.User != nil {
				if pw, ok := u.User.Password(); ok && len(pw) >= 4 {
					seen[pw] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	// Longest first, so a value that holds another is removed whole.
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// runOutput is the part of a command's output the result shows: known
// secrets replaced first (before anything is cut, so no part of one can show),
// printable text only (terminal escapes dropped), the first 2 KiB and the
// last 6 KiB of what was kept.
func runOutput(out []byte, secrets []string) (string, bool) {
	s := string(out)
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "[filtered]")
		}
	}
	s = ansiRe.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return -1
		}
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) <= releaseRunShow {
		return s, false
	}
	head, tail := s[:releaseRunHead], s[len(s)-(releaseRunShow-releaseRunHead):]
	cut := len(s) - len(head) - len(tail)
	return strings.ToValidUTF8(head, "") + "\n[... " + strconv.Itoa(cut) + " bytes left out ...]\n" + strings.ToValidUTF8(tail, ""), true
}

var ansiRe = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// dbEngineOf maps a framework's name of a database driver to the panel's.
func dbEngineOf(driver string) string {
	switch strings.ToLower(driver) {
	case "mysql", "mariadb", "mysqli", "pdo-mysql", "pdo_mysql":
		return "mariadb"
	case "pgsql", "postgres", "postgresql", "pdo-pgsql", "pdo_pgsql":
		return "postgresql"
	}
	return ""
}

// dbFromURL reads the engine and the database name of a database URL
// ("mysql://user:pass@127.0.0.1:3306/shop?serverVersion=...").
func dbFromURL(v string) (engine, name string) {
	u, err := url.Parse(v)
	if err != nil || u.Scheme == "" {
		return "", ""
	}
	return dbEngineOf(strings.Split(u.Scheme, "+")[0]), strings.TrimPrefix(u.Path, "/")
}

// siteUsesDatabase checks that the site's own settings name the database a
// migration is backed up from: Laravel's DB_DATABASE (or DB_URL /
// DATABASE_URL) in data/.env, Symfony's DATABASE_URL in data/.env.local or
// else in the release's own .env. The engine must agree when they name one.
func siteUsesDatabase(env *Env, s Site, dest, engine, name string) error {
	root := webRoot + "/" + s.Domain
	var vars []map[string]string
	if s.Preset == "laravel" {
		vars = append(vars, envLines(env, root+"/data/.env"))
	} else {
		vars = append(vars, envLines(env, root+"/data/.env.local"), envLines(env, dest+"/.env"))
	}
	for _, v := range vars {
		if s.Preset == "laravel" && v["DB_DATABASE"] != "" {
			if v["DB_DATABASE"] != name {
				break
			}
			if e := dbEngineOf(v["DB_CONNECTION"]); v["DB_CONNECTION"] != "" && e != engine {
				return invalid("the site's .env uses another database engine (DB_CONNECTION=%s), not %s", safeShow(v["DB_CONNECTION"]), engine)
			}
			return nil
		}
		for _, k := range []string{"DB_URL", "DATABASE_URL"} {
			if v[k] == "" {
				continue
			}
			e, n := dbFromURL(v[k])
			if n != name {
				continue
			}
			if e != "" && e != engine {
				return invalid("the site's %s names %s on another database engine, not %s", k, name, engine)
			}
			return nil
		}
		if v["DATABASE_URL"] != "" || v["DB_URL"] != "" {
			break // the first file that names a database decides
		}
	}
	where := "DB_DATABASE in data/.env"
	if s.Preset != "laravel" {
		where = "DATABASE_URL in data/.env.local or the release's .env"
	}
	return invalid("the site's settings do not name the database %s (%s); a migration is backed up from the database the site uses", name, where)
}

// ReleaseRun runs one command of the closed list on a prepared release, or on
// the live one when the caller says so, as the site's user in the sandbox of
// its processes. A migration is refused unless a backup of a database the
// site uses was taken first.
var ReleaseRun = &Def{
	Name: "release.run", MinRole: RoleAdmin, Sensitive: true, Timeout: 45 * time.Minute, Target: releaseTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p releaseRunParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := (releaseIDParams{Domain: p.Domain, Release: p.Release}).check(); err != nil {
			return nil, err
		}
		known := false
		for _, l := range releaseCmds {
			for _, c := range l {
				known = known || c.ID == p.Command
			}
		}
		if !known {
			return nil, invalid("the command must be one of the list (for example migrate or config-cache)")
		}
		var db dbParams
		if p.BackupDatabase != nil {
			db = dbParams{Engine: p.BackupDatabase.Engine, Name: p.BackupDatabase.Name}
			if err := db.validateAny(); err != nil {
				return nil, err
			}
		}

		// The checks, under the lock; the site is marked busy for the command.
		phpReleaseMu.Lock()
		if err := releaseNotBusy(p.Domain); err != nil {
			phpReleaseMu.Unlock()
			return nil, err
		}
		s, m, err := releaseFor(env, p.Domain, p.Release)
		if err == nil {
			err = runAllowed(env, s, m, p)
		}
		var cmd releaseCmd
		if err == nil {
			var ok bool
			if cmd, ok = findReleaseCmd(s.Preset, p.Command); !ok {
				err = invalid("%s is not a command of the %s preset", p.Command, presetName(s.Preset))
			}
		}
		if err == nil {
			switch {
			case cmd.Migrate && p.BackupDatabase == nil:
				err = invalid("a migration needs a backup first: name the database the site uses (backup_database)")
			case !cmd.Migrate && p.BackupDatabase != nil:
				err = invalid("only a migration takes a database to back up")
			case cmd.Migrate && db.Engine != "mariadb" && db.Engine != "postgresql":
				err = invalid("a migration is backed up from a MariaDB or PostgreSQL database")
			}
		}
		base := webRoot + "/" + p.Domain
		dest := base + "/releases/" + p.Release
		if err == nil && cmd.Migrate {
			err = panelDatabase(env, db)
			if err == nil {
				err = siteUsesDatabase(env, s, dest, db.Engine, db.Name)
			}
		}
		var uid, webGID int
		if err == nil {
			uid, webGID, err = phpSiteOwners(ctx, env, s)
		}
		if err == nil {
			err = ensureReleaseData(env, s, uid, webGID)
		}
		if err == nil {
			err = tidyWritable(env, dest, m.Writable, uid, webGID)
		}
		if err != nil {
			phpReleaseMu.Unlock()
			return nil, err
		}
		releaseBusy[p.Domain] = true
		phpReleaseMu.Unlock()
		defer func() {
			phpReleaseMu.Lock()
			delete(releaseBusy, p.Domain)
			phpReleaseMu.Unlock()
		}()

		res := releaseRunResult{Domain: s.Domain, Release: p.Release, Live: p.Release == s.Release, Command: cmd.ID, Runs: "php " + strings.Join(cmd.Argv, " ")}
		if cmd.Migrate {
			res.Database = db.Engine + ":" + db.Name
			file, berr := migrationBackup(ctx, env, db)
			if berr != nil {
				return nil, &Error{Code: CodeFailed, Message: "the backup of " + res.Database + " failed, so the migration did not run (" + berr.Error() + ")"}
			}
			res.Backup = file
		}

		argv := releaseRunArgv(s, phpCLIFor(env, s), dest, m.Writable, cmd.Argv)
		rctx, cancel := context.WithTimeout(ctx, releaseRunLimit+30*time.Second)
		start := releaseRunNow()
		var out []byte
		var rerr error
		var cutBytes int64
		if er, ok := env.Run.(EndsRunner); ok {
			out, cutBytes, rerr = er.RunEnds(rctx, systemdRun, argv...)
		} else {
			out, rerr = env.Run.Run(rctx, systemdRun, argv...)
			if len(out) >= maxOutput {
				cutBytes = -1 // the runner kept only the start; the size is not known
			}
		}
		elapsed := releaseRunNow().Sub(start)
		// Read the context before cancel: afterwards its error is always set
		// ("canceled"), which made every failing command look timed out.
		ctxDone := rctx.Err() != nil
		cancel()
		if rerr != nil {
			res.ExitCode = -1
			var ec interface{ ExitCode() int }
			if errors.As(rerr, &ec) && ec.ExitCode() >= 0 {
				res.ExitCode = ec.ExitCode()
			}
			if ctxDone || elapsed >= releaseRunLimit-5*time.Second {
				res.TimedOut = true
			}
		}
		res.OK = rerr == nil
		res.Output, res.OutputCut = runOutput(out, knownSecrets(env, runEnvFiles(s, dest)))
		if cutBytes < 0 {
			res.OutputCut = true
			res.Note = "the output was longer than 64 KiB; only its first 64 KiB were kept"
		} else if cutBytes > 0 {
			res.OutputCut = true
			res.Note = "the output was longer than 64 KiB; the first 16 KiB and the last 48 KiB were kept (" + strconv.FormatInt(cutBytes, 10) + " bytes in between were cut)"
		}
		switch {
		case res.TimedOut:
			res.Note = joinNote(res.Note, fmt.Sprintf("the command was stopped at its limit of %d seconds, with every process it started", int(releaseRunLimit.Seconds())))
		case res.ExitCode >= 200 && res.ExitCode <= 243:
			res.Note = joinNote(res.Note, "systemd could not start the command (is the PHP command line, "+strings.TrimPrefix(phpCLIFor(env, s), "/usr/bin/")+"-cli, installed?)")
		}
		if cmd.Migrate {
			res.Note = joinNote(res.Note, "A rollback of the code never rolls back the database; the backup "+res.Backup+" is the way back.")
		}

		// Root walks the writable folders again and records the command.
		phpReleaseMu.Lock()
		defer phpReleaseMu.Unlock()
		if err := tidyWritable(env, dest, m.Writable, uid, webGID); err != nil {
			res.Note = joinNote(res.Note, err.Error())
		}
		if cur, err := readReleaseMeta(env, base, p.Release); err == nil {
			cur.Commands = append(cur.Commands, ReleaseCommand{ID: cmd.ID, At: nowOf(env).Unix(), Exit: res.ExitCode, Database: res.Database, Backup: res.Backup})
			if len(cur.Commands) > maxCommandLog {
				cur.Commands = cur.Commands[len(cur.Commands)-maxCommandLog:]
			}
			_ = writeReleaseMeta(env, base, cur)
		}
		return res, nil
	},
}

// BackupNameOK says whether s is the name of a backup file, for the panel's
// audit line of a release command.
func BackupNameOK(s string) bool { return backupNameRe.MatchString(s) }

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// runAllowed checks the release a command runs on: a prepared one that may
// still be switched to, or the live one when the caller said so.
func runAllowed(env *Env, s Site, m ReleaseMeta, p releaseRunParams) error {
	if p.Release == s.Release {
		if !p.Live {
			return invalid("that release is live: say so (live) to run a command on it")
		}
		return nil
	}
	if p.Live {
		return invalid("that release is not the live one")
	}
	if !m.Prepared {
		return invalid("a command runs on a prepared release or on the live one, not on an older release")
	}
	if m.PreparedUntil <= nowOf(env).Unix() {
		return invalid("that prepared release has expired; prepare the build again")
	}
	return nil
}

// panelDatabase checks that a database is one the panel made.
func panelDatabase(env *Env, db dbParams) error {
	dbMu.Lock()
	list, err := loadDBs(env)
	dbMu.Unlock()
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the database list could not be read"}
	}
	for _, d := range list {
		if d.Engine == db.Engine && d.Name == db.Name {
			return nil
		}
	}
	return invalid("no such database created by the panel")
}

// migrationBackup takes the encrypted backup a migration needs, marked to be
// kept a week (as before a staging push), and returns its file name.
var migrationBackup = func(ctx context.Context, env *Env, db dbParams) (string, error) {
	backupMu.Lock()
	defer backupMu.Unlock()
	res, err := createBackupLocked(ctx, env, backupParams{Scope: "database", Engine: db.Engine, Name: db.Name})
	if err != nil {
		var ae *Error
		if errors.As(err, &ae) {
			return "", errors.New(ae.Message)
		}
		return "", errors.New("the backup failed")
	}
	file, _ := res["file"].(string)
	if file == "" {
		return "", errors.New("the backup has no name")
	}
	if err := markPrePush(env, file); err != nil {
		return "", errors.New("the backup could not be marked to be kept")
	}
	return file, nil
}

func init() {
	RegisterDefs(ReleaseSwitch, ReleaseDiscard, ReleaseRun)
	permissionDocs["release.switch"] = permissionInfo{EffectChange, "Puts a prepared release of a PHP site in release mode live: its writable folders checked, one request to the release's front controller through the site's own PHP-FPM before the switch (an answer of 500 or more switches nothing), the web server switched, the site checked over HTTP, and the previous release put back if it answers 500 or not at all."}
	permissionDocs["release.discard"] = permissionInfo{EffectChange, "Removes a prepared release of a PHP site that never went live. A database migration that ran on it is not undone."}
	permissionDocs["release.run"] = permissionInfo{EffectDestructive, "Runs one command from a fixed list (Laravel: migrate, config, route, view and event caches, optimize, optimize:clear; Symfony: Doctrine migrations, cache:clear, cache:warmup) on a prepared or the live release of a PHP site, as the site's user in the sandbox of its processes, with a time and memory limit. It runs the release's own code, with PHP's command line (which ignores the pool's disable_functions). A migration first takes an encrypted backup of a database the panel made and the site's settings name, and does not run if the backup fails; a rollback of the code never rolls the database back. The output (secrets filtered) goes to the task, never to the audit log."}
}
