package actions

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type tarEntry struct {
	name string
	typ  byte
	body string
	link string
	mode int64
}

func buildTar(t *testing.T, es ...tarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range es {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: mode, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var goodTar = []tarEntry{
	{name: "./", typ: tar.TypeDir},
	{name: "./public/", typ: tar.TypeDir},
	{name: "./public/index.php", body: "<?php echo 1;"},
	{name: "./public/bin/run.sh", body: "#!/bin/sh", mode: 0o4755},
	{name: "./public/a/b/c.txt", body: "deep"},
	{name: "./public/link", typ: tar.TypeSymlink, link: "/etc"},
}

// syncRunner streams a fixed tar and records how it was asked to.
type syncRunner struct {
	calls []string
	tar   []byte
	err   error
}

func (s *syncRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, bin+" "+strings.Join(args, " "))
	return nil, nil
}
func (s *syncRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	s.calls = append(s.calls, "stream "+bin+" "+strings.Join(args, " "))
	if s.err != nil {
		_, _ = w.Write(s.tar[:len(s.tar)/2])
		return s.err
	}
	_, err := w.Write(s.tar)
	return err
}

func syncEnv(t *testing.T, tarBytes []byte) (*Env, *memFS, *syncRunner) {
	t.Helper()
	old, oldFree := syncRoot, syncFree
	syncRoot = filepath.Join(t.TempDir(), "sitesync")
	syncFree = func(string) (uint64, error) { return 1 << 40, nil }
	t.Cleanup(func() { syncRoot, syncFree = old, oldFree })
	r := &syncRunner{tar: tarBytes}
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Run, e.Files = r, fs
	e.LookupUser = func(string) (int, int, error) { return 990, 989, nil }
	clock := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e.Now = func() time.Time { clock = clock.Add(time.Second); return clock }
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"},{"domain":"static.example.com","kind":"static"},{"domain":"api.example.com","kind":"proxy","port":3000}]`)
	fs.dirs[webRoot+"/blog.example.com"] = true
	fs.dirs[webRoot+"/static.example.com"] = true
	fs.dirs[webRoot+"/api.example.com"] = true
	return e, fs, r
}

func pack(t *testing.T, e *Env, body string) (string, syncMeta) {
	t.Helper()
	res, err := run(SiteSyncPack, e, body)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	return m["id"].(string), m["meta"].(syncMeta)
}

// ship copies a pack through the read and write actions, as the panel does.
func ship(t *testing.T, e, d *Env, id string) {
	t.Helper()
	for _, part := range []string{"files", "meta"} {
		var off int64
		for {
			rb, err := run(SiteSyncRead, e, fmt.Sprintf(`{"id":"%s","part":"%s","offset":%d,"length":%d}`, id, part, off, map[string]int{"files": 7, "meta": 4096}[part]))
			if err != nil {
				t.Fatal(err)
			}
			m := rb.(map[string]any)
			raw, _ := base64.StdEncoding.DecodeString(m["data"].(string))
			if len(raw) > 0 || off == 0 {
				if _, err := run(SiteSyncWrite, d, fmt.Sprintf(`{"id":"%s","part":"%s","offset":%d,"data":"%s"}`, id, part, off, m["data"])); err != nil {
					t.Fatal(err)
				}
			}
			off += int64(len(raw))
			if m["eof"] == true || len(raw) == 0 {
				break
			}
		}
	}
	// The panel discards the source's pack once it is across.
	if _, err := run(SiteSyncDiscard, e, `{"id":"`+id+`"}`); err != nil {
		t.Fatal(err)
	}
}

func TestSyncTarRefusesWhatCouldLeaveTheFolderAndSkipsLinks(t *testing.T) {
	for _, name := range []string{"/etc/passwd", "../x", "./../x", "a/../../x", "a/./b", "a//b", "a\\..\\b", "", strings.Repeat("a", 300), strings.Repeat("a/", 3000) + "z"} {
		_, err := readSyncTar(bytes.NewReader(buildTar(t, tarEntry{name: name, body: "x"})), nil)
		if err == nil {
			t.Errorf("accepted the name %q", name)
		}
	}
	if _, _, err := safeSyncName("a\x00b"); err == nil {
		t.Error("a NUL was accepted")
	}
	// Links, devices and pipes are never created: skipped and counted.
	dir := t.TempDir()
	rt, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	sum, err := readSyncTar(bytes.NewReader(buildTar(t,
		tarEntry{name: "link", typ: tar.TypeSymlink, link: "/etc"},
		tarEntry{name: "link/passwd", body: "pwned"},
		tarEntry{name: "hard", typ: tar.TypeLink, link: "../../etc/passwd"},
		tarEntry{name: "dev", typ: tar.TypeChar},
		tarEntry{name: "pipe", typ: tar.TypeFifo},
		tarEntry{name: "ok.txt", body: "fine"},
	)), rt)
	if err != nil || sum.Skipped != 4 || sum.Count != 2 {
		t.Fatalf("%+v %v", sum, err)
	}
	// "link" was not made a link, so the next member is an ordinary file in a real folder inside the root.
	if b, err := os.ReadFile(filepath.Join(dir, "link", "passwd")); err != nil || string(b) != "pwned" {
		t.Fatalf("the member went somewhere else: %v", err)
	}
	for _, n := range []string{"hard", "dev", "pipe"} {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			t.Errorf("%s was created", n)
		}
	}
}

