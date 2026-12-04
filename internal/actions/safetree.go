package actions

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Root works on folders that a site's own code can rearrange while root is
// busy in them (a folder swapped for a link, a file for a pipe). Everything in
// this file therefore works on file descriptors: a path is opened once, from
// the allowed folder it lies in, one name at a time and without following any
// link, and every later step names a single entry relative to a folder that is
// already open. Whatever the site does in the meantime, nothing outside the
// folder that was opened can be reached.

// TreeSpec says what SetTree does to every folder and regular file of a tree.
type TreeSpec struct {
	// UID and GID are the new owner; -1 leaves that part as it is.
	UID, GID int
	// DirMode and FileMode are the new permission bits; 0 leaves them. The
	// setuid, setgid and sticky bits are always dropped when a mode is set.
	DirMode, FileMode os.FileMode
	// KeepExec gives a file that had any execute bit an execute bit wherever
	// FileMode has a read bit (what chmod's capital X does).
	KeepExec bool
}

// maxTreeDepth bounds how deep a walk goes; each level holds one descriptor.
const maxTreeDepth = 512

// maxStrictRead is the most ReadFile reads from a folder a site can write.
// The agent has 64 MiB in all and ReadAll can briefly hold twice the file, so
// callers that need more stream the file with Open.
const maxStrictRead = 4 << 20

var (
	errTreeTooDeep = errors.New("actions: the folder tree is too deep")
	errChanged     = errors.New("actions: an entry changed while it was being worked on")
	errIsLink      = errors.New("actions: a link is in the way and is never followed")
)

// anchor finds the allowed folder that holds p (the longest match) and the
// names below it. The allowed folder itself is the server's and is opened
// normally; everything under it is opened without following links.
func (f OSFS) anchor(p string) (string, []string, error) {
	best := ""
	for _, r := range f.Roots {
		if (p == r || strings.HasPrefix(p, r+"/")) && len(r) > len(best) {
			best = r
		}
	}
	if best == "" {
		return "", nil, fmt.Errorf("actions: path %q is outside the allowed directories", p)
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(p, best), "/")
	if rest == "" {
		return best, nil, nil
	}
	parts := strings.Split(rest, "/")
	for _, s := range parts {
		if s == "" || s == "." || s == ".." {
			return "", nil, fmt.Errorf("actions: path %q is not allowed", p)
		}
	}
	return best, parts, nil
}

// strict reports whether p lies under an allowed folder that a site can write
// into, where every operation must refuse links.
func (f OSFS) strict(p string) bool {
	for _, r := range f.NoFollow {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

func openDirFD(dirfd int, name string) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.EINTR {
			continue
		}
		if err == unix.ELOOP {
			return -1, errIsLink
		}
		return fd, err
	}
}

// walkTo opens the folder at root/parts..., refusing a link at every step.
func walkTo(root string, parts []string) (int, error) {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: root, Err: err}
	}
	for _, name := range parts {
		next, err := openDirFD(fd, name)
		unix.Close(fd)
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: name, Err: err}
		}
		fd = next
	}
	return fd, nil
}

// openDir opens the folder p without following a link anywhere below its
// allowed folder.
func (f OSFS) openDir(p string) (int, error) {
	root, parts, err := f.anchor(p)
	if err != nil {
		return -1, err
	}
	return walkTo(root, parts)
}

// openParent opens the folder that holds p, as openDir, and returns the last name.
func (f OSFS) openParent(p string) (int, string, error) {
	root, parts, err := f.anchor(p)
	if err != nil {
		return -1, "", err
	}
	if len(parts) == 0 {
		return -1, "", fmt.Errorf("actions: path %q is an allowed folder itself", p)
	}
	fd, err := walkTo(root, parts[:len(parts)-1])
	if err != nil {
		return -1, "", err
	}
	return fd, parts[len(parts)-1], nil
}

func sameFile(a, b *unix.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }

func isType(st *unix.Stat_t, t uint32) bool { return st.Mode&unix.S_IFMT == t }

