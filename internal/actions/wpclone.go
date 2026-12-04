package actions

import (
	"context"
	"encoding/json"
	"io"
	"regexp"
	"time"

	"josjis/internal/validate"
)

var wpDBNameRe = regexp.MustCompile(`define\(\s*'DB_NAME'\s*,\s*'([^']*)'`)

// WPClone copies a WordPress site to a new domain on this server: its files,
// and its database under a new name with a new password, new keys and salts,
// and every address in it changed to the new domain. The copy is a site of its
// own; the original is only read. A staging copy is also hidden from search
// engines. Anything that goes wrong removes what was made.
var WPClone = &Def{
	Name: "wp.clone", MinRole: RoleAdmin, Sensitive: true, Timeout: 40 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain  string `json:"domain"`
			Target  string `json:"target"`
			Staging bool   `json:"staging"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || validate.Domain(p.Target) != nil {
			return nil, invalid("the domains are not valid")
		}
		if p.Domain == p.Target {
			return nil, invalid("the copy needs a different domain")
		}
		sr, ok := env.Run.(StreamRunner)
		pr, ok2 := env.Run.(PipeRunner)
		if !ok || !ok2 {
			return nil, &Error{Code: CodeFailed, Message: "copying is not available here"}
		}
		src, err := wordPressSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		srcDir := webRoot + "/" + src.Domain
		cfg, err := readBounded(env, srcDir+"/public/wp-config.php", smallSiteFile)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
		}
		m := wpDBNameRe.FindSubmatch(cfg)
		if m == nil || string(m[1]) != wpDBName(src.Domain) {
			return nil, invalid("this WordPress site uses a database JosJis did not create; copy it by hand")
		}
		srcDB := string(m[1])
		have := installedPackages(ctx, env)
		for _, pkg := range []string{"mariadb-server", "php-cli"} {
			if _, ok := have[pkg]; !ok {
				return nil, invalid("%s is needed to copy a WordPress site", pkg)
			}
		}
		sitesMu.Lock()
		cur, lerr := loadSites(env)
		sitesMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		for _, s := range cur {
			if s.Domain == p.Target {
				return nil, invalid("a site with that domain already exists")
			}
		}
		if env.Files.Exists(webRoot + "/" + p.Target) {
			return nil, invalid("a folder for that domain is already on this server")
		}
		if err := ensureWPCLI(ctx, env); err != nil {
			return nil, err
		}
		backupMu.Lock()
		defer backupMu.Unlock()

		add, _ := json.Marshal(map[string]any{"domain": p.Target, "kind": "php", "isolation": src.Isolation, "egress": src.Egress})
		if _, err := SiteAdd.Run(ctx, env, add); err != nil {
			return nil, err
		}
		dstDB := wpDBName(p.Target)
		undo := func() {
			rm, _ := json.Marshal(map[string]string{"domain": p.Target})
			_, _ = SiteRemove.Run(ctx, env, rm)
			_ = env.Files.RemoveAll(webRoot + "/" + p.Target)
			removeDatabase(ctx, env, "mariadb", dstDB)
		}
		dst, err := siteByDomain(env, p.Target)
		if err != nil {
			undo()
			return nil, err
		}

		// Files: the whole site folder, streamed straight into the new one.
		repairSiteTmp(env, src)
		rd, wr := io.Pipe()
		go func() {
			wr.CloseWithError(streamSiteTree(ctx, sr, src, wr, true))
		}()
		_, err = restoreSiteTree(ctx, env, pr, dst, rd, false)
		_ = rd.Close()
		if err != nil {
			undo()
			return nil, err
		}

		// Database: a new one, filled from a dump of the original.
		pass, err := createDatabase(ctx, env, "mariadb", dstDB)
		if err != nil {
			undo()
			return nil, err
		}
		// Loaded as the copy's own user: a view, trigger or routine that runs as
		// the original's user cannot come along, and nothing else is reachable.
		imp, err := newDBImport(ctx, env, "mariadb", dstDB, pass)
		if err == nil {
			err = pipeDump(func(w io.Writer) error {
				return sr.RunStream(ctx, mariadbDump, w, "--single-transaction", "--quick", "--routines", srcDB)
			}, func(rd io.Reader) error { return imp.load(ctx, pr, rd) })
		}
		if imp != nil {
			imp.close(ctx)
		}
		if err != nil {
			undo()
			return nil, dumpError(err, "the database could not be copied; the copy was removed")
		}

		// The copy's own database, password, keys and salts.
		cfgPath := webRoot + "/" + p.Target + "/public/wp-config.php"
		nc, err := readBounded(env, cfgPath, smallSiteFile)
		if err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
		}
		text := string(nc)
		set := map[string]string{"DB_NAME": dstDB, "DB_USER": dstDB, "DB_PASSWORD": pass}
		for _, k := range []string{"AUTH_KEY", "SECURE_AUTH_KEY", "LOGGED_IN_KEY", "NONCE_KEY", "AUTH_SALT", "SECURE_AUTH_SALT", "LOGGED_IN_SALT", "NONCE_SALT"} {
			v, err := randomSecret(64)
			if err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "could not create secrets"}
			}
			set[k] = v
		}
		for k, v := range set {
			re := wpDefineRe(k)
			if !re.MatchString(text) {
				undo()
				return nil, invalid("wp-config.php is not in the form JosJis writes")
			}
			text = re.ReplaceAllString(text, "${1}"+v+"${2}")
		}
		// The original's Redis login stays with the original: the copy has no
		// object cache until it is turned on for it (with a login of its own).
		text, _ = setRedisAuth(text, "", "")
		if err := env.Files.WriteAtomic(cfgPath, []byte(text), 0o640); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be updated"}
		}
		if err := applyCodeMode(ctx, env, dst, src.ReadOnlyCode); err != nil {
			undo()
			return nil, err
		}

		// Every address in the copy points at the copy, including addresses
		// inside serialized data, which WP-CLI rewrites safely.
		for _, pair := range [][2]string{{"//" + src.Domain, "//" + p.Target}, {`\/\/` + src.Domain, `\/\/` + p.Target}} {
			if out, err := runWPCLI(ctx, env, p.Target, "", false, "search-replace", pair[0], pair[1], "--all-tables", "--skip-columns=guid", "--report=false"); err != nil {
				undo()
				return nil, wpFail("the addresses could not be changed, so the copy was removed", out)
			}
		}
		// The copy is a WordPress site too.
		if err := setSiteProduct(env, p.Target, productWordPress); err != nil {
			undo()
			return nil, &Error{Code: CodeFailed, Message: "the site record could not be saved, so the copy was removed"}
		}
		if p.Staging {
			if out, err := runWPCLI(ctx, env, p.Target, "", false, "option", "update", "blog_public", "0"); err != nil {
				undo()
				return nil, wpFail("the copy could not be hidden from search engines, so it was removed", out)
			}
			// The pair is remembered, so the copy can later be pushed back to this site.
			if err := setStagingOf(env, p.Target, src.Domain); err != nil {
				undo()
				return nil, &Error{Code: CodeFailed, Message: "the staging pair could not be recorded, so the copy was removed"}
			}
		}
		return map[string]any{"domain": p.Target, "database": dstDB, "staging": p.Staging}, nil
	},
}

// WPSnapshot backs up a WordPress site before a change: its files and its
// database, as two encrypted backups kept with the others.
var WPSnapshot = &Def{
	Name: "wp.snapshot", MinRole: RoleAdmin, Timeout: 40 * time.Minute, Target: wpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if _, err := wordPressSite(env, p.Domain); err != nil {
			return nil, err
		}
		cfg, err := readBounded(env, webRoot+"/"+p.Domain+"/public/wp-config.php", smallSiteFile)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
		}
		m := wpDBNameRe.FindSubmatch(cfg)
		if m == nil || string(m[1]) != wpDBName(p.Domain) {
			return nil, invalid("this site uses a database JosJis did not create, so it cannot be backed up here")
		}
		files, _ := json.Marshal(map[string]string{"scope": "site", "name": p.Domain})
		a, err := BackupCreate.Run(ctx, env, files)
		if err != nil {
			return nil, err
		}
		db, _ := json.Marshal(map[string]string{"scope": "database", "engine": "mariadb", "name": string(m[1])})
		b, err := BackupCreate.Run(ctx, env, db)
		if err != nil {
			return nil, err
		}
		return map[string]any{"files": a, "database": b}, nil
	},
}
