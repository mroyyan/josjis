package actions

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// These tests are about root working in folders that a site's own code can
// rearrange at the same moment. Each failed on the code before the walks and
// single-file operations went through file descriptors (safetree.go).

type siteLayout struct {
	www, site, pub, outside string
	fs                      OSFS
}

func newSiteLayout(t *testing.T) siteLayout {
	t.Helper()
	base := t.TempDir()
	l := siteLayout{www: filepath.Join(base, "www"), outside: filepath.Join(base, "outside")}
	l.site = filepath.Join(l.www, "site")
	l.pub = filepath.Join(l.site, "public")
	for _, d := range []string{l.pub, l.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l.fs = OSFS{Roots: []string{l.www}, NoFollow: []string{l.www}}
	return l
}

func mustT(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func permOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

// raceBudget is how long a race test keeps trying; the old walk lost within a
// fraction of it on an ordinary machine.
const raceBudget = 1500 * time.Millisecond

// A site swaps a sub-folder for a link (and back) while root's walk runs. The
// old walk by path followed the link and changed files outside the tree.
func TestChownTreeModeIsNotRedirectedByAFolderSwappedForALink(t *testing.T) {
	l := newSiteLayout(t)
	a := filepath.Join(l.pub, "a")
	mustT(t, os.MkdirAll(a, 0o755))
	const n = 2000
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("f%05d", i)
		mustT(t, os.WriteFile(filepath.Join(a, name), nil, 0o600))
		mustT(t, os.WriteFile(filepath.Join(l.outside, name), nil, 0o600)) // victims with the same names
	}
	var stop atomic.Bool
	done := make(chan struct{})
	go func() { // the hostile site
		defer close(done)
		real := filepath.Join(l.pub, "a.real")
		for !stop.Load() {
			if os.Rename(a, real) == nil {
				_ = os.Symlink(l.outside, a)
				_ = os.Remove(a)
				_ = os.Rename(real, a)
			}
		}
	}()
	deadline := time.Now().Add(raceBudget)
	hit := ""
	for walks := 0; time.Now().Before(deadline) && hit == ""; walks++ {
		_ = l.fs.ChownTreeMode(l.pub, os.Getuid(), os.Getgid(), 0o750, 0o640)
		for i := 0; i < n; i += 37 {
			p := filepath.Join(l.outside, fmt.Sprintf("f%05d", i))
			if permOf(t, p) != 0o600 {
				hit = p
				break
			}
		}
	}
	stop.Store(true)
	<-done
	if hit == "" {
		entries, _ := os.ReadDir(l.outside)
		for _, e := range entries {
			if p := filepath.Join(l.outside, e.Name()); permOf(t, p) != 0o600 {
				hit = p
				break
			}
		}
	}
	if hit != "" {
		t.Fatalf("a file outside the walked tree was changed: %s", hit)
	}
}

// The same with an atomic exchange of a folder and a link, so a name is never
// missing (the first reviewer's proof).
func TestChownTreeModeIsNotRedirectedByAnAtomicExchange(t *testing.T) {
	l := newSiteLayout(t)
	tmp := filepath.Join(l.site, "tmp")
	secret := filepath.Join(l.outside, "shadow")
	mustT(t, os.WriteFile(secret, []byte("x"), 0o644))
	const n = 50
	for i := 0; i < n; i++ {
		mustT(t, os.MkdirAll(filepath.Join(tmp, fmt.Sprintf("d%02d", i), "x"), 0o755))
		mustT(t, os.Symlink(l.outside, filepath.Join(tmp, fmt.Sprintf("d%02dL", i))))
	}
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			for i := 0; i < n; i++ {
				d := filepath.Join(tmp, fmt.Sprintf("d%02d", i))
				_ = unix.Renameat2(unix.AT_FDCWD, d, unix.AT_FDCWD, d+"L", unix.RENAME_EXCHANGE)
				_ = unix.Renameat2(unix.AT_FDCWD, d, unix.AT_FDCWD, d+"L", unix.RENAME_EXCHANGE)
			}
		}
	}()
	deadline := time.Now().Add(raceBudget)
	for time.Now().Before(deadline) && permOf(t, secret) == 0o644 {
		_ = l.fs.ChownTreeMode(tmp, os.Getuid(), os.Getgid(), 0o700, 0o600)
	}
	stop.Store(true)
	<-done
	if m := permOf(t, secret); m != 0o644 {
		t.Fatalf("%s outside the tree is now %o", secret, m)
	}
}

