package actions

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAllowedFoldersCanBeListedButNeverRemovedOrReplaced(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := OSFS{Roots: []string{root}}
	names, err := f.ReadDir(root)
	if err != nil || len(names) != 1 || names[0] != "a" {
		t.Fatalf("listing the folder: %v %v", names, err)
	}
	if !f.Exists(root) {
		t.Fatal("the folder itself should be visible")
	}
	// But it can never be changed.
	if err := f.RemoveAll(root); err == nil {
		t.Fatal("removed an allowed folder")
	}
	if err := f.Remove(root); err == nil {
		t.Fatal("removed an allowed folder")
	}
	if err := f.WriteAtomic(root, []byte("x"), 0o600); err == nil {
		t.Fatal("replaced an allowed folder")
	}
	if err := f.Chown(root, 0, 0); err == nil {
		t.Fatal("changed the owner of an allowed folder")
	}
	if err := f.Symlink("x", root); err == nil {
		t.Fatal("replaced an allowed folder with a link")
	}
	// A sibling of the allowed folder, or its parent, is still outside.
	for _, p := range []string{filepath.Dir(root), root + "x", root + "/../x"} {
		if _, err := f.ReadDir(p); err == nil {
			t.Errorf("listed %s", p)
		}
		if f.Exists(p) {
			t.Errorf("%s exists", p)
		}
	}
}

func TestMkdirAllCanCreateAnAllowedFolderButNotItsParents(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "state")
	f := OSFS{Roots: []string{root}}
	if err := f.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(root); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", st, err)
	}
	deep := OSFS{Roots: []string{filepath.Join(base, "missing", "deep")}}
	if err := deep.MkdirAll(filepath.Join(base, "missing", "deep"), 0o700); err == nil {
		t.Fatal("created the parents of an allowed folder")
	}
}
