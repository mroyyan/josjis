package actions

import (
	"context"
	"io"
	"strings"
	"testing"
)

type nopPipe struct{}

func (nopPipe) RunPipe(ctx context.Context, bin string, in io.Reader, args ...string) error {
	_, _ = io.Copy(io.Discard, in)
	return nil
}

func TestSFTPMountsAreRestartedAfterASiteRestoreSwapsTheFolder(t *testing.T) {
	e, _, f := sftpEnv(t)
	k, _ := newKey(t, "")
	create(t, e, "ann", k)
	k2, _ := newKey(t, "")
	create(t, e, "bob", k2)
	ua, ub := sftpUser("blog.example.com", "ann"), sftpUser("blog.example.com", "bob")
	// A suspended account has no mount; a restore must not mount it again.
	st := loadState(t, e)
	for i := range st.Accounts {
		if st.Accounts[i].Name == "bob" {
			st.Accounts[i].Suspended = true
		}
	}
	if err := saveSFTP(e, st); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	s := Site{Domain: "blog.example.com", Kind: "php"}
	if _, err := restoreSiteTree(context.Background(), e, nopPipe{}, s, strings.NewReader(""), true); err != nil {
		t.Fatal(err)
	}
	if !f.has("systemctl restart -- "+sftpMountUnit(ua)) || f.has(sftpMountUnit(ub)) {
		t.Errorf("mounts not restarted:\n%s", strings.Join(f.calls, "\n"))
	}
}

func TestSFTPRemovalDropsTheStateEvenWhenSshdRefusesTheSmallerFile(t *testing.T) {
	e, fs, f := sftpEnv(t)
	k, _ := newKey(t, "")
	create(t, e, "ann", k)
	k2, _ := newKey(t, "")
	create(t, e, "bob", k2)
	u := sftpUser("blog.example.com", "ann")
	f.failPre = true // sshd refuses a candidate file that still names an account
	_, _ = SiteRemove.Run(context.Background(), e, []byte(`{"domain":"blog.example.com"}`))
	if n := len(loadState(t, e).Accounts); n != 0 {
		t.Errorf("%d phantom account(s) kept in the state", n)
	}
	if _, ok := fs.files[sftpKeyFile(u)]; ok {
		t.Error("key file kept")
	}
	if !f.has("systemctl disable --now -- " + sftpMountUnit(u)) {
		t.Error("mount not stopped")
	}
}
