package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"josjis/internal/validate"
)

// Pushing a staging copy of a static, PHP or app site to its live site
// (docs/staging-generic-design.md). One job with one rollback, like wp.push:
//
//  1. encrypted backups of the live site's files and, when the database is
//     replaced, of the live database, both marked pre-push and kept for a week;
//     if one cannot be made, nothing has changed;
//  2. the new files prepared beside the live ones (a PHP site: a tree swapped in
//     with two renames; a static site or an app: a new release, and for an app
//     the staging release that was tested, byte for byte);
//  3. maintenance mode (the web server's 503 page) when the database is replaced
//     or PHP files are swapped; the live paths in "keep" are copied across;
//  4. the live database emptied and filled from the staging one;
//  5. the chosen environment variables written;
//  6. the swap (or the new release made current), an app restarted and checked;
//  7. maintenance mode off, and the way back recorded on the live site.
//
// Any failure after step 1 puts the live site, its environment and its database
// back. The staging site is only read.

// stageEnvDir keeps the live environment file as it was before the last push.
const stageEnvDir = "/var/lib/josjis-agent/stage-env"

func stageEnvPrev(domain string) string { return stageEnvDir + "/" + domain + ".prev" }

// stageSleep and stageHealthTries make the health check of an app patient; tests
// replace the sleep.
var (
	stageSleep       = time.Sleep
	stageHealthTries = 8
)

var keepPathRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)

type stagePushParams struct {
	// Domain is the STAGING site; the live site always comes from the recorded pair.
	Domain string `json:"domain"`
	Files  bool   `json:"files"`
	// Keep lists paths of the live PHP public/ folder that stay as they are
	// (uploads, a storage folder): they are left out of the staging files and
	// the live ones are copied across.
	Keep []string `json:"keep"`
	// Env, when present, is the live environment as it should be after the push:
	// the live variables with the ticked staging ones taken over. EnvNames are the
	// ticked ones. Nothing in the pair's live-only or database variables is taken.
	Env      map[string]string `json:"env"`
	EnvNames []string          `json:"env_names"`
	// Database is "" (not pushed), "replace" (the live database becomes the
	// copy's) or "schema" (only what the copy's structure adds is applied to the
	// live database, whose rows stay; stageschema.go).
	Database string `json:"database"`
	// SchemaToken is the token of the schema plan the caller was shown
	// (site.push.plan); a "schema" push runs only that plan.
	SchemaToken string `json:"schema_token"`
}

var schemaTokenRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (p stagePushParams) validate() error {
	if validate.Domain(p.Domain) != nil {
		return invalid("the domain is not valid")
	}
	if p.Database != "" && p.Database != "replace" && p.Database != "schema" {
		return invalid("the database mode must be replace or schema")
	}
	if (p.Database == "schema") != (p.SchemaToken != "") || (p.SchemaToken != "" && !schemaTokenRe.MatchString(p.SchemaToken)) {
		return invalid("a schema-only push needs the token of the plan it was shown (and only it takes one)")
	}
	if !p.Files && p.Env == nil && p.Database == "" {
		return invalid("choose what to push: files, environment or database")
	}
	if len(p.Keep) > 10 || (len(p.Keep) > 0 && !p.Files) {
		return invalid("keep applies to files, at most 10 paths")
	}
	seen := map[string]bool{}
	for _, k := range p.Keep {
		if validate.RelPath(k) != nil || !keepPathRe.MatchString(k) || strings.HasPrefix(k, ".") || strings.Contains(k, "/.") || strings.HasSuffix(k, "/") || seen[k] {
			return invalid("a kept path is not valid: use folders and files of public/, with letters, digits and . _ - / only")
		}
		seen[k] = true
	}
	if p.Env == nil {
		if len(p.EnvNames) != 0 {
			return invalid("variables are taken from staging only when an environment is pushed")
		}
		return nil
	}
	if err := stageVarsOK(p.Env); err != nil {
		return err
	}
	if len(p.EnvNames) == 0 {
		return invalid("tick the variables to push")
	}
	if err := stageVarsOKNames(p.EnvNames); err != nil {
		return err
	}
	for _, n := range p.EnvNames {
		if _, ok := p.Env[n]; !ok {
			return invalid("%s is ticked but has no value", n)
		}
	}
	return nil
}

// stagePush is one push in progress, with what the rollback needs to know.
type stagePush struct {
	ctx  context.Context
	env  *Env
	sr   StreamRunner
	pr   PipeRunner
	p    stagePushParams
	stg  Site
	live Site
	db   *StageDB
	uid  int
	gid  int // the web server's group

	files, doEnv, doDB, maint bool
	// schemaSQL is what a schema-only push runs on the live database ("" for replace).
	schemaSQL string

	bkFiles, bkDB string

	// what has been changed so far
	maintOn, swapped, dbTouched, envWritten, linkFlipped, restartTried bool
	newDir, oldDir                                                     string
	prevLink, newLink, newRel                                          string
	envPrev                                                            []byte
	envHad                                                             bool
	notRestarted                                                       []string

	// j is the journal of this push, kept on the live site's record (nil when
	// the methods are used by an undo); prevLP is the last push before it.
	j      *LastPush
	prevLP *LastPush
}

// stageEnvJournal keeps the live environment as it was before a push that has
// not finished; it becomes stageEnvPrev when the push finishes.
func stageEnvJournal(domain string) string { return stageEnvDir + "/" + domain + ".journal" }

// mark writes down what is about to change, before it changes.
func (r *stagePush) mark(f func(j *LastPush)) error {
	if r.j == nil {
		return nil
	}
	f(r.j)
	return r.saveJournal()
}

func (r *stagePush) saveJournal() error {
	j := *r.j
	if err := stageApply2(r.env, r.live.Domain, func(s *Site) { s.LastPush = &j }); err != nil {
		return &Error{Code: CodeFailed, Message: "the push could not write down what it is doing"}
	}
	return nil
}

