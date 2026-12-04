package actions

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"josjis/internal/validate"
)

// One-way site file sync: a site's files are packed here and unpacked into a
// versioned, read-only copy on another server. Like a transfer, the panel
// carries the pack between the two agents in small pieces; unlike a transfer,
// nothing is turned into a live site. The copy sits in the agent's own folder
// (root only), one folder per release, with a "current" link, and every sync
// is checked with a hash of every file before it is switched in.
//
// The source reads the tree as the site's own user in a sandboxed unit (see
// streamSiteTree); the target unpacks with its own Go code under os.Root, so no
// member can leave the release folder: absolute names and ".." are refused,
// links and device files are not created, and the number of entries and bytes
// is limited.
const (
	syncOutDir = "/var/backups/josjis/sitesync" // packs on their way, on either side
	// The target's copies. A variable so tests can use a temporary folder.
	syncKeep    = 3
	syncMaxName = 4096
)

// Limits of one sync. Variables only so tests can lower them.
var (
	syncMaxEntries = 400000
	syncMaxFiles   = 200000
	syncMaxBytes   = int64(8) << 30 // unpacked
)

var syncRoot = "/var/lib/josjis-agent/sitesync"

// syncFree reports the free bytes under a folder; tests replace it.
var syncFree = func(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// syncUploadDirs are what "without uploads" leaves out.
var syncUploadDirs = []string{"./public/wp-content/uploads", "./public/uploads"}

type syncMeta struct {
	Domain  string `json:"domain"`
	Kind    string `json:"kind"`
	Uploads bool   `json:"uploads"`
	Size    int64  `json:"files_size"`
	SHA     string `json:"files_sha256"`
	Tree    string `json:"tree_sha256"`
	Count   int    `json:"count"`
	Bytes   int64  `json:"bytes"`
	Skipped int    `json:"skipped,omitempty"`
	// Live is, for a static or app site, the release its "current" link
	// pointed at ("releases/<id>"). The copy holds every kept release of the
	// site but no links, so without this it would not say which one was
	// served (seen on a real server).
	Live string `json:"live,omitempty"`
}

// syncLiveRe is the only form a live release may have.
var syncLiveRe = regexp.MustCompile(`^releases/(initial|[0-9]{8}-[0-9]{6})$`)

// SyncRelease is one kept copy on the target.
type SyncRelease struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
	Count   int    `json:"count"`
	Bytes   int64  `json:"bytes"`
	Tree    string `json:"tree_sha256"`
	Uploads bool   `json:"uploads"`
	Skipped int    `json:"skipped,omitempty"`
	Live    string `json:"live,omitempty"`
	Current bool   `json:"current"`
}

type syncReleaseFile struct {
	syncMeta
	Created  int64 `json:"created"`
	Verified bool  `json:"verified"`
}

type syncParams struct {
	Domain  string `json:"domain"`
	ID      string `json:"id"`
	Part    string `json:"part"`
	Offset  int64  `json:"offset"`
	Length  int    `json:"length"`
	Data    string `json:"data"`
	Uploads bool   `json:"uploads"`
}

func syncPartPath(id, part string) (string, error) {
	if !transferIDRe.MatchString(id) {
		return "", invalid("the transfer id is not valid")
	}
	switch part {
	case "files":
		return syncOutDir + "/" + id + ".files.tar.gz", nil
	case "meta":
		return syncOutDir + "/" + id + ".json", nil
	}
	return "", invalid("the part must be files or meta")
}

func syncTarget(raw json.RawMessage) string {
	var p syncParams
	if json.Unmarshal(raw, &p) != nil {
		return "invalid"
	}
	if p.Domain != "" && validate.Domain(p.Domain) == nil {
		return p.Domain
	}
	if transferIDRe.MatchString(p.ID) {
		return p.ID[:8]
	}
	return "invalid"
}

func discardSyncPack(env *Env, id string) {
	for _, part := range []string{"files", "meta"} {
		if p, err := syncPartPath(id, part); err == nil {
			_ = env.Files.Remove(p)
		}
	}
}

// ---- reading a tar: validation, the tree digest and (on the target) unpacking

type syncSummary struct {
	Count   int
	Bytes   int64
	Skipped int
	Tree    string
}

var errSyncTooBig = &Error{Code: CodeFailed, Message: "the site has too many files or is too large to sync (limits: 200,000 files, 8 GiB unpacked)"}

