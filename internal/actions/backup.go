package actions

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"josjis/internal/backupcrypt"
	"josjis/internal/validate"
)

const (
	backupDir     = "/var/backups/josjis"
	backupKeyPath = "/var/lib/josjis-agent/backup.key"
	keepBackups   = 7
	tarBinary     = "/usr/bin/tar"
	mariadbDump   = "/usr/bin/mariadb-dump"
	pgDump        = "/usr/bin/pg_dump"
)

// A backup file name says what it holds, so nothing else has to be recorded.
// A MongoDB backup is a mongodump archive (.archive), the others SQL or tar.
var backupNameRe = regexp.MustCompile(`^(sites|site-[a-z0-9][a-z0-9.-]{2,252}|db-(mariadb|postgresql|mongodb)-[a-z][a-z0-9_]{1,31})-([0-9]{8}-[0-9]{6})\.(tar|sql|archive)\.gz\.jjbk$`)

var backupMu sync.Mutex

// BackupInfo describes one backup file.
type BackupInfo struct {
	File    string `json:"file"`
	Scope   string `json:"scope"` // "sites" or "db-mariadb-shop"
	Created string `json:"created"`
	Size    int64  `json:"size"`
	// Remote says the backup has been copied to the remote storage.
	Remote bool `json:"remote,omitempty"`
	// PrePush marks a backup taken before a staging push: it is kept for at
	// least a week whatever the retention is.
	PrePush bool `json:"pre_push,omitempty"`
}

