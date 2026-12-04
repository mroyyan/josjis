package actions

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"josjis/internal/validate"
)

// Deploying a build made elsewhere (docs/artifact-deploy-design.md).
//
// CI offers a finished .tar.gz to the panel with an artifact key; the panel
// checks it and keeps it, inert, in its own folder. Nothing runs and nothing is
// unpacked until an administrator activates it with a fresh second factor: then
// this action copies it into the agent's own folder (hashing while it copies,
// so what is unpacked is exactly what the administrator was shown), checks every
// member again, unpacks it as root under os.Root into a new release with the
// same rules as a site file sync (readSyncTar), verifies the unpacked tree, and
// switches the site's "current" link as a Git deploy does. The old release stays
// for deploy.rollback.

// Where an uploaded artifact waits (the panel writes it, the agent only reads
// it) and where the agent keeps its private copy while unpacking. Variables so
// tests can use temporary folders.
var (
	artifactStageDir = "/var/lib/josjis/artifacts"
	artifactCopyDir  = "/var/lib/josjis-agent/artifacts"
)

// ArtifactMaxUpload is the size cap of an uploaded archive unless the panel is
// started with another one.
const ArtifactMaxUpload = int64(256) << 20

// artifactHardMax is the largest archive the agent will copy, whatever the panel was told.
const artifactHardMax = int64(2) << 30

// Limits of one artifact once unpacked. Variables so tests can lower them.
var (
	artifactMaxBytes   = int64(2) << 30
	artifactMaxFiles   = 100000
	artifactMaxEntries = 150000
)

// ArtifactSHARe is the form of the hash an artifact is named by.
var ArtifactSHARe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ArtifactSummary is what a check of an archive found.
type ArtifactSummary struct {
	Files int    `json:"files"`
	Dirs  int    `json:"dirs"`
	Bytes int64  `json:"bytes"`
	Tree  string `json:"tree_sha256"`
}

var (
	errArtifactNotGzip = &Error{Code: CodeFailed, Message: "the file is not a gzip-compressed tar archive"}
	errArtifactDamaged = &Error{Code: CodeFailed, Message: "the archive is damaged"}
	errArtifactBig     = &Error{Code: CodeFailed, Message: "the archive unpacks to more than the limits allow (2 GiB, 100,000 files)"}
)

// capReader fails once more than n bytes have been read: a tar bomb stops here.
type capReader struct {
	r io.Reader
	n int64
}

var errCapped = errors.New("too much data")

func (c *capReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, errCapped
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	return n, err
}

// ScanArtifact checks a .tar.gz without unpacking or writing anything. It is
// stricter than the unpacker: an archive that holds a link, a device file, a
// pipe, an absolute name, "..", a name given twice or no file at all is refused
// as a whole, and the unpacked size is capped while it is decompressed (a few
// kilobytes of gzip can stand for gigabytes). The panel runs it when a build is
// offered, the agent again before activating.
func ScanArtifact(r io.Reader) (ArtifactSummary, error) {
	var out ArtifactSummary
	gz, err := gzip.NewReader(r)
	if err != nil {
		return out, errArtifactNotGzip
	}
	defer gz.Close()
	capped := &capReader{r: gz, n: artifactMaxBytes + 64<<20} // the cap on file bytes plus tar framing
	tr := tar.NewReader(capped)
	var dg treeDigest
	kinds := map[string]bool{} // name -> is a folder
	entries := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, errCapped) {
				return out, errArtifactBig
			}
			return out, errArtifactDamaged
		}
		if entries++; entries > artifactMaxEntries {
			return out, errArtifactBig
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // git archive writes one: only the commit id
		}
		name, isRoot, nerr := safeSyncName(h.Name)
		if nerr != nil {
			return out, &Error{Code: CodeFailed, Message: "the archive holds a name that could leave the site's folder (absolute, \"..\" or unusual characters); it was refused"}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if isRoot {
				continue
			}
			if isDir, seen := kinds[name]; seen && !isDir {
				return out, &Error{Code: CodeFailed, Message: "the archive names " + safeShow(name) + " as both a file and a folder"}
			}
			if _, seen := kinds[name]; !seen {
				out.Dirs++
			}
			kinds[name] = true
		case tar.TypeReg:
			if isRoot {
				return out, &Error{Code: CodeFailed, Message: "the archive has a file with no name"}
			}
			if _, seen := kinds[name]; seen {
				return out, &Error{Code: CodeFailed, Message: "the archive names " + safeShow(name) + " twice"}
			}
			kinds[name] = false
			if out.Files++; out.Files > artifactMaxFiles {
				return out, errArtifactBig
			}
			if h.Size < 0 || out.Bytes+h.Size > artifactMaxBytes {
				return out, errArtifactBig
			}
			hh := sha256.New()
			n, err := io.Copy(hh, tr)
			if err != nil {
				if errors.Is(err, errCapped) {
					return out, errArtifactBig
				}
				return out, errArtifactDamaged
			}
			if n != h.Size {
				return out, errArtifactDamaged
			}
			out.Bytes += n
			dg.add(name, hex.EncodeToString(hh.Sum(nil)), n)
		default:
			return out, &Error{Code: CodeFailed, Message: "the archive holds a link, device file or pipe (" + safeShow(h.Name) + "); an artifact may hold only files and folders"}
		}
	}
	// Read the gzip layer to its end so its own checksum is checked.
	if _, err := io.Copy(io.Discard, capped); err != nil {
		if errors.Is(err, errCapped) {
			return out, errArtifactBig
		}
		return out, errArtifactDamaged
	}
	if out.Files == 0 {
		return out, &Error{Code: CodeFailed, Message: "the archive holds no files"}
	}
	out.Tree = dg.sum()
	return out, nil
}