// safeSyncName cleans an archive member name. Absolute names, "..", empty
// parts, NUL and over-long names are refused; "./" is dropped. ok is false for
// the folder itself ("." or "./").
func safeSyncName(name string) (clean string, isRoot bool, err error) {
	if name == "" || len(name) > syncMaxName || strings.ContainsRune(name, 0) || strings.ContainsRune(name, '\\') {
		return "", false, errors.New("bad member name")
	}
	if strings.HasPrefix(name, "/") {
		return "", false, errors.New("absolute member name")
	}
	n := strings.TrimSuffix(strings.TrimPrefix(name, "./"), "/")
	if n == "" || n == "." {
		return "", true, nil
	}
	for _, part := range strings.Split(n, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return "", false, errors.New("unsafe member name")
		}
	}
	if path.Clean(n) != n {
		return "", false, errors.New("unsafe member name")
	}
	return n, false, nil
}

type treeDigest struct{ lines []string }

func (t *treeDigest) add(name, sum string, size int64) {
	t.lines = append(t.lines, fmt.Sprintf("%s\x00%s\x00%d\n", name, sum, size))
}
func (t *treeDigest) sum() string {
	sort.Strings(t.lines)
	h := sha256.New()
	for _, l := range t.lines {
		_, _ = io.WriteString(h, l)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// readSyncTar walks a tar. Without rt it only checks and hashes; with rt it
// also writes the files and folders under that root. Only regular files and
// folders are kept; links, devices and pipes are skipped and counted.
func readSyncTar(r io.Reader, rt *os.Root) (syncSummary, error) {
	var out syncSummary
	var dg treeDigest
	tr := tar.NewReader(r)
	entries := 0
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, &Error{Code: CodeFailed, Message: "the pack is damaged"}
		}
		if entries++; entries > syncMaxEntries {
			return out, errSyncTooBig
		}
		name, isRoot, nerr := safeSyncName(h.Name)
		if nerr != nil {
			return out, &Error{Code: CodeFailed, Message: "the pack holds a name that could leave the site's folder; nothing was changed"}
		}
		if isRoot {
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if rt != nil {
				if err := rt.MkdirAll(name, 0o755); err != nil {
					return out, &Error{Code: CodeFailed, Message: "a folder could not be created"}
				}
			}
		case tar.TypeReg:
			if seen[name] {
				return out, &Error{Code: CodeFailed, Message: "the pack names a file twice"}
			}
			seen[name] = true
			if out.Count++; out.Count > syncMaxFiles {
				return out, errSyncTooBig
			}
			if h.Size < 0 || out.Bytes+h.Size > syncMaxBytes {
				return out, errSyncTooBig
			}
			var w io.Writer = io.Discard
			var f *os.File
			if rt != nil {
				if dir := path.Dir(name); dir != "." {
					if err := rt.MkdirAll(dir, 0o755); err != nil {
						return out, &Error{Code: CodeFailed, Message: "a folder could not be created"}
					}
				}
				mode := os.FileMode(0o644)
				if h.Mode&0o111 != 0 {
					mode = 0o755
				}
				f, err = rt.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
				if err != nil {
					return out, &Error{Code: CodeFailed, Message: "a file could not be written"}
				}
				w = f
			}
			hh := sha256.New()
			n, err := io.Copy(io.MultiWriter(w, hh), io.LimitReader(tr, h.Size+1))
			if f != nil {
				if cerr := f.Close(); err == nil {
					err = cerr
				}
			}
			if err != nil || n != h.Size {
				return out, &Error{Code: CodeFailed, Message: "the pack is damaged"}
			}
			out.Bytes += n
			dg.add(name, hex.EncodeToString(hh.Sum(nil)), n)
		default:
			out.Skipped++
		}
	}
	// Read to the end, so a gzip layer under the tar checks its own checksum.
	if _, err := io.Copy(io.Discard, r); err != nil {
		return out, &Error{Code: CodeFailed, Message: "the pack is damaged"}
	}
	out.Tree = dg.sum()
	return out, nil
}

// digestTree hashes an unpacked release the same way, through os.Root, so a
// link inside it is never followed.
func digestTree(rt *os.Root) (syncSummary, error) {
	var out syncSummary
	var dg treeDigest
	fsys := rt.FS()
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return errors.New("not a regular file: " + p)
		}
		f, err := fsys.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		hh := sha256.New()
		n, err := io.Copy(hh, f)
		if err != nil {
			return err
		}
		out.Count++
		out.Bytes += n
		dg.add(p, hex.EncodeToString(hh.Sum(nil)), n)
		return nil
	})
	out.Tree = dg.sum()
	return out, err
}