func backupKey(env *Env, create bool) ([]byte, error) {
	if b, err := env.Files.ReadFile(backupKeyPath); err == nil {
		if len(b) != backupcrypt.KeySize {
			return nil, errors.New("backup key has the wrong size")
		}
		return b, nil
	} else if !create || !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k := make([]byte, backupcrypt.KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := env.Files.MkdirAll("/var/lib/josjis-agent", 0o700); err != nil {
		return nil, err
	}
	return k, env.Files.WriteAtomic(backupKeyPath, k, 0o600)
}

type backupParams struct {
	Scope  string `json:"scope"`
	Engine string `json:"engine"`
	Name   string `json:"name"`
	File   string `json:"file"`
}

func backupTarget(raw json.RawMessage) string {
	var p backupParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	switch {
	case p.File != "" && backupNameRe.MatchString(p.File):
		return p.File
	case p.Scope == "sites":
		return "sites"
	case p.Scope == "site":
		return "site/" + p.Name
	case p.Scope == "database":
		return "db/" + p.Engine + "/" + p.Name
	}
	return "invalid"
}

func stamp(env *Env) string {
	now := time.Now().UTC()
	if env.Now != nil {
		now = env.Now().UTC()
	}
	return now.Format("20060102-150405")
}

// writeBackup runs a command whose output is the data, compresses it,
// encrypts it, and stores it. The file only appears if the whole thing worked.
// errSiteUnreadable is what a failed read of a site's files is reported as. The
// reader is the site's own user, so a file that user cannot read (or a site
// that is being changed while it is read) stops it; tar's own message is in the
// agent's journal.
var errSiteUnreadable = &Error{Code: CodeFailed, Message: "the site's files could not be read as the site's own user (a file or folder it cannot read, or the site changing while it was read); nothing was saved. The agent's log names the file"}

// siteRunsCode says whether a kind of site has code that runs as its own user
// (and so could rearrange its folder while it is read).
func siteRunsCode(kind string) bool { return kind == "php" || kind == "app" }

// streamSiteTree writes a tar of one site's folder to w. For a site that runs
// code (PHP, an app) the tar is made by the site's own user in a sandboxed unit
// that sees only that folder, read only (see siteTarArgv): root never walks a
// tree the site can rearrange, so a folder swapped for a link mid-walk cannot
// pull another site's files, or the panel's, into the archive. Static and proxy
// sites run no code and only the panel writes there, so root reads them.
// repairSiteTmp gives a code-running site's own temp folder back to the site's
// user. A site made by an older build can have it owned by root, which the
// archive (run as the site) could not open. It is best effort and does nothing
// when the folder or the user is missing. The site's code can rearrange its tmp
// folder while this runs: the walk is done on file descriptors from /var/www
// down, never follows a link and cannot leave the folder (safetree.go).
// It also makes an app's release records readable (repairReleaseRecords).
func repairSiteTmp(env *Env, s Site) {
	if env == nil || env.Files == nil || !siteRunsCode(s.Kind) {
		return
	}
	repairReleaseRecords(env, s)
	tmp := webRoot + "/" + s.Domain + "/tmp"
	if !env.Files.Exists(tmp) {
		return
	}
	if uid, gid, err := lookupUser(env, siteUser(s.Domain)); err == nil {
		_ = env.Files.ChownTreeMode(tmp, uid, gid, 0o700, 0o600)
	}
}

// releaseRecordMode is the mode of a release record (releases/<id>.json):
// readable by the site's user, so a backup of an app, made as that user, can
// read it. It holds nothing secret (id, time, repository, branch, commit,
// build hash).
const releaseRecordMode = 0o644

// repairReleaseRecords makes the release records of an app readable again.
// Found on a real server: records were written 0600 by root, and since
// backups of apps run tar as the site's user, every backup of an app with a
// deployed release failed ("Cannot open: Permission denied", tar status 2).
// Only apps: their releases/ folder is root's inside a root-owned site folder,
// so the site cannot have put anything there (Chmod also refuses a link). PHP
// sites in release mode write their records 0644 and a restore writes them again.
func repairReleaseRecords(env *Env, s Site) {
	if env == nil || env.Files == nil || s.Kind != "app" {
		return
	}
	dir := webRoot + "/" + s.Domain + "/releases"
	names, err := env.Files.ReadDir(dir)
	if err != nil {
		return
	}
	for _, n := range names {
		if id, ok := strings.CutSuffix(n, ".json"); ok && releaseIDRe.MatchString(id) {
			_ = env.Files.Chmod(dir+"/"+n, releaseRecordMode)
		}
	}
}

func streamSiteTree(ctx context.Context, sr StreamRunner, s Site, w io.Writer, skipACME bool, exclude ...string) error {
	args := []string{"--create", "--file", "-", "--exclude=.josjis-tmp"}
	if skipACME {
		args = append(args, "--exclude=./acme")
	}
	for _, e := range exclude {
		args = append(args, "--exclude="+e)
	}
	if siteRunsCode(s.Kind) {
		args = append(args, "--exclude=./shared")
	}
	args = append(args, "--warning=no-file-changed", "-C", webRoot+"/"+s.Domain, ".")
	var err error
	if siteRunsCode(s.Kind) {
		// shared/ holds the environment file the panel writes (root-owned, closed to
		// the site). It is not the site's content and the site's user cannot read it;
		// the panel keeps the variables itself and writes the file again.
		err = sr.RunStream(ctx, systemdRun, w, siteTarArgv(s.Domain, args...)...)
	} else {
		err = sr.RunStream(ctx, tarBinary, w, args...)
	}
	if err != nil {
		slog.Warn("a site's files could not be archived", "site", s.Domain, "err", err)
		return errSiteUnreadable
	}
	return nil
}

// streamAllSites writes one tar with every site under ./<domain>/, each read
// as in streamSiteTree and re-packed here, so no member can name a path outside
// its own site's folder. Folders that are not sites (quarantines, staging
// leftovers, the agent's own) are not included.
func streamAllSites(ctx context.Context, env *Env, sr StreamRunner, w io.Writer) error {
	sitesMu.Lock()
	list, err := loadSites(env)
	sitesMu.Unlock()
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	for _, s := range list {
		if !env.Files.Exists(webRoot + "/" + s.Domain) {
			continue
		}
		rd, wr := io.Pipe()
		done := make(chan error, 1)
		go func() {
			repairSiteTmp(env, s)
			e := streamSiteTree(ctx, sr, s, wr, false, releaseBackupExcludes(env, s)...)
			wr.CloseWithError(e)
			done <- e
		}()
		perr := repackSite(tw, tar.NewReader(rd), s.Domain)
		_, _ = io.Copy(io.Discard, rd)
		_ = rd.Close()
		if rerr := <-done; rerr != nil {
			return rerr
		}
		if perr != nil {
			return perr
		}
	}
	return tw.Close()
}

// repackSite copies the members of one site's tar into tw under ./<domain>/.
func repackSite(tw *tar.Writer, tr *tar.Reader, domain string) error {
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := repackName(h.Name)
		if !ok {
			return fmt.Errorf("backup: the archive of %s has a member name that leaves its folder", domain)
		}
		switch h.Typeflag {
		case tar.TypeLink:
			target, ok := repackName(h.Linkname)
			if !ok || target == "" {
				return fmt.Errorf("backup: the archive of %s has a hard link that leaves its folder", domain)
			}
			h.Linkname = "./" + domain + "/" + target
		case tar.TypeSymlink:
			// A link that points out of the site would point into another site
			// (or anywhere) once the all-sites archive is unpacked. It is left out;
			// a restore strips links anyway.
			if !symlinkStaysInside(name, h.Linkname) {
				slog.Warn("a link that leaves its site was left out of the backup", "site", domain)
				continue
			}
		}
		h.Name = "./" + domain + "/" + name
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}

// repackName checks a member name of one site's archive and returns it without
// its leading "./" (a folder keeps its trailing slash; "" is the site's folder
// itself). Absolute names, ".." parts, backslashes and NUL are refused.
func repackName(n string) (string, bool) {
	if strings.ContainsAny(n, "\x00\\") || strings.HasPrefix(n, "/") {
		return "", false
	}
	n = strings.TrimPrefix(n, "./")
	if n == "." {
		return "", true
	}
	for _, part := range strings.Split(strings.TrimSuffix(n, "/"), "/") {
		if part == ".." {
			return "", false
		}
	}
	return n, true
}

// symlinkStaysInside reports whether a link at name (relative to the site's
// folder) with this target resolves inside that folder.
func symlinkStaysInside(name, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, 0) {
		return false
	}
	p := path.Join(path.Dir(strings.TrimSuffix(name, "/")), target)
	return p != ".." && !strings.HasPrefix(p, "../")
}

