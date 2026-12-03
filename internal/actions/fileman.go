package actions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"josjis/internal/validate"
)

const (
	// MaxFileBytes is the largest file the file manager reads, writes or uploads.
	MaxFileBytes = 256 * 1024
	// fileParamsLimit leaves room for base64 and JSON around MaxFileBytes.
	fileParamsLimit = 400 * 1024
	maxListEntries  = 1000
)

type fmParams struct {
	Domain    string `json:"domain"`
	Path      string `json:"path"`
	To        string `json:"to"`
	Content   string `json:"content"`
	Data      string `json:"data"`
	Recursive bool   `json:"recursive"`
	Overwrite bool   `json:"overwrite"`
	// For copy, chmod, zip, extract and download.
	Paths  []string `json:"paths"`
	Mode   string   `json:"mode"`
	Offset int64    `json:"offset"`
	Length int64    `json:"length"`
}

// extra reports a field that only the newer actions use.
func (p fmParams) extra() bool {
	return len(p.Paths) > 0 || p.Mode != "" || p.Offset != 0 || p.Length != 0
}

func fmTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
		Path   string `json:"path"`
	}
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	if p.Path != "" && validate.RelPath(p.Path) != nil {
		return p.Domain + ":?"
	}
	return p.Domain + ":" + p.Path
}

func (e *Env) siteFiles() SiteFiles {
	if e.Sites != nil {
		return e.Sites
	}
	return OSSiteFiles{}
}

// fmOpen validates the common parameters and opens the site's public folder.
// fmDir is the folder the file manager works in: a PHP site's public folder,
// or the release a static site is serving now.
//
// A PHP site in release mode is opened at its own folder: its code is in
// releases/ (root's, read-only here) and what may change is in data/.
func fmDir(s Site) string {
	if s.Kind == "php" && s.Releases {
		return webRoot + "/" + s.Domain
	}
	if s.Kind == "static" {
		return webRoot + "/" + s.Domain + "/current"
	}
	return webRoot + "/" + s.Domain + "/public"
}

func fmOpen(env *Env, raw json.RawMessage, p *fmParams, limit int, allowEmptyPath bool) (SiteRoot, Site, error) {
	if err := DecodeLimit(raw, p, limit); err != nil {
		return nil, Site{}, err
	}
	if validate.Domain(p.Domain) != nil {
		return nil, Site{}, invalid("the domain is not valid")
	}
	if !(allowEmptyPath && p.Path == "") && validate.RelPath(p.Path) != nil {
		return nil, Site{}, invalid("the path is not valid")
	}
	if p.To != "" && validate.RelPath(p.To) != nil {
		return nil, Site{}, invalid("the new path is not valid")
	}
	sitesMu.Lock()
	list, err := loadSites(env)
	sitesMu.Unlock()
	if err != nil {
		return nil, Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	var site Site
	found := false
	for _, s := range list {
		if s.Domain == p.Domain && (s.Kind == "php" || s.Kind == "static") {
			site, found = s, true
		}
	}
	if !found {
		return nil, Site{}, invalid("the file manager is for PHP and static sites the panel manages")
	}
	root, err := env.siteFiles().OpenRoot(fmDir(site))
	if err != nil {
		return nil, Site{}, &Error{Code: CodeFailed, Message: "the site folder could not be opened"}
	}
	return root, site, nil
}

func fmFail(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return invalid("no such file or folder")
	case errors.Is(err, ErrNotRegular):
		return invalid("that is not a regular file")
	case errors.Is(err, ErrTooBig):
		return invalid("the file is larger than %d KB", MaxFileBytes/1024)
	case errors.Is(err, ErrExists):
		return invalid("something with that name already exists")
	}
	// Includes an attempt to leave the folder: the details stay in the journal.
	return &Error{Code: CodeFailed, Message: "the operation was refused or failed"}
}

// canWrite applies the site's code mode: with read-only code, only the
// folders WordPress itself writes to may change.
func canWrite(site Site, rel string) error {
	base := rel
	if i := strings.IndexByte(base, '/'); i >= 0 {
		base = base[:i]
	}
	if rel == readOnlyMarker || strings.HasSuffix(rel, "/"+readOnlyMarker) {
		return invalid("that file belongs to the panel")
	}
	if site.Kind == "php" && site.Releases {
		if strings.HasPrefix(rel, "data/") && rel != "data/" {
			return nil
		}
		return invalid("code comes from deploys: in a site in release mode only data/ can be changed (releases are read-only)")
	}
	if !site.ReadOnlyCode {
		return nil
	}
	for _, ok := range []string{"wp-content/uploads/", "wp-content/cache/", "wp-content/upgrade/"} {
		if strings.HasPrefix(rel, ok) {
			return nil
		}
	}
	return invalid("this site's code is read-only; switch it to writable on the protection page to change files here")
}