// ---- the source: pack

// SiteSyncPack packs one site's files for syncing.
var SiteSyncPack = &Def{
	Name: "sitesync.pack", MinRole: RoleOperator, Timeout: 30 * time.Minute, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.ID != "" || p.Part != "" || p.Offset != 0 || p.Length != 0 || p.Data != "" || validate.Domain(p.Domain) != nil {
			return nil, invalid("give the site's domain, and whether to include uploads")
		}
		sr, ok := env.Run.(StreamRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "packing is not available here"}
		}
		site, err := siteByDomain(env, p.Domain)
		if err != nil || (site.Kind != "php" && site.Kind != "static" && site.Kind != "app") || !env.Files.Exists(webRoot+"/"+p.Domain) {
			return nil, invalid("only PHP, static and app sites can be synced")
		}
		if err := releaseModeRefusal(site, "Site sync"); err != nil {
			return nil, err
		}
		var idb [16]byte
		if _, err := rand.Read(idb[:]); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "no id could be made"}
		}
		id := hex.EncodeToString(idb[:])
		backupMu.Lock()
		defer backupMu.Unlock()
		if err := env.Files.MkdirAll(syncOutDir, 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the sync folder could not be created"}
		}
		if err := admitPack(env, syncOutDir, id); err != nil {
			return nil, err
		}
		if err := packRoom(syncOutDir, 0); err != nil {
			return nil, err
		}
		fail := func(e *Error) (any, error) {
			discardSyncPack(env, id)
			return nil, e
		}
		fp, _ := syncPartPath(id, "files")
		out, err := env.Files.Create(fp, 0o600)
		if err != nil {
			return fail(&Error{Code: CodeFailed, Message: "the pack could not be created"})
		}
		hw := &hashWriter{w: out, h: sha256.New(), limit: maxPackBytes, dir: syncOutDir}
		gz := gzip.NewWriter(hw)
		var exclude []string
		if !p.Uploads {
			exclude = syncUploadDirs
		}
		repairSiteTmp(env, site)
		sum, perr := packAndDigest(func(w io.Writer) error {
			return streamSiteTree(ctx, sr, site, w, true, exclude...)
		}, gz)
		if perr != nil {
			_ = out.Close()
			if hw.err != nil {
				return fail(hw.err)
			}
			var e *Error
			if errors.As(perr, &e) {
				return fail(e)
			}
			slog.Warn("a site could not be packed for sync", "site", p.Domain, "err", perr)
			return fail(&Error{Code: CodeFailed, Message: "the site's files could not be packed"})
		}
		if err := gz.Close(); err != nil {
			_ = out.Close()
			return fail(&Error{Code: CodeFailed, Message: "the site's files could not be packed"})
		}
		if err := out.Close(); err != nil || hw.n > maxPackBytes {
			return fail(&Error{Code: CodeFailed, Message: "the site is too large to sync this way (limit 1 GiB compressed)"})
		}
		meta := syncMeta{Domain: site.Domain, Kind: site.Kind, Uploads: p.Uploads, Size: hw.n, SHA: hex.EncodeToString(hw.h.Sum(nil)),
			Tree: sum.Tree, Count: sum.Count, Bytes: sum.Bytes, Skipped: sum.Skipped}
		if l, err := env.Files.Readlink(webRoot + "/" + p.Domain + "/current"); err == nil && syncLiveRe.MatchString(l) {
			meta.Live = l
		}
		mb, _ := json.Marshal(meta)
		mp, _ := syncPartPath(id, "meta")
		if err := env.Files.WriteAtomic(mp, mb, 0o600); err != nil {
			return fail(&Error{Code: CodeFailed, Message: "the pack could not be finished"})
		}
		return map[string]any{"id": id, "meta": meta}, nil
	},
}

// packAndDigest runs produce, which writes a tar, and passes it on to out
// while a second reader checks every member and hashes every file. A tar that
// fails the check (or is too big) fails the pack.
func packAndDigest(produce func(io.Writer) error, out io.Writer) (syncSummary, error) {
	pr, pw := io.Pipe()
	type result struct {
		sum syncSummary
		err error
	}
	ch := make(chan result, 1)
	go func() {
		sum, err := readSyncTar(pr, nil)
		_, _ = io.Copy(io.Discard, pr) // keep draining so the writer never blocks
		ch <- result{sum, err}
	}()
	perr := produce(io.MultiWriter(out, pw))
	_ = pw.Close()
	res := <-ch
	if res.err != nil {
		return res.sum, res.err
	}
	return res.sum, perr
}