// A link given as the folder itself, or met on the way to it, is never followed.
func TestSetTreeRefusesLinksOnTheWayAndAsTheFolder(t *testing.T) {
	l := newSiteLayout(t)
	victim := filepath.Join(l.outside, "a", "file")
	mustT(t, os.MkdirAll(filepath.Dir(victim), 0o755))
	mustT(t, os.WriteFile(victim, nil, 0o644))
	mustT(t, os.RemoveAll(l.pub))
	mustT(t, os.Symlink(l.outside, l.pub)) // public -> outside
	spec := TreeSpec{UID: -1, GID: -1, DirMode: 0o700, FileMode: 0o600}
	if err := l.fs.SetTree(filepath.Join(l.pub, "a"), spec); err == nil {
		t.Error("a walk went through a link on its way")
	}
	_ = l.fs.SetTree(l.pub, spec) // the folder itself is the link: only the link is looked at
	_ = l.fs.ChownTreeMode(l.pub, os.Getuid(), os.Getgid(), 0o700, 0o600)
	if permOf(t, victim) != 0o644 || permOf(t, filepath.Dir(victim)) != 0o755 {
		t.Fatal("a file behind a link was changed")
	}
}

// TreeSpec works like chmod's u=rwX,g=rX,o=: execute stays where it was, special
// bits go, folders and files get their modes, pipes are left alone.
func TestSetTreeModes(t *testing.T) {
	l := newSiteLayout(t)
	mustT(t, os.MkdirAll(filepath.Join(l.pub, "d"), 0o777))
	mustT(t, os.WriteFile(filepath.Join(l.pub, "d", "run"), nil, 0o755))
	mustT(t, os.WriteFile(filepath.Join(l.pub, "plain"), nil, 0o666))
	mustT(t, os.WriteFile(filepath.Join(l.pub, "suid"), nil, 0o755))
	mustT(t, os.Chmod(filepath.Join(l.pub, "suid"), 0o4755))
	mustT(t, unix.Mkfifo(filepath.Join(l.pub, "pipe"), 0o666))
	mustT(t, os.Chmod(filepath.Join(l.pub, "pipe"), 0o666))
	mustT(t, os.Symlink("plain", filepath.Join(l.pub, "link")))
	if err := l.fs.SetTree(l.pub, TreeSpec{UID: os.Getuid(), GID: os.Getgid(), DirMode: 0o750, FileMode: 0o640, KeepExec: true}); err != nil {
		t.Fatal(err)
	}
	want := map[string]os.FileMode{"": 0o750, "d": 0o750, "d/run": 0o750, "plain": 0o640, "suid": 0o750, "pipe": 0o666}
	for rel, m := range want {
		p := filepath.Join(l.pub, rel)
		st, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != m || st.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 && rel != "pipe" {
			t.Errorf("%s is %v, want %o", rel, st.Mode(), m)
		}
	}
	if ln, err := os.Readlink(filepath.Join(l.pub, "link")); err != nil || ln != "plain" {
		t.Error("the link was changed")
	}
}

