package actions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"josjis/internal/validate"
)

// Staging push to live (docs/staging-design.md). A staging copy made by
// wp.clone, or linked to its live site by an administrator, is recorded on the
// staging site (Site.StagingOf). wp.push puts the staging site's files, its
// database or both on the live site in one job: a fresh encrypted backup of the
// live site first, maintenance mode for as short a time as possible, the new
// files prepared beside the live ones and swapped in with two renames, the
// staging database imported and its addresses changed to the live ones, and on
// any failure the live site put back as it was. The staging site is only read.

var (
	wpPrefixRe  = regexp.MustCompile(`(?m)^\s*\$table_prefix\s*=\s*'([A-Za-z0-9_]{1,32})'\s*;`)
	wpDBPassRe  = regexp.MustCompile(`define\(\s*'DB_PASSWORD'\s*,\s*'([^']*)'`)
	sqlTableRe  = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	wpSiteURLRe = regexp.MustCompile(`^https?://[a-z0-9.-]{1,253}(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]{0,200})?$`)
)

// maintenancePHP is WordPress's own maintenance file: visitors get the "briefly
// unavailable" page while it is there. The time is taken when it is read, so it
// never expires on its own during a long push.
const maintenancePHP = "<?php $upgrading = time(); ?>\n"

// pushMargin is the room left over after a push, on top of what it needs.
const pushMargin = 256 << 20

// pushFreeSpace reports the bytes free under /var/www; tests replace it.
var pushFreeSpace = func() (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(webRoot, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// wpSide is one site of a pair, as read from its own wp-config.php.
type wpSide struct {
	site   Site
	db     string
	prefix string
	pass   string
}

// wpPanelSite finds a WordPress site the panel manages: a PHP site with
// WordPress in it whose database is the one the panel created for it.
func wpPanelSite(env *Env, domain string) (wpSide, error) {
	s, err := wordPressSite(env, domain)
	if err != nil {
		return wpSide{}, err
	}
	cfg, err := env.Files.ReadFile(webRoot + "/" + domain + "/public/wp-config.php")
	if err != nil {
		return wpSide{}, &Error{Code: CodeFailed, Message: "wp-config.php of " + domain + " could not be read"}
	}
	m := wpDBNameRe.FindSubmatch(cfg)
	if m == nil || string(m[1]) != wpDBName(domain) || !sqlTableRe.Match(m[1]) {
		return wpSide{}, invalid("%s uses a database JosJis did not create", domain)
	}
	pm := wpPrefixRe.FindSubmatch(cfg)
	if pm == nil {
		return wpSide{}, invalid("the table prefix of %s could not be read from its wp-config.php", domain)
	}
	side := wpSide{site: s, db: string(m[1]), prefix: string(pm[1])}
	if pw := wpDBPassRe.FindSubmatch(cfg); pw != nil {
		side.pass = string(pw[1])
	}
	return side, nil
}

// setStagingOf records (or, with an empty live, forgets) which site a site is a staging copy of.
func setStagingOf(env *Env, domain, live string) error {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].Domain == domain {
			list[i].StagingOf = live
			return saveSites(env, list)
		}
	}
	return errors.New("no such site")
}

// WPPairs lists which sites are staging copies of which.
var WPPairs = &Def{
	Name: "wp.pairs", MinRole: RoleOperator, Timeout: 10 * time.Second,
	Target: func(json.RawMessage) string { return "" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		sitesMu.Lock()
		list, err := loadSites(env)
		sitesMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		pairs := []map[string]string{}
		for _, s := range list {
			if s.StagingOf != "" {
				pairs = append(pairs, map[string]string{"staging": s.Domain, "live": s.StagingOf})
			}
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i]["staging"] < pairs[j]["staging"] })
		return map[string]any{"pairs": pairs}, nil
	},
}