// SiteSyncRead returns a piece of a part of a pack this server made.
var SiteSyncRead = &Def{
	Name: "sitesync.read", MinRole: RoleOperator, Timeout: 30 * time.Second, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Domain != "" || p.Data != "" || p.Uploads || p.Offset < 0 || p.Length < 1 || p.Length > maxChunkBytes {
			return nil, invalid("the request is not valid")
		}
		pp, err := syncPartPath(p.ID, p.Part)
		if err != nil {
			return nil, err
		}
		b, err := env.Files.ReadChunk(pp, p.Offset, p.Length)
		if err != nil {
			return nil, invalid("no such part")
		}
		return map[string]any{"data": base64.StdEncoding.EncodeToString(b), "eof": len(b) < p.Length}, nil
	},
}

// SiteSyncWrite appends a piece to a part, strictly in order.
var SiteSyncWrite = &Def{
	Name: "sitesync.write", MinRole: RoleOperator, Timeout: 30 * time.Second, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := DecodeLimit(raw, &p, fileParamsLimit); err != nil {
			return nil, err
		}
		if p.Domain != "" || p.Length != 0 || p.Uploads || p.Offset < 0 || p.Offset > maxPackBytes {
			return nil, invalid("the request is not valid")
		}
		pp, err := syncPartPath(p.ID, p.Part)
		if err != nil {
			return nil, err
		}
		data, derr := base64.StdEncoding.DecodeString(p.Data)
		if derr != nil || len(data) > maxChunkBytes || (p.Part == "meta" && (p.Offset != 0 || len(data) > 4096)) {
			return nil, invalid("the piece is damaged or too large")
		}
		if p.Offset == 0 {
			if err := env.Files.MkdirAll(syncOutDir, 0o700); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the sync folder could not be created"}
			}
			if err := admitPack(env, syncOutDir, p.ID); err != nil {
				return nil, err
			}
			_ = env.Files.Remove(pp)
		}
		if err := packRoom(syncOutDir, int64(len(data))); err != nil {
			return nil, err
		}
		if err := env.Files.Append(pp, data, p.Offset); err != nil {
			return nil, invalid("pieces must arrive in order")
		}
		return map[string]any{"size": p.Offset + int64(len(data))}, nil
	},
}

// SiteSyncDiscard removes a pack.
var SiteSyncDiscard = &Def{
	Name: "sitesync.discard", MinRole: RoleOperator, Timeout: 30 * time.Second, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !transferIDRe.MatchString(p.ID) || p.Domain != "" || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 || p.Uploads {
			return nil, invalid("give only the pack id")
		}
		discardSyncPack(env, p.ID)
		return map[string]string{"result": "discarded"}, nil
	},
}

// ---- the target: receive, list, drop

func syncDomainDir(domain string) string { return filepath.Join(syncRoot, domain) }

func syncNow(env *Env) time.Time {
	if env.Now != nil {
		return env.Now().UTC()
	}
	return time.Now().UTC()
}