// openNodeAt opens the folder or regular file name in dirfd, never following
// a link, never blocking on a pipe and never opening a device, and checks
// that what was opened is what was looked at. A file that may not be read
// (only an unprivileged test meets that; root may always read) is opened as
// an O_PATH descriptor, which still allows a change of owner and mode.
func openNodeAt(dirfd int, name string) (int, unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, st, err
	}
	var flags int
	switch {
	case isType(&st, unix.S_IFDIR):
		flags = unix.O_RDONLY | unix.O_DIRECTORY
	case isType(&st, unix.S_IFREG):
		flags = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOCTTY
	case isType(&st, unix.S_IFLNK):
		return -1, st, errIsLink
	default:
		return -1, st, ErrNotRegular
	}
	fd, err := unix.Openat(dirfd, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.EACCES && isType(&st, unix.S_IFREG) {
		fd, err = unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		if err == unix.ELOOP {
			err = errIsLink
		}
		return -1, st, err
	}
	var now unix.Stat_t
	if err := unix.Fstat(fd, &now); err != nil {
		unix.Close(fd)
		return -1, st, err
	}
	if !sameFile(&st, &now) || st.Mode&unix.S_IFMT != now.Mode&unix.S_IFMT {
		unix.Close(fd)
		return -1, st, errChanged
	}
	return fd, now, nil
}

// fchmod changes the mode through a descriptor; an O_PATH descriptor (see
// openNodeAt) goes through its /proc entry, which names that very inode.
func fchmod(fd int, mode uint32) error {
	err := unix.Fchmod(fd, mode)
	if err == unix.EBADF {
		return unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode)
	}
	return err
}

func fchown(fd, uid, gid int) error {
	return unix.Fchownat(fd, "", uid, gid, unix.AT_EMPTY_PATH)
}