// Single-file operations under a site's folder never go through a link.
func TestStrictFileOperationsNeverFollowALink(t *testing.T) {
	l := newSiteLayout(t)
	mustT(t, os.RemoveAll(l.pub))
	mustT(t, os.Symlink(l.outside, l.pub)) // public -> outside (say, /etc/logrotate.d)
	secret := filepath.Join(l.outside, "wp-config.php")
	mustT(t, os.WriteFile(secret, []byte("<?php define('DB_PASSWORD', 'x');"), 0o600))
	cfg := filepath.Join(l.pub, "wp-config.php")

	if _, err := l.fs.ReadFile(cfg); err == nil {
		t.Error("ReadFile went through the link")
	}
	if err := l.fs.WriteAtomic(filepath.Join(l.pub, "new.conf"), []byte("postrotate"), 0o644); err == nil {
		t.Error("WriteAtomic went through the link")
	}
	if _, err := os.Stat(filepath.Join(l.outside, "new.conf")); err == nil {
		t.Fatal("a file was written outside the site")
	}
	if err := l.fs.Chmod(cfg, 0o644); err == nil || permOf(t, secret) != 0o600 {
		t.Error("Chmod went through the link")
	}
	if err := l.fs.MkdirAll(filepath.Join(l.pub, "wp-content", "cache"), 0o750); err == nil {
		t.Error("MkdirAll went through the link")
	}
	if _, err := os.Stat(filepath.Join(l.outside, "wp-content")); err == nil {
		t.Error("a folder was made outside the site")
	}
	if err := l.fs.RemoveAll(filepath.Join(l.pub, "wp-config.php")); err == nil {
		if _, serr := os.Stat(secret); serr != nil {
			t.Fatal("RemoveAll deleted a file outside the site")
		}
	}
	if err := l.fs.Remove(cfg); err == nil {
		t.Error("Remove went through the link")
	}
	if err := l.fs.Rename(cfg, filepath.Join(l.site, "stolen")); err == nil {
		t.Error("Rename went through the link")
	}
	if _, err := l.fs.Open(cfg); err == nil {
		t.Error("Open went through the link")
	}
	if _, err := l.fs.Size(cfg); err == nil {
		t.Error("Size went through the link")
	}
	if _, _, err := l.fs.ListFiles(l.pub, 10); err == nil {
		t.Error("ListFiles went through the link")
	}

	// A final link is never followed either.
	mustT(t, os.Remove(l.pub))
	mustT(t, os.MkdirAll(l.pub, 0o755))
	mustT(t, os.Symlink(secret, cfg)) // wp-config.php -> a secret elsewhere
	if _, err := l.fs.ReadFile(cfg); err == nil {
		t.Error("ReadFile followed a final link")
	}
	if err := l.fs.Chmod(cfg, 0o644); err == nil || permOf(t, secret) != 0o600 {
		t.Error("Chmod followed a final link")
	}
	if err := l.fs.WriteAtomic(cfg, []byte("x"), 0o640); err == nil {
		t.Error("WriteAtomic replaced a link")
	}
	if b, _ := os.ReadFile(secret); !bytes.Contains(b, []byte("DB_PASSWORD")) {
		t.Fatal("the file behind the link was changed")
	}
	// Chown changes the link itself, as Lchown did.
	if err := l.fs.Chown(cfg, os.Getuid(), os.Getgid()); err != nil {
		t.Error(err)
	}
}

// The strict operations still do their job on ordinary files and folders.
func TestStrictFileOperationsWork(t *testing.T) {
	l := newSiteLayout(t)
	f := l.fs
	cfg := filepath.Join(l.pub, "wp-config.php")
	mustT(t, f.WriteAtomic(cfg, []byte("one"), 0o640))
	if b, err := f.ReadFile(cfg); err != nil || string(b) != "one" || permOf(t, cfg) != 0o640 {
		t.Fatalf("%q %v %o", b, err, permOf(t, cfg))
	}
	mustT(t, f.WriteAtomic(cfg, []byte("two"), 0o600))
	mustT(t, f.Chmod(cfg, 0o644))
	if permOf(t, cfg) != 0o644 {
		t.Error("chmod")
	}
	dir := filepath.Join(l.pub, "wp-content", "uploads")
	mustT(t, f.MkdirAll(dir, 0o750))
	if permOf(t, dir) != 0o750 || permOf(t, filepath.Dir(dir)) != 0o750 {
		t.Error("mkdir modes")
	}
	mustT(t, f.MkdirAll(dir, 0o755))
	if permOf(t, dir) != 0o755 {
		t.Error("mkdir did not set the mode of an existing folder")
	}
	mustT(t, f.Symlink("releases/1", filepath.Join(l.site, "current")))
	if ln, err := f.Readlink(filepath.Join(l.site, "current")); err != nil || ln != "releases/1" {
		t.Error("symlink")
	}
	if names, err := f.ReadDir(l.pub); err != nil || strings.Join(names, ",") != "wp-config.php,wp-content" {
		t.Errorf("readdir %v %v", names, err)
	}
	if sz, err := f.Size(cfg); err != nil || sz != 3 {
		t.Error("size")
	}
	if b, err := f.ReadChunk(cfg, 1, 5); err != nil || string(b) != "wo" {
		t.Errorf("chunk %q %v", b, err)
	}
	mustT(t, f.Rename(cfg, filepath.Join(l.pub, "moved.php")))
	mustT(t, f.Remove(filepath.Join(l.pub, "moved.php")))
	mustT(t, f.RemoveAll(filepath.Join(l.pub, "wp-content")))
	mustT(t, f.RemoveAll(filepath.Join(l.pub, "not-there")))
	if names, _ := f.ReadDir(l.pub); len(names) != 0 {
		t.Errorf("left: %v", names)
	}
}

