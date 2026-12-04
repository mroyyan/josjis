package actions

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type tent struct {
	name string
	typ  byte
	body string
	link string
	size int64 // header size when it differs from the body
}

func mkArtifact(t *testing.T, ents ...tent) []byte {
	t.Helper()
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.link}
		switch typ {
		case tar.TypeReg:
			h.Size = int64(len(e.body))
			if e.size != 0 {
				h.Size = e.size
			}
		case tar.TypeDir:
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg && e.size == 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil && !strings.Contains(err.Error(), "missed writing") {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func shaOf(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func good(t *testing.T) []byte {
	return mkArtifact(t, tent{name: "./", typ: tar.TypeDir}, tent{name: "index.html", body: "<h1>hi</h1>"}, tent{name: "css/", typ: tar.TypeDir}, tent{name: "css/a.css", body: "a{}"})
}

func TestScanArtifactAcceptsAPlainBuild(t *testing.T) {
	sum, err := ScanArtifact(bytes.NewReader(good(t)))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Files != 2 || sum.Dirs != 1 || sum.Bytes != int64(len("<h1>hi</h1>")+len("a{}")) || len(sum.Tree) != 64 {
		t.Fatalf("%+v", sum)
	}
}

func TestScanArtifactRefusesHostileArchives(t *testing.T) {
	old1, old2, old3 := artifactMaxBytes, artifactMaxFiles, artifactMaxEntries
	defer func() { artifactMaxBytes, artifactMaxFiles, artifactMaxEntries = old1, old2, old3 }()
	artifactMaxBytes, artifactMaxFiles = 1<<20, 3

	bomb := mkArtifact(t, tent{name: "zeros", body: strings.Repeat("\x00", 4<<20)})
	if len(bomb) > 10<<10 {
		t.Fatalf("the bomb is not small: %d", len(bomb))
	}
	manyFiles := []tent{}
	for i := 0; i < 5; i++ {
		manyFiles = append(manyFiles, tent{name: "f" + string(rune('a'+i)), body: "x"})
	}
	var notGzip = []byte("this is not an archive")
	truncated := good(t)
	truncated = truncated[:len(truncated)-12]
	cases := map[string][]byte{
		"absolute name":     mkArtifact(t, tent{name: "/etc/cron.d/x", body: "x"}),
		"dot dot":           mkArtifact(t, tent{name: "../evil", body: "x"}),
		"dot dot inside":    mkArtifact(t, tent{name: "a/../../evil", body: "x"}),
		"backslash":         mkArtifact(t, tent{name: `a\..\evil`, body: "x"}),
		"empty part":        mkArtifact(t, tent{name: "a//b", body: "x"}),
		"symlink":           mkArtifact(t, tent{name: "link", typ: tar.TypeSymlink, link: "/etc"}, tent{name: "ok", body: "x"}),
		"symlink up":        mkArtifact(t, tent{name: "link", typ: tar.TypeSymlink, link: "../../.."}, tent{name: "ok", body: "x"}),
		"hard link":         mkArtifact(t, tent{name: "ok", body: "x"}, tent{name: "h", typ: tar.TypeLink, link: "/etc/shadow"}),
		"device":            mkArtifact(t, tent{name: "dev", typ: tar.TypeChar}, tent{name: "ok", body: "x"}),
		"block device":      mkArtifact(t, tent{name: "dev", typ: tar.TypeBlock}, tent{name: "ok", body: "x"}),
		"fifo":              mkArtifact(t, tent{name: "p", typ: tar.TypeFifo}, tent{name: "ok", body: "x"}),
		"same file twice":   mkArtifact(t, tent{name: "a", body: "1"}, tent{name: "a", body: "2"}),
		"file and folder":   mkArtifact(t, tent{name: "a", body: "1"}, tent{name: "a/", typ: tar.TypeDir}),
		"no files":          mkArtifact(t, tent{name: "d/", typ: tar.TypeDir}),
		"not gzip":          notGzip,
		"truncated":         truncated,
		"tar bomb":          bomb,
		"claimed huge size": mkArtifact(t, tent{name: "big", size: 1 << 40}),
		"too many files":    mkArtifact(t, manyFiles...),
		"over-long segment": mkArtifact(t, tent{name: strings.Repeat("a", 300), body: "x"}),
		"empty input":       {},
	}
	for name, b := range cases {
		if _, err := ScanArtifact(bytes.NewReader(b)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	artifactMaxEntries = 2
	if _, err := ScanArtifact(bytes.NewReader(good(t))); err == nil {
		t.Error("too many entries was accepted")
	}
}

func TestUnpackStaysInsideTheReleaseAndVerifies(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "release")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	b := mkArtifact(t, tent{name: "./", typ: tar.TypeDir}, tent{name: "index.html", body: "hi"}, tent{name: "bin/", typ: tar.TypeDir}, tent{name: "bin/run", body: "#!x"})
	arc := filepath.Join(root, "a.tar.gz")
	if err := os.WriteFile(arc, b, 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := ScanArtifact(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if err := unpackArtifactReal(arc, dest, sum); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "bin/run")); string(got) != "#!x" {
		t.Fatalf("%q", got)
	}
	// A different expectation (the archive "changed") is refused.
	dest2 := filepath.Join(root, "release2")
	_ = os.Mkdir(dest2, 0o755)
	bad := sum
	bad.Tree = strings.Repeat("0", 64)
	if err := unpackArtifactReal(arc, dest2, bad); err == nil {
		t.Fatal("a tree that does not match was accepted")
	}
}

// Even if the scan were skipped, the unpacker itself keeps every member inside
// the release: names that leave it are refused, links are not created, and a
// file written "through" a link name lands inside the folder.
func TestUnpackerConfinesMembersWithoutTheScan(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, ents := range map[string][]tent{
		"dot dot":  {{name: "../outside/x", body: "pwn"}},
		"absolute": {{name: outside + "/x", body: "pwn"}},
		"symlink then write": {
			{name: "l", typ: tar.TypeSymlink, link: outside},
			{name: "l/x", body: "pwn"},
		},
	} {
		dest := filepath.Join(root, "rel-"+strings.ReplaceAll(name, " ", "-"))
		_ = os.Mkdir(dest, 0o755)
		rt, err := os.OpenRoot(dest)
		if err != nil {
			t.Fatal(err)
		}
		gz, _ := gzip.NewReader(bytes.NewReader(mkArtifact(t, ents...)))
		_, _ = readSyncTar(gz, rt)
		rt.Close()
		if _, err := os.Lstat(filepath.Join(outside, "x")); err == nil {
			t.Fatalf("%s: a file was written outside the release", name)
		}
		if fi, err := os.Lstat(filepath.Join(dest, "l")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s: a link was created", name)
		}
	}
}

// ---- activation, with an in-memory site and real temporary artifact folders

type artifactRig struct {
	e     *Env
	fs    *memFS
	r     *argvRunner
	stage string
}

func newArtifactRig(t *testing.T, kind string) *artifactRig {
	t.Helper()
	oldStage, oldCopy, oldFree, oldUnpack := artifactStageDir, artifactCopyDir, syncFree, unpackArtifact
	t.Cleanup(func() {
		artifactStageDir, artifactCopyDir, syncFree, unpackArtifact = oldStage, oldCopy, oldFree, oldUnpack
	})
	tmp := t.TempDir()
	artifactStageDir, artifactCopyDir = filepath.Join(tmp, "stage"), filepath.Join(tmp, "copy")
	syncFree = func(string) (uint64, error) { return 1 << 40, nil }
	e, fs, r := deployEnv(t)
	site := `{"domain":"example.com","kind":"static"}`
	if kind == "app" {
		site = `{"domain":"example.com","kind":"app","runtime":"go","port":3000}`
	}
	fs.files[sitesPath] = []byte(`[` + site + `,{"domain":"shop.example.com","kind":"php"}]`)
	// The memory file system cannot be unpacked into, so the unpacker records
	// what it was given and creates the files the scan counted.
	unpackArtifact = func(archive, dest string, want ArtifactSummary) error {
		if _, err := os.Stat(archive); err != nil {
			return err
		}
		fs.dirs[dest] = true
		fs.files[dest+"/index.html"] = []byte("hi")
		if kind == "app" {
			fs.files[dest+"/app"] = []byte("elf")
		}
		return nil
	}
	return &artifactRig{e: e, fs: fs, r: r, stage: artifactStageDir}
}

func (g *artifactRig) put(t *testing.T, domain string, b []byte) string {
	t.Helper()
	sha := shaOf(b)
	dir := filepath.Join(g.stage, domain)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sha+".tar.gz"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return sha
}

func TestActivateUnpacksSwitchesAndKeepsTheOldRelease(t *testing.T) {
	g := newArtifactRig(t, "static")
	sha := g.put(t, "example.com", good(t))
	res, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["release"] != "20261201-103002" || m["result"] != "live" || m["previous"] != "initial" || m["sha256"] != sha {
		t.Fatalf("%v", m)
	}
	if g.fs.links["/var/www/example.com/current"] != "releases/20261201-103002" {
		t.Fatalf("current: %v", g.fs.links)
	}
	if !g.fs.dirs["/var/www/example.com/releases/initial"] {
		t.Fatal("the old release is gone")
	}
	var meta ReleaseMeta
	if err := json.Unmarshal(g.fs.files["/var/www/example.com/releases/20261201-103002.json"], &meta); err != nil || meta.Artifact != sha {
		t.Fatalf("meta: %v %+v", err, meta)
	}
	var chmod bool
	for _, c := range g.fs.trees {
		chmod = chmod || c == "/var/www/example.com/releases/20261201-103002 -1:-1 755/644"
	}
	if !chmod {
		t.Fatalf("modes were not set: %v", g.fs.trees)
	}
	if entries, _ := os.ReadDir(artifactCopyDir); len(entries) != 0 {
		t.Fatalf("the agent's copy was left behind: %v", entries)
	}
	// Roll back with the existing action.
	if _, err := run(DeployRollback, g.e, `{"domain":"example.com","release":"initial"}`); err != nil {
		t.Fatal(err)
	}
	if g.fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("rollback did not switch back")
	}
}

func TestActivateTwiceMakesTwoReleases(t *testing.T) {
	g := newArtifactRig(t, "static")
	sha := g.put(t, "example.com", good(t))
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err != nil {
		t.Fatal(err)
	}
	// Same second: a new release with the next free second, the first one kept.
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err != nil {
		t.Fatalf("a second activation in the same second was refused: %v", err)
	}
	if !g.fs.Exists("/var/www/example.com/releases/20261201-103002") || !g.fs.Exists("/var/www/example.com/releases/20261201-103003") {
		t.Fatalf("the two activations did not make two releases: %v", g.fs.dirs)
	}
	g.e.Now = func() time.Time { return time.Date(2026, 12, 1, 10, 31, 0, 0, time.UTC) }
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err != nil {
		t.Fatal(err)
	}
	if g.fs.links["/var/www/example.com/current"] != "releases/20261201-103100" {
		t.Fatalf("%v", g.fs.links)
	}
}

func TestActivateRefusesWhatDoesNotMatch(t *testing.T) {
	g := newArtifactRig(t, "static")
	b := good(t)
	sha := g.put(t, "example.com", b)
	// The file under that name is not what the name says.
	other := mkArtifact(t, tent{name: "other.txt", body: "x"})
	if err := os.WriteFile(artifactPath("example.com", sha), other, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("hash mismatch: %v", err)
	}
	// An artifact waiting for another site is not found for this one.
	sha2 := g.put(t, "shop.example.com", b)
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha2+`"}`); err == nil {
		t.Fatal("an artifact of another site was activated")
	}
	// A PHP site is not deployable.
	if _, err := run(ArtifactActivate, g.e, `{"domain":"shop.example.com","sha256":"`+sha2+`"}`); err == nil {
		t.Fatal("a PHP site accepted an artifact")
	}
	// A symlink inside is refused before any release folder exists.
	evil := mkArtifact(t, tent{name: "l", typ: tar.TypeSymlink, link: "/etc"}, tent{name: "ok", body: "x"})
	sha3 := g.put(t, "example.com", evil)
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha3+`"}`); err == nil {
		t.Fatal("an archive with a link was activated")
	}
	if g.fs.dirs["/var/www/example.com/releases/20261201-103002"] || g.fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("a refused artifact changed the site")
	}
	// Bad parameters.
	for _, body := range []string{`{"domain":"example.com","sha256":"ABC"}`, `{"domain":"example.com","sha256":"` + strings.ToUpper(sha) + `"}`, `{"domain":"../x","sha256":"` + sha + `"}`, `{"domain":"example.com","sha256":"../../etc/passwd"}`} {
		if _, err := run(ArtifactActivate, g.e, body); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestActivateAnAppRestartsItAndPutsTheOldReleaseBackIfItDoesNotStart(t *testing.T) {
	g := newArtifactRig(t, "app")
	sha := g.put(t, "example.com", good(t))
	g.fs.files["/var/www/example.com/releases/initial/app"] = []byte("old")
	res, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["release"] == "" {
		t.Fatal("no release")
	}
	var restarted bool
	for _, c := range g.r.calls {
		restarted = restarted || strings.Contains(c, "restart")
	}
	if !restarted {
		t.Fatalf("the app was not restarted: %v", g.r.calls)
	}
	// Now a release that does not start.
	g.e.Now = func() time.Time { return time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC) }
	g.r.failOn = "restart"
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err == nil {
		t.Fatal("a release that does not start was kept")
	}
	if g.fs.links["/var/www/example.com/current"] != "releases/20261201-103002" {
		t.Fatalf("the previous release was not put back: %v", g.fs.links)
	}
	if g.fs.dirs["/var/www/example.com/releases/20261201-110000"] {
		t.Fatal("the failed release was kept")
	}
}

func TestActivateAnAppWithoutItsProgramIsRefused(t *testing.T) {
	g := newArtifactRig(t, "app")
	unpackArtifact = func(archive, dest string, want ArtifactSummary) error {
		g.fs.dirs[dest] = true
		g.fs.files[dest+"/index.html"] = []byte("hi")
		return nil
	}
	sha := g.put(t, "example.com", good(t))
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err == nil || !strings.Contains(err.Error(), "no app") {
		t.Fatalf("%v", err)
	}
	if g.fs.links["/var/www/example.com/current"] != "releases/initial" {
		t.Fatal("the site was switched")
	}
}

func TestActivateNeverFollowsALinkAtTheStagedPath(t *testing.T) {
	g := newArtifactRig(t, "static")
	sha := shaOf(good(t))
	dir := filepath.Join(g.stage, "example.com")
	_ = os.MkdirAll(dir, 0o700)
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, good(t), 0o600)
	if err := os.Symlink(secret, filepath.Join(dir, sha+".tar.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err == nil {
		t.Fatal("a link in the artifact folder was followed")
	}
	_ = context.Background
}

// Found on a real server: release records were written 0600 by root, and a
// backup of an app runs tar as the site's user, so every backup of an app
// with a deployed release failed (tar: Cannot open: Permission denied).
func TestAnAppsReleaseRecordsAreReadableByItsBackup(t *testing.T) {
	g := newArtifactRig(t, "app")
	sha := g.put(t, "example.com", good(t))
	g.fs.files["/var/www/example.com/releases/initial/app"] = []byte("old")
	if _, err := run(ArtifactActivate, g.e, `{"domain":"example.com","sha256":"`+sha+`"}`); err != nil {
		t.Fatal(err)
	}
	rec := "/var/www/example.com/releases/20261201-103002.json"
	if g.fs.modes[rec] != 0o644 {
		t.Fatalf("record mode %o", g.fs.modes[rec])
	}
	// A record left 0600 by an older version is made readable before a backup;
	// nothing else in releases/ is touched, and other kinds of site are not.
	old := "/var/www/example.com/releases/20261130-090000.json"
	g.fs.files[old], g.fs.modes[old] = []byte(`{"id":"20261130-090000"}`), 0o600
	g.fs.files["/var/www/example.com/releases/notes.json"], g.fs.modes["/var/www/example.com/releases/notes.json"] = []byte("x"), 0o600
	repairSiteTmp(g.e, Site{Domain: "example.com", Kind: "app"})
	if g.fs.modes[old] != 0o644 || g.fs.modes["/var/www/example.com/releases/notes.json"] != 0o600 {
		t.Fatalf("modes %o %o", g.fs.modes[old], g.fs.modes["/var/www/example.com/releases/notes.json"])
	}
	g.fs.modes[old] = 0o600
	repairSiteTmp(g.e, Site{Domain: "example.com", Kind: "php"})
	repairSiteTmp(g.e, Site{Domain: "example.com", Kind: "static"})
	if g.fs.modes[old] != 0o600 {
		t.Fatal("a record of a site that is not an app was changed")
	}
}
