package actions

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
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
var backupNameRe = regexp.MustCompile(`^(sites|site-[a-z0-9][a-z0-9.-]{2,252}|db-(mariadb|postgresql)-[a-z][a-z0-9_]{1,31})-([0-9]{8}-[0-9]{6})\.(tar|sql)\.gz\.jjbk$`)

var backupMu sync.Mutex

// BackupInfo describes one backup file.
type BackupInfo struct {
	File    string `json:"file"`
	Scope   string `json:"scope"` // "sites" or "db-mariadb-shop"
	Created string `json:"created"`
	Size    int64  `json:"size"`
	// Remote says the backup has been copied to the remote storage.
	Remote bool `json:"remote,omitempty"`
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
	var mine []string
	for _, n := range names {
		if m := backupNameRe.FindStringSubmatch(n); m != nil && m[1] == scope {
			mine = append(mine, n)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(mine)))
	for i, n := range mine {
		if i >= keepBackups {
			_ = env.Files.Remove(backupDir + "/" + n)
		}
	}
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
		produce = func(w io.Writer) error {
			return sr.RunStream(ctx, tarBinary, w, "--create", "--file", "-", "--exclude=.josjis-tmp", "--warning=no-file-changed", "-C", webRoot, ".")
		}
	case "site":
		if p.Engine != "" || validate.Domain(p.Name) != nil {
			return nil, invalid("give the site's domain as the name")
		}
		if !env.Files.Exists(webRoot + "/" + p.Name) {
			return nil, invalid("no such site")
		}
		scope, ext = "site-"+p.Name, "tar"
		dir := webRoot + "/" + p.Name
		produce = func(w io.Writer) error {
			return sr.RunStream(ctx, tarBinary, w, "--create", "--file", "-", "--exclude=.josjis-tmp", "--exclude=./acme", "--warning=no-file-changed", "-C", dir, ".")
		}
	case "database":
		dp := dbParams{Engine: p.Engine, Name: p.Name}
		if err := dp.validate(); err != nil {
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
		if p.Engine == "mariadb" {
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
		for _, n := range names {
			m := backupNameRe.FindStringSubmatch(n)
			if m == nil {
				continue
			}
			size, _ := env.Files.Size(backupDir + "/" + n)
			out = append(out, BackupInfo{File: n, Scope: m[1], Created: m[3], Size: size, Remote: sent[n]})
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