// The server's file system treats every site's folder this way.
func TestTheDefaultFileSystemRefusesLinksUnderTheSites(t *testing.T) {
	if !DefaultFS().strict(webRoot+"/example.com/public/wp-config.php") || DefaultFS().strict("/etc/letsencrypt/live/x/fullchain.pem") {
		t.Fatal("the sites' folder must be strict, the system's must not")
	}
}

func withTimeout(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked on a pipe", what)
	}
}

// A pipe in place of a file must not block root (and hold one of the agent's
// few action slots) for ever.
func TestAPipeNeverBlocksAReader(t *testing.T) {
	l := newSiteLayout(t)
	fifo := filepath.Join(l.pub, "wp-config.php")
	mustT(t, unix.Mkfifo(fifo, 0o666))
	shell := filepath.Join(l.pub, "shell.php")
	mustT(t, unix.Mkfifo(shell, 0o666))
	mustT(t, os.WriteFile(filepath.Join(l.pub, "index.php"), []byte("<?php"), 0o644))
	mustT(t, os.Symlink("index.php", filepath.Join(l.pub, "link.php")))
	withTimeout(t, "ReadFile", func() {
		if _, err := l.fs.ReadFile(fifo); err == nil {
			t.Error("a pipe was read")
		}
	})
	withTimeout(t, "Open", func() {
		if _, err := l.fs.Open(fifo); err == nil {
			t.Error("a pipe was opened")
		}
	})
	loose := OSFS{Roots: []string{l.www}} // not a site's folder: still no pipe
	withTimeout(t, "Open (not strict)", func() {
		if _, err := loose.Open(fifo); err == nil {
			t.Error("a pipe was opened")
		}
	})
	files, _, err := l.fs.ListFiles(l.pub, 100)
	if err != nil || strings.Join(files, ",") != "index.php" {
		t.Fatalf("ListFiles must return regular files only: %v %v", files, err)
	}
	withTimeout(t, "the built-in scanner", func() {
		env := &Env{Files: l.fs}
		if _, err := builtinScan(env, l.site); err != nil {
			t.Error(err)
		}
	})
}

// A folder inside a site is opened from the site's own folder: a link may lead
// elsewhere in the site, never out of it.
func TestSiteRootsStayInsideTheSite(t *testing.T) {
	l := newSiteLayout(t)
	mustT(t, os.WriteFile(filepath.Join(l.outside, "wp-config.php"), []byte("secret"), 0o600))
	mustT(t, os.RemoveAll(l.pub))
	mustT(t, os.Symlink(l.outside, l.pub))
	if r, err := openSiteRoot(l.www, l.pub); err == nil {
		r.Close()
		t.Fatal("a site's public folder that is a link out of the site was opened")
	}
	mustT(t, os.Remove(l.pub))
	mustT(t, os.MkdirAll(filepath.Join(l.site, "releases", "1"), 0o755))
	mustT(t, os.WriteFile(filepath.Join(l.site, "releases", "1", "index.html"), []byte("hi"), 0o644))
	mustT(t, os.Symlink("releases/1", filepath.Join(l.site, "current")))
	r, err := openSiteRoot(l.www, filepath.Join(l.site, "current"))
	if err != nil {
		t.Fatalf("a link inside the site (a static site's current release) must work: %v", err)
	}
	defer r.Close()
	if b, err := r.ReadFile("index.html"); err != nil || string(b) != "hi" {
		t.Fatal(err)
	}
}

func TestStripSymlinksByDescriptor(t *testing.T) {
	l := newSiteLayout(t)
	mustT(t, os.MkdirAll(filepath.Join(l.pub, "a", "b"), 0o755))
	mustT(t, os.Symlink("/etc/passwd", filepath.Join(l.pub, "a", "b", "x")))
	mustT(t, os.Symlink(l.outside, filepath.Join(l.pub, "out")))
	mustT(t, os.WriteFile(filepath.Join(l.outside, "keep"), nil, 0o644))
	n, err := l.fs.StripSymlinks(l.pub)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(l.outside, "keep")); err != nil {
		t.Fatal("a file behind a link was removed")
	}
}