// readNames lists a folder from its descriptor, sorted. The descriptor stays open.
func readNames(fd int) ([]string, error) {
	dup, err := unix.Dup(fd)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(dup), "dir")
	defer d.Close()
	// The copy shares the read position: start from the top every time.
	if _, err := unix.Seek(dup, 0, io.SeekStart); err != nil {
		return nil, err
	}
	names, err := d.Readdirnames(-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

func (s TreeSpec) apply(fd int, st *unix.Stat_t) error {
	var want uint32
	if isType(st, unix.S_IFDIR) {
		want = uint32(s.DirMode.Perm())
	} else {
		want = uint32(s.FileMode.Perm())
		if want != 0 && s.KeepExec && st.Mode&0o111 != 0 {
			want |= (want & 0o444) >> 2
		}
	}
	// Modes first, while the owner is still the old one.
	if want != 0 && st.Mode&0o7777 != want {
		if err := fchmod(fd, want); err != nil {
			return err
		}
	}
	uid, gid := s.UID, s.GID
	if uid >= 0 && uint32(uid) == st.Uid {
		uid = -1
	}
	if gid >= 0 && uint32(gid) == st.Gid {
		gid = -1
	}
	if uid >= 0 || gid >= 0 {
		return fchown(fd, uid, gid)
	}
	return nil
}

// setTreeAt applies spec to name in dirfd and, for a folder, to everything in it.
// Links get the owner (never a mode, never followed); pipes, sockets and
// devices are left alone. A regular file with more than one name that is not
// already the new owner's is not given to a non-root user: it may be another
// name for a file outside the tree.
func setTreeAt(dirfd int, name string, spec TreeSpec, depth int) error {
	if depth > maxTreeDepth {
		return errTreeTooDeep
	}
	fd, st, err := openNodeAt(dirfd, name)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil // removed meanwhile: nothing to do
	case err == errIsLink:
		if spec.UID < 0 && spec.GID < 0 {
			return nil
		}
		if err := unix.Fchownat(dirfd, name, spec.UID, spec.GID, unix.AT_SYMLINK_NOFOLLOW); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		return nil
	case err == ErrNotRegular:
		return nil
	case err != nil:
		return &os.PathError{Op: "open", Path: name, Err: err}
	}
	defer unix.Close(fd)
	if isType(&st, unix.S_IFREG) {
		if st.Nlink > 1 && spec.UID > 0 && st.Uid != uint32(spec.UID) {
			return nil
		}
		return spec.apply(fd, &st)
	}
	if err := spec.apply(fd, &st); err != nil {
		return err
	}
	names, err := readNames(fd)
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := setTreeAt(fd, n, spec, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// SetTree applies spec to dir and everything under it without following a
// link or leaving dir, whatever is swapped in while it runs.
func (f OSFS) SetTree(dir string, spec TreeSpec) error {
	if err := f.check(dir); err != nil {
		return err
	}
	pfd, name, err := f.openParent(dir)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	return setTreeAt(pfd, name, spec, 0)
}

func (f OSFS) ChownTree(dir string, uid, gid int) error {
	return f.SetTree(dir, TreeSpec{UID: uid, GID: gid})
}

func (f OSFS) ChownTreeMode(dir string, uid, gid int, dirMode, fileMode os.FileMode) error {
	return f.SetTree(dir, TreeSpec{UID: uid, GID: gid, DirMode: dirMode, FileMode: fileMode})
}

// listFilesAt adds the regular files under fd to out as paths below prefix.
func listFilesAt(fd int, prefix string, limit int, out *[]string, depth int) (bool, error) {
	if depth > maxTreeDepth {
		return false, nil
	}
	names, err := readNames(fd)
	if err != nil {
		return false, nil // unreadable folders are skipped, not fatal
	}
	for _, n := range names {
		var st unix.Stat_t
		if unix.Fstatat(fd, n, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			continue
		}
		switch {
		case isType(&st, unix.S_IFREG):
			if len(*out) >= limit {
				return true, nil
			}
			*out = append(*out, prefix+n)
		case isType(&st, unix.S_IFDIR):
			sub, err := openDirFD(fd, n)
			if err != nil {
				continue
			}
			trunc, _ := listFilesAt(sub, prefix+n+"/", limit, out, depth+1)
			unix.Close(sub)
			if trunc {
				return true, nil
			}
		}
	}
	return false, nil
}

// ListFiles returns the regular files under dir (never links, pipes or
// devices), never following a link.
func (f OSFS) ListFiles(dir string, limit int) ([]string, bool, error) {
	if err := f.checkRead(dir); err != nil {
		return nil, false, err
	}
	fd, err := f.openDir(dir)
	if err != nil {
		return nil, false, err
	}
	defer unix.Close(fd)
	var out []string
	trunc, err := listFilesAt(fd, "", limit, &out, 0)
	return out, trunc, err
}

// TreeEntry is one entry ListTree found: its path below the folder that was
// listed and what it is ('d' a folder, 'f' a regular file, 'l' a link, 'o'
// anything else: a pipe, a socket or a device).
type TreeEntry struct {
	Path string
	Kind byte
}

// listTreeAt adds every entry under fd to out. Unlike listFilesAt it reports a
// folder it cannot read as an error: a check of a release must see everything.
func listTreeAt(fd int, prefix string, limit int, out *[]TreeEntry, depth int) (bool, error) {
	if depth > maxTreeDepth {
		return false, errTreeTooDeep
	}
	names, err := readNames(fd)
	if err != nil {
		return false, err
	}
	for _, n := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(fd, n, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return false, err
		}
		if len(*out) >= limit {
			return true, nil
		}
		kind := byte('o')
		switch {
		case isType(&st, unix.S_IFREG):
			kind = 'f'
		case isType(&st, unix.S_IFDIR):
			kind = 'd'
		case isType(&st, unix.S_IFLNK):
			kind = 'l'
		}
		*out = append(*out, TreeEntry{Path: prefix + n, Kind: kind})
		if kind != 'd' {
			continue
		}
		sub, err := openDirFD(fd, n)
		if err == errIsLink { // swapped for a link just now: report it as one
			(*out)[len(*out)-1].Kind = 'l'
			continue
		}
		if err != nil {
			return false, err
		}
		trunc, err := listTreeAt(sub, prefix+n+"/", limit, out, depth+1)
		unix.Close(sub)
		if trunc || err != nil {
			return trunc, err
		}
	}
	return false, nil
}

// ListTree returns every entry under dir (folders, files, links and anything
// else, each with its kind), never following a link, up to limit entries.
func (f OSFS) ListTree(dir string, limit int) ([]TreeEntry, bool, error) {
	if err := f.check(dir); err != nil {
		return nil, false, err
	}
	fd, err := f.openDir(dir)
	if err != nil {
		return nil, false, err
	}
	defer unix.Close(fd)
	var out []TreeEntry
	trunc, err := listTreeAt(fd, "", limit, &out, 0)
	return out, trunc, err
}

func stripAt(fd int, n *int, depth int) error {
	if depth > maxTreeDepth {
		return errTreeTooDeep
	}
	names, err := readNames(fd)
	if err != nil {
		return err
	}
	for _, name := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return err
		}
		switch {
		case isType(&st, unix.S_IFLNK):
			if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				return err
			}
			*n++
		case isType(&st, unix.S_IFDIR):
			sub, err := openDirFD(fd, name)
			if err == errIsLink { // swapped for a link just now: remove it too
				if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
					return err
				}
				*n++
				continue
			}
			if err != nil {
				return err
			}
			err = stripAt(sub, n, depth+1)
			unix.Close(sub)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// maxSiblingCopy is the largest file CopySiblingLinks copies in place of a link.