func TestSyncTarLimitsAndDuplicates(t *testing.T) {
	oe, of, ob := syncMaxEntries, syncMaxFiles, syncMaxBytes
	defer func() { syncMaxEntries, syncMaxFiles, syncMaxBytes = oe, of, ob }()
	three := buildTar(t, tarEntry{name: "a", body: "1"}, tarEntry{name: "b", body: "2"}, tarEntry{name: "c", body: "3"})
	syncMaxEntries = 2
	if _, err := readSyncTar(bytes.NewReader(three), nil); err == nil {
		t.Error("too many entries accepted")
	}
	syncMaxEntries, syncMaxFiles = 10, 2
	if _, err := readSyncTar(bytes.NewReader(three), nil); err == nil {
		t.Error("too many files accepted")
	}
	syncMaxFiles, syncMaxBytes = 10, 2
	if _, err := readSyncTar(bytes.NewReader(three), nil); err == nil {
		t.Error("too many bytes accepted")
	}
	syncMaxBytes = ob
	if _, err := readSyncTar(bytes.NewReader(buildTar(t, tarEntry{name: "a", body: "1"}, tarEntry{name: "./a", body: "2"})), nil); err == nil {
		t.Error("a file named twice was accepted")
	}
	// A damaged tar.
	if _, err := readSyncTar(bytes.NewReader(three[:1100]), nil); err == nil {
		t.Error("a cut tar was accepted")
	}
	if _, err := readSyncTar(strings.NewReader("this is not a tar archive at all, not even close, "+strings.Repeat("x", 600)), nil); err == nil {
		t.Error("garbage accepted")
	}
}

func TestSyncPackReadsAsTheSiteAndLeavesUploadsOutUnlessAsked(t *testing.T) {
	e, fs, r := syncEnv(t, buildTar(t, goodTar...))
	id, meta := pack(t, e, `{"domain":"blog.example.com"}`)
	if meta.Count != 3 || meta.Skipped != 1 || len(meta.Tree) != 64 || meta.Uploads {
		t.Fatalf("%+v", meta)
	}
	last := r.calls[len(r.calls)-1]
	if !strings.Contains(last, "systemd-run") || !strings.Contains(last, "User=pblog") && !strings.Contains(last, "--property=User=") {
		t.Fatalf("a PHP site must be read as its own user in a unit: %s", last)
	}
	for _, d := range syncUploadDirs {
		if !strings.Contains(last, "--exclude="+d) {
			t.Errorf("%s not excluded: %s", d, last)
		}
	}
	if _, ok := fs.files[syncOutDir+"/"+id+".files.tar.gz"]; !ok {
		t.Fatal("no pack file")
	}
	_, _ = pack(t, e, `{"domain":"blog.example.com","uploads":true}`)
	if last := r.calls[len(r.calls)-1]; strings.Contains(last, "uploads") {
		t.Fatalf("uploads were asked for: %s", last)
	}
	// A static site is read by tar directly, as a backup does.
	_, _ = pack(t, e, `{"domain":"static.example.com"}`)
	if last := r.calls[len(r.calls)-1]; !strings.HasPrefix(last, "stream "+tarBinary) {
		t.Fatalf("%s", last)
	}
}

