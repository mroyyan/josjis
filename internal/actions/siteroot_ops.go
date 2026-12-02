package actions

import (
	"archive/tar"
	"archive/zip"
	"compress/flate"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"

	"josjis/internal/validate"
)

// Limits for the operations that move many files: copying a folder, making a
// zip and unpacking an archive. They stop a small request from filling the
// disk or tying up the agent.
const (
	maxOpBytes   = 512 << 20
	maxOpEntries = 20000
	maxOpDepth   = 24
	// MaxDownloadBytes is the largest file the panel will hand to a browser.
	MaxDownloadBytes = 256 << 20
)

var (
	// ErrTooMany is returned when an operation touches more files than allowed.
	ErrTooMany = errors.New("too many files")
	// ErrUnsafe is returned for a request that would leave the folder or make a file the panel refuses.
	ErrUnsafe = errors.New("refused")
)

// Owner says who owns what an operation creates, and with which modes. A uid
// of -1 leaves the owner alone.
type Owner struct {
	UID, GID          int
	FileMode, DirMode fs.FileMode
}

// OpStats counts what an operation did.
type OpStats struct {
	Files   int   `json:"files"`
	Folders int   `json:"folders"`
	Bytes   int64 `json:"bytes"`
	Skipped int   `json:"skipped"`
}

type budget struct {
	bytes   int64
	entries int
}

func (b *budget) entry() error {
	b.entries++
	if b.entries > maxOpEntries {
		return ErrTooMany
	}
	return nil
}

func (b *budget) add(n int64) error {
	b.bytes += n
	if b.bytes > maxOpBytes {
		return ErrTooBig
	}
	return nil
}

// ---- small helpers on the confined root -------------------------------------

func (o osRoot) Chmod(p string, mode fs.FileMode) error {
	// os.Root follows a final link that stays inside the folder, so: look at the
	// entry itself, open it, and make sure the open handle is that same entry
	// (a link swapped in between shows up as a different file). The mode is
	// then changed on the handle, not on the name.
	li, err := o.r.Lstat(p)
	if err != nil {
		return err
	}
	if li.Mode()&fs.ModeSymlink != 0 || !(li.Mode().IsRegular() || li.IsDir()) {
		return ErrNotRegular
	}
	f, err := o.r.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(li, fi) {
		return ErrNotRegular
	}
	return f.Chmod(mode)
}

func (o osRoot) ReadAt(p string, off, n int64) ([]byte, int64, error) {
	li, err := o.r.Lstat(p)
	if err != nil {
		return nil, 0, err
	}
	if !li.Mode().IsRegular() {
		return nil, 0, ErrNotRegular
	}
	if li.Size() > MaxDownloadBytes {
		return nil, li.Size(), ErrTooBig
	}
	f, err := o.r.Open(p)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if off < 0 || off > li.Size() {
		return nil, li.Size(), ErrUnsafe
	}
	buf := make([]byte, n)
	m, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	return buf[:m], li.Size(), nil
}

