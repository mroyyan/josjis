package actions

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sshApprovalDir points the approval at a private folder owned by the test's
// user (the real one is root's) and returns the folder.
func sshApprovalDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldPath, oldOwner := SSHApprovalPath, sshApprovalOwner
	SSHApprovalPath, sshApprovalOwner = filepath.Join(dir, "ssh-keys-allowed"), os.Getuid()
	t.Cleanup(func() { SSHApprovalPath, sshApprovalOwner = oldPath, oldOwner })
	return dir
}

// allowSSH makes a valid approval, as `josjis ssh-keys allow` does.
func allowSSH(t *testing.T) {
	t.Helper()
	sshApprovalDir(t)
	if _, err := WriteSSHApproval(time.Now(), 10); err != nil {
		t.Fatal(err)
	}
}

func sshAddOne(t *testing.T) (*keyHome, error) {
	t.Helper()
	loginAs(t, "deb", "/home/deb", "1000", nil)
	h := &keyHome{}
	e := &Env{Run: h, Proc: fakeProc{}}
	p, _, _ := ed25519.GenerateKey(rand.Reader)
	line, _ := pubLine(t, p, "x")
	_, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": line}))
	return h, err
}

func mustRefuseWithHint(t *testing.T, h *keyHome, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the change was made without a valid approval")
	}
	if !strings.Contains(err.Error(), "josjis ssh-keys allow") {
		t.Fatalf("the message does not tell what to run: %v", err)
	}
	if h.file != nil {
		t.Fatal("authorized_keys was written")
	}
}

func TestSSHKeysAddNeedsALocalApproval(t *testing.T) {
	sshApprovalDir(t) // no approval file
	h, err := sshAddOne(t)
	mustRefuseWithHint(t, h, err)
}

func TestSSHKeysRemoveNeedsALocalApprovalToo(t *testing.T) {
	sshApprovalDir(t)
	loginAs(t, "deb", "/home/deb", "1000", nil)
	p, _, _ := ed25519.GenerateKey(rand.Reader)
	line, fp := pubLine(t, p, "x")
	file := line + "\n"
	h := &keyHome{file: &file}
	e := &Env{Run: h, Proc: fakeProc{}}
	_, err := SSHKeysRemove.Run(context.Background(), e, sshMustJSON(map[string]any{"fingerprint": fp, "confirm_last": true}))
	if err == nil || !strings.Contains(err.Error(), "josjis ssh-keys allow") || *h.file != file {
		t.Fatalf("removed without approval: %v", err)
	}
}

