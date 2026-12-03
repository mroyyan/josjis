package actions

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
)

// FileEntry is one line of a folder listing.
type FileEntry struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"` // file, dir or link
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	Mode  string `json:"mode"`
}

// SiteFiles opens one site's folder. Everything done through the returned
// root stays inside that folder, whatever symbolic links it contains.
type SiteFiles interface {
	OpenRoot(dir string) (SiteRoot, error)
}

// SiteRoot is a handle on a folder. Paths are relative and already validated
// by the caller; "" means the folder itself.
type SiteRoot interface {
	Close() error
	List(rel string, limit int) (entries []FileEntry, truncated bool, err error)
	Read(rel string, max int64) (data []byte, size int64, err error)
	// Write replaces or creates a regular file atomically and gives it to uid:gid.
	Write(rel string, data []byte, uid, gid int, newMode fs.FileMode, overwrite bool) error
	Mkdir(rel string, uid, gid int, mode fs.FileMode) error
	Remove(rel string, recursive bool) error
	Rename(from, to string) error
	// Chmod changes the permission bits of a file or folder (never a link).
	Chmod(rel string, mode fs.FileMode) error
	// ReadAt reads a piece of a regular file, for downloads; size is the whole file's.
	ReadAt(rel string, off, n int64) (data []byte, size int64, err error)
	// Copy, Zip and Extract move many files; they skip links and stop at the limits in siteroot_ops.go.
	Copy(from, to string, own Owner, allow func(string) error) (OpStats, error)
	Zip(sources []string, dest string, own Owner, allow func(string) error) (OpStats, error)
	Extract(archive, dest string, own Owner, overwrite bool, allow func(string) error) (OpStats, error)
}

var (
	// ErrNotRegular is returned when a file operation meets a folder, link or device.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooBig is returned when a file is over the size limit.
	ErrTooBig = errors.New("file too large")
	// ErrExists is returned when a file is already there and may not be replaced.
	ErrExists = errors.New("already exists")
)

// OSSiteFiles is the real implementation, built on os.Root: it refuses any
// path that leaves the folder, including through symbolic links, and does so
// without a gap between checking and using.
type OSSiteFiles struct{}

func (OSSiteFiles) OpenRoot(dir string) (SiteRoot, error) {
	r, err := openSiteRoot(webRoot, dir)
	if err != nil {
		return nil, err
	}
	return osRoot{r}, nil
}

// openSiteRoot opens dir. A folder inside a site (its public folder, say) is
// opened from the site's own folder base/<domain>, which only root can replace:
// if the site swapped the folder for a link, the link may lead elsewhere in the
// site, never out of it (static sites serve through such a link, "current").
func openSiteRoot(base, dir string) (*os.Root, error) {
	if rest, ok := strings.CutPrefix(dir, base+"/"); ok {
		if domain, sub, ok := strings.Cut(rest, "/"); ok && domain != "" && sub != "" {
			site, err := os.OpenRoot(base + "/" + domain)
			if err != nil {
				return nil, err
			}
			defer site.Close()
			return site.OpenRoot(sub)
		}
	}
	return os.OpenRoot(dir)
}

type osRoot struct{ r *os.Root }

func (o osRoot) Close() error { return o.r.Close() }

func rel(p string) string {
	if p == "" {
		return "."
	}
	return p
}

func kindOf(m fs.FileMode) string {
	switch {
	case m&fs.ModeSymlink != 0:
		return "link"
	case m.IsDir():
		return "dir"
	}
	return "file"
}

func (o osRoot) List(p string, limit int) ([]FileEntry, bool, error) {
	d, err := o.r.Open(rel(p))
	if err != nil {
		return nil, false, err
	}
	defer d.Close()
	st, err := d.Stat()
	if err != nil {
		return nil, false, err
	}
	if !st.IsDir() {
		return nil, false, errors.New("not a folder")
	}
	names, err := d.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	truncated := len(names) > limit
	if truncated {
		names = names[:limit]
	}
	out := make([]FileEntry, 0, len(names))
	for _, n := range names {
		child := n
		if p != "" {
			child = p + "/" + n
		}
		li, err := o.r.Lstat(child)
		if err != nil {
			continue
		}
		out = append(out, FileEntry{Name: n, Kind: kindOf(li.Mode()), Size: li.Size(), MTime: li.ModTime().Unix(), Mode: "0" + octal(li.Mode().Perm())})
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Kind == "dir") != (out[j].Kind == "dir") {
			return out[i].Kind == "dir"
		}
		return out[i].Name < out[j].Name
	})
	return out, truncated, nil
}

func octal(m fs.FileMode) string {
	const d = "01234567"
	v := uint32(m)
	return string([]byte{d[(v>>6)&7], d[(v>>3)&7], d[v&7]})
}

func (o osRoot) Read(p string, max int64) ([]byte, int64, error) {
	li, err := o.r.Lstat(p)
	if err != nil {
		return nil, 0, err
	}
	if !li.Mode().IsRegular() {
		return nil, 0, ErrNotRegular
	}
	if li.Size() > max {
		return nil, li.Size(), ErrTooBig
	}
	// Between the check above and the open the file may have been swapped for
	// a pipe; opening one for reading would block forever. So it is opened
	// without waiting, without following a link, and looked at again.
	f, err := o.r.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, 0, ErrNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(b)) > max {
		return nil, int64(len(b)), ErrTooBig
	}
	return b, int64(len(b)), nil
}

func (o osRoot) Write(p string, data []byte, uid, gid int, newMode fs.FileMode, overwrite bool) error {
	mode := newMode
	if li, err := o.r.Lstat(p); err == nil {
		if !overwrite {
			return ErrExists
		}
		if !li.Mode().IsRegular() {
			return ErrNotRegular
		}
		mode = li.Mode().Perm()
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	dir := ""
	if i := strings.LastIndex(p, "/"); i >= 0 {
		dir = p[:i+1]
	}
	tmp := dir + ".josjis-tmp-" + hex.EncodeToString(rnd[:])
	f, err := o.r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	cleanup := func() { _ = o.r.Remove(tmp) }
	if _, err := f.Write(data); err != nil {
		f.Close()
		cleanup()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		cleanup()
		return err
	}
	if uid >= 0 {
		if err := f.Chown(uid, gid); err != nil {
			f.Close()
			cleanup()
			return err
		}
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := o.r.Rename(tmp, p); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (o osRoot) Mkdir(p string, uid, gid int, mode fs.FileMode) error {
	if err := o.r.Mkdir(p, mode); err != nil {
		return err
	}
	if uid >= 0 {
		if err := o.r.Chown(p, uid, gid); err != nil {
			_ = o.r.Remove(p)
			return err
		}
	}
	return nil
}

func (o osRoot) Remove(p string, recursive bool) error {
	li, err := o.r.Lstat(p)
	if err != nil {
		return err
	}
	if li.IsDir() && recursive {
		return o.r.RemoveAll(p)
	}
	return o.r.Remove(p)
}

func (o osRoot) Rename(from, to string) error {
	if _, err := o.r.Lstat(to); err == nil {
		return ErrExists
	}
	return o.r.Rename(from, to)
}