const maxSiblingCopy = 1 << 20

// CopySiblingLinks replaces every symlink under dir whose target is a plain
// name in the same folder (no "/", not "." or "..") and is a regular file of
// at most 1 MiB with a copy of that file. Other links are left for
// StripSymlinks. A pinned release can ship such links (Nextcloud 35 has 121
// "x.js.map.license -> x.js.license"); removing them makes its own integrity
// check report missing files.
func (f OSFS) CopySiblingLinks(dir string) (int, error) {
	if err := f.check(dir); err != nil {
		return 0, err
	}
	fd, err := f.openDir(dir)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	n := 0
	err = copySiblingsAt(fd, &n, 0)
	return n, err
}

// siblingTarget says whether a link target names an entry of the same folder.
func siblingTarget(t string) bool {
	return t != "" && t != "." && t != ".." && !strings.ContainsRune(t, '/') && !strings.ContainsRune(t, 0)
}

func copySiblingsAt(fd int, n *int, depth int) error {
	if depth > maxTreeDepth {
		return errTreeTooDeep
	}
	names, err := readNames(fd)
	if err != nil {
		return err
	}
	for _, name := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if errors.Is(err, unix.ENOENT) {
				continue
			}
			return err
		}
		switch {
		case isType(&st, unix.S_IFLNK):
			ok, err := copySibling(fd, name)
			if err != nil {
				return err
			}
			if ok {
				*n++
			}
		case isType(&st, unix.S_IFDIR):
			sub, err := openDirFD(fd, name)
			if err == errIsLink {
				continue // StripSymlinks removes it
			}
			if err != nil {
				return err
			}
			err = copySiblingsAt(sub, n, depth+1)
			unix.Close(sub)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// copySibling replaces the link name in fd with a copy of its sibling target,
// when the target is a small regular file; it reports whether it did.
func copySibling(fd int, name string) (bool, error) {
	buf := make([]byte, unix.PathMax)
	k, err := unix.Readlinkat(fd, name, buf)
	if err != nil || k >= len(buf) || !siblingTarget(string(buf[:k])) {
		return false, nil
	}
	src, err := unix.Openat(fd, string(buf[:k]), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return false, nil // a link to a link, or to nothing
	}
	defer unix.Close(src)
	var st unix.Stat_t
	if unix.Fstat(src, &st) != nil || !isType(&st, unix.S_IFREG) || st.Size > maxSiblingCopy {
		return false, nil
	}
	data := make([]byte, st.Size+1)
	got := 0
	for got < len(data) {
		m, err := unix.Read(src, data[got:])
		if err != nil {
			return false, err
		}
		if m == 0 {
			break
		}
		got += m
	}
	if int64(got) != st.Size {
		return false, nil // changed while it was read
	}
	if err := unix.Unlinkat(fd, name, 0); err != nil {
		return false, err
	}
	dst, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return false, err
	}
	for off := 0; off < got; {
		m, err := unix.Write(dst, data[off:got])
		if err != nil {
			unix.Close(dst)
			return false, err
		}
		off += m
	}
	return true, unix.Close(dst)
}