// safeShow makes a member name fit to put in a message: printable, short.
func safeShow(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			r = '?'
		}
		b.WriteRune(r)
		if b.Len() > 60 {
			b.WriteString("...")
			break
		}
	}
	return b.String()
}

// unpackArtifact unpacks a checked archive into dest (an existing, empty
// folder) under os.Root and verifies the result against the scan. It is a
// variable so the tests of the surrounding steps can use an in-memory file
// system; the real one is exercised on temporary folders.
var unpackArtifact = unpackArtifactReal

func unpackArtifactReal(archive, dest string, want ArtifactSummary) error {
	rt, err := os.OpenRoot(dest)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the release folder could not be opened"}
	}
	defer rt.Close()
	f, err := os.Open(archive)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the archive could not be read"}
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return errArtifactNotGzip
	}
	defer gz.Close()
	sum, err := readSyncTar(&capReader{r: gz, n: artifactMaxBytes + 64<<20}, rt)
	if err != nil {
		return err
	}
	if sum.Tree != want.Tree || sum.Count != want.Files || sum.Bytes != want.Bytes {
		return &Error{Code: CodeFailed, Message: "the archive changed while it was unpacked; nothing was switched"}
	}
	got, err := digestTree(rt)
	if err != nil || got.Tree != want.Tree || got.Count != want.Files || got.Bytes != want.Bytes {
		return &Error{Code: CodeFailed, Message: "the unpacked release did not verify against the archive; it was deleted and the site kept"}
	}
	return nil
}

// artifactPath is where the panel keeps a waiting artifact.
func artifactPath(domain, sha string) string {
	return filepath.Join(artifactStageDir, domain, sha+".tar.gz")
}

// copyArtifact copies a waiting artifact into the agent's folder, hashing as it
// goes. The source is opened without following links and must be a regular file
// of the allowed size; the copy is what gets unpacked, so the panel cannot swap
// the file between the check and the unpacking.
func copyArtifact(domain, sha string) (string, error) {
	src := artifactPath(domain, sha)
	fd, err := syscall.Open(src, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", invalid("no waiting artifact with that hash for this site")
	}
	in := os.NewFile(uintptr(fd), src)
	defer in.Close()
	st, err := in.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > artifactHardMax {
		return "", invalid("the waiting artifact is not a regular file of an allowed size")
	}
	if err := os.MkdirAll(artifactCopyDir, 0o700); err != nil {
		return "", &Error{Code: CodeFailed, Message: "the agent's artifact folder could not be created"}
	}
	dst := filepath.Join(artifactCopyDir, sha+".tar.gz")
	_ = os.Remove(dst)
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", &Error{Code: CodeFailed, Message: "the artifact could not be copied"}
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, st.Size()+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil || n != st.Size() {
		_ = os.Remove(dst)
		return "", &Error{Code: CodeFailed, Message: "the artifact could not be copied"}
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		_ = os.Remove(dst)
		return "", &Error{Code: CodeFailed, Message: "the waiting file does not match its hash; nothing was changed"}
	}
	return dst, nil
}

var artifactMu sync.Mutex