// fmOwner decides who owns what the file manager creates. A PHP site's files
// belong to its own user. A static site has no user: its files stay owned by
// root and readable by the web server (-1 means "do not change the owner").
func fmOwner(ctx context.Context, env *Env, site Site) (uid, gid int, fileMode, dirMode fs.FileMode, err error) {
	if site.Kind == "static" {
		return -1, -1, 0o644, 0o755, nil
	}
	domain := site.Domain
	ws, err := activeServer(ctx, env)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	uid, _, err = lookupUser(env, siteUser(domain))
	if err != nil {
		return 0, 0, 0, 0, invalid("the site has no user yet")
	}
	_, gid, err = lookupUser(env, ws.User())
	if err != nil {
		return 0, 0, 0, 0, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	return uid, gid, 0o640, 0o750, nil
}

// FMList lists a folder of a PHP site.
var FMList = &Def{
	Name: "fm.list", MinRole: RoleAdmin, Timeout: 20 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, _, err := fmOpen(env, raw, &p, MaxParamsBytes, true)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To != "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite {
			return nil, invalid("unexpected field")
		}
		entries, trunc, err := root.List(p.Path, maxListEntries)
		if err != nil {
			return nil, fmFail(err)
		}
		if entries == nil {
			entries = []FileEntry{}
		}
		return map[string]any{"path": p.Path, "entries": entries, "truncated": trunc}, nil
	},
}

// FMRead returns a text file. Reading can reveal secrets (wp-config.php), so
// it needs a fresh second factor like revealing an environment value.
var FMRead = &Def{
	Name: "fm.read", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, _, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To != "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite {
			return nil, invalid("unexpected field")
		}
		b, size, err := root.Read(p.Path, MaxFileBytes)
		if err != nil {
			return nil, fmFail(err)
		}
		if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
			return nil, invalid("this is not a text file")
		}
		return map[string]any{"path": p.Path, "size": size, "content": string(b)}, nil
	},
}

// FMWrite saves a text file.
var FMWrite = &Def{
	Name: "fm.write", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, fileParamsLimit, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To != "" || p.Data != "" || p.Recursive {
			return nil, invalid("unexpected field")
		}
		if len(p.Content) > MaxFileBytes || !utf8.ValidString(p.Content) {
			return nil, invalid("the text is too large or not valid UTF-8")
		}
		if err := canWrite(site, p.Path); err != nil {
			return nil, err
		}
		uid, gid, fmode, _, err := fmOwner(ctx, env, site)
		if err != nil {
			return nil, err
		}
		if err := root.Write(p.Path, []byte(p.Content), uid, gid, fmode, p.Overwrite); err != nil {
			return nil, fmFail(err)
		}
		return map[string]any{"path": p.Path, "size": len(p.Content)}, nil
	},
}

// FMUpload stores a small binary file.
var FMUpload = &Def{
	Name: "fm.upload", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, fileParamsLimit, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To != "" || p.Content != "" || p.Recursive {
			return nil, invalid("unexpected field")
		}
		data, derr := base64.StdEncoding.DecodeString(p.Data)
		if derr != nil || len(data) == 0 || len(data) > MaxFileBytes {
			return nil, invalid("the file is empty, damaged or larger than %d KB", MaxFileBytes/1024)
		}
		if err := canWrite(site, p.Path); err != nil {
			return nil, err
		}
		uid, gid, fmode, _, err := fmOwner(ctx, env, site)
		if err != nil {
			return nil, err
		}
		if err := root.Write(p.Path, data, uid, gid, fmode, p.Overwrite); err != nil {
			return nil, fmFail(err)
		}
		return map[string]any{"path": p.Path, "size": len(data)}, nil
	},
}

// FMMkdir creates a folder.
var FMMkdir = &Def{
	Name: "fm.mkdir", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To != "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite {
			return nil, invalid("unexpected field")
		}
		if err := canWrite(site, p.Path); err != nil {
			return nil, err
		}
		uid, gid, _, dmode, err := fmOwner(ctx, env, site)
		if err != nil {
			return nil, err
		}
		if err := root.Mkdir(p.Path, uid, gid, dmode); err != nil {
			return nil, fmFail(err)
		}
		return map[string]string{"path": p.Path, "result": "created"}, nil
	},
}

// FMDelete removes a file or a folder.
var FMDelete = &Def{
	Name: "fm.delete", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To != "" || p.Content != "" || p.Data != "" || p.Overwrite {
			return nil, invalid("unexpected field")
		}
		if err := canWrite(site, p.Path); err != nil {
			return nil, err
		}
		if err := root.Remove(p.Path, p.Recursive); err != nil {
			return nil, fmFail(err)
		}
		return map[string]string{"path": p.Path, "result": "deleted"}, nil
	},
}

// FMRename moves or renames inside the site folder.
var FMRename = &Def{
	Name: "fm.rename", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.To == "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite {
			return nil, invalid("a new path is required and nothing else")
		}
		if err := canWrite(site, p.Path); err != nil {
			return nil, err
		}
		if err := canWrite(site, p.To); err != nil {
			return nil, err
		}
		if err := root.Rename(p.Path, p.To); err != nil {
			return nil, fmFail(err)
		}
		return map[string]string{"from": p.Path, "to": p.To}, nil
	},
}