// StripSymlinks removes symlinks from a downloaded tree. A link in a
// repository could point at any file on the server, and the web server would
// follow it.
func (f OSFS) StripSymlinks(dir string) (int, error) {
	if err := f.check(dir); err != nil {
		return 0, err
	}
	fd, err := f.openDir(dir)
	if err != nil {
		return 0, err
	}
	defer unix.Close(fd)
	n := 0
	err = stripAt(fd, &n, 0)
	return n, err
}

// removeAt removes name in dirfd and, for a folder, everything in it, never
// following a link.
func removeAt(dirfd int, name string, depth int) error {
	if depth > maxTreeDepth {
		return errTreeTooDeep
	}
	err := unix.Unlinkat(dirfd, name, 0)
	if err == nil || errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != unix.EISDIR && err != unix.EPERM {
		return err
	}
	fd, err := openDirFD(dirfd, name)
	if err == errIsLink { // swapped meanwhile: remove the link itself
		return removeAt(dirfd, name, depth+1)
	}
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	for round := 0; ; round++ {
		names, err := readNames(fd)
		if err != nil {
			unix.Close(fd)
			return err
		}
		if len(names) == 0 || round > 64 {
			break
		}
		for _, n := range names {
			if err := removeAt(fd, n, depth+1); err != nil {
				unix.Close(fd)
				return err
			}
		}
	}
	unix.Close(fd)
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

func tmpName(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// ---- strict single-entry operations (folders a site can write into) --------

func (f OSFS) strictReadFile(p string) ([]byte, error) {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return nil, err
	}
	defer unix.Close(pfd)
	fh, err := openRegularAt(pfd, name, p)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, maxStrictRead+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxStrictRead {
		return nil, ErrTooBig
	}
	return b, nil
}

// openRegularAt opens a regular file for reading without following a link and
// without blocking on a pipe; anything but a regular file is refused.
func openRegularAt(dirfd int, name, p string) (*os.File, error) {
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		if err == unix.ELOOP {
			err = errIsLink
		}
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || !isType(&st, unix.S_IFREG) {
		unix.Close(fd)
		return nil, &os.PathError{Op: "open", Path: p, Err: ErrNotRegular}
	}
	// A regular file never blocks; reads go back to the usual mode.
	_ = unix.SetNonblock(fd, false)
	return os.NewFile(uintptr(fd), p), nil
}

func (f OSFS) strictWriteAtomic(p string, data []byte, mode os.FileMode) error {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && isType(&st, unix.S_IFLNK) {
		return fmt.Errorf("actions: %q is a symlink", p)
	}
	tmp := tmpName(".josjis-")
	fd, err := unix.Openat(pfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return &os.PathError{Op: "create", Path: p, Err: err}
	}
	fh := os.NewFile(uintptr(fd), tmp)
	drop := func() { _ = unix.Unlinkat(pfd, tmp, 0) }
	if _, err := fh.Write(data); err != nil {
		fh.Close()
		drop()
		return err
	}
	if err := fh.Chmod(mode); err != nil {
		fh.Close()
		drop()
		return err
	}
	if err := fh.Sync(); err != nil {
		fh.Close()
		drop()
		return err
	}
	if err := fh.Close(); err != nil {
		drop()
		return err
	}
	if err := unix.Renameat(pfd, tmp, pfd, name); err != nil {
		drop()
		return &os.LinkError{Op: "rename", Old: tmp, New: p, Err: err}
	}
	return nil
}

func (f OSFS) strictChmod(p string, mode os.FileMode) error {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	fd, _, err := openNodeAt(pfd, name)
	if err != nil {
		return &os.PathError{Op: "chmod", Path: p, Err: err}
	}
	defer unix.Close(fd)
	return fchmod(fd, uint32(mode.Perm()))
}

func (f OSFS) strictChown(p string, uid, gid int) error {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	if err := unix.Fchownat(pfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &os.PathError{Op: "lchown", Path: p, Err: err}
	}
	return nil
}

func (f OSFS) strictRemove(p string) error {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	err = unix.Unlinkat(pfd, name, 0)
	if err == unix.EISDIR || err == unix.EPERM {
		err = unix.Unlinkat(pfd, name, unix.AT_REMOVEDIR)
	}
	if err != nil {
		return &os.PathError{Op: "remove", Path: p, Err: err}
	}
	return nil
}

func (f OSFS) strictRemoveAll(p string) error {
	pfd, name, err := f.openParent(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer unix.Close(pfd)
	if err := removeAt(pfd, name, 0); err != nil {
		return &os.PathError{Op: "removeall", Path: p, Err: err}
	}
	return nil
}

func (f OSFS) strictMkdirAll(p string, mode os.FileMode) error {
	root, parts, err := f.anchor(p)
	if err != nil {
		return err
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: root, Err: err}
	}
	perm := uint32(mode.Perm())
	for i, name := range parts {
		created := false
		next, err := openDirFD(fd, name)
		if errors.Is(err, unix.ENOENT) {
			if err := unix.Mkdirat(fd, name, perm); err != nil && !errors.Is(err, unix.EEXIST) {
				unix.Close(fd)
				return &os.PathError{Op: "mkdir", Path: p, Err: err}
			}
			created = true
			next, err = openDirFD(fd, name)
		}
		unix.Close(fd)
		if err != nil {
			return &os.PathError{Op: "mkdir", Path: p, Err: err}
		}
		fd = next
		if created || i == len(parts)-1 {
			var st unix.Stat_t
			if err := unix.Fstat(fd, &st); err != nil {
				unix.Close(fd)
				return err
			}
			if st.Mode&0o7777 != perm {
				if err := unix.Fchmod(fd, perm); err != nil {
					unix.Close(fd)
					return err
				}
			}
		}
	}
	unix.Close(fd)
	return nil
}

func (f OSFS) strictRename(from, to string) error {
	pf, nf, err := f.openParent(from)
	if err != nil {
		return err
	}
	defer unix.Close(pf)
	pt, nt, err := f.openParent(to)
	if err != nil {
		return err
	}
	defer unix.Close(pt)
	if err := unix.Renameat(pf, nf, pt, nt); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func (f OSFS) strictReadDir(p string) ([]string, error) {
	fd, err := f.openDir(p)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return readNames(fd)
}

func (f OSFS) strictReadlink(p string) (string, error) {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return "", err
	}
	defer unix.Close(pfd)
	buf := make([]byte, 4096)
	n, err := unix.Readlinkat(pfd, name, buf)
	if err != nil {
		return "", &os.PathError{Op: "readlink", Path: p, Err: err}
	}
	return string(buf[:n]), nil
}

func (f OSFS) strictSymlink(target, link string) error {
	pfd, name, err := f.openParent(link)
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	tmp := name + ".josjis-tmp"
	_ = unix.Unlinkat(pfd, tmp, 0)
	if err := unix.Symlinkat(target, pfd, tmp); err != nil {
		return &os.LinkError{Op: "symlink", Old: target, New: link, Err: err}
	}
	if err := unix.Renameat(pfd, tmp, pfd, name); err != nil {
		_ = unix.Unlinkat(pfd, tmp, 0)
		return &os.LinkError{Op: "rename", Old: tmp, New: link, Err: err}
	}
	return nil
}

func (f OSFS) strictOpen(p string) (*os.File, error) {
	pfd, name, err := f.openParent(p)
	if err != nil {
		return nil, err
	}
	defer unix.Close(pfd)
	return openRegularAt(pfd, name, p)
}

func (f OSFS) strictLstat(p string) (unix.Stat_t, error) {
	var st unix.Stat_t
	pfd, name, err := f.openParent(p)
	if err != nil {
		return st, err
	}
	defer unix.Close(pfd)
	if err := unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return st, &os.PathError{Op: "lstat", Path: p, Err: err}
	}
	return st, nil
}
