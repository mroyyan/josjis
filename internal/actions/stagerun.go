package actions

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

type stageParams struct {
	// Domain is the live site, Target the new staging site.
	Domain string `json:"domain"`
	Target string `json:"target"`
	// Database is the one database to copy, DBVars the environment variables that
	// hold its connection (written with the copy's new connection).
	Database *stageDBRef `json:"database"`
	DBVars   StageDBVars `json:"db_vars"`
	// Vars is the environment of the copy: the live variables the panel chose to
	// copy, with the replacements the caller typed. LiveOnly are the names that
	// were left out; they are recorded so a push never carries them.
	Vars     map[string]string `json:"vars"`
	LiveOnly []string          `json:"live_only"`
	// Unprotected leaves the copy without the default password.
	Unprotected bool `json:"unprotected"`
}

const stageParamsLimit = 480 * 1024

func (p stageParams) validate() error {
	if validate.Domain(p.Domain) != nil || validate.Domain(p.Target) != nil {
		return invalid("the domains are not valid")
	}
	if p.Domain == p.Target {
		return invalid("the copy needs a different domain")
	}
	if err := stageVarsOK(p.Vars); err != nil {
		return err
	}
	if err := stageVarsOKNames(p.LiveOnly); err != nil {
		return err
	}
	for _, n := range p.LiveOnly {
		if _, ok := p.Vars[n]; ok {
			return invalid("%s is both copied and live-only", n)
		}
	}
	if p.Database != nil {
		if err := p.Database.validate(); err != nil {
			return err
		}
	} else if len(p.DBVars.names()) != 0 {
		return invalid("database variables need a database")
	}
	return nil
}

// stageCopyJobs copies a live site's scheduled tasks to the copy, switched off,
// so the copy never runs the live site's jobs (mails, charges, imports).
func stageCopyJobs(ctx context.Context, env *Env, live string, dst Site) (int, error) {
	cronMu.Lock()
	defer cronMu.Unlock()
	all := loadJobs(env)
	have, n := 0, 0
	for _, j := range all {
		if j.Domain == dst.Domain {
			have++
		}
	}
	for _, j := range append([]CronJob(nil), all...) {
		if j.Domain != live || j.Kind != "php" {
			continue
		}
		id, err := randomHex(4)
		if err != nil {
			return n, &Error{Code: CodeFailed, Message: "could not create a task"}
		}
		if have >= maxJobsSite || len(all) >= maxJobsAll {
			return n, invalid("too many scheduled tasks")
		}
		c := j
		c.ID, c.Domain, c.Enabled = id, dst.Domain, false
		if err := writeJob(ctx, env, dst, c); err != nil {
			dropJob(ctx, env, c.ID)
			return n, err
		}
		all = append(all, c)
		have++
		n++
		if err := saveJobs(env, all); err != nil {
			return n, &Error{Code: CodeFailed, Message: "the task list could not be saved"}
		}
	}
	return n, nil
}

// stageCopyProcs copies a live site's long-running processes, switched off.
func stageCopyProcs(ctx context.Context, env *Env, live string, dst Site) (int, error) {
	procsMu.Lock()
	defer procsMu.Unlock()
	all := loadProcs(env)
	have, n := 0, 0
	for _, p := range all {
		if p.Domain == dst.Domain {
			have++
		}
	}
	for _, p := range append([]Proc(nil), all...) {
		if p.Domain != live {
			continue
		}
		id, err := randomHex(4)
		if err != nil {
			return n, &Error{Code: CodeFailed, Message: "could not create a process"}
		}
		if have >= maxProcsSite || len(all) >= maxProcsAll {
			return n, invalid("too many processes")
		}
		c := p
		c.ID, c.Domain, c.Enabled = id, dst.Domain, false
		if err := c.validate(dst); err != nil {
			return n, err
		}
		if err := writeProc(ctx, env, dst, c, false); err != nil {
			dropProc(ctx, env, c.ID)
			return n, err
		}
		all = append(all, c)
		have++
		n++
		if err := saveProcs(env, all); err != nil {
			return n, &Error{Code: CodeFailed, Message: "the process list could not be saved"}
		}
	}
	return n, nil
}

// treeContains reports whether a regular file under dir holds needle. It is how
// a copy notices a live database password written into the code itself. Large
// files are not read past their first MiB.
func treeContains(env *Env, dir, needle string) bool {
	files, _, err := env.Files.ListFiles(dir, 20000)
	if err != nil {
		return false
	}
	for _, f := range files {
		if sz, err := env.Files.Size(dir + "/" + f); err != nil || sz > 8<<20 {
			continue
		}
		b, err := env.Files.ReadChunk(dir+"/"+f, 0, 1<<20)
		if err == nil && strings.Contains(string(b), needle) {
			return true
		}
	}
	return false
}