// startJournal records the push as unfinished, with the backups it took,
// before anything on the live site changes.
func (r *stagePush) startJournal() error {
	r.j = &LastPush{Staging: r.stg.Domain, At: nowOf(r.env).Unix(), Files: r.files, Env: r.doEnv, Database: r.doDB,
		BackupFiles: r.bkFiles, BackupDB: r.bkDB, PrevLink: r.prevLink, InProgress: true, Previous: r.prevLP}
	if r.doDB {
		r.j.DBEngine, r.j.DBName, r.j.DBMode = r.db.Engine, r.db.Live, r.p.Database
	}
	return r.saveJournal()
}

func (r *stagePush) livePub() string  { return webRoot + "/" + r.live.Domain + "/public" }
func (r *stagePush) liveBase() string { return webRoot + "/" + r.live.Domain }
func (r *stagePush) envPath() string  { return r.liveBase() + "/shared/.env" }

func words(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Message
	}
	return "an unexpected error"
}

func (r *stagePush) backup() error {
	if r.files {
		a, err := createBackupLocked(r.ctx, r.env, backupParams{Scope: "site", Name: r.live.Domain})
		if err != nil {
			return err
		}
		r.bkFiles, _ = a["file"].(string)
		if err := markPrePush(r.env, r.bkFiles); err != nil {
			return &Error{Code: CodeFailed, Message: "the backup could not be kept"}
		}
	}
	if r.doDB {
		b, err := createBackupLocked(r.ctx, r.env, backupParams{Scope: "database", Engine: r.db.Engine, Name: r.db.Live})
		if err != nil {
			return err
		}
		r.bkDB, _ = b["file"].(string)
		if err := markPrePush(r.env, r.bkDB); err != nil {
			return &Error{Code: CodeFailed, Message: "the database backup could not be kept"}
		}
	}
	return nil
}

// stageFiles prepares the new files beside the live ones, while the live site is up.
func (r *stagePush) stageFiles() error {
	if r.live.Kind == "php" {
		r.newDir = webRoot + "/.push-" + r.live.Domain
		if err := r.mark(func(j *LastPush) { j.NewDir = r.newDir }); err != nil {
			return err
		}
		_ = r.env.Files.RemoveAll(r.newDir)
		if err := r.env.Files.MkdirAll(r.newDir, 0o700); err != nil {
			return &Error{Code: CodeFailed, Message: "the folder for the new files could not be created"}
		}
		args := append([]string{"--create", "--file", "-"}, tarExcludes...)
		for _, k := range r.p.Keep {
			args = append(args, "--exclude=./"+k)
		}
		args = append(args, "--warning=no-file-changed", "-C", webRoot+"/"+r.stg.Domain+"/public", ".")
		if err := tarCopyVia(r.ctx, r.sr, r.pr, systemdRun, siteTarArgv(r.stg.Domain, args...), r.newDir); err != nil {
			return &Error{Code: CodeFailed, Message: "the staging files could not be copied"}
		}
		if _, err := r.env.Files.StripSymlinks(r.newDir); err != nil {
			return &Error{Code: CodeFailed, Message: "the copied files could not be checked"}
		}
		return nil
	}
	// A static site or an app: the staging release, whole, becomes a release of
	// the live site. A static site keeps its own robots.txt.
	srcDir, link, err := releaseDirOf(r.env, r.stg.Domain)
	if err != nil {
		return err
	}
	sub := releaseSub(link)
	robots := ""
	if r.live.Kind == "static" {
		robots = "./" + joinSub(sub, "robots.txt")
	}
	id := stamp(r.env)
	if planned := r.liveBase() + "/releases/" + id; !r.env.Files.Exists(planned) {
		if err := r.mark(func(j *LastPush) { j.NewRel = planned }); err != nil {
			return err
		}
	}
	dest, err := copyRelease(r.ctx, r.env, r.sr, r.pr, srcDir, r.live.Domain, id, robots)
	if err != nil {
		return err
	}
	r.newRel = dest
	if err := r.mark(func(j *LastPush) { j.NewRel = dest }); err != nil {
		return err
	}
	if r.live.Kind == "static" {
		// The live site's robots.txt stays (the copy's asks crawlers to keep out).
		if ld, ll, lerr := releaseDirOf(r.env, r.live.Domain); lerr == nil {
			if b, err := r.env.Files.ReadFile(ld + "/" + joinSub(releaseSub(ll), "robots.txt")); err == nil {
				target := dest
				if sub != "" {
					target += "/" + sub
				}
				if r.env.Files.MkdirAll(target, 0o755) == nil {
					_ = r.env.Files.WriteAtomic(target+"/robots.txt", b, 0o644)
				}
			}
		}
	}
	meta := ReleaseMeta{ID: id, Created: nowOf(r.env).Unix()}
	if m := releaseLinkRe.FindStringSubmatch(link); m != nil {
		if b, err := r.env.Files.ReadFile(webRoot + "/" + r.stg.Domain + "/releases/" + m[1] + ".json"); err == nil {
			_ = json.Unmarshal(b, &meta)
		}
	}
	meta.ID, meta.Created = id, nowOf(r.env).Unix()
	if b, err := json.Marshal(meta); err == nil {
		_ = r.env.Files.WriteAtomic(r.liveBase()+"/releases/"+id+".json", b, releaseRecordMode)
	}
	r.newLink = "releases/" + id
	if sub != "" {
		r.newLink += "/" + sub
	}
	return r.mark(func(j *LastPush) { j.NewLink = r.newLink })
}

func (r *stagePush) maintenanceOn() error {
	if err := r.mark(func(j *LastPush) { j.MaintOn = true }); err != nil {
		return err
	}
	if err := setMaintenance(r.ctx, r.env, r.live.Domain, true); err != nil {
		return err
	}
	r.maintOn = true
	return nil
}

func (r *stagePush) maintenanceOff() error {
	if err := setMaintenance(r.ctx, r.env, r.live.Domain, false); err != nil {
		return err
	}
	r.maintOn = false
	return nil
}