// SiteSyncReceive checks a received pack, unpacks it into a new release of the
// site's copy, verifies every file against the hashes made at the source and
// switches the copy to it. A release that does not verify is deleted and the
// copy stays as it was.
var SiteSyncReceive = &Def{
	Name: "sitesync.receive", MinRole: RoleOperator, Timeout: 40 * time.Minute, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !transferIDRe.MatchString(p.ID) || validate.Domain(p.Domain) != nil || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 || p.Uploads {
			return nil, invalid("give the pack id and the site's domain")
		}
		defer discardSyncPack(env, p.ID)
		// Only sites an administrator said this server takes (or already holds a
		// copy of): an operator-level caller cannot fill the disk with copies of
		// any name it likes.
		syncMu.Lock()
		accepted := syncAccepts(env, p.Domain)
		syncMu.Unlock()
		if !accepted {
			return nil, invalid("this server has not been told to take copies of %s; set the sync up again from the panel (an administrator accepts it with a fresh code)", p.Domain)
		}
		mp, _ := syncPartPath(p.ID, "meta")
		mb, err := readBounded(env, mp, 1<<20)
		if err != nil {
			return nil, invalid("that pack has not arrived")
		}
		var meta syncMeta
		if json.Unmarshal(mb, &meta) != nil || meta.Domain != p.Domain || validate.Domain(meta.Domain) != nil ||
			(meta.Kind != "php" && meta.Kind != "static" && meta.Kind != "app") || meta.Count < 0 || meta.Bytes < 0 || len(meta.Tree) != 64 ||
			(meta.Live != "" && !syncLiveRe.MatchString(meta.Live)) {
			return nil, invalid("the pack does not match this site")
		}
		fp, _ := syncPartPath(p.ID, "files")
		if sum, n, err := sha256File(env, fp); err != nil || sum != meta.SHA || n != meta.Size {
			return nil, &Error{Code: CodeFailed, Message: "the files did not arrive intact; nothing was changed"}
		}
		syncMu.Lock()
		defer syncMu.Unlock()
		// The disk must hold the new release next to the kept ones.
		if err := os.MkdirAll(filepath.Join(syncDomainDir(meta.Domain), "releases"), 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the copy's folder could not be created"}
		}
		if free, err := syncFree(syncRoot); err == nil && uint64(meta.Bytes)+(1<<30) > free {
			return nil, &Error{Code: CodeFailed, Message: "there is not enough free disk space for this copy"}
		}
		// First pass: check every member and the digest, writing nothing.
		open := func() (io.ReadCloser, error) {
			in, err := env.Files.Open(fp)
			if err != nil {
				return nil, err
			}
			gz, err := gzip.NewReader(in)
			if err != nil {
				in.Close()
				return nil, err
			}
			return &gzCloser{gz, in}, nil
		}
		rd, err := open()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the pack is damaged"}
		}
		sum, err := readSyncTar(rd, nil)
		rd.Close()
		if err != nil {
			return nil, err
		}
		if sum.Tree != meta.Tree || sum.Count != meta.Count || sum.Bytes != meta.Bytes {
			return nil, &Error{Code: CodeFailed, Message: "the pack does not match the hashes made at the source; nothing was changed"}
		}
		// Second pass: unpack into a new release folder.
		rel := syncNow(env).Format("20060102-150405")
		relDir := filepath.Join(syncDomainDir(meta.Domain), "releases", rel)
		if _, err := os.Lstat(relDir); err == nil {
			return nil, invalid("a copy with this time already exists; try again")
		}
		clean := func() {
			_ = os.RemoveAll(relDir)
			_ = os.Remove(relDir + ".json")
		}
		if err := os.Mkdir(relDir, 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the copy's folder could not be created"}
		}
		rt, err := os.OpenRoot(relDir)
		if err != nil {
			clean()
			return nil, &Error{Code: CodeFailed, Message: "the copy's folder could not be opened"}
		}
		defer rt.Close()
		if rd, err = open(); err != nil {
			clean()
			return nil, &Error{Code: CodeFailed, Message: "the pack is damaged"}
		}
		_, err = readSyncTar(rd, rt)
		rd.Close()
		if err != nil {
			clean()
			return nil, err
		}
		// Verification: what is on disk must hash to what the source sent.
		got, err := digestTree(rt)
		if err != nil || got.Tree != meta.Tree || got.Count != meta.Count || got.Bytes != meta.Bytes {
			clean()
			return nil, &Error{Code: CodeFailed, Message: "the unpacked copy did not verify against the source's hashes; the new copy was deleted and the current one kept"}
		}
		rec, _ := json.Marshal(syncReleaseFile{syncMeta: meta, Created: syncNow(env).Unix(), Verified: true})
		if err := os.WriteFile(relDir+".json", rec, 0o600); err != nil {
			clean()
			return nil, &Error{Code: CodeFailed, Message: "the copy could not be recorded"}
		}
		// Switch "current" atomically.
		link := filepath.Join(syncDomainDir(meta.Domain), "current")
		tmp := link + ".new"
		_ = os.Remove(tmp)
		if err := os.Symlink("releases/"+rel, tmp); err != nil {
			clean()
			return nil, &Error{Code: CodeFailed, Message: "the copy could not be switched to the new release"}
		}
		if err := os.Rename(tmp, link); err != nil {
			_ = os.Remove(tmp)
			clean()
			return nil, &Error{Code: CodeFailed, Message: "the copy could not be switched to the new release"}
		}
		pruneSyncReleases(meta.Domain, rel)
		return map[string]any{"domain": meta.Domain, "release": rel, "verified": true, "files": got.Count, "bytes": got.Bytes, "tree_sha256": got.Tree, "skipped": meta.Skipped, "uploads": meta.Uploads}, nil
	},
}

