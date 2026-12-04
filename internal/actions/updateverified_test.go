package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// swapAfterVerify is a runner that, once the program has been verified and its
// test start asked for, has the unprivileged downloader rewrite its download.
type swapAfterVerify struct{ inner *updRunner }

func (s *swapAfterVerify) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	j := strings.Join(args, " ")
	if strings.HasSuffix(j, " version") || strings.Contains(j, "--refresh-units") {
		s.inner.fs.files[updateWork+"/josjis-linux-"+runtime.GOARCH] = []byte("EVIL")
	}
	return s.inner.Run(ctx, bin, args...)
}

func TestUpdateRunsAndInstallsOnlyTheVerifiedCopy(t *testing.T) {
	e, r, fs := updEnv(t, true)
	e.Run = &swapAfterVerify{r}
	if _, err := UpdateApply.Run(context.Background(), e, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer()))); err != nil {
		t.Fatal(err)
	}
	if string(fs.files[binPath]) != "NEW-BINARY" {
		t.Fatalf("the installed program is %q: what the downloader wrote after the check was used", fs.files[binPath])
	}
	ran := 0
	for _, c := range r.calls {
		if strings.HasSuffix(c, " version") || strings.Contains(c, "--refresh-units") {
			ran++
			if !strings.Contains(c, updateVerified+"/") || strings.Contains(c, updateWork) {
				t.Errorf("run from outside the verified folder: %s", c)
			}
		}
	}
	if ran != 2 {
		t.Fatalf("%d runs", ran)
	}
	for f := range fs.files {
		if strings.HasPrefix(f, updateVerified) || strings.HasPrefix(f, updateWork) {
			t.Errorf("left behind: %s", f)
		}
	}
}

func TestUpdateKeepsNothingWhenTheChecksumDoesNotMatch(t *testing.T) {
	e, r, fs := updEnv(t, false)
	if _, err := UpdateApply.Run(context.Background(), e, []byte(fmt.Sprintf(`{"version":"v%s"}`, newer()))); err == nil {
		t.Fatal("a bad download was installed")
	}
	for _, c := range r.calls {
		if strings.Contains(c, updateVerified) {
			t.Errorf("a program that did not match was run: %s", c)
		}
	}
	if string(fs.files[binPath]) != "OLD-BINARY" {
		t.Fatal("the program changed")
	}
}

func TestAVerifiedCopyIsMadeFromARegularFileOnly(t *testing.T) {
	www := t.TempDir()
	outside := t.TempDir()
	fs := OSFS{Roots: []string{www}, NoFollow: []string{www}}
	e := &Env{Files: fs}
	body := []byte("a program")
	sum := sha256.Sum256(body)
	name := "josjis-linux-" + runtime.GOARCH
	sums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
	real := filepath.Join(outside, "real")
	mustT(t, os.WriteFile(real, body, 0o755))
	dl := filepath.Join(www, "dl")
	keep := filepath.Join(www, "ok")
	mustT(t, os.Symlink(real, dl))
	if err := verifyAndKeep(e, dl, keep, sums, name); err == nil {
		t.Fatal("a link was followed")
	}
	if _, err := os.Lstat(keep); err == nil {
		t.Fatal("a copy was made from a link")
	}
	mustT(t, os.Remove(dl))
	mustT(t, os.WriteFile(dl, body, 0o644))
	mustT(t, verifyAndKeep(e, dl, keep, sums, name))
	st, err := os.Stat(keep)
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", st, err)
	}
	if b, _ := os.ReadFile(keep); string(b) != string(body) {
		t.Fatal("wrong content")
	}
}