// keepLive copies the live paths that stay into the new tree and hands the
// tree to the live site's user. The tree is root's alone until then.
func (r *stagePush) keepLive() error {
	var members []string
	for _, k := range r.p.Keep {
		if r.env.Files.Exists(r.livePub() + "/" + k) {
			members = append(members, "./"+k)
		}
	}
	if len(members) > 0 {
		args := append([]string{"--create", "--file", "-", "--exclude=.josjis-tmp", "--warning=no-file-changed", "-C", r.livePub(), "--"}, members...)
		if err := tarCopyVia(r.ctx, r.sr, r.pr, systemdRun, siteTarArgv(r.live.Domain, args...), r.newDir); err != nil {
			return &Error{Code: CodeFailed, Message: "the live site's own files could not be kept"}
		}
		if _, err := r.env.Files.StripSymlinks(r.newDir); err != nil {
			return &Error{Code: CodeFailed, Message: "the copied files could not be checked"}
		}
	}
	if err := handTree(r.ctx, r.env, r.newDir, r.uid, r.gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the new files could not be given to the site's user"}
	}
	return nil
}

func (r *stagePush) database() error {
	if err := r.mark(func(j *LastPush) { j.DBTouched = true }); err != nil {
		return err
	}
	r.dbTouched = true
	if r.p.Database == "schema" {
		// Only the statements of the plan: nothing is emptied, the live rows stay.
		if err := dbLoad(r.ctx, r.env, r.pr, r.db.Engine, r.db.Live, strings.NewReader(r.schemaSQL), ""); err != nil {
			return schemaLoadError(err, "the structure of the live database could not be changed")
		}
		return nil
	}
	if err := dbWipe(r.ctx, r.env, r.db.Engine, r.db.Live); err != nil {
		return &Error{Code: CodeFailed, Message: "the live database could not be emptied"}
	}
	if err := dbCopyData(r.ctx, r.env, r.sr, r.pr, r.db.Engine, r.db.Staging, r.db.Live, ""); err != nil {
		return dumpError(err, "the staging database could not be loaded into the live one")
	}
	return nil
}

func (r *stagePush) writeEnv() error {
	b, err := r.env.Files.ReadFile(r.envPath())
	switch {
	case err == nil:
		r.envHad, r.envPrev = true, b
	case errors.Is(err, os.ErrNotExist):
		r.envHad, r.envPrev = false, nil
	default:
		return &Error{Code: CodeFailed, Message: "the live environment could not be read"}
	}
	if err := r.env.Files.MkdirAll(stageEnvDir, 0o700); err != nil {
		return &Error{Code: CodeFailed, Message: "the old environment could not be kept"}
	}
	// Kept beside the journal; it becomes the undo's copy only when the push
	// finishes, so the copy kept by the last finished push is not lost.
	if err := r.env.Files.WriteAtomic(stageEnvJournal(r.live.Domain), r.envPrev, 0o600); err != nil {
		return &Error{Code: CodeFailed, Message: "the old environment could not be kept"}
	}
	if err := r.env.Files.MkdirAll(r.liveBase()+"/shared", 0o750); err != nil {
		return &Error{Code: CodeFailed, Message: "the environment folder could not be created"}
	}
	if err := r.mark(func(j *LastPush) { j.EnvWritten, j.EnvHad = true, r.envHad }); err != nil {
		return err
	}
	r.envWritten = true
	if err := r.env.Files.WriteAtomic(r.envPath(), []byte(RenderEnv(r.p.Env)), 0o600); err != nil {
		return &Error{Code: CodeFailed, Message: "the environment could not be written"}
	}
	return nil
}