func writeBackup(ctx context.Context, env *Env, name string, key []byte, produce func(io.Writer) error) error {
	out, err := env.Files.Create(backupDir+"/"+name, 0o600)
	if err != nil {
		return err
	}
	enc, err := backupcrypt.NewWriter(out, key)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(enc)
	if err := produce(gz); err != nil {
		return err // the temporary file is dropped without being renamed
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return out.Close()
}

func prune(env *Env, scope string) {
	names, _ := env.Files.ReadDir(backupDir)
	protected := prePushProtected(env)
	var mine []string
	for _, n := range names {
		// A backup taken before a staging push is kept for prePushKeep whatever
		// the normal retention is, and does not use up one of its places.
		if m := backupNameRe.FindStringSubmatch(n); m != nil && m[1] == scope && !protected[n] {
			mine = append(mine, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(mine)))
	for i, n := range mine {
		if i >= keepBackups {
			_ = env.Files.Remove(backupDir + "/" + n)
		}
	}
	forgetPrePush(env)
}

// forgetPrePush drops marks that have run out, or whose backup is gone.
func forgetPrePush(env *Env) {
	m := loadPrePush(env)
	now := nowOf(env).Unix()
	changed := false
	for n, until := range m {
		if until <= now || !env.Files.Exists(backupDir+"/"+n) {
			delete(m, n)
			changed = true
		}
	}
	if changed {
		if b, err := json.Marshal(m); err == nil {
			_ = env.Files.WriteAtomic(prePushPath, b, 0o600)
		}
	}
}

// prePushKeep is how long a backup marked "pre-push" is kept at least. It is
// the way back from a staging push, so normal retention must not remove it.
const prePushKeep = 7 * 24 * time.Hour

// prePushPath records the backups marked pre-push, name to the time until which
// they are kept. It is not a backup name, so listings and restores ignore it.
const prePushPath = backupDir + "/.pre-push.json"

func loadPrePush(env *Env) map[string]int64 {
	m := map[string]int64{}
	if b, err := env.Files.ReadFile(prePushPath); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func nowOf(env *Env) time.Time {
	if env.Now != nil {
		return env.Now()
	}
	return time.Now()
}

// prePushProtected is the set of backup names that must not be pruned yet.
func prePushProtected(env *Env) map[string]bool {
	out := map[string]bool{}
	now := nowOf(env).Unix()
	for n, until := range loadPrePush(env) {
		if until > now && backupNameRe.MatchString(n) {
			out[n] = true
		}
	}
	return out
}

// markPrePush keeps a backup for prePushKeep from now. Entries that have run
// out, or whose file is gone, are dropped from the record.
func markPrePush(env *Env, file string) error {
	if !backupNameRe.MatchString(file) {
		return errors.New("not a backup name")
	}
	m := loadPrePush(env)
	now := nowOf(env).Unix()
	for n, until := range m {
		if until <= now || !env.Files.Exists(backupDir+"/"+n) {
			delete(m, n)
		}
	}
	m[file] = nowOf(env).Add(prePushKeep).Unix()
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(prePushPath, b, 0o600)
}

// BackupCreate makes an encrypted backup of all sites or of one database the
// panel created.
var BackupCreate = &Def{
	Name: "backup.create", MinRole: RoleOperator, Timeout: 30 * time.Minute, Target: backupTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p backupParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.File != "" {
			return nil, invalid("unexpected field")
		}
		backupMu.Lock()
		defer backupMu.Unlock()
		return createBackupLocked(ctx, env, p)
	},
}

// createBackupLocked makes one backup. The caller holds backupMu, so a job that
// needs the lock for longer (a staging push) can take backups inside it.
func createBackupLocked(ctx context.Context, env *Env, p backupParams) (map[string]any, error) {
	sr, ok := env.Run.(StreamRunner)
	if !ok {
		return nil, &Error{Code: CodeFailed, Message: "backups are not available here"}
	}
	var scope, ext string
	var produce func(io.Writer) error
	switch p.Scope {
	case "sites":
		if p.Engine != "" || p.Name != "" {
			return nil, invalid("unexpected field")
		}
		scope, ext = "sites", "tar"
		produce = func(w io.Writer) error { return streamAllSites(ctx, env, sr, w) }
	case "site":
		if p.Engine != "" || validate.Domain(p.Name) != nil {
			return nil, invalid("give the site's domain as the name")
		}
		site, err := siteByDomain(env, p.Name)
		if err != nil || !env.Files.Exists(webRoot+"/"+p.Name) {
			return nil, invalid("no such site")
		}
		scope, ext = "site-"+p.Name, "tar"
		// A PHP site in release mode keeps its live release only (the others
		// are up to five more copies of vendor/); a restore makes its links again.
		produce = func(w io.Writer) error {
			repairSiteTmp(env, site)
			return streamSiteTree(ctx, sr, site, w, true, releaseBackupExcludes(env, site)...)
		}
	case "database":
		dp := dbParams{Engine: p.Engine, Name: p.Name}
		if err := dp.validateAny(); err != nil {
			return nil, err
		}
		dbMu.Lock()
		list, err := loadDBs(env)
		dbMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the database list could not be read"}
		}
		found := false
		for _, d := range list {
			if d.Engine == p.Engine && d.Name == p.Name {
				found = true
			}
		}
		if !found {
			return nil, invalid("no such database created by the panel")
		}
		scope, ext = "db-"+p.Engine+"-"+p.Name, "sql"
		if p.Engine == "mongodb" {
			ext = "archive"
			produce = func(w io.Writer) error { return mongoDump(ctx, env, sr, p.Name, w) }
		} else if p.Engine == "mariadb" {
			produce = func(w io.Writer) error {
				return sr.RunStream(ctx, mariadbDump, w, "--single-transaction", "--quick", "--routines", "--databases", p.Name)
			}
		} else {
			produce = func(w io.Writer) error {
				return sr.RunStream(ctx, systemdRun, w, "--quiet", "--pipe", "--wait", "--collect",
					"--property=User=postgres", "--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
					"--property=ProtectHome=yes", "--property=PrivateTmp=yes", "--property=RestrictAddressFamilies=AF_UNIX",
					"--property=CapabilityBoundingSet=", "--property=TimeoutStartSec=1700",
					pgDump, "--no-owner", "--clean", "--if-exists", p.Name)
			}
		}
	default:
		return nil, invalid("the scope must be sites or database")
	}
	key, err := backupKey(env, true)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the backup key could not be prepared"}
	}
	if err := env.Files.MkdirAll(backupDir, 0o700); err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the backup folder could not be created"}
	}
	name := fmt.Sprintf("%s-%s.%s.gz.jjbk", scope, stamp(env), ext)
	if !backupNameRe.MatchString(name) {
		return nil, invalid("that name cannot be backed up")
	}
	if err := writeBackup(ctx, env, name, key, produce); err != nil {
		if errors.Is(err, errSiteUnreadable) {
			return nil, errSiteUnreadable
		}
		return nil, &Error{Code: CodeFailed, Message: "the backup failed; nothing was saved"}
	}
	prune(env, scope)
	size, _ := env.Files.Size(backupDir + "/" + name)
	return map[string]any{"file": name, "size": size}, nil
}

