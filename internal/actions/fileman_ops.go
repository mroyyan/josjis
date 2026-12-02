package actions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"regexp"
	"strconv"
	"time"

	"josjis/internal/validate"
)

// The file manager's operations beyond reading and writing one file: copy
// (which with rename also gives cut and paste), permissions, zip, unpacking and
// download. They run through the same confined folder handle as the others.

var modeRe = regexp.MustCompile(`^[0-7]{3}$`)

// parseMode turns "644" into permission bits. Only the nine rwx bits are
// accepted, and not world-writable: a site's files are never open to every
// user of the server.
func parseMode(s string) (fs.FileMode, error) {
	if !modeRe.MatchString(s) {
		return 0, invalid("the permissions are three octal digits, such as 644")
	}
	v, _ := strconv.ParseUint(s, 8, 32)
	if v&0o002 != 0 {
		return 0, invalid("files that every user of the server can change are not allowed")
	}
	return fs.FileMode(v), nil
}

// fmOwnerOf is fmOwner with the checks every writing operation needs.
func fmWriter(ctx context.Context, env *Env, site Site) (Owner, func(string) error, error) {
	uid, gid, fm, dm, err := fmOwner(ctx, env, site)
	if err != nil {
		return Owner{}, nil, err
	}
	return Owner{UID: uid, GID: gid, FileMode: fm, DirMode: dm}, func(rel string) error { return canWrite(site, rel) }, nil
}

// FMCopy copies a file or folder to a new path.
var FMCopy = &Def{
	Name: "fm.copy", MinRole: RoleAdmin, Sensitive: true, Timeout: 5 * time.Minute, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.To == "" || p.extra() || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite {
			return nil, invalid("a new path is required and nothing else")
		}
		own, allow, err := fmWriter(ctx, env, site)
		if err != nil {
			return nil, err
		}
		st, err := root.Copy(p.Path, p.To, own, allow)
		if err != nil {
			return nil, fmFail(err)
		}
		return map[string]any{"from": p.Path, "to": p.To, "stats": st}, nil
	},
}

// FMChmod changes the permissions of a file or folder.
var FMChmod = &Def{
	Name: "fm.chmod", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.To != "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite || len(p.Paths) > 0 || p.Offset != 0 || p.Length != 0 {
			return nil, invalid("unexpected field")
		}
		mode, err := parseMode(p.Mode)
		if err != nil {
			return nil, err
		}
		if err := canWrite(site, p.Path); err != nil {
			return nil, err
		}
		if err := root.Chmod(p.Path, mode); err != nil {
			return nil, fmFail(err)
		}
		return map[string]string{"path": p.Path, "mode": p.Mode}, nil
	},
}

// FMZip packs files and folders into a new .zip inside the site folder.
var FMZip = &Def{
	Name: "fm.zip", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes*4, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		// Path is the zip to make; Paths are what goes into it.
		if len(p.Paths) == 0 || len(p.Paths) > 200 || p.To != "" || p.Mode != "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite || p.Offset != 0 || p.Length != 0 {
			return nil, invalid("name the zip and between 1 and 200 things to put in it")
		}
		seen := map[string]bool{}
		for _, s := range p.Paths {
			if validate.RelPath(s) != nil || seen[s] {
				return nil, invalid("a path to pack is not valid or is listed twice")
			}
			seen[s] = true
		}
		own, allow, err := fmWriter(ctx, env, site)
		if err != nil {
			return nil, err
		}
		st, err := root.Zip(p.Paths, p.Path, own, allow)
		if err != nil {
			return nil, fmFail(err)
		}
		return map[string]any{"path": p.Path, "stats": st}, nil
	},
}

// FMExtract unpacks a .zip, .tar, .tar.gz or .tgz into a folder.
var FMExtract = &Def{
	Name: "fm.extract", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, site, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.extra() || p.Content != "" || p.Data != "" || p.Recursive {
			return nil, invalid("unexpected field")
		}
		own, allow, err := fmWriter(ctx, env, site)
		if err != nil {
			return nil, err
		}
		st, err := root.Extract(p.Path, p.To, own, p.Overwrite, allow)
		if err != nil {
			return nil, fmFail(err)
		}
		return map[string]any{"archive": p.Path, "to": p.To, "stats": st}, nil
	},
}

// DownloadChunk is how much of a file one download request carries.
const DownloadChunk = 192 * 1024

// FMDownload returns a piece of a file of any kind, for downloading. Like
// reading, it can reveal secrets, so it needs a fresh second factor.
var FMDownload = &Def{
	Name: "fm.download", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: fmTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fmParams
		root, _, err := fmOpen(env, raw, &p, MaxParamsBytes, false)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if p.To != "" || p.Content != "" || p.Data != "" || p.Recursive || p.Overwrite || len(p.Paths) > 0 || p.Mode != "" {
			return nil, invalid("unexpected field")
		}
		if p.Offset < 0 || p.Length < 1 || p.Length > DownloadChunk {
			return nil, invalid("the length must be between 1 and %d", DownloadChunk)
		}
		b, size, err := root.ReadAt(p.Path, p.Offset, p.Length)
		if err != nil {
			return nil, fmFail(err)
		}
		return map[string]any{"size": size, "data": base64.StdEncoding.EncodeToString(b), "eof": p.Offset+int64(len(b)) >= size}, nil
	},
}