func TestListingKeysNeedsNoApproval(t *testing.T) {
	sshApprovalDir(t)
	loginAs(t, "deb", "/home/deb", "1000", nil)
	file := ""
	e := &Env{Run: &keyHome{file: &file}, Proc: fakeProc{}}
	if _, err := SSHKeysList.Run(context.Background(), e, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAnExpiredApprovalIsRefused(t *testing.T) {
	sshApprovalDir(t)
	if _, err := WriteSSHApproval(time.Now().Add(-11*time.Minute), 10); err != nil {
		t.Fatal(err)
	}
	h, err := sshAddOne(t)
	mustRefuseWithHint(t, h, err)
	if !strings.Contains(err.Error(), "expired") {
		t.Fatalf("%v", err)
	}
	if _, serr := os.Lstat(SSHApprovalPath); serr == nil {
		t.Fatal("an expired approval was left behind")
	}
}

func TestAValidApprovalWorksOnce(t *testing.T) {
	allowSSH(t)
	h, err := sshAddOne(t)
	if err != nil || h.file == nil {
		t.Fatalf("a valid approval was refused: %v", err)
	}
	if _, serr := os.Lstat(SSHApprovalPath); serr == nil {
		t.Fatal("the approval was not used up")
	}
	// A second change needs a new approval.
	loginAs(t, "deb", "/home/deb", "1000", nil)
	h2 := &keyHome{}
	e := &Env{Run: h2, Proc: fakeProc{}}
	p, _, _ := ed25519.GenerateKey(rand.Reader)
	line, _ := pubLine(t, p, "y")
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": line})); err == nil {
		t.Fatal("one approval allowed two changes")
	}
}

func TestAnInvalidKeyDoesNotUseUpTheApproval(t *testing.T) {
	allowSSH(t)
	loginAs(t, "deb", "/home/deb", "1000", nil)
	e := &Env{Run: &keyHome{}, Proc: fakeProc{}}
	if _, err := SSHKeysAdd.Run(context.Background(), e, sshMustJSON(map[string]string{"key": "not a key"})); err == nil {
		t.Fatal("accepted")
	}
	if _, err := os.Lstat(SSHApprovalPath); err != nil {
		t.Fatal("a refused request used up the approval")
	}
}

func TestAnApprovalWithTheWrongOwnerModeOrKindIsRefused(t *testing.T) {
	valid, _ := json.Marshal(sshApproval{Created: time.Now().Unix(), Expires: time.Now().Add(5 * time.Minute).Unix()})
	cases := map[string]func(t *testing.T, dir string){
		"mode 0644": func(t *testing.T, dir string) {
			mustT(t, os.WriteFile(SSHApprovalPath, valid, 0o644))
			mustT(t, os.Chmod(SSHApprovalPath, 0o644))
		},
		"mode 0666": func(t *testing.T, dir string) {
			mustT(t, os.WriteFile(SSHApprovalPath, valid, 0o600))
			mustT(t, os.Chmod(SSHApprovalPath, 0o666))
		},
		"executable": func(t *testing.T, dir string) {
			mustT(t, os.WriteFile(SSHApprovalPath, valid, 0o600))
			mustT(t, os.Chmod(SSHApprovalPath, 0o700))
		},
		"a symlink to a valid file": func(t *testing.T, dir string) {
			real := filepath.Join(dir, "real")
			mustT(t, os.WriteFile(real, valid, 0o600))
			mustT(t, os.Symlink(real, SSHApprovalPath))
		},
		"a folder": func(t *testing.T, dir string) {
			mustT(t, os.Mkdir(SSHApprovalPath, 0o700))
		},
		"wrong owner": func(t *testing.T, dir string) {
			mustT(t, os.WriteFile(SSHApprovalPath, valid, 0o600))
			sshApprovalOwner = os.Getuid() + 1 // the file is not the required user's
		},
		"garbage": func(t *testing.T, dir string) {
			mustT(t, os.WriteFile(SSHApprovalPath, []byte("yes please"), 0o600))
		},
		"valid for a day": func(t *testing.T, dir string) {
			b, _ := json.Marshal(sshApproval{Created: time.Now().Unix(), Expires: time.Now().Add(24 * time.Hour).Unix()})
			mustT(t, os.WriteFile(SSHApprovalPath, b, 0o600))
		},
		"a loose folder": func(t *testing.T, dir string) {
			mustT(t, os.WriteFile(SSHApprovalPath, valid, 0o600))
			mustT(t, os.Chmod(dir, 0o777))
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := sshApprovalDir(t)
			setup(t, dir)
			h, err := sshAddOne(t)
			mustRefuseWithHint(t, h, err)
		})
	}
}

func TestWriteSSHApprovalMakesAPrivateFileAndBoundsTheTime(t *testing.T) {
	sshApprovalDir(t)
	now := time.Now()
	exp, err := WriteSSHApproval(now, 10)
	if err != nil || !exp.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("%v %v", exp, err)
	}
	st, err := os.Lstat(SSHApprovalPath)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	for _, m := range []int{0, -1, SSHApprovalMaxMinutes + 1} {
		if _, err := WriteSSHApproval(now, m); err == nil {
			t.Errorf("%d minutes accepted", m)
		}
	}
}
