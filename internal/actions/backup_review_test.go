package actions

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"sort"
	"strings"
	"testing"
)

func mkTar(files map[string]string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	_ = tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		_ = tw.WriteHeader(&tar.Header{Name: "./" + n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[n]))})
		_, _ = tw.Write([]byte(files[n]))
	}
	_ = tw.Close()
	return b.Bytes()
}

func readTar(t *testing.T, s string) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(strings.NewReader(s))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = string(b)
	}
}

// assertSandboxedAs checks that a tar of dom's folder ran in a unit as the
// site's own user with no write access and nothing but that folder visible.
func assertSandboxedAs(t *testing.T, calls []string, dom string) {
	t.Helper()
	user, found := siteUser(dom), false
	for _, c := range calls {
		if !strings.Contains(c, systemdRun+" ") && !strings.HasPrefix(c, systemdRun+" ") {
			continue
		}
		if !strings.Contains(c, " -C "+webRoot+"/"+dom+" .") {
			continue
		}
		found = true
		for _, p := range []string{"User=" + user + " ", "Group=" + user + " ", "NoNewPrivileges=yes", "CapabilityBoundingSet= ", "ProtectSystem=strict", "PrivateNetwork=yes", "TemporaryFileSystem=/var/www:ro", "BindReadOnlyPaths=" + webRoot + "/" + dom + " ", "InaccessiblePaths=-/var/lib/josjis"} {
			if !strings.Contains(c, "--property="+p) {
				t.Errorf("the unit for %s lacks %s: %s", dom, p, c)
			}
		}
		if strings.Contains(c, "ReadWritePaths") || strings.Contains(c, "BindPaths="+webRoot) || strings.Contains(c, "--property=User=root") {
			t.Errorf("the unit for %s can write or is root: %s", dom, c)
		}
	}
	if !found {
		t.Errorf("no sandboxed tar for %s in %v", dom, calls)
	}
}

// noRootSiteTar fails when a tar --create ran outside a unit, i.e. as root.
func noRootSiteTar(t *testing.T, calls []string) {
	t.Helper()
	for _, c := range calls {
		if strings.Contains(c, tarBinary+" --create") && !strings.Contains(c, systemdRun) {
			t.Errorf("a site tree was read as root: %s", c)
		}
	}
}

func TestBackupOfOneSiteReadsItAsTheSite(t *testing.T) {
	e, fs, r := backupEnv()
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php","isolation":"service"},{"domain":"app.example.com","kind":"app"}]`)
	fs.dirs["/var/www/blog.example.com"] = true
	fs.dirs["/var/www/app.example.com"] = true
	for _, d := range []string{"blog.example.com", "app.example.com"} {
		if _, err := bcall(BackupCreate, e, `{"scope":"site","name":"`+d+`"}`); err != nil {
			t.Fatal(err)
		}
		assertSandboxedAs(t, r.calls, d)
	}
	noRootSiteTar(t, r.calls)
}

func TestBackupOfAllSitesReadsEachAsItsOwnUserAndKeepsStaticOnes(t *testing.T) {
	e, fs, r := backupEnv()
	fs.files[sitesPath] = []byte(`[{"domain":"a.example.com","kind":"php"},{"domain":"b.example.com","kind":"app"},{"domain":"s.example.com","kind":"static"},{"domain":"gone.example.com","kind":"php"}]`)
	for _, d := range []string{"a.example.com", "b.example.com", "s.example.com", ".quarantine-a.example.com-1"} {
		fs.dirs["/var/www/"+d] = true
	}
	r.tars = map[string][]byte{
		"a.example.com": mkTar(map[string]string{"public/a.php": "A"}),
		"b.example.com": mkTar(map[string]string{"data/b": "B"}),
		"s.example.com": mkTar(map[string]string{"current/index.html": "S"}),
	}
	res, err := bcall(BackupCreate, e, `{"scope":"sites"}`)
	if err != nil {
		t.Fatal(err)
	}
	got := readTar(t, decrypt(t, e, fs, res.(map[string]any)["file"].(string)))
	for k, v := range map[string]string{"./a.example.com/public/a.php": "A", "./b.example.com/data/b": "B", "./s.example.com/current/index.html": "S"} {
		if got[k] != v {
			t.Errorf("%s = %q", k, got[k])
		}
	}
	for k := range got {
		if strings.Contains(k, "quarantine") || strings.Contains(k, "gone") {
			t.Errorf("a folder that is not a site is in the backup: %s", k)
		}
	}
	assertSandboxedAs(t, r.calls, "a.example.com")
	assertSandboxedAs(t, r.calls, "b.example.com")
	// A static site runs no code and has no user; root reads it, and only it.
	for _, c := range r.calls {
		if strings.Contains(c, tarBinary+" --create") && !strings.Contains(c, systemdRun) && !strings.Contains(c, "-C /var/www/s.example.com .") {
			t.Errorf("root read something other than the static site: %s", c)
		}
	}
}

func TestBackupOfASiteItsUserCannotReadFailsClearly(t *testing.T) {
	e, fs, r := backupEnv()
	fs.dirs["/var/www/blog.example.com"] = true
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"}]`)
	r.failOn = "blog.example.com"
	_, err := bcall(BackupCreate, e, `{"scope":"site","name":"blog.example.com"}`)
	var ae *Error
	if !errors.As(err, &ae) || !strings.Contains(ae.Message, "read as the site's own user") {
		t.Fatalf("error: %v", err)
	}
	for n := range fs.files {
		if strings.HasPrefix(n, backupDir+"/") {
			t.Errorf("a failed backup left %s behind", n)
		}
	}
}

func TestBackupOfAFolderThatIsNotASiteIsRefused(t *testing.T) {
	e, fs, r := backupEnv()
	fs.dirs["/var/www/other.example.com"] = true
	if _, err := bcall(BackupCreate, e, `{"scope":"site","name":"other.example.com"}`); err == nil {
		t.Fatal("a folder that is not a site was archived")
	}
	if len(r.calls) != 0 {
		t.Errorf("calls: %v", r.calls)
	}
}

func TestWPCloneReadsTheOriginalAsItsOwnUserAndUnpacksAsRoot(t *testing.T) {
	e, _, c := cloneEnv()
	if _, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"staging.example.com","staging":true}`); err != nil {
		t.Fatal(err)
	}
	assertSandboxedAs(t, c.calls, "blog.example.com")
	noRootSiteTar(t, c.calls)
	// The copy is unpacked as root into the root-only staging folder.
	if indexOf(c.calls, "pipe "+tarBinary+" --extract --file - -C /var/www/.restore-staging.example.com") < 0 {
		t.Errorf("calls: %v", c.calls)
	}
}

func TestSiteFilesOfAFailedCloneAreReportedClearly(t *testing.T) {
	e, _, c := cloneEnv()
	c.failTar = true
	_, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"staging.example.com"}`)
	if err == nil {
		t.Fatal("expected failure")
	}
}