// SiteStage makes a staging copy of a static, PHP or app site: a new site with
// its own domain, a copy of the files and the environment, one database copied
// into a new one, tasks and processes switched off, outgoing mail blocked, the
// copy hidden from search engines and protected by a password. The live site is
// only read. Anything that goes wrong removes what was made.
var SiteStage = &Def{
	Name: "site.stage", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Minute, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p stageParams
		if err := DecodeLimit(raw, &p, stageParamsLimit); err != nil {
			return nil, err
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		sr, ok := env.Run.(StreamRunner)
		pr, ok2 := env.Run.(PipeRunner)
		if !ok || !ok2 {
			return nil, &Error{Code: CodeFailed, Message: "copying is not available here"}
		}
		live, err := stageFind(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if err := stageEligible(env, live); err != nil {
			return nil, err
		}
		if live.Maintenance {
			return nil, invalid("%s is in maintenance mode; finish or undo the push that left it so first", p.Domain)
		}
		if live.StagingOf != "" {
			return nil, invalid("%s is itself a staging copy", p.Domain)
		}
		if live.Kind == "static" && (len(p.Vars) != 0 || p.Database != nil || len(p.LiveOnly) != 0) {
			return nil, invalid("a static site has no environment and no database")
		}
		var dbs *stageDBRef
		livePass := ""
		if p.Database != nil {
			dbs = p.Database
			if err := stageDBKnown(env, dbs.Engine, dbs.Name); err != nil {
				return nil, err
			}
			if err := stageEngineInstalled(ctx, env, dbs.Engine); err != nil {
				return nil, err
			}
			if err := dbPlainTables(ctx, env, dbs.Engine, dbs.Name); err != nil {
				return nil, err
			}
			// Dry run with a stand-in password: a connection that cannot be pointed
			// at the copy is found out before anything is made.
			var rerr error
			if _, livePass, rerr = rewriteEnvForDB(p.Vars, p.DBVars, dbs.Name, stageDBName(p.Target), "dryrun-password"); rerr != nil {
				return nil, rerr
			}
		}
		sitesMu.Lock()
		cur, lerr := loadSites(env)
		sitesMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		if len(cur) >= maxSites {
			return nil, invalid("too many sites")
		}
		for _, s := range cur {
			if s.Domain == p.Target {
				return nil, invalid("a site with that domain already exists")
			}
		}
		if owner := hostOwner(cur, p.Target, ""); owner != "" {
			return nil, invalid("that name is already an alias or redirect of %s", owner)
		}
		if env.Files.Exists(webRoot + "/" + p.Target) {
			return nil, invalid("a folder for that domain is already on this server")
		}
		var srcDir string
		switch live.Kind {
		case "php":
			srcDir = webRoot + "/" + live.Domain + "/public"
		default:
			d, _, err := releaseDirOf(env, live.Domain)
			if err != nil {
				return nil, err
			}
			srcDir = d
		}
		if !backupMu.TryLock() {
			return nil, invalid("a backup, restore, copy or push is running; try again when it has finished")
		}
		defer backupMu.Unlock()
		sizes := dbSizes(ctx, env)
		need := uint64(treeSize(env, srcDir)) + pushMargin
		if dbs != nil {
			need += 2 * uint64(sizes[dbs.Engine+"/"+dbs.Name])
		}
		if free, err := pushFreeSpace(); err != nil || free < need {
			return nil, invalid("there is not enough free disk space: a copy needs about %d MB", need>>20)
		}

		// ---- the new site
		egress := "smtp"
		if live.Egress == "strict" || live.Egress == "off" {
			egress = live.Egress
		}
		add := map[string]any{"domain": p.Target, "kind": live.Kind, "isolation": live.Isolation, "egress": egress, "allow_exec": live.AllowExec}
		switch live.Kind {
		case "php":
			add["php_version"] = live.PHPVersion
		case "app":
			port, err := freeAppPort(cur, live.Port)
			if err != nil {
				return nil, err
			}
			add["port"], add["runtime"], add["entry"] = port, live.Runtime, live.Entry
		}
		if live.Kind != "php" {
			delete(add, "isolation")
			delete(add, "allow_exec")
		}
		if live.Kind == "static" {
			delete(add, "egress") // network limits are for code that runs
		}
		ab, _ := json.Marshal(add)
		if _, err := SiteAdd.Run(ctx, env, ab); err != nil {
			return nil, err
		}
		newDB := "" // set only once the database exists: undo drops what it made, nothing else
		undo := func() {
			rm, _ := json.Marshal(map[string]string{"domain": p.Target})
			_, _ = SiteRemove.Run(ctx, env, rm)
			removeCronJobs(ctx, env, p.Target)
			_ = env.Files.RemoveAll(webRoot + "/" + p.Target)
			_ = env.Files.RemoveAll(webRoot + "/.stage-" + p.Target)
			if newDB != "" {
				removeDatabase(ctx, env, dbs.Engine, newDB)
			}
		}
		failed := func(err error) (any, error) {
			undo()
			if e, ok := err.(*Error); ok {
				return nil, &Error{Code: e.Code, Message: e.Message + " (the copy was removed)"}
			}
			return nil, &Error{Code: CodeFailed, Message: "the copy failed and was removed"}
		}

		password, hash, err := stagePassword()
		if err != nil {
			return failed(&Error{Code: CodeFailed, Message: "could not create the password"})
		}
		liveOnly := append([]string(nil), p.LiveOnly...)
		sort.Strings(liveOnly)
		var pair *StageDB
		if dbs != nil {
			pair = &StageDB{Engine: dbs.Engine, Live: dbs.Name, Staging: stageDBName(p.Target), Vars: p.DBVars}
		}
		if err := stageApply(ctx, env, p.Target, func(s *Site) {
			s.PHPMemory, s.PHPUpload, s.PHPTime = live.PHPMemory, live.PHPUpload, live.PHPTime
			s.PHPIni, s.Preset = live.PHPIni, live.Preset
			if live.Kind != "php" {
				s.PHPIni, s.Preset = PHPIni{}, ""
			}
			a := &SiteAccess{NoIndex: true}
			if !p.Unprotected {
				a.Auth = &AccessAuth{Users: []AccessUser{{Name: "staging", Hash: hash}}}
			}
			s.Access = a
			s.StagingOf, s.StageDB, s.StageLiveOnly = live.Domain, pair, liveOnly
		}); err != nil {
			return failed(err)
		}
		dst, err := stageFind(env, p.Target)
		if err != nil {
			return failed(err)
		}

		// ---- files
		if err := stageCopyFiles(ctx, env, sr, pr, live, dst, srcDir, livePass); err != nil {
			return failed(err)
		}

		// ---- database and environment
		finalVars := p.Vars
		if dbs != nil {
			// The password is made here, in the same step as the database, and
			// written to the copy's environment only.
			pass, err := createDatabase(ctx, env, dbs.Engine, pair.Staging)
			if err != nil {
				return failed(err)
			}
			newDB = pair.Staging
			finalVars, _, err = rewriteEnvForDB(p.Vars, p.DBVars, dbs.Name, newDB, pass)
			if err != nil {
				return failed(err)
			}
			if err := dbCopyData(ctx, sr, pr, dbs.Engine, dbs.Name, newDB); err != nil {
				return failed(&Error{Code: CodeFailed, Message: "the database could not be copied"})
			}
		}
		if len(finalVars) > 0 {
			dir := webRoot + "/" + p.Target + "/shared"
			if err := env.Files.MkdirAll(dir, 0o750); err != nil {
				return failed(&Error{Code: CodeFailed, Message: "the environment folder could not be created"})
			}
			if err := env.Files.WriteAtomic(dir+"/.env", []byte(RenderEnv(finalVars)), 0o600); err != nil {
				return failed(&Error{Code: CodeFailed, Message: "the environment could not be written"})
			}
		}

		// ---- tasks and processes, switched off
		jobs, perr := 0, 0
		if live.Kind == "php" {
			if jobs, err = stageCopyJobs(ctx, env, live.Domain, dst); err != nil {
				return failed(err)
			}
		}
		if live.Kind == "php" || live.Kind == "app" {
			if perr, err = stageCopyProcs(ctx, env, live.Domain, dst); err != nil {
				return failed(err)
			}
		}

		res := map[string]any{"domain": p.Target, "live": live.Domain, "kind": live.Kind, "staging": true, "protected": !p.Unprotected,
			"database": newDB, "tasks": jobs, "processes": perr, "egress": egress, "live_only": nonNil(liveOnly), "env": nonNilMap(finalVars)}
		if !p.Unprotected {
			res["user"], res["password"] = "staging", password
		}
		if live.Kind == "app" {
			res["port"] = dst.Port
			if err := startApp(ctx, env, p.Target); err != nil {
				res["started"] = false
			} else {
				res["started"] = true
			}
		}
		return res, nil
	},
}

// stageCopyFiles puts a copy of the live site's files in the new site.
func stageCopyFiles(ctx context.Context, env *Env, sr StreamRunner, pr PipeRunner, live, dst Site, srcDir, livePass string) error {
	switch live.Kind {
	case "php":
		repairSiteTmp(env, live)
		tmp := webRoot + "/.stage-" + dst.Domain
		_ = env.Files.RemoveAll(tmp)
		if err := env.Files.MkdirAll(tmp, 0o700); err != nil {
			return &Error{Code: CodeFailed, Message: "the folder for the copy could not be created"}
		}
		args := append([]string{"--create", "--file", "-"}, tarExcludes...)
		args = append(args, "--warning=no-file-changed", "-C", srcDir, ".")
		if err := tarCopyVia(ctx, sr, pr, systemdRun, siteTarArgv(live.Domain, args...), tmp); err != nil {
			return &Error{Code: CodeFailed, Message: "the files could not be copied"}
		}
		if _, err := env.Files.StripSymlinks(tmp); err != nil {
			return &Error{Code: CodeFailed, Message: "the copied files could not be checked"}
		}
		// The tree is still root's alone: a live database password written into the
		// code would make the copy write to the live database.
		if len(livePass) >= 8 && treeContains(env, tmp, livePass) {
			_ = env.Files.RemoveAll(tmp)
			return invalid("the files contain the live database password: the copy would write to the live database")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return err
		}
		uid, _, err := lookupUser(env, siteUser(dst.Domain))
		if err != nil {
			return &Error{Code: CodeFailed, Message: "the copy has no user yet"}
		}
		_, webGID, err := lookupUser(env, ws.User())
		if err != nil {
			return &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
		}
		if err := handTree(ctx, env, tmp, uid, webGID); err != nil {
			return &Error{Code: CodeFailed, Message: "the copied files could not be given to the copy's user"}
		}
		pub := webRoot + "/" + dst.Domain + "/public"
		if err := env.Files.RemoveAll(pub); err != nil {
			return &Error{Code: CodeFailed, Message: "the placeholder files could not be removed"}
		}
		if err := env.Files.Rename(tmp, pub); err != nil {
			return &Error{Code: CodeFailed, Message: "the copied files could not be put in place"}
		}
		return nil
	default: // static and app: the whole release folder becomes a release of the copy
		_, link, err := releaseDirOf(env, live.Domain)
		if err != nil {
			return err
		}
		robots := ""
		if live.Kind == "static" {
			robots = "./" + joinSub(releaseSub(link), "robots.txt")
		}
		id := stamp(env)
		dest, err := copyRelease(ctx, env, sr, pr, srcDir, dst.Domain, id, robots)
		if err != nil {
			return err
		}
		sub := releaseSub(link)
		if live.Kind == "static" {
			// The copy asks crawlers to keep out; a push never takes this file back.
			robotsDir := dest
			if sub != "" {
				robotsDir += "/" + sub
			}
			if err := env.Files.MkdirAll(robotsDir, 0o755); err != nil {
				return &Error{Code: CodeFailed, Message: "the release could not be prepared"}
			}
			if err := env.Files.WriteAtomic(robotsDir+"/robots.txt", []byte("User-agent: *\nDisallow: /\n"), 0o644); err != nil {
				return &Error{Code: CodeFailed, Message: "robots.txt could not be written"}
			}
		}
		// The live release's record travels with it (where it came from), under
		// the copy's own id.
		base := webRoot + "/" + live.Domain + "/releases/"
		if m := releaseLinkRe.FindStringSubmatch(link); m != nil {
			meta := ReleaseMeta{ID: id, Created: nowOf(env).Unix()}
			if b, err := env.Files.ReadFile(base + m[1] + ".json"); err == nil {
				_ = json.Unmarshal(b, &meta)
			}
			meta.ID, meta.Created = id, nowOf(env).Unix()
			if mb, err := json.Marshal(meta); err == nil {
				_ = env.Files.WriteAtomic(webRoot+"/"+dst.Domain+"/releases/"+id+".json", mb, 0o600)
			}
		}
		next := "releases/" + id
		if sub != "" {
			next += "/" + sub
		}
		if err := env.Files.Symlink(next, webRoot+"/"+dst.Domain+"/current"); err != nil {
			return &Error{Code: CodeFailed, Message: "the copy could not be switched to its release"}
		}
		return nil
	}
}

func joinSub(sub, name string) string {
	if sub == "" {
		return name
	}
	return sub + "/" + name
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