// BackupList lists backups, newest first.
var BackupList = &Def{
	Name: "backup.list", MinRole: RoleOperator, Timeout: 10 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		names, err := env.Files.ReadDir(backupDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, &Error{Code: CodeFailed, Message: "the backups could not be listed"}
		}
		out := []BackupInfo{}
		sent := loadSent(env)
		pre := prePushProtected(env)
		for _, n := range names {
			m := backupNameRe.FindStringSubmatch(n)
			if m == nil {
				continue
			}
			size, _ := env.Files.Size(backupDir + "/" + n)
			out = append(out, BackupInfo{File: n, Scope: m[1], Created: m[3], Size: size, Remote: sent[n], PrePush: pre[n]})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
		_, keyErr := backupKey(env, false)
		return map[string]any{"backups": out, "has_key": keyErr == nil}, nil
	},
}

func backupFile(raw json.RawMessage) (string, error) {
	var p backupParams
	if err := Decode(raw, &p); err != nil {
		return "", err
	}
	if p.Scope != "" || p.Engine != "" || p.Name != "" {
		return "", invalid("unexpected field")
	}
	if !backupNameRe.MatchString(p.File) {
		return "", invalid("that is not a backup file name")
	}
	return p.File, nil
}

// BackupVerify decrypts a whole backup and checks that it is intact.
var BackupVerify = &Def{
	Name: "backup.verify", MinRole: RoleOperator, Timeout: 30 * time.Minute, Target: backupTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		f, err := backupFile(raw)
		if err != nil {
			return nil, err
		}
		key, err := backupKey(env, false)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "there is no backup key"}
		}
		in, err := env.Files.Open(backupDir + "/" + f)
		if err != nil {
			return nil, invalid("no such backup")
		}
		defer in.Close()
		dec, err := backupcrypt.NewReader(in, key)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "this is not a readable backup"}
		}
		gz, err := gzip.NewReader(dec)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the backup is damaged or the key is wrong"}
		}
		n, err := io.Copy(io.Discard, gz)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the backup is damaged or the key is wrong"}
		}
		return map[string]any{"file": f, "ok": true, "bytes": n}, nil
	},
}

// BackupDelete removes one backup file.
var BackupDelete = &Def{
	Name: "backup.delete", MinRole: RoleAdmin, Sensitive: true, Timeout: 15 * time.Second, Target: backupTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		f, err := backupFile(raw)
		if err != nil {
			return nil, err
		}
		if !env.Files.Exists(backupDir + "/" + f) {
			return nil, invalid("no such backup")
		}
		if err := env.Files.Remove(backupDir + "/" + f); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the backup could not be deleted"}
		}
		return map[string]string{"file": f, "result": "deleted"}, nil
	},
}

// BackupKey shows the backup key. Without a copy of it, backups cannot be read
// after the server is lost, so the panel offers it here.
var BackupKey = &Def{
	Name: "backup.key", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		k, err := backupKey(env, true)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the backup key could not be read"}
		}
		return map[string]string{"key": base64.StdEncoding.EncodeToString(k)}, nil
	},
}