func TestSyncPackRefusesBadRequestsAndCleansUpAfterFailures(t *testing.T) {
	e, fs, r := syncEnv(t, buildTar(t, goodTar...))
	for _, b := range []string{
		`{}`, `{"domain":"../etc"}`, `{"domain":"nope.example.com"}`, `{"domain":"api.example.com"}`, // a proxy site has no files
		`{"domain":"blog.example.com","id":"` + tid + `"}`, `{"domain":"blog.example.com","part":"files"}`, `{"domain":"blog.example.com","offset":1}`,
		`{"domain":"blog.example.com","data":"x"}`, `{"domain":"blog.example.com","extra":1}`, `{"domain":"BLOG.example.com"}`,
	} {
		if _, err := run(SiteSyncPack, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	// The tar program fails half way.
	r.err = errors.New("tar: Permission denied")
	if _, err := run(SiteSyncPack, e, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("a failed tar produced a pack")
	}
	r.err = nil
	// The site's tar holds a name that would leave the folder (a tampered tool, or a bug).
	r.tar = buildTar(t, tarEntry{name: "../../etc/cron.d/x", body: "x"})
	if _, err := run(SiteSyncPack, e, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("a hostile tar produced a pack")
	}
	// A tar over the limits.
	old := syncMaxFiles
	syncMaxFiles = 1
	r.tar = buildTar(t, goodTar...)
	if _, err := run(SiteSyncPack, e, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("a site over the file limit produced a pack")
	}
	syncMaxFiles = old
	for p := range fs.files {
		if strings.HasPrefix(p, syncOutDir) {
			t.Errorf("a failed pack left %s behind", p)
		}
	}
}

// A static or app site keeps its releases side by side with a "current" link
// the copy does not carry; the copy says which release was live (seen on a
// real server: a copy of releases/ alone did not say which one was served).
func TestSyncRecordsWhichReleaseOfAStaticSiteWasLive(t *testing.T) {
	e, fs, _ := syncEnv(t, buildTar(t, tarEntry{name: "./releases/initial/index.html", body: "old"}, tarEntry{name: "./releases/20260101-000000/index.html", body: "new"}))
	d, _ := peer(e)
	fs.links[webRoot+"/static.example.com/current"] = "releases/20260101-000000"
	if _, err := run(SiteSyncAccept, d, `{"domain":"static.example.com"}`); err != nil {
		t.Fatal(err)
	}
	id, meta := pack(t, e, `{"domain":"static.example.com"}`)
	if meta.Live != "releases/20260101-000000" {
		t.Fatalf("live %q", meta.Live)
	}
	ship(t, e, d, id)
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"static.example.com"}`); err != nil {
		t.Fatal(err)
	}
	res, err := run(SiteSyncList, d, `{"domain":"static.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `"live":"releases/20260101-000000"`) {
		t.Fatalf("%s", b)
	}
	// A link that is not a release of the site is not passed on.
	fs.links[webRoot+"/static.example.com/current"] = "/etc"
	if _, meta := pack(t, e, `{"domain":"static.example.com"}`); meta.Live != "" {
		t.Fatalf("live %q", meta.Live)
	}
}

func TestSyncEndToEndVerifiesVersionsAndPrunes(t *testing.T) {
	e, _, _ := syncEnv(t, buildTar(t, goodTar...))
	d, dfs := peer(e)
	var rels []string
	for i := 0; i < 5; i++ {
		id, _ := pack(t, e, `{"domain":"blog.example.com"}`)
		ship(t, e, d, id)
		res, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`)
		if err != nil {
			t.Fatal(err)
		}
		m := res.(map[string]any)
		if m["verified"] != true || m["files"] != 3 || m["skipped"] != 1 {
			t.Fatalf("%v", m)
		}
		rels = append(rels, m["release"].(string))
		for p := range dfs.files {
			if strings.HasPrefix(p, syncOutDir) {
				t.Errorf("the pack %s was not discarded", p)
			}
		}
	}
	base := filepath.Join(syncRoot, "blog.example.com")
	if l, _ := os.Readlink(filepath.Join(base, "current")); l != "releases/"+rels[4] {
		t.Fatalf("current -> %q", l)
	}
	ents, _ := os.ReadDir(filepath.Join(base, "releases"))
	dirs := 0
	for _, d := range ents {
		if d.IsDir() {
			dirs++
		}
	}
	if dirs != syncKeep {
		t.Fatalf("%d releases kept, want %d", dirs, syncKeep)
	}
	// What is there: files, executable bit kept, no setuid, no link, root of the release only.
	cur := filepath.Join(base, "current")
	if b, err := os.ReadFile(filepath.Join(cur, "public/a/b/c.txt")); err != nil || string(b) != "deep" {
		t.Fatalf("%v", err)
	}
	fi, _ := os.Stat(filepath.Join(cur, "public/bin/run.sh"))
	if fi.Mode().Perm() != 0o755 || fi.Mode()&os.ModeSetuid != 0 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := os.Lstat(filepath.Join(cur, "public/link")); err == nil {
		t.Fatal("a link was created")
	}
	// The list shows the three kept releases, the newest as current.
	res, err := run(SiteSyncList, d, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if !strings.Contains(string(b), `"current":"`+rels[4]+`"`) || strings.Count(string(b), `"verified"`) != 0 || strings.Count(string(b), `"tree_sha256"`) != 3 {
		t.Fatalf("%s", b)
	}
	if _, err := run(SiteSyncList, d, `{"domain":"../x"}`); err == nil {
		t.Fatal("list accepted a bad domain")
	}
	if _, err := run(SiteSyncDrop, d, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(base); err == nil {
		t.Fatal("not dropped")
	}
	if _, err := run(SiteSyncDrop, d, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("dropping what is not there succeeded")
	}
	if !SiteSyncDrop.Sensitive || SiteSyncDrop.MinRole != RoleAdmin {
		t.Fatal("dropping a copy needs a second factor")
	}
}

func TestSyncReceiveRefusesTamperedPacksAndKeepsTheCurrentCopy(t *testing.T) {
	e, _, _ := syncEnv(t, buildTar(t, goodTar...))
	d, dfs := peer(e)
	id, _ := pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	cur := func() string { l, _ := os.Readlink(filepath.Join(syncRoot, "blog.example.com", "current")); return l }
	before := cur()
	nReleases := func() int { return len(syncReleaseIDs("blog.example.com")) }

	try := func(name string, mutate func(files, meta map[string][]byte, id string), domain string) {
		t.Helper()
		nid, _ := pack(t, e, `{"domain":"blog.example.com"}`)
		ship(t, e, d, nid)
		mutate(dfs.files, dfs.files, nid)
		_, err := run(SiteSyncReceive, d, `{"id":"`+nid+`","domain":"`+domain+`"}`)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		if cur() != before || nReleases() != 1 {
			t.Errorf("%s: the copy changed (%s, %d releases)", name, cur(), nReleases())
		}
		for p := range dfs.files {
			if strings.HasPrefix(p, syncOutDir) {
				t.Errorf("%s: %s left behind", name, p)
			}
		}
	}
	try("a flipped byte", func(f, _ map[string][]byte, id string) {
		p := syncOutDir + "/" + id + ".files.tar.gz"
		f[p] = append([]byte{}, f[p]...)
		f[p][len(f[p])/2] ^= 0xff
	}, "blog.example.com")
	try("a cut pack", func(f, _ map[string][]byte, id string) {
		p := syncOutDir + "/" + id + ".files.tar.gz"
		f[p] = f[p][:len(f[p])-5]
	}, "blog.example.com")
	try("another site's name", func(f, _ map[string][]byte, id string) {}, "static.example.com")
	try("a lying tree hash", func(f, _ map[string][]byte, id string) {
		p := syncOutDir + "/" + id + ".json"
		var m syncMeta
		_ = json.Unmarshal(f[p], &m)
		m.Tree = strings.Repeat("b", 64)
		f[p], _ = json.Marshal(m)
	}, "blog.example.com")
	try("no meta", func(f, _ map[string][]byte, id string) { delete(f, syncOutDir+"/"+id+".json") }, "blog.example.com")
	try("a meta of the wrong kind", func(f, _ map[string][]byte, id string) {
		p := syncOutDir + "/" + id + ".json"
		f[p] = []byte(strings.Replace(string(f[p]), `"kind":"php"`, `"kind":"proxy"`, 1))
	}, "blog.example.com")

	// A pack whose bytes and hashes are consistent but whose tar names a path outside the folder:
	// the target checks it again by itself and writes nothing.
	hostile := buildTar(t, tarEntry{name: "./ok.txt", body: "ok"}, tarEntry{name: "../../escape.txt", body: "no"})
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	_, _ = zw.Write(hostile)
	_ = zw.Close()
	hid := "11111111111111111111111111111111"
	m := syncMeta{Domain: "blog.example.com", Kind: "php", Size: int64(z.Len()), SHA: sum(z.Bytes()), Tree: strings.Repeat("c", 64), Count: 2, Bytes: 4}
	mb, _ := json.Marshal(m)
	dfs.files[syncOutDir+"/"+hid+".files.tar.gz"] = z.Bytes()
	dfs.files[syncOutDir+"/"+hid+".json"] = mb
	if _, err := run(SiteSyncReceive, d, `{"id":"`+hid+`","domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "leave") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Lstat(filepath.Join(syncRoot, "escape.txt")); err == nil {
		t.Fatal("a file escaped")
	}
}

func TestSyncPartsAreValidatedAndOnlyPackFilesAreReachable(t *testing.T) {
	e, fs, _ := syncEnv(t, buildTar(t, goodTar...))
	fs.files["/etc/passwd"] = []byte("root")
	fs.files[syncOutDir+"/"+tid+".files.tar.gz"] = []byte("data")
	for _, b := range []string{
		`{"id":"../../etc/passwd","part":"files","length":10}`, `{"id":"` + tid + `/../x","part":"files","length":10}`, `{"id":"short","part":"files","length":10}`,
		`{"id":"` + tid + `","part":"../../etc/passwd","length":10}`, `{"id":"` + tid + `","part":"db","length":10}`, `{"id":"` + tid + `","part":"files","length":0}`,
		`{"id":"` + tid + `","part":"files","length":99999999}`, `{"id":"` + tid + `","part":"files","length":10,"offset":-5}`,
		`{"id":"` + tid + `","part":"files","length":10,"domain":"x.com"}`, `{"id":"` + tid + `","part":"files","length":10,"data":"eA=="}`, `{"id":"` + tid + `","part":"files","length":10,"uploads":true}`,
	} {
		if _, err := run(SiteSyncRead, e, b); err == nil {
			t.Errorf("read accepted %s", b)
		}
	}
	put := func(part string, off int, data []byte) error {
		_, err := run(SiteSyncWrite, e, fmt.Sprintf(`{"id":"%s","part":"%s","offset":%d,"data":"%s"}`, tid, part, off, base64.StdEncoding.EncodeToString(data)))
		return err
	}
	if err := put("files", 0, []byte("hello ")); err != nil {
		t.Fatal(err)
	}
	if err := put("files", 6, []byte("world")); err != nil {
		t.Fatal(err)
	}
	if err := put("files", 3, []byte("x")); err == nil {
		t.Error("an out-of-order piece was accepted")
	}
	if err := put("files", 99, []byte("x")); err == nil {
		t.Error("a gap was accepted")
	}
	if err := put("meta", 0, bytes.Repeat([]byte("a"), 5000)); err == nil {
		t.Error("an oversized meta was accepted")
	}
	if err := put("db", 0, []byte("x")); err == nil {
		t.Error("an unknown part was accepted")
	}
	for _, b := range []string{`{"id":"` + tid + `","part":"files","offset":0,"data":"!!"}`, `{"id":"` + tid + `","part":"files","offset":0,"data":"eA==","length":3}`, `{"id":"` + tid + `","part":"files","offset":0,"data":"eA==","domain":"a.com"}`} {
		if _, err := run(SiteSyncWrite, e, b); err == nil {
			t.Errorf("write accepted %s", b)
		}
	}
	for _, b := range []string{`{}`, `{"id":"x"}`, `{"id":"` + tid + `","part":"files"}`, `{"id":"` + tid + `","domain":"a.com"}`} {
		if _, err := run(SiteSyncDiscard, e, b); err == nil {
			t.Errorf("discard accepted %s", b)
		}
	}
	if _, err := run(SiteSyncDiscard, e, `{"id":"`+tid+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[syncOutDir+"/"+tid+".files.tar.gz"]; ok {
		t.Fatal("not discarded")
	}
	for _, b := range []string{`{}`, `{"id":"short","domain":"a.example.com"}`, `{"id":"` + tid + `","domain":"../x"}`, `{"id":"` + tid + `","domain":"a.example.com","uploads":true}`, `{"id":"` + tid + `","domain":"a.example.com","part":"files"}`} {
		if _, err := run(SiteSyncReceive, e, b); err == nil {
			t.Errorf("receive accepted %s", b)
		}
	}
}

func TestSyncReceiveChecksDiskSpaceAndRefusesAClashingRelease(t *testing.T) {
	e, _, _ := syncEnv(t, buildTar(t, goodTar...))
	d, _ := peer(e)
	id, _ := pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	syncFree = func(string) (uint64, error) { return 1024, nil }
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("%v", err)
	}
	syncFree = func(string) (uint64, error) { return 1 << 40, nil }
	id, _ = pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	fixed := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	d.Now = func() time.Time { return fixed }
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	id, _ = pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err == nil {
		t.Fatal("a release with the same time replaced the first")
	}
}

func TestSyncActionsAreNotWiderThanTheirJob(t *testing.T) {
	// Run by the scheduler as an operator, they touch only the sync folders; what deletes is for administrators.
	for _, d := range []*Def{SiteSyncPack, SiteSyncRead, SiteSyncWrite, SiteSyncDiscard, SiteSyncReceive, SiteSyncList} {
		if d.Sensitive || d.MinRole != RoleOperator {
			t.Errorf("%s: %v %v", d.Name, d.Sensitive, d.MinRole)
		}
	}
	if SiteSyncDrop.MinRole != RoleAdmin {
		t.Error("drop")
	}
	if SiteSyncReceive.Target(json.RawMessage(`{"domain":"../x"}`)) != "invalid" || SiteSyncReceive.Target(json.RawMessage(`{"domain":"a.example.com"}`)) != "a.example.com" {
		t.Error("audit target")
	}
}

// peer is a second server: its own file system, the same sync folder (a temporary one) and clock.
func peer(e *Env) (*Env, *memFS) {
	fs := newMemFS()
	d := env(&fakeRunner{})
	d.Run, d.Files, d.Now = &syncRunner{}, fs, e.Now
	// An administrator set the sync of blog.example.com up on this target.
	fs.files[syncAcceptPath] = []byte(`["blog.example.com"]`)
	return d, fs
}