// mkdirs makes every missing folder on the way to dir.
func (o osRoot) mkdirs(dir string, own Owner) error {
	if dir == "" || dir == "." {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		if cur == "" {
			cur = part
		} else {
			cur = cur + "/" + part
		}
		li, err := o.r.Lstat(cur)
		if err == nil {
			if !li.IsDir() {
				return ErrNotRegular
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := o.Mkdir(cur, own.UID, own.GID, own.DirMode); err != nil {
			return err
		}
	}
	return nil
}

// newFile starts a file written in pieces: the data goes to a hidden temporary
// file beside the target and replaces it only when commit succeeds.
type newFile struct {
	o    osRoot
	f    *os.File
	tmp  string
	dest string
	own  Owner
	mode fs.FileMode
}

func (o osRoot) newFile(dest string, own Owner, mode fs.FileMode, overwrite bool) (*newFile, error) {
	if li, err := o.r.Lstat(dest); err == nil {
		if !overwrite {
			return nil, ErrExists
		}
		if !li.Mode().IsRegular() {
			return nil, ErrNotRegular
		}
		mode = li.Mode().Perm()
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	dir := ""
	if i := strings.LastIndex(dest, "/"); i >= 0 {
		dir = dest[:i+1]
	}
	tmp := dir + ".josjis-tmp-" + hex.EncodeToString(rnd[:])
	f, err := o.r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &newFile{o: o, f: f, tmp: tmp, dest: dest, own: own, mode: mode}, nil
}

func (n *newFile) Write(b []byte) (int, error) { return n.f.Write(b) }

func (n *newFile) abort() {
	n.f.Close()
	_ = n.o.r.Remove(n.tmp)
}

func (n *newFile) commit() error {
	if err := n.f.Chmod(n.mode); err != nil {
		n.abort()
		return err
	}
	if n.own.UID >= 0 {
		if err := n.f.Chown(n.own.UID, n.own.GID); err != nil {
			n.abort()
			return err
		}
	}
	if err := n.f.Close(); err != nil {
		_ = n.o.r.Remove(n.tmp)
		return err
	}
	if err := n.o.r.Rename(n.tmp, n.dest); err != nil {
		_ = n.o.r.Remove(n.tmp)
		return err
	}
	return nil
}

func isTemp(name string) bool { return strings.HasPrefix(path.Base(name), ".josjis-tmp-") }

func join2(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return dir + "/" + name
}

func parentOf(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func inside(child, parent string) bool {
	return child == parent || strings.HasPrefix(child, parent+"/")
}

// readdir lists the names in a folder without following links.
func (o osRoot) readdir(p string) ([]string, error) {
	d, err := o.r.Open(rel(p))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return names, nil
}

// ---- copy -----------------------------------------------------------------------

// Copy copies a file or a folder tree to a path that does not exist yet.
// Links and other special files are skipped, never copied.
func (o osRoot) Copy(from, to string, own Owner, allow func(string) error) (OpStats, error) {
	var st OpStats
	if inside(to, from) {
		return st, ErrUnsafe
	}
	if _, err := o.r.Lstat(to); err == nil {
		return st, ErrExists
	}
	if par := parentOf(to); par != "" {
		if li, err := o.r.Lstat(par); err != nil || !li.IsDir() {
			return st, os.ErrNotExist
		}
	}
	var b budget
	err := o.copyNode(from, to, own, allow, &b, &st, 0)
	return st, err
}

func (o osRoot) copyNode(from, to string, own Owner, allow func(string) error, b *budget, st *OpStats, depth int) error {
	if depth > maxOpDepth {
		return ErrTooMany
	}
	li, err := o.r.Lstat(from)
	if err != nil {
		return err
	}
	if err := b.entry(); err != nil {
		return err
	}
	if err := allow(to); err != nil {
		return err
	}
	switch {
	case li.Mode()&fs.ModeSymlink != 0 || !(li.Mode().IsRegular() || li.IsDir()):
		if depth == 0 {
			return ErrNotRegular
		}
		st.Skipped++
		return nil
	case li.IsDir():
		if err := o.Mkdir(to, own.UID, own.GID, own.DirMode); err != nil {
			return err
		}
		st.Folders++
		names, err := o.readdir(from)
		if err != nil {
			return err
		}
		for _, n := range names {
			if isTemp(n) {
				continue
			}
			if err := o.copyNode(join2(from, n), join2(to, n), own, allow, b, st, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	src, err := o.r.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	mode := own.FileMode
	if li.Mode().Perm()&0o111 != 0 {
		mode = own.DirMode // the folder mode carries the execute bits (0755 or 0750)
	}
	nf, err := o.newFile(to, own, mode, false)
	if err != nil {
		return err
	}
	n, err := io.Copy(nf, io.LimitReader(src, maxOpBytes-b.bytes+1))
	if err == nil {
		err = b.add(n)
	}
	if err != nil {
		nf.abort()
		return err
	}
	if err := nf.commit(); err != nil {
		return err
	}
	st.Files++
	st.Bytes += n
	return nil
}

// ---- zip ------------------------------------------------------------------------

// Zip packs files and folders into a new .zip. Names inside the archive start
// at the name of each source, so unpacking it elsewhere gives the same tree.
func (o osRoot) Zip(sources []string, dest string, own Owner, allow func(string) error) (OpStats, error) {
	var st OpStats
	if !strings.HasSuffix(strings.ToLower(dest), ".zip") {
		return st, ErrUnsafe
	}
	if err := allow(dest); err != nil {
		return st, err
	}
	for _, s := range sources {
		if inside(dest, s) {
			return st, ErrUnsafe
		}
	}
	// 0600: the web server (another account) cannot serve the archive, which may hold
	// secrets such as wp-config.php; fm.download reads it as root.
	nf, err := o.newFile(dest, own, 0o600, false)
	if err != nil {
		return st, err
	}
	zw := zip.NewWriter(nf)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.DefaultCompression) })
	var b budget
	for _, src := range sources {
		if err := o.zipNode(zw, src, path.Base(src), &b, &st, 0); err != nil {
			nf.abort()
			return st, err
		}
	}
	if err := zw.Close(); err != nil {
		nf.abort()
		return st, err
	}
	if err := nf.commit(); err != nil {
		return st, err
	}
	return st, nil
}

func (o osRoot) zipNode(zw *zip.Writer, from, name string, b *budget, st *OpStats, depth int) error {
	if depth > maxOpDepth {
		return ErrTooMany
	}
	li, err := o.r.Lstat(from)
	if err != nil {
		return err
	}
	if li.Mode()&fs.ModeSymlink != 0 || !(li.Mode().IsRegular() || li.IsDir()) {
		if depth == 0 {
			return ErrNotRegular
		}
		st.Skipped++
		return nil
	}
	if err := b.entry(); err != nil {
		return err
	}
	if li.IsDir() {
		h, err := zip.FileInfoHeader(li)
		if err != nil {
			return err
		}
		h.Name = name + "/"
		h.Method = zip.Store
		if _, err := zw.CreateHeader(h); err != nil {
			return err
		}
		st.Folders++
		names, err := o.readdir(from)
		if err != nil {
			return err
		}
		for _, n := range names {
			if isTemp(n) {
				continue
			}
			if err := o.zipNode(zw, join2(from, n), name+"/"+n, b, st, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	h, err := zip.FileInfoHeader(li)
	if err != nil {
		return err
	}
	h.Name = name
	h.Method = zip.Deflate
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	f, err := o.r.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.Copy(w, io.LimitReader(f, maxOpBytes-b.bytes+1))
	if err == nil {
		err = b.add(n)
	}
	if err != nil {
		return err
	}
	st.Files++
	st.Bytes += n
	return nil
}

// ---- extract --------------------------------------------------------------------

// safeMember cleans an archive member's name, or reports that it must be skipped.
func safeMember(name string) (string, bool) {
	name = strings.TrimPrefix(name, "./")
	name = strings.TrimSuffix(name, "/")
	if name == "" || name == "." {
		return "", false
	}
	if validate.RelPath(name) != nil {
		return "", false
	}
	if strings.Count(name, "/") >= maxOpDepth {
		return "", false
	}
	return name, true
}

// Extract unpacks a .zip, .tar, .tar.gz or .tgz into a folder. Members with
// unsafe names, links and special files are skipped and counted. Existing
// files are kept unless overwrite is set. If it stops half way (too big, a
// refused path), what was already written stays.
func (o osRoot) Extract(archive, dest string, own Owner, overwrite bool, allow func(string) error) (OpStats, error) {
	var st OpStats
	li, err := o.r.Lstat(archive)
	if err != nil {
		return st, err
	}
	if !li.Mode().IsRegular() {
		return st, ErrNotRegular
	}
	if li.Size() > maxOpBytes {
		return st, ErrTooBig
	}
	if dest != "" {
		if err := allow(dest + "/x"); err != nil {
			return st, err
		}
	}
	if err := o.mkdirs(dest, own); err != nil {
		return st, err
	}
	f, err := o.r.Open(archive)
	if err != nil {
		return st, err
	}
	defer f.Close()
	var b budget
	lower := strings.ToLower(archive)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		zr, err := zip.NewReader(f, li.Size())
		if err != nil {
			return st, ErrUnsafe
		}
		for _, zf := range zr.File {
			name, ok := safeMember(zf.Name)
			mode := zf.Mode()
			if !ok || !(mode.IsRegular() || mode.IsDir()) {
				st.Skipped++
				continue
			}
			var rc io.ReadCloser
			if !mode.IsDir() {
				if rc, err = zf.Open(); err != nil {
					return st, ErrUnsafe
				}
			}
			err := o.place(join2(dest, name), mode.IsDir(), mode.Perm(), rc, own, overwrite, allow, &b, &st)
			if rc != nil {
				rc.Close()
			}
			if err != nil {
				return st, err
			}
		}
	case strings.HasSuffix(lower, ".tar"), strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		var r io.Reader = f
		if !strings.HasSuffix(lower, ".tar") {
			gz, err := gzip.NewReader(f)
			if err != nil {
				return st, ErrUnsafe
			}
			defer gz.Close()
			r = gz
		}
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return st, ErrUnsafe
			}
			name, ok := safeMember(h.Name)
			if !ok || !(h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeDir) {
				st.Skipped++
				continue
			}
			var rd io.Reader
			if h.Typeflag == tar.TypeReg {
				rd = tr
			}
			if err := o.place(join2(dest, name), h.Typeflag == tar.TypeDir, fs.FileMode(h.Mode).Perm(), rd, own, overwrite, allow, &b, &st); err != nil {
				return st, err
			}
		}
	default:
		return st, ErrUnsafe
	}
	return st, nil
}

// place writes one archive member.
func (o osRoot) place(target string, isDir bool, perm fs.FileMode, body io.Reader, own Owner, overwrite bool, allow func(string) error, b *budget, st *OpStats) error {
	if err := b.entry(); err != nil {
		return err
	}
	if err := allow(target); err != nil {
		return err
	}
	if isDir {
		if err := o.mkdirs(target, own); err != nil {
			return err
		}
		st.Folders++
		return nil
	}
	if err := o.mkdirs(parentOf(target), own); err != nil {
		return err
	}
	mode := own.FileMode
	if perm&0o111 != 0 {
		mode = own.DirMode
	}
	nf, err := o.newFile(target, own, mode, overwrite)
	if errors.Is(err, ErrExists) {
		st.Skipped++
		return nil
	}
	if err != nil {
		return err
	}
	n, err := io.Copy(nf, io.LimitReader(body, maxOpBytes-b.bytes+1))
	if err == nil {
		err = b.add(n)
	}
	if err != nil {
		nf.abort()
		return err
	}
	if err := nf.commit(); err != nil {
		return err
	}
	st.Files++
	st.Bytes += n
	return nil
}