func (r *stagePush) restoreEnv() error {
	if r.envHad {
		return r.env.Files.WriteAtomic(r.envPath(), r.envPrev, 0o600)
	}
	if err := r.env.Files.Remove(r.envPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// swap puts the new files in place: two renames.
func (r *stagePush) swap() error {
	if r.live.Kind == "php" {
		r.oldDir = webRoot + "/.push-old-" + r.live.Domain + "-" + stamp(r.env)
		if err := r.mark(func(j *LastPush) { j.OldDir, j.Swapped = r.oldDir, true }); err != nil {
			return err
		}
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
	if err := r.mark(func(j *LastPush) { j.LinkFlipped = true }); err != nil {
		return err
	}
	if err := r.env.Files.Symlink(r.newLink, r.liveBase()+"/current"); err != nil {
		return &Error{Code: CodeFailed, Message: "the live site could not be switched to the new release"}
	}
	r.linkFlipped = true
	return nil
}

// finish makes the new version run: the page cache of a PHP site is emptied; an
// app and its processes are restarted and the app must answer.
func (r *stagePush) finish() error {
	switch r.live.Kind {
	case "php":
		if r.live.PageCache {
			if _, err := purgeCache(r.env, r.live.Domain); err != nil {
				return err
			}
		}
	case "app":
		return r.restartApp()
	}
	return nil
}

func (r *stagePush) restartApp() error {
	if err := r.mark(func(j *LastPush) { j.RestartTried = true }); err != nil {
		return err
	}
	r.restartTried = true
	if err := startApp(r.ctx, r.env, r.live.Domain); err != nil {
		return err
	}
	if err := appHealthy(r.ctx, r.env, r.live); err != nil {
		return err
	}
	r.notRestarted = restartProcs(r.ctx, r.env, r.live.Domain)
	return nil
}

// restartProcs restarts the enabled processes of a site (workers read the code
// when they start) and returns the names of those that would not restart.
func restartProcs(ctx context.Context, env *Env, domain string) []string {
	procsMu.Lock()
	defer procsMu.Unlock()
	var bad []string
	for _, p := range loadProcs(env) {
		if p.Domain != domain || !p.Enabled {
			continue
		}
		if _, err := env.Run.Run(ctx, systemctl, "restart", "--", procUnit(p.ID)); err != nil {
			bad = append(bad, p.Name)
		}
	}
	return bad
}

// appHealthy waits for an app's service to run and answer on its port. Any HTTP
// answer below 500 counts: the check is that the app is up, not what it serves.
func appHealthy(ctx context.Context, env *Env, s Site) error {
	haveCurl := false
	if _, ok := installedPackages(ctx, env)["curl"]; ok {
		haveCurl = true
	}
	for i := 0; i < stageHealthTries; i++ {
		stageSleep(2 * time.Second)
		out, _ := env.Run.Run(ctx, systemctl, "is-active", "--", appUnit(s.Domain))
		if strings.TrimSpace(string(out)) != "active" {
			continue
		}
		if !haveCurl {
			return nil
		}
		code, err := env.Run.Run(ctx, systemdRun, sandboxArgv("", true, curlBin, "--silent", "--output", "/dev/null", "--write-out", "%{http_code}", "--max-time", "5",
			"http://127.0.0.1:"+strconv.Itoa(s.Port)+"/")...)
		if n, aerr := strconv.Atoi(strings.TrimSpace(string(code))); err == nil && aerr == nil && n >= 100 && n < 500 {
			return nil
		}
	}
	return &Error{Code: CodeFailed, Message: "the app did not start or did not answer on its port"}
}

// dropTree removes a tree that may belong to a site's user: it is first taken
// from the user with tools that walk by file descriptor, then removed.
func stageDropTree(ctx context.Context, env *Env, dir string) error {
	if dir == "" || !env.Files.Exists(dir) {
		return nil
	}
	if err := lockTree(ctx, env, dir); err != nil {
		return err
	}
	return env.Files.RemoveAll(dir)
}

// rollback undoes whatever the push had done, in reverse. It returns what could
// not be put back.
func (r *stagePush) rollback() []string {
	var problems []string
	if r.swapped {
		failed := webRoot + "/.push-failed-" + r.live.Domain + "-" + stamp(r.env)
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
		_ = stageDropTree(r.ctx, r.env, failed)
	}
	_ = stageDropTree(r.ctx, r.env, r.newDir)
	linkBack := !r.linkFlipped
	if r.linkFlipped {
		if err := r.env.Files.Symlink(r.prevLink, r.liveBase()+"/current"); err != nil {
			problems = append(problems, "the release link")
		} else {
			linkBack = true
		}
	}
	if r.newRel != "" && linkBack { // never remove the release the site still points at
		_ = r.env.Files.RemoveAll(r.newRel)
		_ = r.env.Files.Remove(r.newRel + ".json")
	}
	if r.envWritten {
		if err := r.restoreEnv(); err != nil {
			problems = append(problems, "the environment")
		}
	}
	if r.dbTouched {
		if err := dbRestore(r.ctx, r.env, r.pr, r.db.Engine, r.db.Live, r.bkDB); err != nil {
			problems = append(problems, "the database")
		}
	}
	if r.restartTried {
		_ = startApp(r.ctx, r.env, r.live.Domain)
		restartProcs(r.ctx, r.env, r.live.Domain)
	}
	if r.maintOn && len(problems) == 0 {
		if err := r.maintenanceOff(); err != nil {
			problems = append(problems, "maintenance mode")
		}
	}
	r.closeJournal(problems)
	return problems
}

// closeJournal ends the journal after a rollback: when everything was put back
// the last finished push is the last push again; otherwise the journal keeps
// what is still to be put back, for "undo".
func (r *stagePush) closeJournal(problems []string) {
	if r.j == nil {
		return
	}
	if len(problems) == 0 {
		prev := r.prevLP
		if stageApply2(r.env, r.live.Domain, func(s *Site) { s.LastPush = prev }) == nil {
			_ = r.env.Files.Remove(stageEnvJournal(r.live.Domain))
		}
		return
	}
	failed := map[string]bool{}
	for _, p := range problems {
		failed[p] = true
	}
	if !failed["the files"] {
		r.j.Swapped, r.j.OldDir = false, ""
	}
	r.j.NewDir = ""
	if !failed["the release link"] {
		r.j.LinkFlipped, r.j.NewRel = false, ""
	}
	if !failed["the environment"] {
		r.j.EnvWritten = false
	}
	if !failed["the database"] {
		r.j.DBTouched = false
	}
	_ = r.saveJournal()
}

// restoreFiles puts the files back from the backup taken first (a PHP site).
func (r *stagePush) restoreFiles() error {
	rd, c, err := openBackup(r.env, r.bkFiles)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = restoreSiteTree(r.ctx, r.env, r.pr, r.live, rd, true)
	return err
}

func dbStepWords(mode string) string {
	if mode == "schema" {
		return "changing the structure of the live database"
	}
	return "replacing the live database"
}

// SitePush pushes a staging copy of a static, PHP or app site to the live site
// it is the recorded copy of. See docs/staging-generic-design.md.
var SitePush = &Def{
	Name: "site.push", MinRole: RoleAdmin, Sensitive: true, Timeout: 55 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p stagePushParams
		if err := DecodeLimit(raw, &p, stageParamsLimit); err != nil {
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
		stg, err := stageFind(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if stg.StagingOf == "" {
			return nil, invalid("%s is not recorded as the staging copy of another site; link the pair first", p.Domain)
		}
		if validate.Domain(stg.StagingOf) != nil || stg.StagingOf == p.Domain {
			return nil, invalid("the recorded live site is not valid")
		}
		live, err := stageFind(env, stg.StagingOf)
		if err != nil {
			return nil, err
		}
		for _, s := range []Site{stg, live} {
			if err := stageEligible(env, s); err != nil {
				return nil, err
			}
		}
		if err := stageSameShape(live, stg); err != nil {
			return nil, err
		}
		if live.StagingOf != "" {
			return nil, invalid("the recorded live site is itself a staging copy")
		}
		if live.LastPush != nil && live.LastPush.InProgress {
			return nil, invalid("an earlier push to %s did not finish (the agent stopped, or putting the site back failed); use \"undo the last push\" on its Staging page first, which puts back exactly what that push changed", live.Domain)
		}
		if live.Maintenance {
			return nil, invalid("%s is in maintenance mode, which a push that was interrupted can leave; check the site and its pre-push backups, then use \"undo the last push\" or switch it back on from the site list", live.Domain)
		}
		if live.Kind == "static" && (p.Env != nil || p.Database != "") {
			return nil, invalid("a static site has no environment and no database")
		}
		if len(p.Keep) > 0 && live.Kind != "php" {
			return nil, invalid("keep is for PHP sites; a release is replaced whole")
		}
		r := &stagePush{ctx: ctx, env: env, sr: sr, pr: pr, p: p, stg: stg, live: live,
			files: p.Files, doEnv: p.Env != nil, doDB: p.Database != "", prevLP: live.LastPush}
		if r.doEnv {
			guard := map[string]bool{}
			for _, n := range stg.StageLiveOnly {
				guard[n] = true
			}
			if stg.StageDB != nil {
				for _, n := range stg.StageDB.Vars.names() {
					guard[n] = true
				}
			}
			for _, n := range p.EnvNames {
				if guard[n] {
					return nil, invalid("%s belongs to the staging site (live-only, or the staging database's connection) and is never pushed", n)
				}
				if stg.StageDB != nil && strings.Contains(p.Env[n], stg.StageDB.Staging) {
					return nil, invalid("%s mentions the staging database and is never pushed", n)
				}
			}
		}
		if r.doDB {
			if stg.StageDB == nil {
				return nil, invalid("no database is recorded for this pair; link it with the database pair first")
			}
			r.db = stg.StageDB
			for _, n := range []string{r.db.Live, r.db.Staging} {
				if err := stageDBKnown(env, r.db.Engine, n); err != nil {
					return nil, err
				}
				if err := dbPlainTables(ctx, env, r.db.Engine, n); err != nil {
					return nil, err
				}
			}
			if err := stageEngineInstalled(ctx, env, r.db.Engine); err != nil {
				return nil, err
			}
		}
		if p.Files && live.Kind != "php" {
			if _, link, err := releaseDirOf(env, live.Domain); err != nil {
				return nil, err
			} else {
				r.prevLink = link
			}
			if _, _, err := releaseDirOf(env, stg.Domain); err != nil {
				return nil, err
			}
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		if live.Kind == "php" && p.Files {
			uid, _, err := lookupUser(env, siteUser(live.Domain))
			if err != nil {
				return nil, invalid("the live site has no user yet")
			}
			_, gid, err := lookupUser(env, ws.User())
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
			}
			r.uid, r.gid = uid, gid
		}
		r.maint = r.doDB || (live.Kind == "php" && p.Files)
		if !backupMu.TryLock() {
			return nil, invalid("a backup, restore, copy or push is running; try again when it has finished")
		}
		defer backupMu.Unlock()

		if p.Database == "schema" {
			// The plan is made again here, under the lock, and must be the one
			// the caller was shown: what runs is exactly what was confirmed.
			plan, err := buildSchemaPlan(ctx, env, sr, r.db.Engine, r.db.Staging, r.db.Live)
			if err != nil {
				return nil, err
			}
			if len(plan.Refused) > 0 {
				return nil, invalid("a schema-only push is refused: %s", strings.Join(plan.Refused, "; "))
			}
			if plan.Token == "" {
				return nil, invalid("the structure of the two databases is the same: there is nothing to push with schema only")
			}
			if plan.Token != p.SchemaToken {
				return nil, invalid("the structure of the databases changed since the plan was shown; look at the plan again")
			}
			r.schemaSQL = plan.SQL
		}

		sizes := dbSizes(ctx, env)
		need := uint64(pushMargin)
		if p.Files {
			if live.Kind == "php" {
				need += uint64(treeSize(env, webRoot+"/"+live.Domain)) + uint64(treeSize(env, webRoot+"/"+stg.Domain+"/public"))
			} else if d, _, err := releaseDirOf(env, stg.Domain); err == nil {
				need += uint64(treeSize(env, webRoot+"/"+live.Domain)) + uint64(treeSize(env, d))
			}
		}
		if r.doDB {
			need += uint64(sizes[r.db.Engine+"/"+r.db.Live])
			if p.Database == "replace" {
				need += uint64(sizes[r.db.Engine+"/"+r.db.Staging])
			}
		}
		if free, err := pushFreeSpace(); err != nil || free < need {
			return nil, invalid("there is not enough free disk space: a push needs about %d MB for the backups and the copy", need>>20)
		}

		type step struct {
			what string
			run  func() error
			on   bool
		}
		steps := []step{
			{"backing up the live site", r.backup, r.files || r.doDB},
			{"copying the staging files", r.stageFiles, r.files},
			{"switching on maintenance mode", r.maintenanceOn, r.maint},
			{"keeping the live site's own files", r.keepLive, r.files && live.Kind == "php"},
			{dbStepWords(p.Database), r.database, r.doDB},
			{"writing the environment", r.writeEnv, r.doEnv},
			{"putting the new files in place", r.swap, r.files},
			{"finishing", r.finish, r.files || r.doEnv || r.doDB},
			{"switching off maintenance mode", r.maintenanceOff, r.maint},
		}
		first := true
		for i, s := range steps {
			if !s.on {
				continue
			}
			if i > 0 && r.j == nil {
				// The journal is written before the first change on the live site.
				if err := r.startJournal(); err != nil {
					msg := "the push to " + live.Domain + " could not start: " + words(err) + ". Nothing was changed"
					if kept := strings.TrimSpace(r.bkFiles + " " + r.bkDB); kept != "" {
						msg += "; the backups taken are kept: " + kept
					}
					return nil, &Error{Code: CodeFailed, Message: msg + "."}
				}
			}
			if err := s.run(); err != nil {
				msg := "the push to " + live.Domain + " failed while " + s.what + ": " + words(err)
				if first && r.j == nil {
					return nil, &Error{Code: CodeFailed, Message: msg + ". Nothing was changed."}
				}
				kept := strings.TrimSpace(r.bkFiles + " " + r.bkDB)
				if problems := r.rollback(); len(problems) > 0 {
					return nil, &Error{Code: CodeFailed, Message: msg + ". Putting the live site back failed too (" + strings.Join(problems, ", ") +
						"), so it was left in maintenance mode if it was in it: restore " + kept + " from Backups."}
				}
				if kept != "" {
					kept = "; the backups taken first are kept: " + kept
				}
				return nil, &Error{Code: CodeFailed, Message: msg + ". The live site was put back as it was" + kept + "."}
			}
			first = false
		}

		// ---- done: record the way back
		lp := &LastPush{Staging: stg.Domain, At: nowOf(env).Unix(), Files: r.files, Env: r.doEnv, Database: r.doDB,
			BackupFiles: r.bkFiles, BackupDB: r.bkDB, PrevLink: r.prevLink, NewLink: r.newLink, EnvHad: r.envHad}
		if r.doDB {
			lp.DBEngine, lp.DBName, lp.DBMode = r.db.Engine, r.db.Live, p.Database
		}
		res := map[string]any{"staging": stg.Domain, "live": live.Domain, "files": r.files, "env": r.doEnv, "database": r.doDB,
			"backup_files": r.bkFiles, "backup_database": r.bkDB}
		if r.doDB {
			res["database_mode"] = p.Database
		}
		// From here the set-aside tree may become .push-prev-<live>; the journal
		// says so, so an undo after a crash here still finds it.
		_ = r.mark(func(j *LastPush) { j.Finishing, j.MaintOn = true, false })
		if r.envWritten {
			if err := env.Files.WriteAtomic(stageEnvPrev(live.Domain), r.envPrev, 0o600); err != nil {
				lp.Env = false
				res["environment_undo_available"] = false
			}
		}
		if r.oldDir != "" {
			prev := webRoot + "/.push-prev-" + live.Domain
			_ = stageDropTree(ctx, env, prev)
			if lockTree(ctx, env, r.oldDir) == nil && env.Files.Rename(r.oldDir, prev) == nil {
				lp.PrevTree = true
			} else {
				res["previous_files_kept_at"] = strings.TrimPrefix(r.oldDir, webRoot+"/")
			}
		}
		if live.Kind != "php" && r.files {
			pruneReleases(env, r.liveBase(), r.newLink)
		}
		if len(r.notRestarted) > 0 {
			res["processes_not_restarted"] = r.notRestarted
		}
		if err := stageApply2(env, live.Domain, func(s *Site) { s.LastPush = lp }); err != nil {
			// The journal stays: "undo" puts this push back from it.
			res["undo_available"] = true
			res["recorded"] = false
		} else {
			res["undo_available"] = true
			_ = env.Files.Remove(stageEnvJournal(live.Domain))
		}
		return res, nil
	},
}

// ---- undo -------------------------------------------------------------------

type stageUndoParams struct {
	// Domain is the LIVE site.
	Domain string `json:"domain"`
	// Database also restores the live database from the backup taken before the
	// push. It needs Confirm to be the live domain.
	Database bool   `json:"database"`
	Confirm  string `json:"confirm"`
}

// SitePushUndo undoes the last push to a live site by hand.
var SitePushUndo = &Def{
	Name: "site.push.undo", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p stageUndoParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		sr, ok := env.Run.(StreamRunner)
		pr, ok2 := env.Run.(PipeRunner)
		if !ok || !ok2 {
			return nil, &Error{Code: CodeFailed, Message: "undoing is not available here"}
		}
		live, err := stageFind(env, p.Domain)
		if err != nil {
			return nil, err
		}
		lp := live.LastPush
		if lp == nil || lp.Undone {
			return nil, invalid("there is no push to undo on %s", p.Domain)
		}
		if live.Isolated {
			return nil, invalid("%s is isolated; bring it back first", p.Domain)
		}
		if lp.InProgress {
			// A push that did not finish is put back from its journal, never by
			// undoing the push before it.
			return recoverPush(ctx, env, sr, pr, live, lp, p)
		}
		if p.Database {
			if !lp.Database || lp.BackupDB == "" {
				return nil, invalid("the last push did not replace the database, so there is nothing to restore")
			}
			if p.Confirm != p.Domain {
				return nil, invalid("type the live domain (%s) to confirm that the database goes back and later data is lost", p.Domain)
			}
			if !env.Files.Exists(backupDir + "/" + lp.BackupDB) {
				return nil, invalid("the backup taken before the push is gone")
			}
			if err := stageDBKnown(env, lp.DBEngine, lp.DBName); err != nil {
				return nil, err
			}
		} else if p.Confirm != "" {
			return nil, invalid("unexpected field")
		}
		prevTree := webRoot + "/.push-prev-" + p.Domain
		if lp.Files {
			if live.Kind == "php" {
				if !(lp.PrevTree && env.Files.Exists(prevTree)) && (lp.BackupFiles == "" || !env.Files.Exists(backupDir+"/"+lp.BackupFiles)) {
					return nil, invalid("neither the previous files nor their backup are left")
				}
			} else {
				cur, _ := env.Files.Readlink(webRoot + "/" + p.Domain + "/current")
				if cur != lp.NewLink {
					return nil, invalid("the site was deployed again after the push; go back with Deployments instead")
				}
				m := releaseLinkRe.FindStringSubmatch(lp.PrevLink)
				if m == nil || !env.Files.Exists(webRoot+"/"+p.Domain+"/releases/"+m[1]) {
					return nil, invalid("the previous release is gone")
				}
			}
		}
		if lp.Env && !env.Files.Exists(stageEnvPrev(p.Domain)) {
			return nil, invalid("the previous environment is gone")
		}
		if !backupMu.TryLock() {
			return nil, invalid("a backup, restore, copy or push is running; try again when it has finished")
		}
		defer backupMu.Unlock()

		u := &stagePush{ctx: ctx, env: env, sr: sr, pr: pr, live: live}
		fail := func(what string, err error, stuck bool) (any, error) {
			msg := "undoing the push failed while " + what + ": " + words(err)
			if stuck {
				msg += ". The live site was left in maintenance mode; the backups " + strings.TrimSpace(lp.BackupFiles+" "+lp.BackupDB) + " are kept in Backups"
			}
			return nil, &Error{Code: CodeFailed, Message: msg + "."}
		}
		res := map[string]any{"live": p.Domain, "files": lp.Files, "env": lp.Env, "database": p.Database}
		maint := (p.Database || (live.Kind == "php" && lp.Files)) && !live.Maintenance
		if p.Database {
			// What is on the live database now goes into a backup first, kept like the others.
			b, err := createBackupLocked(ctx, env, backupParams{Scope: "database", Engine: lp.DBEngine, Name: lp.DBName})
			if err != nil {
				return fail("taking a backup of the live database", err, false)
			}
			f, _ := b["file"].(string)
			if err := markPrePush(env, f); err != nil {
				return fail("keeping the backup of the live database", err, false)
			}
			res["safety_backup"] = f
		}
		if maint {
			if err := setMaintenance(ctx, env, p.Domain, true); err != nil {
				return fail("switching on maintenance mode", err, false)
			}
		}
		if lp.Files {
			if err := undoFiles(ctx, env, pr, live, lp, u, res); err != nil {
				return fail("putting the previous files back", err, maint)
			}
		}
		if lp.Env {
			u.envHad = lp.EnvHad
			if b, err := env.Files.ReadFile(stageEnvPrev(p.Domain)); err == nil {
				u.envPrev = b
			}
			if err := u.restoreEnv(); err != nil {
				return fail("putting the previous environment back", &Error{Code: CodeFailed, Message: "the environment could not be written"}, maint)
			}
		}
		if p.Database {
			if err := dbRestore(ctx, env, pr, lp.DBEngine, lp.DBName, lp.BackupDB); err != nil {
				return fail("restoring the database", err, true)
			}
		}
		if live.Kind == "app" && (lp.Files || lp.Env || p.Database) {
			if err := u.restartApp(); err != nil {
				return fail("restarting the app", err, maint)
			}
			if len(u.notRestarted) > 0 {
				res["processes_not_restarted"] = u.notRestarted
			}
		}
		if live.Kind == "php" && live.PageCache && lp.Files {
			_, _ = purgeCache(env, p.Domain)
		}
		if maint {
			if err := setMaintenance(ctx, env, p.Domain, false); err != nil {
				return fail("switching off maintenance mode", err, true)
			}
		} else if live.Maintenance {
			_ = setMaintenance(ctx, env, p.Domain, false)
		}
		undone := *lp
		undone.Undone, undone.PrevTree = true, false
		if err := stageApply2(env, p.Domain, func(s *Site) { s.LastPush = &undone }); err != nil {
			res["recorded"] = false
		}
		res["result"] = "undone"
		return res, nil
	},
}

// undoFiles puts the files of the live site back as they were before the push.
func undoFiles(ctx context.Context, env *Env, pr PipeRunner, live Site, lp *LastPush, u *stagePush, res map[string]any) error {
	if live.Kind != "php" {
		return env.Files.Symlink(lp.PrevLink, webRoot+"/"+live.Domain+"/current")
	}
	pub := webRoot + "/" + live.Domain + "/public"
	prev := webRoot + "/.push-prev-" + live.Domain
	undone := webRoot + "/.push-undone-" + live.Domain + "-" + stamp(env)
	// Only the newest undone tree is kept.
	if names, err := env.Files.ReadDir(webRoot); err == nil {
		for _, n := range names {
			if strings.HasPrefix(n, ".push-undone-"+live.Domain+"-") {
				_ = stageDropTree(ctx, env, webRoot+"/"+n)
			}
		}
	}
	if lp.PrevTree && env.Files.Exists(prev) {
		uid, _, err := lookupUser(env, siteUser(live.Domain))
		if err != nil {
			return &Error{Code: CodeFailed, Message: "the site has no user"}
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return err
		}
		_, gid, err := lookupUser(env, ws.User())
		if err != nil {
			return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
		}
		// The previous tree is normalised while it still sits in a folder only
		// root can reach, and only then moved into place.
		if err := handTree(ctx, env, prev, uid, gid); err != nil {
			return &Error{Code: CodeFailed, Message: "the previous files could not be given back to the site's user"}
		}
		if err := env.Files.Rename(pub, undone); err != nil {
			return &Error{Code: CodeFailed, Message: "the current files could not be set aside"}
		}
		if err := env.Files.Rename(prev, pub); err != nil {
			_ = env.Files.Rename(undone, pub)
			return &Error{Code: CodeFailed, Message: "the previous files could not be put in place"}
		}
		res["files_set_aside_at"] = strings.TrimPrefix(undone, webRoot+"/")
		return nil
	}
	// The previous tree is gone: the backup taken before the push has it.
	rd, c, err := openBackup(env, lp.BackupFiles)
	if err != nil {
		return err
	}
	defer c.Close()
	q, err := restoreSiteTree(ctx, env, pr, live, rd, true)
	if err != nil {
		return err
	}
	res["files_set_aside_at"] = strings.TrimPrefix(q, webRoot+"/")
	return nil
}

// recoverPush puts back a push that did not finish (the agent stopped in the
// middle, or its own rollback failed), using the journal it wrote before each
// change. It undoes only what the journal says was touched, and it switches
// maintenance mode off only when everything is back: a database that the push
// had started to empty or fill is restored from the backup taken first, so the
// live site is never served from a half-loaded database.
func recoverPush(ctx context.Context, env *Env, sr StreamRunner, pr PipeRunner, live Site, j *LastPush, p stageUndoParams) (any, error) {
	if j.DBTouched && !p.Database {
		return nil, invalid("the unfinished push had started to replace the database of %s, which may be half loaded; undo it with the database (type the domain to confirm) so the backup taken before the push goes back", p.Domain)
	}
	if p.Database {
		if !j.DBTouched {
			return nil, invalid("the unfinished push had not touched the database yet, so there is nothing to restore; undo it without the database")
		}
		if p.Confirm != p.Domain {
			return nil, invalid("type the live domain (%s) to confirm that the database goes back and later data is lost", p.Domain)
		}
		if j.BackupDB == "" || !env.Files.Exists(backupDir+"/"+j.BackupDB) {
			return nil, invalid("the backup taken before the push is gone")
		}
		if err := stageDBKnown(env, j.DBEngine, j.DBName); err != nil {
			return nil, err
		}
	} else if p.Confirm != "" {
		return nil, invalid("unexpected field")
	}
	if !backupMu.TryLock() {
		return nil, invalid("a backup, restore, copy or push is running; try again when it has finished")
	}
	defer backupMu.Unlock()

	domain := live.Domain
	base := webRoot + "/" + domain
	pub := base + "/public"
	prevTree := webRoot + "/.push-prev-" + domain
	u := &stagePush{ctx: ctx, env: env, sr: sr, pr: pr, live: live}
	res := map[string]any{"live": domain, "recovered": true, "files": j.Swapped || j.LinkFlipped, "env": j.EnvWritten, "database": j.DBTouched}
	stuck := func(what string, err error) (any, error) {
		return nil, &Error{Code: CodeFailed, Message: "putting back the unfinished push failed while " + what + ": " + words(err) +
			". The live site was left in maintenance mode; the backups " + strings.TrimSpace(j.BackupFiles+" "+j.BackupDB) + " are kept in Backups, and undo can be tried again."}
	}
	if p.Database {
		b, err := createBackupLocked(ctx, env, backupParams{Scope: "database", Engine: j.DBEngine, Name: j.DBName})
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "undoing the push failed while taking a backup of the live database: " + words(err) + "."}
		}
		f, _ := b["file"].(string)
		if err := markPrePush(env, f); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "undoing the push failed while keeping the backup of the live database."}
		}
		res["safety_backup"] = f
	}
	if err := setMaintenance(ctx, env, domain, true); err != nil {
		return nil, &Error{Code: CodeFailed, Message: "undoing the push failed while switching on maintenance mode: " + words(err) + "."}
	}
	// Files.
	if live.Kind == "php" {
		if j.Swapped {
			old := j.OldDir
			if (old == "" || !env.Files.Exists(old)) && j.Finishing && env.Files.Exists(prevTree) {
				old = prevTree
			}
			switch {
			case old != "" && env.Files.Exists(old):
				if env.Files.Exists(pub) {
					aside := webRoot + "/.push-undone-" + domain + "-" + stamp(env)
					if err := env.Files.Rename(pub, aside); err != nil {
						return stuck("setting the pushed files aside", &Error{Code: CodeFailed, Message: "the current files could not be set aside"})
					}
					res["files_set_aside_at"] = strings.TrimPrefix(aside, webRoot+"/")
				}
				if err := env.Files.Rename(old, pub); err != nil {
					return stuck("putting the previous files back", &Error{Code: CodeFailed, Message: "the previous files could not be put in place"})
				}
				if err := recoverHandBack(ctx, env, live, pub); err != nil {
					return stuck("giving the previous files back to the site's user", err)
				}
			case !env.Files.Exists(pub):
				if err := u.restoreFromBackup(j.BackupFiles); err != nil {
					return stuck("restoring the files from the backup", err)
				}
			}
			// Otherwise the old tree is already back (the push's own rollback put it there).
		}
		if j.NewDir != "" {
			_ = stageDropTree(ctx, env, j.NewDir)
		}
	} else {
		if j.LinkFlipped {
			if !releaseLinkRe.MatchString(j.PrevLink) {
				return stuck("switching back to the previous release", &Error{Code: CodeFailed, Message: "the previous release is not known"})
			}
			if err := env.Files.Symlink(j.PrevLink, base+"/current"); err != nil {
				return stuck("switching back to the previous release", &Error{Code: CodeFailed, Message: "the release link could not be changed"})
			}
		}
		if j.NewRel != "" && strings.HasPrefix(j.NewRel, base+"/releases/") {
			if cur, _ := env.Files.Readlink(base + "/current"); cur == "" || cur != j.NewLink {
				_ = env.Files.RemoveAll(j.NewRel)
				_ = env.Files.Remove(j.NewRel + ".json")
			}
		}
	}
	// Environment.
	if j.EnvWritten {
		b, err := env.Files.ReadFile(stageEnvJournal(domain))
		if err != nil {
			return stuck("putting the previous environment back", &Error{Code: CodeFailed, Message: "the copy of the previous environment is gone"})
		}
		u.envHad, u.envPrev = j.EnvHad, b
		if err := u.restoreEnv(); err != nil {
			return stuck("putting the previous environment back", &Error{Code: CodeFailed, Message: "the environment could not be written"})
		}
	}
	// Database: only from the backup taken before the push.
	if j.DBTouched {
		if err := dbRestore(ctx, env, pr, j.DBEngine, j.DBName, j.BackupDB); err != nil {
			return stuck("restoring the database", dumpError(err, "the database could not be restored"))
		}
	}
	if live.Kind == "app" && (j.Swapped || j.LinkFlipped || j.EnvWritten || j.DBTouched || j.RestartTried) {
		if err := u.restartApp(); err != nil {
			return stuck("restarting the app", err)
		}
		if len(u.notRestarted) > 0 {
			res["processes_not_restarted"] = u.notRestarted
		}
	}
	if live.Kind == "php" && live.PageCache {
		_, _ = purgeCache(env, domain)
	}
	if err := setMaintenance(ctx, env, domain, false); err != nil {
		return stuck("switching off maintenance mode", err)
	}
	// The push before is the last push again, unless this one had got as far as
	// replacing what that one kept for its own undo.
	prev := j.Previous
	if j.Finishing {
		prev = nil
		res["previous_push_undo_available"] = false
	}
	if err := stageApply2(env, domain, func(s *Site) { s.LastPush = prev }); err != nil {
		res["recorded"] = false
	} else {
		_ = env.Files.Remove(stageEnvJournal(domain))
	}
	res["result"] = "undone"
	return res, nil
}

// recoverHandBack gives a PHP tree that was set aside back to the site's user.
func recoverHandBack(ctx context.Context, env *Env, live Site, dir string) error {
	uid, _, err := lookupUser(env, siteUser(live.Domain))
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the site has no user"}
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	_, gid, err := lookupUser(env, ws.User())
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	if err := handTree(ctx, env, dir, uid, gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the previous files could not be given back to the site's user"}
	}
	return nil
}

// restoreFromBackup puts a PHP site's files back from a files backup.
func (r *stagePush) restoreFromBackup(file string) error {
	if file == "" {
		return &Error{Code: CodeFailed, Message: "there is no backup of the files"}
	}
	r.bkFiles = file
	return r.restoreFiles()
}
