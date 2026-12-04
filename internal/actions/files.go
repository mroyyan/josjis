package actions

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// FS is the small set of file operations actions may use. The real
// implementation refuses any path outside a few fixed directories.
type FS interface {
	ReadFile(path string) ([]byte, error)
	WriteAtomic(path string, data []byte, mode os.FileMode) error
	MkdirAll(path string, mode os.FileMode) error
	Remove(path string) error
	Exists(path string) bool
	// ReadDir lists entry names; Readlink and Symlink manage a link, and Symlink
	// replaces an existing link atomically.
	ReadDir(path string) ([]string, error)
	Readlink(path string) (string, error)
	Symlink(target, link string) error
	RemoveAll(path string) error
	// StripSymlinks deletes every symlink under dir and reports how many.
	StripSymlinks(dir string) (int, error)
	// CopySiblingLinks replaces every symlink under dir that names a small
	// regular file in its own folder with a copy of that file, and reports how many.
	CopySiblingLinks(dir string) (int, error)
	Chown(path string, uid, gid int) error
	// ChownTree gives every file and folder under dir (not following links) to uid:gid.
	ChownTree(dir string, uid, gid int) error
	// ChownTreeMode also sets every folder to dirMode and every file to fileMode.
	ChownTreeMode(dir string, uid, gid int, dirMode, fileMode os.FileMode) error
	// SetTree applies spec to dir and everything in it, by file descriptor:
	// it never follows a link and never leaves dir (see safetree.go).
	SetTree(dir string, spec TreeSpec) error
	// Chmod sets the mode of one folder or file.
	Chmod(path string, mode os.FileMode) error
	// Rename moves a file or folder; both ends must be inside allowed folders.
	Rename(from, to string) error
	// ListFiles returns the regular files under dir as relative paths, never
	// following links, up to limit; truncated reports if there were more.
	ListFiles(dir string, limit int) (paths []string, truncated bool, err error)
	// ListTree returns every entry under dir with its kind (folder, file, link
	// or other), never following a link, up to limit entries.
	ListTree(dir string, limit int) (entries []TreeEntry, truncated bool, err error)
	// Create opens a file for streaming writes; it appears at path only when closed.
	Create(path string, mode os.FileMode) (io.WriteCloser, error)
	Open(path string) (io.ReadCloser, error)
	Size(path string) (int64, error)
	// ReadChunk reads up to n bytes at an offset; Append adds data to the end
	// of a file, which must be exactly size bytes long now (0 creates it).
	ReadChunk(path string, off int64, n int) ([]byte, error)
	Append(path string, data []byte, size int64) error
}

// OSFS is the real file system, limited to Roots. Under the folders in
// NoFollow (the sites' own, which a site's code can rearrange while root works
// there) every operation is done by file descriptor from the allowed folder
// down, refuses a link anywhere on the way and never follows a final link (see
// safetree.go). Tree walks (SetTree, ChownTree, ListFiles, StripSymlinks)
// work that way everywhere.
type OSFS struct {
	Roots    []string
	NoFollow []string
}

// DefaultFS allows exactly the places the agent writes to.
func DefaultFS() OSFS {
	return OSFS{NoFollow: []string{"/var/www"}, Roots: []string{"/etc/caddy", "/etc/mysql", "/etc/postgresql", "/etc/php", "/etc/systemd/system", "/etc/ssh", "/etc/nginx", "/etc/apache2", "/etc/letsencrypt", "/etc/josjis-certs", "/etc/josjis-redis", "/var/lib/josjis-sftp", "/var/backups/josjis", "/var/www", "/var/lib/josjis-agent", "/usr/local/bin", "/etc/keepalived", "/var/cache/nginx/josjis"}}
}

func (f OSFS) check(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
		return fmt.Errorf("actions: path %q is not allowed", p)
	}
	for _, r := range f.Roots {
		if strings.HasPrefix(p, r+"/") {
			return nil
		}
	}
	return fmt.Errorf("actions: path %q is outside the allowed directories", p)
}

// checkRead is like check but also accepts an allowed folder itself, so its
// contents can be listed. Writing and removing still require a path inside it:
// the allowed folders themselves can never be deleted or replaced.
func (f OSFS) checkRead(p string) error {
	for _, r := range f.Roots {
		if p == r {
			return nil
		}
	}
	return f.check(p)
}

func (f OSFS) ReadFile(p string) ([]byte, error) {
	if err := f.check(p); err != nil {
		return nil, err
	}
	if f.strict(p) {
		return f.strictReadFile(p)
	}
	return os.ReadFile(p)
}

func (f OSFS) Exists(p string) bool {
	if f.checkRead(p) != nil {
		return false
	}
	_, err := os.Lstat(p)
	return err == nil
}

// MkdirAll creates a folder and any missing parents with exactly mode. The
// process umask (0077 for the agent) would otherwise make web folders private
// to root, and the web server could not read them.
func (f OSFS) MkdirAll(p string, mode os.FileMode) error {
	if err := f.checkRead(p); err != nil {
		return err
	}
	if f.strict(p) && f.check(p) == nil {
		return f.strictMkdirAll(p, mode)
	}
	for _, r := range f.Roots {
		if p == r { // an allowed folder itself: create only that one, never its parents
			if err := os.Mkdir(p, mode); err != nil && !os.IsExist(err) {
				return err
			}
			return os.Chmod(p, mode)
		}
	}
	var missing []string
	for d := p; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		missing = append(missing, d)
		if d == filepath.Dir(d) {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], mode); err != nil && !os.IsExist(err) {
			return err
		}
		if err := os.Chmod(missing[i], mode); err != nil {
			return err
		}
	}
	// The folder asked for always ends up with the mode asked for, even if an
	// earlier run left it stricter.
	if st, err := os.Lstat(p); err == nil && st.IsDir() && st.Mode().Perm() != mode {
		return os.Chmod(p, mode)
	}
	return nil
}