// artifactRelease is the shared core of activating an artifact, for a site's
// own activation and for a preview: copy, scan, unpack into a new release,
// check an app's entry file, record, switch, prune, restart. srcDomain is the
// site whose folder holds the waiting artifact, site the site that gets the
// release. On any failure the new release is removed and the old one stays.
func artifactRelease(ctx context.Context, env *Env, srcDomain, sha string, site Site, branch string, prepare bool) (map[string]any, error) {
	artifactMu.Lock()
	defer artifactMu.Unlock()
	base := webRoot + "/" + site.Domain
	if prepare {
		if err := preparedRoom(env, site); err != nil {
			return nil, err
		}
	}
	if site.Kind == "app" {
		if err := appRuntimeMissing(installedPackages(ctx, env), site); err != nil {
			return nil, err
		}
	}
	copyPath, err := copyArtifact(srcDomain, sha)
	if err != nil {
		return nil, err
	}
	defer os.Remove(copyPath)
	f, err := os.Open(copyPath)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the artifact could not be read"}
	}
	sum, err := ScanArtifact(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	if free, ferr := syncFree(artifactCopyDir); ferr == nil && uint64(sum.Bytes)*2+(256<<20) > free {
		return nil, &Error{Code: CodeFailed, Message: "there is not enough free disk space to unpack this artifact"}
	}
	releaseIDMu.Lock()
	id := freeReleaseID(env, base, nil)
	dest := base + "/releases/" + id
	if env.Files.Exists(dest) {
		releaseIDMu.Unlock()
		return nil, invalid("a release with this time already exists; try again")
	}
	mkErr := env.Files.MkdirAll(dest, 0o755)
	releaseIDMu.Unlock()
	if mkErr != nil {
		return nil, &Error{Code: CodeFailed, Message: "the release folder could not be created"}
	}
	cleanup := func() { _ = env.Files.RemoveAll(dest); _ = env.Files.Remove(base + "/releases/" + id + ".json") }
	if err := unpackArtifact(copyPath, dest, sum); err != nil {
		cleanup()
		return nil, err
	}
	if site.Kind == "php" {
		res, err := phpRelease(ctx, env, site.Domain, id, ReleaseMeta{Created: nowOf(env).Unix(), Artifact: sha, Branch: branch}, prepare)
		if err != nil {
			return nil, err
		}
		res["sha256"], res["files"], res["bytes"] = sha, sum.Files, sum.Bytes
		return res, nil
	}
	// The release is root's; the web server and the app only read it.
	if err := releaseModes(env, dest); err != nil {
		cleanup()
		return nil, &Error{Code: CodeFailed, Message: "the release could not be prepared"}
	}
	if site.Kind == "app" {
		if err := checkAppRelease(env, site, dest); err != nil {
			cleanup()
			return nil, err
		}
	}
	now := nowOf(env)
	meta, _ := json.Marshal(ReleaseMeta{ID: id, Created: now.Unix(), Artifact: sha, Branch: branch})
	if err := env.Files.WriteAtomic(base+"/releases/"+id+".json", meta, releaseRecordMode); err != nil {
		cleanup()
		return nil, &Error{Code: CodeFailed, Message: "the release could not be recorded"}
	}
	prev, _ := env.Files.Readlink(base + "/current")
	link := "releases/" + id
	if err := env.Files.Symlink(link, base+"/current"); err != nil {
		cleanup()
		return nil, &Error{Code: CodeFailed, Message: "the site could not be switched to the new release"}
	}
	if site.Kind == "app" {
		// The app must run and answer on its port, or the old release goes back.
		if err := startOrPutBack(ctx, env, site, base, prev); err != nil {
			cleanup()
			return nil, err
		}
	}
	pruneReleases(env, base, link)
	res := map[string]any{"release": id, "result": "live", "sha256": sha, "files": sum.Files, "bytes": sum.Bytes}
	if m := releaseLinkRe.FindStringSubmatch(prev); m != nil {
		res["previous"] = m[1]
	}
	return res, nil
}

type artifactParams struct {
	Domain string `json:"domain"`
	SHA256 string `json:"sha256"`
	// Prepare stops a PHP release before its switch (see deployParams.Prepare).
	Prepare bool `json:"prepare"`
}

func (p artifactParams) validate() error {
	if validate.Domain(p.Domain) != nil {
		return invalid("the domain is not valid")
	}
	if !ArtifactSHARe.MatchString(p.SHA256) {
		return invalid("the hash must be 64 lowercase hexadecimal characters")
	}
	return nil
}

// ArtifactActivate unpacks a waiting artifact into a new release of its site and
// switches the site to it. It is the human decision the artifact key cannot
// make: administrator, fresh second factor.
var ArtifactActivate = &Def{
	Name: "artifact.activate", MinRole: RoleAdmin, Sensitive: true, Timeout: 15 * time.Minute, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p artifactParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		site, err := deployableSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		res, err := artifactRelease(ctx, env, p.Domain, p.SHA256, site, "", p.Prepare)
		if err != nil {
			return nil, err
		}
		return res, nil
	},
}

func init() {
	RegisterDefs(ArtifactActivate)
	permissionDocs["artifact.activate"] = permissionInfo{EffectChange, "Unpacks a build that CI offered (a waiting artifact, checked against its hash) into a new release of a static site, an app or a PHP site in release mode and switches the site to it. Nothing in the archive is run; absolute names, \"..\", links and device files are refused, and the old release is kept for rollback. A PHP release is refused if it holds .git or the site's own data (storage/, .env, ...), gets the site's data/ linked in, and is put back if the site answers 500 or not at all after the switch."}
}
