package actions

import (
	"context"
	"crypto/sha1" //nolint:gosec // WordPress publishes SHA-1
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// curlWrites is a runner whose curl writes body to the -o file.
type curlWrites struct {
	fs   *memFS
	body string
}

func (c *curlWrites) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	for i, a := range args {
		if a == "-o" {
			c.fs.files[args[i+1]] = []byte(c.body)
		}
	}
	return nil, nil
}

// noReadFS fails ReadFile for the listed paths, so a test proves a download
// is streamed and never read whole.
type noReadFS struct {
	*memFS
	deny map[string]bool
	t    *testing.T
}

func (n *noReadFS) ReadFile(p string) ([]byte, error) {
	if n.deny[p] {
		n.t.Errorf("%s was read whole", p)
		return nil, errors.New("read whole")
	}
	return n.memFS.ReadFile(p)
}

func TestHashFileStreamStopsAtTheCap(t *testing.T) {
	fs := newMemFS()
	e := &Env{Files: fs}
	fs.files["/a"] = []byte(strings.Repeat("x", 100))
	fs.files["/b"] = []byte(strings.Repeat("x", 101))
	want := sha1.Sum(fs.files["/a"])                     //nolint:gosec
	got, err := hashFileStream(e, "/a", sha1.New(), 100) //nolint:gosec
	if err != nil || got != hex.EncodeToString(want[:]) {
		t.Fatalf("at the cap: %v %q", err, got)
	}
	if _, err := hashFileStream(e, "/b", sha1.New(), 100); !errors.Is(err, ErrTooBig) { //nolint:gosec
		t.Fatalf("over the cap: %v", err)
	}
}