func (f OSFS) Remove(p string) error {
	if err := f.check(p); err != nil {
		return err
	}
	if f.strict(p) {
		return f.strictRemove(p)
	}
	return os.Remove(p)
}

// WriteAtomic writes next to the destination and renames, so a reader never
// sees a half written file. It refuses to replace a symlink.
func (f OSFS) WriteAtomic(p string, data []byte, mode os.FileMode) error {
	if err := f.check(p); err != nil {
		return err
	}
	if f.strict(p) {
		return f.strictWriteAtomic(p, data, mode)
	}
	if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("actions: %q is a symlink", p)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".josjis-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (f OSFS) ReadDir(p string) ([]string, error) {
	if err := f.checkRead(p); err != nil {
		return nil, err
	}
	if f.strict(p) {
		return f.strictReadDir(p)
	}
	ents, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out, nil
}

func (f OSFS) Readlink(p string) (string, error) {
	if err := f.check(p); err != nil {
		return "", err
	}
	if f.strict(p) {
		return f.strictReadlink(p)
	}
	return os.Readlink(p)
}

// Symlink points link at target, replacing a previous link in one step.
func (f OSFS) Symlink(target, link string) error {
	if err := f.check(link); err != nil {
		return err
	}
	if f.strict(link) {
		return f.strictSymlink(target, link)
	}
	tmp := link + ".josjis-tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (f OSFS) RemoveAll(p string) error {
	if err := f.check(p); err != nil {
		return err
	}
	if f.strict(p) {
		return f.strictRemoveAll(p)
	}
	return os.RemoveAll(p)
}

func (f OSFS) Chown(p string, uid, gid int) error {
	if err := f.check(p); err != nil {
		return err
	}
	if f.strict(p) {
		return f.strictChown(p, uid, gid)
	}
	return os.Lchown(p, uid, gid)
}

type atomicFile struct {
	*os.File
	dst string
}

func (a *atomicFile) Close() error {
	if err := a.File.Sync(); err != nil {
		a.File.Close()
		os.Remove(a.File.Name())
		return err
	}
	if err := a.File.Close(); err != nil {
		os.Remove(a.File.Name())
		return err
	}
	return os.Rename(a.File.Name(), a.dst)
}

// Abort drops the temporary file without putting it in place.
func (a *atomicFile) Abort() {
	a.File.Close()
	os.Remove(a.File.Name())
}

// Create returns a writer for a new file. The data goes to a temporary file
// beside it and is renamed into place on Close, so a backup that is cut short
// never looks complete.
func (f OSFS) Create(p string, mode os.FileMode) (io.WriteCloser, error) {
	if err := f.check(p); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".josjis-*")
	if err != nil {
		return nil, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return nil, err
	}
	return &atomicFile{File: tmp, dst: p}, nil
}

func (f OSFS) Open(p string) (io.ReadCloser, error) {
	if err := f.check(p); err != nil {
		return nil, err
	}
	if f.strict(p) {
		return f.strictOpen(p)
	}
	// Never wait on a pipe someone put in place of a file.
	fh, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() {
		fh.Close()
		return nil, &os.PathError{Op: "open", Path: p, Err: ErrNotRegular}
	}
	return fh, nil
}

func (f OSFS) Size(p string) (int64, error) {
	if err := f.check(p); err != nil {
		return 0, err
	}
	if f.strict(p) {
		st, err := f.strictLstat(p)
		if err != nil {
			return 0, err
		}
		if !isType(&st, unix.S_IFREG) {
			return 0, &os.PathError{Op: "stat", Path: p, Err: ErrNotRegular}
		}
		return st.Size, nil
	}
	st, err := os.Stat(p)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func (f OSFS) Chmod(p string, mode os.FileMode) error {
	if err := f.check(p); err != nil {
		return err
	}
	if f.strict(p) {
		return f.strictChmod(p, mode)
	}
	return os.Chmod(p, mode)
}

func (f OSFS) Rename(from, to string) error {
	if err := f.check(from); err != nil {
		return err
	}
	if err := f.check(to); err != nil {
		return err
	}
	if f.strict(from) || f.strict(to) {
		return f.strictRename(from, to)
	}
	return os.Rename(from, to)
}

func (f OSFS) ReadChunk(p string, off int64, n int) ([]byte, error) {
	if err := f.check(p); err != nil {
		return nil, err
	}
	rc, err := f.Open(p)
	if err != nil {
		return nil, err
	}
	fh := rc.(*os.File)
	defer fh.Close()
	buf := make([]byte, n)
	m, err := fh.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:m], nil
}

func (f OSFS) Append(p string, data []byte, size int64) error {
	if err := f.check(p); err != nil {
		return err
	}
	fh, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return err
	}
	if st.Size() != size {
		return fmt.Errorf("actions: %s is %d bytes, expected %d", p, st.Size(), size)
	}
	_, err = fh.Write(data)
	return err
}