// Nextcloud 35's release has 121 links "x.js.map.license -> x.js.license";
// its integrity check reported all of them missing after they were stripped
// (real server, 2026-12-03). Same-folder links to small files become copies;
// nothing else does.
func TestCopySiblingLinksCopiesOnlySmallFilesOfTheSameFolder(t *testing.T) {
	l := newSiteLayout(t)
	d := filepath.Join(l.pub, "dist")
	mustT(t, os.MkdirAll(filepath.Join(d, "sub"), 0o755))
	mustT(t, os.WriteFile(filepath.Join(d, "a.js.license"), []byte("SPDX: AGPL"), 0o644))
	mustT(t, os.Symlink("a.js.license", filepath.Join(d, "a.js.map.license")))
	mustT(t, os.WriteFile(filepath.Join(l.outside, "secret"), []byte("x"), 0o600))
	mustT(t, os.Symlink(filepath.Join(l.outside, "secret"), filepath.Join(d, "abs")))
	mustT(t, os.Symlink("../a.js.license", filepath.Join(d, "sub", "up")))
	mustT(t, os.Symlink("sub", filepath.Join(d, "dirlink")))
	mustT(t, os.Symlink("missing", filepath.Join(d, "dangling")))
	mustT(t, os.WriteFile(filepath.Join(d, "big"), make([]byte, maxSiblingCopy+1), 0o644))
	mustT(t, os.Symlink("big", filepath.Join(d, "tobig")))
	mustT(t, os.Symlink("..", filepath.Join(d, "dotdot")))

	n, err := l.fs.CopySiblingLinks(l.pub)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	b, err := os.ReadFile(filepath.Join(d, "a.js.map.license"))
	if err != nil || string(b) != "SPDX: AGPL" {
		t.Fatalf("the link was not replaced by a copy: %q %v", b, err)
	}
	if fi, _ := os.Lstat(filepath.Join(d, "a.js.map.license")); fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", fi.Mode())
	}
	for _, still := range []string{"abs", "sub/up", "dirlink", "dangling", "tobig", "dotdot"} {
		fi, err := os.Lstat(filepath.Join(d, still))
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s should still be a link (left for StripSymlinks)", still)
		}
	}
	m, err := l.fs.StripSymlinks(l.pub)
	if err != nil || m != 6 {
		t.Fatalf("strip %d %v", m, err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.outside, "secret")); string(b) != "x" {
		t.Error("a file outside was touched")
	}
}

// ---- tar streams ------------------------------------------------------------

func tarOf(t *testing.T, add func(tw *tar.Writer)) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	add(tw)
	mustT(t, tw.Close())
	return b.Bytes()
}

func TestTheTarGuardStopsStreamsOverTheirLimits(t *testing.T) {
	small := tarOf(t, func(tw *tar.Writer) {
		mustT(t, tw.WriteHeader(&tar.Header{Name: "./a", Typeflag: tar.TypeReg, Size: 3, Mode: 0o644}))
		_, _ = tw.Write([]byte("abc"))
	})
	lim := tarLimits{Bytes: 1 << 20, Unpacked: 1 << 20, Entries: 10}
	g := newTarGuard(bytes.NewReader(small), lim)
	out, err := io.ReadAll(g)
	if err != nil || !bytes.Equal(out, small) {
		t.Fatalf("a small archive must pass unchanged: %v", err)
	}
	_ = g.Close()

	many := tarOf(t, func(tw *tar.Writer) {
		for i := 0; i < 50; i++ {
			mustT(t, tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("./f%d", i), Typeflag: tar.TypeReg, Mode: 0o644}))
		}
	})
	g = newTarGuard(bytes.NewReader(many), lim)
	if _, err := io.ReadAll(g); !errors.Is(err, errTarOverLimit) {
		t.Errorf("too many files: %v", err)
	}
	_ = g.Close()

	// A file that claims to be huge (a sparse file, say) counts in full.
	huge := tarOf(t, func(tw *tar.Writer) {
		mustT(t, tw.WriteHeader(&tar.Header{Name: "./big", Typeflag: tar.TypeReg, Size: 2 << 20, Mode: 0o644}))
		_, _ = tw.Write(make([]byte, 2<<20))
	})
	g = newTarGuard(bytes.NewReader(huge), lim)
	if _, err := io.ReadAll(g); !errors.Is(err, errTarOverLimit) {
		t.Errorf("too large: %v", err)
	}
	_ = g.Close()

	g = newTarGuard(bytes.NewReader(huge), tarLimits{Bytes: 4096, Unpacked: 1 << 40, Entries: 10})
	if _, err := io.ReadAll(g); !errors.Is(err, errTarOverLimit) {
		t.Errorf("stream too long: %v", err)
	}
	_ = g.Close()

	g = newTarGuard(strings.NewReader(strings.Repeat("not a tar ", 200)), lim)
	if _, err := io.ReadAll(g); err == nil {
		t.Error("a stream that is not an archive was passed on")
	}
	_ = g.Close()
}