type gzCloser struct {
	*gzip.Reader
	f io.Closer
}

func (g *gzCloser) Close() error { _ = g.Reader.Close(); return g.f.Close() }

var syncMu sync.Mutex

func syncReleaseIDs(domain string) []string {
	ents, _ := os.ReadDir(filepath.Join(syncDomainDir(domain), "releases"))
	var ids []string
	for _, e := range ents {
		if e.IsDir() && releaseIDRe.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	return ids
}

func pruneSyncReleases(domain, live string) {
	for i, id := range syncReleaseIDs(domain) {
		if i < syncKeep || id == live {
			continue
		}
		_ = os.RemoveAll(filepath.Join(syncDomainDir(domain), "releases", id))
		_ = os.Remove(filepath.Join(syncDomainDir(domain), "releases", id+".json"))
	}
}

// SiteSyncList lists the copies kept on this server.
var SiteSyncList = &Def{
	Name: "sitesync.list", MinRole: RoleOperator, Timeout: 20 * time.Second, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.ID != "" || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 || p.Uploads || (p.Domain != "" && validate.Domain(p.Domain) != nil) {
			return nil, invalid("give nothing, or the site's domain")
		}
		var domains []string
		if p.Domain != "" {
			domains = []string{p.Domain}
		} else {
			ents, _ := os.ReadDir(syncRoot)
			for _, e := range ents {
				if e.IsDir() && validate.Domain(e.Name()) == nil {
					domains = append(domains, e.Name())
				}
			}
		}
		type copyInfo struct {
			Domain   string        `json:"domain"`
			Current  string        `json:"current"`
			Releases []SyncRelease `json:"releases"`
		}
		out := []copyInfo{}
		for _, d := range domains {
			cur := ""
			if l, err := os.Readlink(filepath.Join(syncDomainDir(d), "current")); err == nil {
				cur = strings.TrimPrefix(l, "releases/")
			}
			ci := copyInfo{Domain: d, Current: cur, Releases: []SyncRelease{}}
			for _, id := range syncReleaseIDs(d) {
				b, err := os.ReadFile(filepath.Join(syncDomainDir(d), "releases", id+".json"))
				if err != nil {
					continue
				}
				var rf syncReleaseFile
				if json.Unmarshal(b, &rf) != nil || !rf.Verified {
					continue
				}
				ci.Releases = append(ci.Releases, SyncRelease{ID: id, Created: rf.Created, Count: rf.Count, Bytes: rf.Bytes, Tree: rf.Tree, Uploads: rf.Uploads, Skipped: rf.Skipped, Live: rf.Live, Current: id == cur})
			}
			if len(ci.Releases) > 0 || p.Domain != "" {
				out = append(out, ci)
			}
		}
		return map[string]any{"copies": out}, nil
	},
}

// SiteSyncDrop deletes this server's copy of a site, every release.
var SiteSyncDrop = &Def{
	Name: "sitesync.drop", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute, Target: syncTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p syncParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || p.ID != "" || p.Part != "" || p.Data != "" || p.Offset != 0 || p.Length != 0 || p.Uploads {
			return nil, invalid("give only the site's domain")
		}
		syncMu.Lock()
		defer syncMu.Unlock()
		// The domain is no longer taken, whether or not a copy was here.
		acc := loadSyncAccepted(env)
		wasAccepted := acc[p.Domain]
		if wasAccepted {
			delete(acc, p.Domain)
			if err := saveSyncAccepted(env, acc); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the list of accepted sites could not be written"}
			}
		}
		dir := syncDomainDir(p.Domain)
		if _, err := os.Lstat(dir); err != nil {
			if wasAccepted {
				return map[string]string{"domain": p.Domain, "result": "no longer accepted"}, nil
			}
			return nil, invalid("there is no copy of that site here")
		}
		if err := os.RemoveAll(dir); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the copy could not be deleted"}
		}
		return map[string]string{"domain": p.Domain, "result": "deleted"}, nil
	},
}

func init() {
	RegisterDefs(SiteSyncPack, SiteSyncRead, SiteSyncWrite, SiteSyncDiscard, SiteSyncReceive, SiteSyncList, SiteSyncDrop)
}