// WPLink records an existing pair by hand (a staging copy made before pairs were
// recorded), or forgets a pair when live is empty. Both must be WordPress sites
// the panel manages, and a site is never the staging copy of itself.
var WPLink = &Def{
	Name: "wp.link", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
			Live   string `json:"live"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if p.Live == "" {
			if _, err := wordPressSite(env, p.Domain); err != nil {
				return nil, err
			}
			if err := setStagingOf(env, p.Domain, ""); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
			}
			return map[string]string{"staging": p.Domain, "live": "", "result": "unlinked"}, nil
		}
		if validate.Domain(p.Live) != nil {
			return nil, invalid("the live domain is not valid")
		}
		if p.Live == p.Domain {
			return nil, invalid("a site cannot be the staging copy of itself")
		}
		if _, err := wpPanelSite(env, p.Domain); err != nil {
			return nil, err
		}
		live, err := wpPanelSite(env, p.Live)
		if err != nil {
			return nil, err
		}
		if live.site.StagingOf == p.Domain {
			return nil, invalid("%s is already the staging copy of %s", p.Live, p.Domain)
		}
		if err := setStagingOf(env, p.Domain, p.Live); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		return map[string]string{"staging": p.Domain, "live": p.Live, "result": "linked"}, nil
	},
}

type pushParams struct {
	Domain    string `json:"domain"`
	Scope     string `json:"scope"`
	Uploads   bool   `json:"uploads"`
	SkipUsers bool   `json:"skip_users"`
}

func (p pushParams) validate() error {
	if validate.Domain(p.Domain) != nil {
		return invalid("the domain is not valid")
	}
	switch p.Scope {
	case "database", "files", "both":
	default:
		return invalid("the scope must be database, files or both")
	}
	if p.Uploads && p.Scope == "database" {
		return invalid("uploads are files: choose files or both")
	}
	if p.SkipUsers && p.Scope == "files" {
		return invalid("keeping the live users applies to a database push")
	}
	return nil
}

func (p pushParams) files() bool    { return p.Scope != "database" }
func (p pushParams) database() bool { return p.Scope != "files" }

// stagingExcludes are what never travels from staging to live: the live site's
// own configuration and secrets, the panel's markers and helpers, the object
// cache drop-in (it belongs to the live site's own cache settings) and caches.
var stagingExcludes = []string{
	"--exclude=.josjis-tmp", "--exclude=./.josjis-*", "--exclude=./wp-config.php", "--exclude=./.maintenance",
	"--exclude=./wp-content/object-cache.php", "--exclude=./wp-content/mu-plugins/josjis-login.php", "--exclude=./wp-content/cache",
}

// liveKeeps are the live site's own files copied into the new tree, if present.
var liveKeeps = []string{"./wp-content/object-cache.php", "./wp-content/mu-plugins/josjis-login.php"}

// pushRun is one push in progress, with what the rollback needs to know.
type pushRun struct {
	ctx       context.Context
	env       *Env
	sr        StreamRunner
	pr        PipeRunner
	p         pushParams
	stg       wpSide
	live      wpSide
	uid       int
	sgid      int
	webGID    int
	secrets   []string
	opts      [][2]string // the live site's own options, put back after the import
	tables    []string    // the live database's tables before the push
	newDir    string
	oldDir    string
	files     string // the backups taken first
	database  string
	hadMaint  bool
	maintOn   bool
	dbTouched bool
	swapped   bool
}

func (r *pushRun) livePub() string { return webRoot + "/" + r.live.site.Domain + "/public" }

// fail turns an error into words without secrets.
func (r *pushRun) words(err error) string {
	var e *Error
	msg := "an unexpected error"
	if errors.As(err, &e) {
		msg = e.Message
	}
	return string(redact([]byte(msg), r.secrets...))
}

func (r *pushRun) wp(prefix string, args ...string) error {
	out, err := runWPCLI(r.ctx, r.env, r.live.site.Domain, "", false, args...)
	if err != nil {
		return wpFail(prefix, redact(out, r.secrets...))
	}
	return nil
}

// tarCopy streams a tar of one tree into another folder, as root, without
// keeping owners or modes; the caller normalizes them afterwards.
func (r *pushRun) tarCopy(create []string, dest string) error {
	rd, wr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := r.sr.RunStream(r.ctx, tarBinary, wr, create...)
		wr.CloseWithError(err)
		done <- err
	}()
	err := r.pr.RunPipe(r.ctx, tarBinary, rd, "--extract", "--file", "-", "-C", dest, "--no-overwrite-dir", "--no-same-owner", "--no-same-permissions")
	_ = rd.Close()
	cerr := <-done
	if err != nil {
		return err
	}
	return cerr
}

func showTables(ctx context.Context, env *Env, db string) ([]string, error) {
	ir, ok := env.Run.(InputRunner)
	if !ok || !sqlTableRe.MatchString(db) {
		return nil, errors.New("tables cannot be listed")
	}
	out, err := ir.RunInput(ctx, mariadbBin, []byte("SHOW TABLES FROM `"+db+"`;"), "-N", "-B")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if !sqlTableRe.MatchString(l) {
			return nil, invalid("the database has a table whose name JosJis does not handle")
		}
		names = append(names, l)
	}
	return names, nil
}

// treeSize adds up the sizes of the regular files under dir (links are not followed).
func treeSize(env *Env, dir string) int64 {
	files, _, err := env.Files.ListFiles(dir, 500000)
	if err != nil {
		return 0
	}
	var n int64
	for _, f := range files {
		if s, err := env.Files.Size(dir + "/" + f); err == nil {
			n += s
		}
	}
	return n
}

// ---- the steps, in order ----------------------------------------------------

func (r *pushRun) backup() error {
	a, err := createBackupLocked(r.ctx, r.env, backupParams{Scope: "site", Name: r.live.site.Domain})
	if err != nil {
		return err
	}
	r.files, _ = a["file"].(string)
	b, err := createBackupLocked(r.ctx, r.env, backupParams{Scope: "database", Engine: "mariadb", Name: r.live.db})
	if err != nil {
		return err
	}
	r.database, _ = b["file"].(string)
	return nil
}

func (r *pushRun) stageFiles() error {
	r.newDir = webRoot + "/.push-" + r.live.site.Domain
	_ = r.env.Files.RemoveAll(r.newDir)
	if err := r.env.Files.MkdirAll(r.newDir, 0o700); err != nil {
		return &Error{Code: CodeFailed, Message: "the folder for the new files could not be created"}
	}
	args := append([]string{"--create", "--file", "-"}, stagingExcludes...)
	if !r.p.Uploads {
		args = append(args, "--exclude=./wp-content/uploads")
	}
	args = append(args, "--warning=no-file-changed", "-C", webRoot+"/"+r.stg.site.Domain+"/public", ".")
	if err := r.tarCopy(args, r.newDir); err != nil {
		return &Error{Code: CodeFailed, Message: "the staging files could not be copied"}
	}
	if _, err := r.env.Files.StripSymlinks(r.newDir); err != nil {
		return &Error{Code: CodeFailed, Message: "the copied files could not be checked"}
	}
	return nil
}

func (r *pushRun) maintenanceOn() error {
	root, err := r.env.siteFiles().OpenRoot(r.livePub())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the live site's folder could not be opened"}
	}
	defer root.Close()
	if _, _, err := root.Read(".maintenance", 4096); err == nil {
		r.hadMaint = true
	}
	if err := root.Write(".maintenance", []byte(maintenancePHP), 0, 0, 0o644, true); err != nil {
		return &Error{Code: CodeFailed, Message: "maintenance mode could not be switched on"}
	}
	r.maintOn = true
	return nil
}

func (r *pushRun) keepLiveFiles() error {
	pub := r.livePub()
	if !r.env.Files.Exists(pub + "/wp-config.php") {
		return &Error{Code: CodeFailed, Message: "the live wp-config.php is missing"}
	}
	members := []string{"./wp-config.php"}
	keeps := liveKeeps
	if !r.p.Uploads {
		keeps = append(append([]string(nil), keeps...), "./wp-content/uploads")
	}
	if r.live.site.RedisCache {
		// The kept object-cache drop-in needs the plugin's library next to it.
		keeps = append(append([]string(nil), keeps...), "./wp-content/plugins/redis-cache")
	}
	for _, k := range keeps {
		if r.env.Files.Exists(pub + "/" + strings.TrimPrefix(k, "./")) {
			members = append(members, k)
		}
	}
	args := append([]string{"--create", "--file", "-", "--exclude=.josjis-tmp", "--warning=no-file-changed", "-C", pub, "--"}, members...)
	if err := r.tarCopy(args, r.newDir); err != nil {
		return &Error{Code: CodeFailed, Message: "the live site's own files could not be kept"}
	}
	if _, err := r.env.Files.StripSymlinks(r.newDir); err != nil {
		return &Error{Code: CodeFailed, Message: "the copied files could not be checked"}
	}
	if err := r.env.Files.WriteAtomic(r.newDir+"/.maintenance", []byte(maintenancePHP), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "maintenance mode could not be prepared in the new files"}
	}
	// The tree is still root's alone, in a folder only root can open, so the
	// modes are set before anything is given to the site's user, and with
	// tools that walk by file descriptor.
	fail := &Error{Code: CodeFailed, Message: "the new files could not be given to the site's user"}
	if !r.live.site.ReadOnlyCode {
		if handTree(r.ctx, r.env, r.newDir, r.uid, r.webGID) != nil {
			return fail
		}
		return nil
	}
	if rootTool(r.ctx, r.env, "/usr/bin/chmod", "-R", "u=rwX,g=rX,o=rX", "--", r.newDir) != nil {
		return fail
	}
	if r.env.Files.Chown(r.newDir+"/wp-config.php", 0, r.sgid) != nil || r.env.Files.Chmod(r.newDir+"/wp-config.php", 0o640) != nil {
		return fail
	}
	for _, d := range []string{"wp-content/uploads", "wp-content/cache", "wp-content/upgrade"} {
		dir := r.newDir + "/" + d
		if r.env.Files.MkdirAll(dir, 0o750) != nil || handTree(r.ctx, r.env, dir, r.uid, r.webGID) != nil {
			return fail
		}
	}
	if r.env.Files.WriteAtomic(r.newDir+"/"+readOnlyMarker, []byte("1\n"), 0o644) != nil {
		return fail
	}
	return nil
}

func (r *pushRun) importDatabase() error {
	args := []string{"--single-transaction", "--quick", "--routines"}
	if r.p.SkipUsers {
		args = append(args, "--ignore-table="+r.stg.db+"."+r.stg.prefix+"users", "--ignore-table="+r.stg.db+"."+r.stg.prefix+"usermeta")
	}
	args = append(args, r.stg.db)
	r.dbTouched = true
	rd, wr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := r.sr.RunStream(r.ctx, mariadbDump, wr, args...)
		wr.CloseWithError(err)
		done <- err
	}()
	err := r.pr.RunPipe(r.ctx, mariadbBin, rd, r.live.db)
	_ = rd.Close()
	if cerr := <-done; err == nil {
		err = cerr
	}
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the staging database could not be imported"}
	}
	return nil
}

func (r *pushRun) replaceAddresses() error {
	from, to := r.stg.site.Domain, r.live.site.Domain
	for _, pair := range [][2]string{{"//" + from, "//" + to}, {`\/\/` + from, `\/\/` + to}} {
		if err := r.wp("the addresses could not be changed", "search-replace", pair[0], pair[1], "--all-tables", "--skip-columns=guid", "--report=false"); err != nil {
			return err
		}
	}
	// The live site's own address and search engine setting stay as they were
	// (the staging copy is hidden from search engines; the live site may not be).
	for _, o := range r.opts {
		if err := r.wp("the live site's settings could not be kept", "option", "update", o[0], o[1]); err != nil {
			return err
		}
	}
	return nil
}

func (r *pushRun) swap() error {
	r.oldDir = webRoot + "/.push-old-" + r.live.site.Domain + "-" + stamp(r.env)
	_ = r.env.Files.RemoveAll(r.oldDir)
	if err := r.env.Files.Rename(r.livePub(), r.oldDir); err != nil {
		return &Error{Code: CodeFailed, Message: "the live files could not be set aside"}
	}
	if err := r.env.Files.Rename(r.newDir, r.livePub()); err != nil {
		if r.env.Files.Rename(r.oldDir, r.livePub()) != nil {
			r.swapped = true // half done: the rollback puts the old files back
		}
		return &Error{Code: CodeFailed, Message: "the new files could not be put in place"}
	}
	r.swapped = true
	r.newDir = ""
	return nil
}

func (r *pushRun) finish() error {
	if err := r.wp("the database could not be updated for this WordPress", "core", "update-db"); err != nil {
		return err
	}
	if err := r.wp("the object cache could not be emptied", "cache", "flush"); err != nil {
		return err
	}
	if r.live.site.PageCache {
		if _, err := purgeCache(r.env, r.live.site.Domain); err != nil {
			return err
		}
	}
	return nil
}

func (r *pushRun) maintenanceOff() error {
	if r.hadMaint {
		r.maintOn = false
		return nil
	}
	root, err := r.env.siteFiles().OpenRoot(r.livePub())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "maintenance mode could not be switched off"}
	}
	defer root.Close()
	if err := root.Remove(".maintenance", false); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &Error{Code: CodeFailed, Message: "maintenance mode could not be switched off"}
	}
	r.maintOn = false
	return nil
}

// dropTree removes a tree that may belong to the site's user: it is first taken
// from the user with tools that walk by file descriptor, then removed.
func (r *pushRun) dropTree(dir string) error {
	if dir == "" || !r.env.Files.Exists(dir) {
		return nil
	}
	if err := lockTree(r.ctx, r.env, dir); err != nil {
		return err
	}
	return r.env.Files.RemoveAll(dir)
}

// ---- rollback ---------------------------------------------------------------

func (r *pushRun) rollback() []string {
	var problems []string
	if r.swapped {
		failed := webRoot + "/.push-failed-" + r.live.site.Domain + "-" + stamp(r.env)
		putBack := false
		if r.env.Files.Exists(r.oldDir) {
			if !r.env.Files.Exists(r.livePub()) || r.env.Files.Rename(r.livePub(), failed) == nil {
				putBack = r.env.Files.Rename(r.oldDir, r.livePub()) == nil
			}
		}
		if !putBack {
			if err := r.restoreFiles(); err != nil {
				problems = append(problems, "the files")
			}
		}
		_ = r.dropTree(failed)
	}
	_ = r.dropTree(r.newDir)
	if r.dbTouched {
		if err := r.restoreDatabase(); err != nil {
			problems = append(problems, "the database")
		}
	}
	if r.maintOn && len(problems) == 0 {
		if err := r.maintenanceOff(); err != nil {
			problems = append(problems, "maintenance mode")
		}
	}
	return problems
}

func (r *pushRun) restoreFiles() error {
	rd, c, err := openBackup(r.env, r.files)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = restoreSiteTree(r.ctx, r.env, r.pr, r.live.site, rd, true)
	return err
}

func (r *pushRun) restoreDatabase() error {
	now, err := showTables(r.ctx, r.env, r.live.db)
	if err != nil {
		return err
	}
	before := map[string]bool{}
	for _, t := range r.tables {
		before[t] = true
	}
	var drops []string
	for _, t := range now {
		if !before[t] {
			drops = append(drops, "DROP TABLE IF EXISTS `"+r.live.db+"`.`"+t+"`;")
		}
	}
	if len(drops) > 0 {
		if err := runSQL(r.ctx, r.env, "mariadb", strings.Join(drops, " ")); err != nil {
			return err
		}
	}
	rd, c, err := openBackup(r.env, r.database)
	if err != nil {
		return err
	}
	defer c.Close()
	return r.pr.RunPipe(r.ctx, mariadbBin, rd)
}

// WPPush puts a staging site's files, database or both on the live site it is
// the recorded staging copy of. See docs/staging-design.md.
var WPPush = &Def{
	Name: "wp.push", MinRole: RoleAdmin, Sensitive: true, Timeout: 55 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p pushParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		sr, ok := env.Run.(StreamRunner)
		pr, ok2 := env.Run.(PipeRunner)
		if !ok || !ok2 {
			return nil, &Error{Code: CodeFailed, Message: "pushing is not available here"}
		}
		stg, err := wpPanelSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		liveDomain := stg.site.StagingOf
		if liveDomain == "" {
			return nil, invalid("%s is not recorded as the staging copy of another site; link the pair first", p.Domain)
		}
		if validate.Domain(liveDomain) != nil || liveDomain == p.Domain {
			return nil, invalid("the recorded live site is not valid")
		}
		live, err := wpPanelSite(env, liveDomain)
		if err != nil {
			return nil, err
		}
		if stg.site.Isolated || live.site.Isolated {
			return nil, invalid("an isolated site cannot be pushed or pushed to")
		}
		if stg.prefix != live.prefix {
			return nil, invalid("the two sites use different table prefixes, so their tables do not match")
		}
		have := installedPackages(ctx, env)
		for _, pkg := range []string{"mariadb-server", "php-cli"} {
			if _, ok := have[pkg]; !ok {
				return nil, invalid("%s is needed to push a WordPress site", pkg)
			}
		}
		if err := ensureWPCLI(ctx, env); err != nil {
			return nil, err
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		uid, sgid, err := lookupUser(env, siteUser(liveDomain))
		if err != nil {
			return nil, invalid("the live site has no user yet")
		}
		_, webGID, err := lookupUser(env, ws.User())
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
		}
		// One backup, restore, copy or push at a time: the live site's backup and
		// its rollback must not interleave with another.
		if !backupMu.TryLock() {
			return nil, invalid("a backup, restore, copy or push is running; try again when it has finished")
		}
		defer backupMu.Unlock()

		r := &pushRun{ctx: ctx, env: env, sr: sr, pr: pr, p: p, stg: stg, live: live, uid: uid, sgid: sgid, webGID: webGID,
			secrets: []string{stg.pass, live.pass}}

		// Read-only checks first: nothing is changed until the backup is taken.
		if p.database() {
			for _, name := range []string{"home", "siteurl", "blog_public"} {
				out, err := runWPCLI(ctx, env, liveDomain, "", false, "option", "get", name)
				if err != nil {
					return nil, wpFail("the live site's settings could not be read", redact(out, r.secrets...))
				}
				v := strings.TrimSpace(string(out))
				if (name == "blog_public" && v != "0" && v != "1") || (name != "blog_public" && !wpSiteURLRe.MatchString(v)) {
					return nil, invalid("the live site's %s setting is not in a form JosJis can keep", name)
				}
				r.opts = append(r.opts, [2]string{name, v})
			}
			if r.tables, err = showTables(ctx, env, live.db); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the live database's tables could not be listed"}
			}
		}
		sizes := dbSizes(ctx, env)
		need := uint64(treeSize(env, webRoot+"/"+liveDomain)) + uint64(sizes["mariadb/"+live.db]) + pushMargin
		if p.files() {
			need += uint64(treeSize(env, webRoot+"/"+p.Domain+"/public"))
		}
		if p.database() {
			need += uint64(sizes["mariadb/"+stg.db])
		}
		if free, err := pushFreeSpace(); err != nil || free < need {
			return nil, invalid("there is not enough free disk space: a push needs about %d MB for the backup and the copy", need>>20)
		}

		type step struct {
			what string
			run  func() error
			on   bool
		}
		steps := []step{
			{"backing up the live site", r.backup, true},
			{"copying the staging files", r.stageFiles, p.files()},
			{"switching on maintenance mode", r.maintenanceOn, true},
			{"keeping the live site's own files", r.keepLiveFiles, p.files()},
			{"importing the staging database", r.importDatabase, p.database()},
			{"changing the addresses", r.replaceAddresses, p.database()},
			{"putting the new files in place", r.swap, p.files()},
			{"finishing", r.finish, true},
			{"switching off maintenance mode", r.maintenanceOff, true},
		}
		for i, s := range steps {
			if !s.on {
				continue
			}
			if err := s.run(); err != nil {
				msg := "the push to " + liveDomain + " failed while " + s.what + ": " + r.words(err)
				if i == 0 {
					return nil, &Error{Code: CodeFailed, Message: msg + ". Nothing was changed."}
				}
				if problems := r.rollback(); len(problems) > 0 {
					return nil, &Error{Code: CodeFailed, Message: msg + ". Putting the live site back failed too (" + strings.Join(problems, ", ") +
						"), so it was left in maintenance mode: restore " + r.files + " and " + r.database + " from Backups."}
				}
				return nil, &Error{Code: CodeFailed, Message: msg + ". The live site was put back as it was; the backups taken first are kept: " + r.files + " and " + r.database + "."}
			}
		}
		res := map[string]any{"staging": p.Domain, "live": liveDomain, "scope": p.Scope, "uploads": p.Uploads, "skip_users": p.SkipUsers,
			"backup_files": r.files, "backup_database": r.database}
		if r.oldDir != "" {
			if err := r.dropTree(r.oldDir); err != nil {
				res["previous_files_kept_at"] = strings.TrimPrefix(r.oldDir, webRoot+"/")
			}
		}
		return res, nil
	},
}

func init() {
	RegisterDefs(WPPush, WPPairs, WPLink)
	permissionDocs["wp.push"] = permissionInfo{EffectDestructive, "Puts a staging WordPress site's files, database or both on the live site it is the recorded staging copy of: an encrypted backup of the live site first, maintenance mode during the swap, the live wp-config.php, panel helpers and (optionally) uploads and user accounts kept, addresses changed to the live domain, and the live site put back as it was if any step fails. The staging site is only read."}
	permissionDocs["wp.pairs"] = permissionInfo{EffectRead, "Lists which WordPress sites are recorded as staging copies of which."}
	permissionDocs["wp.link"] = permissionInfo{EffectChange, "Records (or forgets) that one WordPress site the panel manages is the staging copy of another, so it can be pushed to it."}
}