// The guard sits between the site's tar and root's: a stream over the limit
// makes the copy fail.
func TestTarCopyIsCapped(t *testing.T) {
	old := unpackLimits
	unpackLimits = func(string) tarLimits { return tarLimits{Bytes: 1 << 30, Unpacked: 1 << 30, Entries: 5} }
	t.Cleanup(func() { unpackLimits = old })
	many := tarOf(t, func(tw *tar.Writer) {
		for i := 0; i < 50; i++ {
			mustT(t, tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("./f%d", i), Typeflag: tar.TypeReg, Mode: 0o644}))
		}
	})
	sr := streamFunc(func(w io.Writer) error { _, err := w.Write(many); return err })
	pr := pipeFunc(func(in io.Reader) error { _, err := io.Copy(io.Discard, in); return err })
	if err := tarCopyVia(t.Context(), sr, pr, tarBinary, nil, t.TempDir()); err == nil {
		t.Fatal("an archive over the file limit was unpacked")
	}
}

type streamFunc func(io.Writer) error

func (f streamFunc) RunStream(_ context.Context, _ string, w io.Writer, _ ...string) error {
	return f(w)
}

type pipeFunc func(io.Reader) error

func (f pipeFunc) RunPipe(_ context.Context, _ string, in io.Reader, _ ...string) error {
	return f(in)
}

// ---- repacking one site into the all-sites archive --------------------------

func TestRepackRefusesNamesThatLeaveTheSite(t *testing.T) {
	repack := func(h *tar.Header) (*tar.Reader, error) {
		in := tarOf(t, func(tw *tar.Writer) { mustT(t, tw.WriteHeader(h)) })
		var out bytes.Buffer
		tw := tar.NewWriter(&out)
		err := repackSite(tw, tar.NewReader(bytes.NewReader(in)), "example.com")
		_ = tw.Close()
		return tar.NewReader(&out), err
	}
	for _, h := range []*tar.Header{
		{Name: "../other.example.com/x", Typeflag: tar.TypeReg},
		{Name: "./a/../../x", Typeflag: tar.TypeReg},
		{Name: "/etc/cron.d/x", Typeflag: tar.TypeReg},
		{Name: "./a\\..\\x", Typeflag: tar.TypeReg},
		{Name: "./h", Typeflag: tar.TypeLink, Linkname: "../other.example.com/public/wp-config.php"},
		{Name: "./h", Typeflag: tar.TypeLink, Linkname: "/etc/shadow"},
	} {
		if _, err := repack(h); err == nil {
			t.Errorf("%s -> %s was repacked", h.Name, h.Linkname)
		}
	}
	// A link that leaves the site is left out; one that stays is kept.
	tr, err := repack(&tar.Header{Name: "./public/x", Typeflag: tar.TypeSymlink, Linkname: "../../other.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Error("a link out of the site was kept")
	}
	tr, err = repack(&tar.Header{Name: "./public/x", Typeflag: tar.TypeSymlink, Linkname: "../tmp"})
	if err != nil {
		t.Fatal(err)
	}
	if h, err := tr.Next(); err != nil || h.Name != "./example.com/public/x" {
		t.Errorf("%v %v", h, err)
	}
	tr, err = repack(&tar.Header{Name: "./public/h", Typeflag: tar.TypeLink, Linkname: "./public/index.php"})
	if err != nil {
		t.Fatal(err)
	}
	if h, err := tr.Next(); err != nil || h.Linkname != "./example.com/public/index.php" {
		t.Errorf("%v %v", h, err)
	}
}
