package actions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FS is the small set of file operations actions may use. The real
// implementation refuses any path outside a few fixed directories.
type FS interface {
	ReadFile(path string) ([]byte, error)
	WriteAtomic(path string, data []byte, mode os.FileMode) error
	MkdirAll(path string, mode os.FileMode) error
	Remove(path string) error
	Exists(path string) bool
}

// OSFS is the real file system, limited to Roots.
type OSFS struct{ Roots []string }

// DefaultFS allows exactly the places the agent writes to.
func DefaultFS() OSFS {
	return OSFS{Roots: []string{"/etc/caddy", "/var/www", "/var/lib/josjis-agent"}}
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

func (f OSFS) ReadFile(p string) ([]byte, error) {
	if err := f.check(p); err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

func (f OSFS) Exists(p string) bool {
	if f.check(p) != nil {
		return false
	}
	_, err := os.Lstat(p)
	return err == nil
}

func (f OSFS) MkdirAll(p string, mode os.FileMode) error {
	if err := f.check(p); err != nil {
		return err
	}
	return os.MkdirAll(p, mode)
}

func (f OSFS) Remove(p string) error {
	if err := f.check(p); err != nil {
		return err
	}
	return os.Remove(p)
}

// WriteAtomic writes next to the destination and renames, so a reader never
// sees a half written file. It refuses to replace a symlink.
func (f OSFS) WriteAtomic(p string, data []byte, mode os.FileMode) error {
	if err := f.check(p); err != nil {
		return err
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
