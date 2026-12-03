package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"josjis/internal/validate"
)

// Staging for static, PHP and app sites (docs/staging-generic-design.md).
// site.stage makes a copy of a live site (files, environment, one database,
// scheduled tasks and processes switched off), site.link records a pair made by
// hand, site.pairs lists the pairs, and stagepush.go pushes a copy back.
// WordPress keeps wp.clone, wp.push and wp.link, which know its tables.

// StageDBVars are the names of the environment variables that hold the
// connection of a site's database. The copy writes the new connection into
// exactly these variables, and a push never carries them back to live.
type StageDBVars struct {
	Name     string `json:"name,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
	URL      string `json:"url,omitempty"`
}

func (v StageDBVars) names() []string {
	var out []string
	for _, n := range []string{v.Name, v.User, v.Password, v.URL} {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// StageDB is the database pair of a staging site: the live database, its copy
// and the variables that hold the connection of the copy.
type StageDB struct {
	Engine  string      `json:"engine"`
	Live    string      `json:"live"`
	Staging string      `json:"staging"`
	Vars    StageDBVars `json:"vars,omitempty"`
}

// LastPush is what the last push to a live site changed, kept on the live site
// so that it can be undone by hand.
type LastPush struct {
	Staging  string `json:"staging"`
	At       int64  `json:"at"`
	Files    bool   `json:"files,omitempty"`
	Env      bool   `json:"env,omitempty"`
	Database bool   `json:"database,omitempty"`
	// The encrypted backups taken first. BackupDB is the way back for the database.
	BackupFiles string `json:"backup_files,omitempty"`
	BackupDB    string `json:"backup_db,omitempty"`
	DBEngine    string `json:"db_engine,omitempty"`
	DBName      string `json:"db_name,omitempty"`
	// DBMode is how the database was pushed: "replace" or "schema" (empty in
	// records made before the schema-only push existed: replace).
	DBMode string `json:"db_mode,omitempty"`
	// PrevTree says the live public/ from before the push is kept beside the site
	// (a PHP site); PrevLink is where current pointed before (static, app) and
	// NewLink where the push pointed it.
	PrevTree bool   `json:"prev_tree,omitempty"`
	PrevLink string `json:"prev_link,omitempty"`
	NewLink  string `json:"new_link,omitempty"`
	// EnvHad says the live site had an environment file; the old one is kept.
	EnvHad bool `json:"env_had,omitempty"`
	Undone bool `json:"undone,omitempty"`

	// The journal of a push that has not finished. It is written before the
	// first change and kept up to date before each further one, so after a
	// crash (or a rollback that failed) "undo" knows exactly what was touched.
	// InProgress is cleared only when the push finished or was put back.
	InProgress bool `json:"in_progress,omitempty"`
	// Previous is the last finished push before this one; it becomes the last
	// push again when this one is put back.
	Previous     *LastPush `json:"previous,omitempty"`
	NewDir       string    `json:"new_dir,omitempty"`    // the new PHP tree being prepared
	OldDir       string    `json:"old_dir,omitempty"`    // where the live PHP tree was set aside
	NewRel       string    `json:"new_rel,omitempty"`    // the new release folder (static, app)
	MaintOn      bool      `json:"maint_on,omitempty"`   // maintenance mode was (being) switched on
	DBTouched    bool      `json:"db_touched,omitempty"` // the live database was (being) emptied or loaded
	EnvWritten   bool      `json:"env_written,omitempty"`
	Swapped      bool      `json:"swapped,omitempty"`      // the PHP trees were (being) swapped
	LinkFlipped  bool      `json:"link_flipped,omitempty"` // current was (being) switched
	RestartTried bool      `json:"restart_tried,omitempty"`
	// Finishing: every step succeeded and the push was recording itself; the
	// set-aside tree may already have become .push-prev-<live>.
	Finishing bool `json:"finishing,omitempty"`
}

var releaseLinkRe = regexp.MustCompile(`^releases/(initial|[0-9]{8}-[0-9]{6})(/(.+))?$`)

// releaseLinkOK says whether a value of a site's current link is one the panel
// itself writes: a release folder and, optionally, a folder inside it.
func releaseLinkOK(link string) bool {
	m := releaseLinkRe.FindStringSubmatch(link)
	if m == nil {
		return false
	}
	return m[3] == "" || validate.RelPath(m[3]) == nil
}

// validateStage checks the pair records kept in the site list.
func (s Site) validateStage() error {
	if s.StageDB != nil {
		d := s.StageDB
		if s.StagingOf == "" {
			return invalid("a database pair belongs to a staging site")
		}
		if (d.Engine != "mariadb" && d.Engine != "postgresql") || validate.Identifier(d.Live) != nil || validate.Identifier(d.Staging) != nil || d.Live == d.Staging {
			return invalid("the database pair is not valid")
		}
		for _, n := range d.Vars.names() {
			if validate.EnvName(n) != nil {
				return invalid("a database variable name is not valid")
			}
		}
	}
	if len(s.StageLiveOnly) > maxEnvVars {
		return invalid("too many live-only variables")
	}
	for _, n := range s.StageLiveOnly {
		if validate.EnvName(n) != nil {
			return invalid("a live-only variable name is not valid")
		}
	}
	if lp := s.LastPush; lp != nil {
		bad := validate.Domain(lp.Staging) != nil
		for _, f := range []string{lp.BackupFiles, lp.BackupDB} {
			bad = bad || (f != "" && !backupNameRe.MatchString(f))
		}
		bad = bad || (lp.PrevLink != "" && !releaseLinkOK(lp.PrevLink)) || (lp.NewLink != "" && !releaseLinkOK(lp.NewLink))
		bad = bad || (lp.DBName != "" && validate.Identifier(lp.DBName) != nil) || (lp.DBEngine != "" && lp.DBEngine != "mariadb" && lp.DBEngine != "postgresql") ||
			(lp.DBMode != "" && lp.DBMode != "replace" && lp.DBMode != "schema")
		if bad {
			return invalid("the record of the last push is not valid")
		}
	}
	return nil
}

func stageTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
	}
	// Loose on purpose: only the domain is read, never a value.
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// stageFind finds a site by domain.
func stageFind(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	list, err := loadSites(env)
	sitesMu.Unlock()
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain {
			return s, nil
		}
	}
	return Site{}, invalid("%s is not a site of this server", domain)
}

func isWordPressSite(env *Env, s Site) bool {
	return s.Kind == "php" && env.Files.Exists(webRoot+"/"+s.Domain+"/public/wp-config.php")
}

// stageEligible says whether a site can be one side of a staging pair.
func stageEligible(env *Env, s Site) error {
	switch s.Kind {
	case "static", "php", "app":
	default:
		return invalid("%s is a %s site: it owns no files or data, so it has no staging", s.Domain, s.Kind)
	}
	if s.Kind == "php" && s.Releases {
		return invalid("%s is a PHP site in release mode: staging, previews and pushes of such sites are not built yet", s.Domain)
	}
	if isWordPressSite(env, s) {
		return invalid("%s is a WordPress site: use the WordPress copy and push, which know its tables", s.Domain)
	}
	if s.Isolated {
		return invalid("%s is isolated; bring it back first", s.Domain)
	}
	return nil
}

// stageSameShape checks that two sites can be a pair.
func stageSameShape(live, stg Site) error {
	if live.Kind != stg.Kind || live.Runtime != stg.Runtime {
		return invalid("the two sites are not of the same kind and runtime")
	}
	return nil
}

// stageDBRef names a database of the panel: the engine and the name.
type stageDBRef struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

func (d stageDBRef) validate() error {
	return dbParams{Engine: d.Engine, Name: d.Name}.validate()
}

// stageDBKnown checks that the panel created a database.
func stageDBKnown(env *Env, engine, name string) error {
	dbMu.Lock()
	list, err := loadDBs(env)
	dbMu.Unlock()
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the database list could not be read"}
	}
	for _, d := range list {
		if d.Engine == engine && d.Name == name {
			return nil
		}
	}
	return invalid("%s is not a database created by the panel", name)
}

// stageEngineInstalled checks that the engine's server is installed.
func stageEngineInstalled(ctx context.Context, env *Env, engine string) error {
	pkg := "mariadb-server"
	if engine == "postgresql" {
		pkg = "postgresql"
	}
	if _, ok := installedPackages(ctx, env)[pkg]; !ok {
		return invalid("%s is needed to copy a database", pkg)
	}
	return nil
}

// stageDBName is the name of the copy's database, from the copy's domain.
func stageDBName(domain string) string { return "sg" + strings.TrimPrefix(siteUser(domain), "p")[:8] }

// stageVarsOK validates an environment given to a copy or a push.
func stageVarsOK(vars map[string]string) error {
	if len(vars) > maxEnvVars {
		return invalid("too many variables")
	}
	for n, v := range vars {
		if validate.EnvName(n) != nil || validate.EnvValue(v) != nil {
			return invalid("a variable is not valid")
		}
	}
	return nil
}

// rewriteEnvForDB points the variables that hold a database's connection at a
// new database. The caller names those variables; nothing is guessed. It
// returns the new environment and the live password it found. A variable that
// is not named but still mentions the live database (its name, or its password
// when that is known) is refused: it would keep the copy writing to live.
func rewriteEnvForDB(vars map[string]string, v StageDBVars, liveDB, newName, newPass string) (map[string]string, string, error) {
	out := make(map[string]string, len(vars))
	for k, x := range vars {
		out[k] = x
	}
	roles := map[string]string{}
	for role, n := range map[string]string{"name": v.Name, "user": v.User, "password": v.Password, "url": v.URL} {
		if n == "" {
			continue
		}
		if validate.EnvName(n) != nil {
			return nil, "", invalid("the variable name for the database %s is not valid", role)
		}
		if _, dup := roles[n]; dup {
			return nil, "", invalid("%s is named twice for the database connection", n)
		}
		if _, ok := vars[n]; !ok {
			return nil, "", invalid("%s is named as the database %s but the site has no such variable", n, role)
		}
		roles[n] = role
	}
	if len(roles) == 0 {
		return nil, "", invalid("name the environment variables that hold the database connection; without them the copy would keep using the live database")
	}
	livePass := ""
	if v.Name != "" {
		if vars[v.Name] != liveDB {
			return nil, "", invalid("%s does not hold the database name %s", v.Name, liveDB)
		}
		out[v.Name] = newName
	}
	if v.User != "" {
		if vars[v.User] != liveDB {
			return nil, "", invalid("%s does not hold the database user %s", v.User, liveDB)
		}
		out[v.User] = newName
	}
	if v.Password != "" {
		if vars[v.Password] == "" {
			return nil, "", invalid("%s is empty", v.Password)
		}
		livePass = vars[v.Password]
		out[v.Password] = newPass
	}
	if v.URL != "" {
		u, err := url.Parse(vars[v.URL])
		if err != nil || u.Scheme == "" || u.User == nil || u.User.Username() != liveDB || strings.TrimPrefix(u.Path, "/") != liveDB {
			return nil, "", invalid("%s is not an address of the form scheme://%s:password@host/%s", v.URL, liveDB, liveDB)
		}
		if p, ok := u.User.Password(); ok && p != "" {
			if livePass != "" && p != livePass {
				return nil, "", invalid("the password in %s differs from the one in %s", v.URL, v.Password)
			}
			livePass = p
		}
		u.User = url.UserPassword(newName, newPass)
		u.Path, u.RawPath = "/"+newName, ""
		out[v.URL] = u.String()
	}
	names := make([]string, 0, len(vars))
	for n := range vars {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if _, bound := roles[n]; bound {
			continue
		}
		if strings.Contains(vars[n], liveDB) {
			return nil, "", invalid("%s mentions the live database %s; name it as part of the connection, replace it, or mark it live-only", n, liveDB)
		}
		if len(livePass) >= 8 && strings.Contains(vars[n], livePass) {
			return nil, "", invalid("%s contains the live database password; replace it or mark it live-only", n)
		}
	}
	for n, x := range out {
		if validate.EnvValue(x) != nil {
			return nil, "", invalid("the value of %s is not valid after the change", n)
		}
	}
	return out, livePass, nil
}

// stageApply changes one site's record in the site list and puts it in effect:
// the PHP pool, the web server and the network limits. The change is validated
// first and undone when it cannot be applied.
func stageApply(ctx context.Context, env *Env, domain string, mutate func(*Site)) error {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	idx := -1
	for i, s := range list {
		if s.Domain == domain {
			idx = i
		}
	}
	if idx < 0 {
		return invalid("no such site")
	}
	old := list[idx]
	next := old
	mutate(&next)
	if err := next.validate(); err != nil {
		return err
	}
	ws, err := activeServer(ctx, env)
	if err != nil {
		return err
	}
	list[idx] = next
	if next.Kind == "php" {
		if err := configurePHP(ctx, env, next, ws); err != nil {
			return err
		}
	}
	if err := ws.Apply(ctx, env, list); err != nil {
		if old.Kind == "php" {
			_ = configurePHP(ctx, env, old, ws)
		}
		return err
	}
	if err := saveSites(env, list); err != nil {
		return &Error{Code: CodeFailed, Message: "the site list could not be saved"}
	}
	_, _ = applyEgress(ctx, env, list)
	return nil
}

// setMaintenance switches the web server's 503 page for a site on or off.
func setMaintenance(ctx context.Context, env *Env, domain string, on bool) error {
	err := stageApply(ctx, env, domain, func(s *Site) { s.Maintenance = on })
	if err != nil {
		return &Error{Code: CodeFailed, Message: "maintenance mode could not be switched " + map[bool]string{true: "on", false: "off"}[on]}
	}
	return nil
}

// stagePassword makes the password that protects a copy.
func stagePassword() (string, string, error) {
	p, err := newPassword()
	if err != nil {
		return "", "", err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(p), accessBcryptCost)
	if err != nil {
		return "", "", err
	}
	return p, string(h), nil
}

// freeAppPort finds the next loopback port no proxy or app uses, after from.
func freeAppPort(list []Site, from int) (int, error) {
	used := map[int]bool{2019: true}
	for _, s := range list {
		if s.Port != 0 {
			used[s.Port] = true
		}
	}
	for i := 0; i < 64512; i++ {
		p := 1024 + (from-1024+1+i)%64512
		if !used[p] {
			return p, nil
		}
	}
	return 0, invalid("there is no free port left")
}

// tarCopyVia streams a tar made by bin (the site's own user in a sandboxed unit,
// or root's tar for a folder only root writes) into dest, extracted as root
// without keeping owners or modes. The caller normalizes them afterwards. The
// stream is capped by what dest's disk can take (see tarcap.go).
func tarCopyVia(ctx context.Context, sr StreamRunner, pr PipeRunner, bin string, argv []string, dest string) error {
	rd, wr := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := sr.RunStream(ctx, bin, wr, argv...)
		wr.CloseWithError(err)
		done <- err
	}()
	in, stop := guardTarStream(rd, dest)
	err := pr.RunPipe(ctx, tarBinary, in, "--extract", "--file", "-", "-C", dest, "--no-overwrite-dir", "--no-same-owner", "--no-same-permissions")
	_ = stop()
	_ = rd.Close()
	cerr := <-done
	if err != nil {
		return err
	}
	return cerr
}

// tarExcludes are what never travels between a live site and its copy.
var tarExcludes = []string{"--exclude=.josjis-tmp", "--exclude=./.josjis-*", "--exclude=./.maintenance"}

// releaseDirOf resolves where a static site or an app serves from: the release
// folder its current link names, accepted only in the form the panel writes.
func releaseDirOf(env *Env, domain string) (dir, link string, err error) {
	base := webRoot + "/" + domain
	link, lerr := env.Files.Readlink(base + "/current")
	if lerr != nil || !releaseLinkOK(link) {
		return "", "", &Error{Code: CodeFailed, Message: "the current release of " + domain + " could not be found"}
	}
	m := releaseLinkRe.FindStringSubmatch(link)
	dir = base + "/releases/" + m[1]
	if !env.Files.Exists(dir) {
		return "", "", &Error{Code: CodeFailed, Message: "the current release folder of " + domain + " is missing"}
	}
	return dir, link, nil
}

// releaseSub is the folder inside a release that a link points at ("" for none).
func releaseSub(link string) string {
	m := releaseLinkRe.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	return m[3]
}

// copyRelease copies the whole release folder of one site into a new release
// of another, strips links and makes it readable, and returns the new id.
// robots is a member of the release that is left out ("" for none).
func copyRelease(ctx context.Context, env *Env, sr StreamRunner, pr PipeRunner, fromDir, toDomain, id, robots string) (string, error) {
	dest := webRoot + "/" + toDomain + "/releases/" + id
	if env.Files.Exists(dest) {
		return "", invalid("a release with this time already exists; try again")
	}
	if err := env.Files.MkdirAll(dest, 0o755); err != nil {
		return "", &Error{Code: CodeFailed, Message: "the release folder could not be created"}
	}
	fail := func(msg string) (string, error) {
		_ = env.Files.RemoveAll(dest)
		return "", &Error{Code: CodeFailed, Message: msg}
	}
	args := []string{"--create", "--file", "-", "--exclude=.josjis-tmp"}
	if robots != "" {
		args = append(args, "--exclude="+robots)
	}
	args = append(args, "--warning=no-file-changed", "-C", fromDir, ".")
	if err := tarCopyVia(ctx, sr, pr, tarBinary, args, dest); err != nil {
		return fail("the release could not be copied")
	}
	if _, err := env.Files.StripSymlinks(dest); err != nil {
		return fail("the copied release could not be checked")
	}
	// A release is root's: the web server and the app only read it.
	if releaseModes(env, dest) != nil {
		return fail("the copied release could not be prepared")
	}
	return dest, nil
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ---- pairs and links --------------------------------------------------------

type stageLinkParams struct {
	Domain   string       `json:"domain"`
	Live     string       `json:"live"`
	Database *stageLinkDB `json:"database"`
	DBVars   StageDBVars  `json:"db_vars"`
	LiveOnly []string     `json:"live_only"`
}

type stageLinkDB struct {
	Engine  string `json:"engine"`
	Live    string `json:"live"`
	Staging string `json:"staging"`
}

// SitePairs lists which sites are staging copies of which, with the last push
// to each live site.
var SitePairs = &Def{
	Name: "site.pairs", MinRole: RoleOperator, Timeout: 10 * time.Second,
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
		byDomain := map[string]Site{}
		for _, s := range list {
			byDomain[s.Domain] = s
		}
		pairs := []map[string]any{}
		for _, s := range list {
			if s.StagingOf == "" || isWordPressSite(env, s) {
				continue // WordPress pairs are listed by wp.pairs
			}
			live := byDomain[s.StagingOf]
			row := map[string]any{"staging": s.Domain, "live": s.StagingOf, "kind": s.Kind, "runtime": s.Runtime,
				"database": s.StageDB, "live_only": nonNil(s.StageLiveOnly), "live_maintenance": live.Maintenance}
			if lp := live.LastPush; lp != nil && lp.Staging == s.Domain {
				row["last_push"] = lp
			}
			pairs = append(pairs, row)
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i]["staging"].(string) < pairs[j]["staging"].(string) })
		return map[string]any{"pairs": pairs}, nil
	},
}

// SiteLink records a pair made by hand, or forgets it when live is empty. Both
// sites must be static, PHP (not WordPress) or app sites of the same kind. The
// copy's database, and the variables that hold its connection, can be recorded
// so a push can replace the live database.
var SiteLink = &Def{
	Name: "site.link", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: stageTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p stageLinkParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		stg, err := stageFind(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if p.Live == "" {
			if p.Database != nil || len(p.LiveOnly) != 0 || len(p.DBVars.names()) != 0 {
				return nil, invalid("unexpected field")
			}
			if err := stageApply2(env, p.Domain, func(s *Site) { s.StagingOf, s.StageDB, s.StageLiveOnly = "", nil, nil }); err != nil {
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
		if err := stageEligible(env, stg); err != nil {
			return nil, err
		}
		live, err := stageFind(env, p.Live)
		if err != nil {
			return nil, err
		}
		if err := stageEligible(env, live); err != nil {
			return nil, err
		}
		if err := stageSameShape(live, stg); err != nil {
			return nil, err
		}
		if live.StagingOf != "" {
			return nil, invalid("%s is itself a staging copy; a pair is a live site and its copy", p.Live)
		}
		sitesMu.Lock()
		all, _ := loadSites(env)
		sitesMu.Unlock()
		for _, o := range all {
			if o.StagingOf == p.Domain {
				return nil, invalid("%s is the live site of %s; a pair is a live site and its copy", p.Domain, o.Domain)
			}
		}
		if err := stageVarsOKNames(p.LiveOnly); err != nil {
			return nil, err
		}
		var pair *StageDB
		if p.Database != nil {
			if stg.Kind == "static" {
				return nil, invalid("a static site has no database")
			}
			d := p.Database
			if (stageDBRef{d.Engine, d.Live}).validate() != nil || (stageDBRef{d.Engine, d.Staging}).validate() != nil || d.Live == d.Staging {
				return nil, invalid("the database pair is not valid")
			}
			for _, n := range []string{d.Live, d.Staging} {
				if err := stageDBKnown(env, d.Engine, n); err != nil {
					return nil, err
				}
			}
			if len(p.DBVars.names()) == 0 {
				return nil, invalid("name the environment variables that hold the copy's database connection; a push never carries them to live")
			}
			for _, n := range p.DBVars.names() {
				if validate.EnvName(n) != nil {
					return nil, invalid("a database variable name is not valid")
				}
			}
			pair = &StageDB{Engine: d.Engine, Live: d.Live, Staging: d.Staging, Vars: p.DBVars}
		} else if len(p.DBVars.names()) != 0 {
			return nil, invalid("database variables need a database pair")
		}
		liveOnly := append([]string(nil), p.LiveOnly...)
		sort.Strings(liveOnly)
		if err := stageApply2(env, p.Domain, func(s *Site) { s.StagingOf, s.StageDB, s.StageLiveOnly = p.Live, pair, liveOnly }); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		return map[string]string{"staging": p.Domain, "live": p.Live, "result": "linked"}, nil
	},
}

// stageVarsOKNames validates a list of variable names.
func stageVarsOKNames(names []string) error {
	if len(names) > maxEnvVars {
		return invalid("too many variables")
	}
	seen := map[string]bool{}
	for _, n := range names {
		if validate.EnvName(n) != nil || seen[n] {
			return invalid("a variable name is not valid")
		}
		seen[n] = true
	}
	return nil
}

// stageApply2 changes a site's record in the list without touching the web
// server: for fields that only the agent reads.
func stageApply2(env *Env, domain string, mutate func(*Site)) error {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].Domain == domain {
			mutate(&list[i])
			return saveSites(env, list)
		}
	}
	return invalid("no such site")
}

func init() {
	RegisterDefs(SitePairs, SiteLink, SiteStage, SitePush, SitePushUndo)
	permissionDocs["site.pairs"] = permissionInfo{EffectRead, "Lists which static, PHP and app sites are recorded as staging copies of which, and the last push to each live site."}
	permissionDocs["site.link"] = permissionInfo{EffectChange, "Records (or forgets) that one static, PHP or app site is the staging copy of another of the same kind, with the database pair and connection variables, so it can be pushed to it."}
	permissionDocs["site.stage"] = permissionInfo{EffectChange, "Makes a staging copy of a static, PHP or app site as a new site: a copy of its files (read as the site's own user in a sandbox), its environment (live-only variables left out), one database of the caller's choice copied into a new database with its own user and password, and its tasks and processes copied switched off. The copy blocks outgoing mail, is hidden from search engines and is protected by a password shown once."}
	permissionDocs["site.push"] = permissionInfo{EffectDestructive, "Pushes a staging copy of a static, PHP or app site to the live site it is the recorded copy of: files (an app's tested release is promoted), chosen environment variables, and the live database either replaced by the copy's or, with schema only, given what the copy's structure adds (new tables, columns, indexes, keys and constraints; anything else that differs refuses the push, and only the plan the caller was shown runs). An encrypted backup of the live site and database is taken first and kept for at least a week, maintenance mode covers the swap, and any failure puts the live site, its environment and its database back."}
	permissionDocs["site.push.undo"] = permissionInfo{EffectDestructive, "Undoes the last push to a live site: the previous files (or release) and environment are put back and, when the caller asks and the push replaced the database, the live database is restored from the backup taken before the push; data written since is lost."}
}