func TestCopyVerifiedKeepsOnlyAMatchingFile(t *testing.T) {
	fs := newMemFS()
	e := &Env{Files: fs}
	body := []byte("the pinned file")
	fs.files["/work/f"] = body
	sum := sha512.Sum512(body)
	if err := copyVerified(e, "/work/f", "/dst/f", 0o644, sha512.New(), hex.EncodeToString(sum[:]), 100); err != nil {
		t.Fatal(err)
	}
	if string(fs.files["/dst/f"]) != string(body) {
		t.Fatal("not copied")
	}
	err := copyVerified(e, "/work/f", "/dst/g", 0o644, sha512.New(), "00", 100)
	if !errors.Is(err, errHashMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if _, ok := fs.files["/dst/g"]; ok {
		t.Fatal("a file that did not match was left in place")
	}
	if err := copyVerified(e, "/work/f", "/dst/h", 0o644, sha512.New(), hex.EncodeToString(sum[:]), 5); !errors.Is(err, ErrTooBig) {
		t.Fatalf("over the cap: %v", err)
	}
	if _, ok := fs.files["/dst/h"]; ok {
		t.Fatal("a too large file was left in place")
	}
}

func TestOSFSCopyVerifiedLeavesNothingBehindOnAMismatch(t *testing.T) {
	dir := t.TempDir()
	e := &Env{Files: OSFS{Roots: []string{dir}}}
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	mustT(t, os.WriteFile(src, []byte("data"), 0o600))
	if err := copyVerified(e, src, dst, 0o644, sha512.New(), "00", 100); !errors.Is(err, errHashMismatch) {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("a temporary file or the destination was left: %v", ents)
	}
	sum := sha512.Sum512([]byte("data"))
	mustT(t, copyVerified(e, src, dst, 0o644, sha512.New(), hex.EncodeToString(sum[:]), 100))
	if b, _ := os.ReadFile(dst); string(b) != "data" {
		t.Fatal("not copied")
	}
}

func TestEnsureWPCLIStreamsTheDownload(t *testing.T) {
	body := "wp-cli phar"
	old := wpcliSHA512
	s := sha512.Sum512([]byte(body))
	wpcliSHA512 = hex.EncodeToString(s[:])
	t.Cleanup(func() { wpcliSHA512 = old })
	mem := newMemFS()
	fs := &noReadFS{memFS: mem, deny: map[string]bool{webRoot + "/.josjis-work-wpcli/wp-cli.phar": true}, t: t}
	cw := &curlWrites{fs: mem, body: body}
	e := env(&fakeRunner{})
	e.Run = cw
	e.Files = fs
	if err := ensureWPCLI(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if string(mem.files[wpcliPath]) != body {
		t.Fatal("WP-CLI was not put in place")
	}
	// A wrong download is discarded and nothing is installed.
	delete(mem.files, wpcliPath)
	cw.body = "evil"
	if err := ensureWPCLI(t.Context(), e); err == nil {
		t.Fatal("a download with the wrong checksum was accepted")
	}
	if _, ok := mem.files[wpcliPath]; ok {
		t.Fatal("a wrong WP-CLI was installed")
	}
}

func TestReadBoundedAtAndOverTheCap(t *testing.T) {
	fs := newMemFS()
	e := &Env{Files: fs}
	fs.files["/at"] = []byte(strings.Repeat("a", smallSiteFile))
	fs.files["/over"] = []byte(strings.Repeat("a", smallSiteFile+1))
	if b, err := readBounded(e, "/at", smallSiteFile); err != nil || len(b) != smallSiteFile {
		t.Fatalf("at the cap: %v", err)
	}
	if _, err := readBounded(e, "/over", smallSiteFile); !errors.Is(err, ErrTooBig) {
		t.Fatalf("over the cap: %v", err)
	}
	if b, err := readHead(e, "/over", pluginHeadBytes); err != nil || len(b) != pluginHeadBytes {
		t.Fatalf("head: %v %d", err, len(b))
	}
}

func TestAStrictReadIsCappedAtFourMiB(t *testing.T) {
	l := newSiteLayout(t)
	at, over := filepath.Join(l.pub, "at"), filepath.Join(l.pub, "over")
	mustT(t, os.WriteFile(at, make([]byte, maxStrictRead), 0o644))
	mustT(t, os.WriteFile(over, make([]byte, maxStrictRead+1), 0o644))
	if maxStrictRead != 4<<20 {
		t.Fatalf("maxStrictRead is %d", maxStrictRead)
	}
	if b, err := l.fs.ReadFile(at); err != nil || len(b) != maxStrictRead {
		t.Fatalf("at the cap: %v", err)
	}
	if _, err := l.fs.ReadFile(over); !errors.Is(err, ErrTooBig) {
		t.Fatalf("over the cap: %v", err)
	}
}

func TestACallerOfAWpConfigRefusesAHugeOne(t *testing.T) {
	fs := newMemFS()
	e := &Env{Files: fs}
	fs.files["/c"] = []byte("define('DB_NAME','x');" + strings.Repeat("//", smallSiteFile))
	if _, err := readBounded(e, "/c", smallSiteFile); !errors.Is(err, ErrTooBig) {
		t.Fatal(err)
	}
}

func TestTheGuardCapsAStatementThatIsNotRowData(t *testing.T) {
	big := func(first string, n int) string {
		return first + " x " + strings.Repeat("a", n) + ";\n"
	}
	cases := []struct {
		name, engine, dump string
		refused            bool
	}{
		{"plain at 1 MiB", "mariadb", "SET @a='" + strings.Repeat("a", guardMaxPlain-20) + "';\n", false},
		{"plain over 1 MiB", "mariadb", "SET @a='" + strings.Repeat("a", guardMaxPlain+10) + "';\n", true},
		{"create at 4 MiB", "mariadb", "CREATE TABLE t (a text DEFAULT '" + strings.Repeat("a", guardMaxStatement-60) + "');\n", false},
		{"create over 4 MiB", "mariadb", "CREATE TABLE t (a text DEFAULT '" + strings.Repeat("a", guardMaxStatement+10) + "');\n", true},
		{"mariadb insert streams", "mariadb", "INSERT INTO `t` VALUES ('" + strings.Repeat("a", 6<<20) + "');\n", false},
	}
	_ = big
	for _, c := range cases {
		_, err := guardAll(t, c.engine, "shop", "", c.dump)
		if (err != nil) != c.refused {
			t.Errorf("%s: err=%v, want refused=%v", c.name, err, c.refused)
		}
	}
}
