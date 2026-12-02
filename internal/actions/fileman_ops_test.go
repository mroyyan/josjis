package actions

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fmCall(e *Env, action *Def, body string) (any, error) { return run(action, e, body) }

func write(t *testing.T, p, s string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

func TestCopyMakesACopyOfFilesAndFoldersAndSkipsLinks(t *testing.T) {
	e, pub, outside := fmEnv(t, wpSite)
	write(t, filepath.Join(pub, "assets", "app.css"), "a{}", 0o644)
	write(t, filepath.Join(pub, "assets", "sub", "x.txt"), "x", 0o644)
	if err := os.Symlink(outside, filepath.Join(pub, "assets", "evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := fmCall(e, FMCopy, `{"domain":"blog.example.com","path":"assets","to":"assets2"}`); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"assets2/app.css", "assets2/sub/x.txt"} {
		if _, err := os.Stat(filepath.Join(pub, f)); err != nil {
			t.Errorf("%s was not copied: %v", f, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(pub, "assets2", "evil")); err == nil {
		t.Fatal("a symbolic link was copied")
	}
	// The original is untouched, and nothing outside was copied.
	if b, _ := os.ReadFile(filepath.Join(pub, "assets", "app.css")); string(b) != "a{}" {
		t.Fatal("the original changed")
	}
	for _, bad := range []string{
		`{"domain":"blog.example.com","path":"assets","to":"assets2"}`,           // exists
		`{"domain":"blog.example.com","path":"assets","to":"assets/inner"}`,      // into itself
		`{"domain":"blog.example.com","path":"assets/evil","to":"copy-evil"}`,    // a link itself
		`{"domain":"blog.example.com","path":"assets","to":"nowhere/deep/copy"}`, // parent missing
		`{"domain":"blog.example.com","path":"assets","to":"../out"}`,
		`{"domain":"blog.example.com","path":"assets"}`,
		`{"domain":"blog.example.com","path":"assets","to":"c","overwrite":true}`,
	} {
		if _, err := fmCall(e, FMCopy, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(pub), "copy-evil")); err == nil {
		t.Fatal("a link target was copied out")
	}
}

func TestChmodAcceptsSafeModesOnly(t *testing.T) {
	e, pub, outside := fmEnv(t, wpSite)
	write(t, filepath.Join(pub, "run.sh"), "#!/bin/sh\n", 0o644)
	if _, err := fmCall(e, FMChmod, `{"domain":"blog.example.com","path":"run.sh","mode":"755"}`); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(pub, "run.sh")); fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if err := os.Symlink(outside, filepath.Join(pub, "link")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"777", "666", "002", "4755", "2755", "1777", "75", "8", "rwx", "0755", "", "-1", "755 "} {
		body, _ := json.Marshal(map[string]string{"domain": "blog.example.com", "path": "run.sh", "mode": bad})
		if _, err := fmCall(e, FMChmod, string(body)); err == nil {
			t.Errorf("accepted mode %q", bad)
		}
	}
	// Never through a link, and never outside the folder.
	if _, err := fmCall(e, FMChmod, `{"domain":"blog.example.com","path":"link","mode":"777"}`); err == nil {
		t.Error("changed a link")
	}
	if fi, _ := os.Stat(outside); fi.Mode().Perm() != 0o600 {
		t.Fatalf("a file outside changed: %v", fi.Mode())
	}
	if _, err := fmCall(e, FMChmod, `{"domain":"blog.example.com","path":"../secret.txt","mode":"644"}`); err == nil {
		t.Error("accepted a path outside")
	}
}

func readZip(t *testing.T, p string) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		var b bytes.Buffer
		_, _ = b.ReadFrom(rc)
		rc.Close()
		out[f.Name] = b.String()
	}
	return out
}

func TestZipAndExtractRoundTrip(t *testing.T) {
	e, pub, outside := fmEnv(t, wpSite)
	write(t, filepath.Join(pub, "site", "index.html"), "<p>hi</p>", 0o644)
	write(t, filepath.Join(pub, "site", "css", "a.css"), "a{}", 0o644)
	write(t, filepath.Join(pub, "note.txt"), "note", 0o644)
	if err := os.Symlink(outside, filepath.Join(pub, "site", "evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := fmCall(e, FMZip, `{"domain":"blog.example.com","path":"pack.zip","paths":["site","note.txt"]}`); err != nil {
		t.Fatal(err)
	}
	got := readZip(t, filepath.Join(pub, "pack.zip"))
	for _, want := range []string{"site/index.html", "site/css/a.css", "note.txt"} {
		if _, ok := got[want]; !ok {
			t.Errorf("zip lacks %s: %v", want, got)
		}
	}
	for name := range got {
		if strings.Contains(name, "evil") || strings.Contains(name, "TOP SECRET") {
			t.Fatalf("a link went into the zip: %s", name)
		}
	}
	if got["site/index.html"] != "<p>hi</p>" {
		t.Fatalf("content: %v", got)
	}
	if entries, _ := os.ReadDir(pub); func() bool {
		for _, en := range entries {
			if strings.HasPrefix(en.Name(), ".josjis-tmp-") {
				return true
			}
		}
		return false
	}() {
		t.Fatal("a temporary file was left")
	}
	// Unpack it elsewhere.
	if _, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"pack.zip","to":"out"}`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(pub, "out", "site", "css", "a.css")); string(b) != "a{}" {
		t.Fatalf("extracted: %q", b)
	}
	// A second unpack keeps what is there; overwrite replaces it.
	write(t, filepath.Join(pub, "out", "note.txt"), "changed", 0o640)
	if _, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"pack.zip","to":"out"}`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(pub, "out", "note.txt")); string(b) != "changed" {
		t.Fatal("an existing file was replaced without overwrite")
	}
	if _, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"pack.zip","to":"out","overwrite":true}`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(pub, "out", "note.txt")); string(b) != "note" {
		t.Fatal("overwrite did not replace")
	}
	// Bad requests.
	for _, bad := range []string{
		`{"domain":"blog.example.com","path":"pack.txt","paths":["note.txt"]}`,
		`{"domain":"blog.example.com","path":"p.zip","paths":[]}`,
		`{"domain":"blog.example.com","path":"p.zip","paths":["note.txt","note.txt"]}`,
		`{"domain":"blog.example.com","path":"p.zip","paths":["../secret.txt"]}`,
		`{"domain":"blog.example.com","path":"pack.zip","paths":["note.txt"]}`, // exists
		`{"domain":"blog.example.com","path":"site/inside.zip","paths":["site"]}`,
	} {
		if _, err := fmCall(e, FMZip, bad); err == nil {
			t.Errorf("zip accepted %s", bad)
		}
	}
}

func makeZip(t *testing.T, path string, files map[string]string, links map[string]string) {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for n, c := range files {
		w, _ := zw.Create(n)
		_, _ = w.Write([]byte(c))
	}
	for n, target := range links {
		h := &zip.FileHeader{Name: n}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := zw.CreateHeader(h)
		_, _ = w.Write([]byte(target))
	}
	_ = zw.Close()
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExtractSkipsUnsafeNamesAndLinks(t *testing.T) {
	e, pub, outside := fmEnv(t, wpSite)
	makeZip(t, filepath.Join(pub, "evil.zip"),
		map[string]string{
			"ok/fine.txt":       "fine",
			"../escape.txt":     "no",
			"/abs.txt":          "no",
			"a/../../up.txt":    "no",
			"back\\slash.txt":   "no",
			"dots..in/name.txt": "no",
			"ok/.htaccess":      "kept",
		},
		map[string]string{"ok/link": outside})
	res, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"evil.zip","to":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(pub, "x", "ok", "fine.txt")); string(b) != "fine" {
		t.Fatal("the safe file was not extracted")
	}
	if _, err := os.Stat(filepath.Join(pub, "x", "ok", ".htaccess")); err != nil {
		t.Fatal("a dot file was lost")
	}
	// Nothing left the folder, and the link was not made.
	base := filepath.Dir(pub)
	for _, p := range []string{filepath.Join(base, "escape.txt"), filepath.Join(pub, "escape.txt"), filepath.Join(pub, "up.txt"), filepath.Join(base, "up.txt"), "/abs.txt"} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s exists", p)
		}
	}
	if _, err := os.Lstat(filepath.Join(pub, "x", "ok", "link")); err == nil {
		t.Fatal("a link was made")
	}
	if st := res.(map[string]any)["stats"].(OpStats); st.Skipped < 6 {
		t.Fatalf("skipped %d: %+v", st.Skipped, st)
	}
}

func TestExtractTarAndTgzAndRefuseWhatIsNotAnArchive(t *testing.T) {
	e, pub, _ := fmEnv(t, wpSite)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, typ byte, body, link string) {
		h := &tar.Header{Name: name, Typeflag: typ, Mode: 0o644, Size: int64(len(body)), Linkname: link}
		if typ == tar.TypeDir {
			h.Mode = 0o755
		}
		_ = tw.WriteHeader(h)
		_, _ = tw.Write([]byte(body))
	}
	add("pkg/", tar.TypeDir, "", "")
	add("pkg/a.txt", tar.TypeReg, "tar-a", "")
	add("pkg/link", tar.TypeSymlink, "", "/etc/passwd")
	add("pkg/hard", tar.TypeLink, "", "pkg/a.txt")
	add("../out.txt", tar.TypeReg, "no", "")
	_ = tw.Close()
	if err := os.WriteFile(filepath.Join(pub, "p.tar"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(buf.Bytes())
	_ = gw.Close()
	if err := os.WriteFile(filepath.Join(pub, "p.tar.gz"), gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"p.tar", "p.tar.gz"} {
		dest := "u-" + a
		if _, err := fmCall(e, FMExtract, fmt.Sprintf(`{"domain":"blog.example.com","path":%q,"to":%q}`, a, dest)); err != nil {
			t.Fatalf("%s: %v", a, err)
		}
		if b, _ := os.ReadFile(filepath.Join(pub, dest, "pkg", "a.txt")); string(b) != "tar-a" {
			t.Errorf("%s: %q", a, b)
		}
		for _, n := range []string{"link", "hard"} {
			if _, err := os.Lstat(filepath.Join(pub, dest, "pkg", n)); err == nil {
				t.Errorf("%s: %s was created", a, n)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(pub), "out.txt")); err == nil {
		t.Fatal("a member left the folder")
	}
	write(t, filepath.Join(pub, "notes.txt"), "plain", 0o644)
	write(t, filepath.Join(pub, "broken.zip"), "this is not a zip", 0o644)
	for _, a := range []string{"notes.txt", "broken.zip", "missing.zip", "pkg"} {
		body, _ := json.Marshal(map[string]string{"domain": "blog.example.com", "path": a, "to": "z"})
		if _, err := fmCall(e, FMExtract, string(body)); err == nil {
			t.Errorf("unpacked %s", a)
		}
	}
}

func TestExtractStopsAtTheLimits(t *testing.T) {
	e, pub, _ := fmEnv(t, wpSite)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for i := 0; i <= maxOpEntries; i++ {
		_, _ = zw.Create(fmt.Sprintf("d/f%05d", i))
	}
	_ = zw.Close()
	if err := os.WriteFile(filepath.Join(pub, "many.zip"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"many.zip","to":"m"}`); err == nil {
		t.Fatal("an archive with too many files was unpacked")
	}
	// A deep path is skipped, not followed.
	deep := strings.Repeat("d/", maxOpDepth+2) + "f.txt"
	makeZip(t, filepath.Join(pub, "deep.zip"), map[string]string{deep: "x", "ok.txt": "ok"}, nil)
	if _, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"deep.zip","to":"dz"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pub, "dz", deep)); err == nil {
		t.Fatal("a too-deep path was extracted")
	}
}

func TestReadOnlyCodeSitesCannotBeChangedByTheNewOperations(t *testing.T) {
	e, pub, _ := fmEnv(t, `[{"domain":"blog.example.com","kind":"php","readonly_code":true}]`)
	write(t, filepath.Join(pub, "index.php"), "<?php", 0o640)
	write(t, filepath.Join(pub, "wp-content", "uploads", "a.txt"), "a", 0o640)
	makeZip(t, filepath.Join(pub, "wp-content", "uploads", "pack.zip"), map[string]string{"x.php": "<?php evil"}, nil)
	for _, c := range []struct {
		d    *Def
		body string
	}{
		{FMCopy, `{"domain":"blog.example.com","path":"index.php","to":"copy.php"}`},
		{FMChmod, `{"domain":"blog.example.com","path":"index.php","mode":"600"}`},
		{FMZip, `{"domain":"blog.example.com","path":"all.zip","paths":["index.php"]}`},
		{FMExtract, `{"domain":"blog.example.com","path":"wp-content/uploads/pack.zip","to":""}`},
	} {
		if _, err := fmCall(e, c.d, c.body); err == nil {
			t.Errorf("%s changed a read-only site: %s", c.d.Name, c.body)
		}
	}
	if _, err := os.Stat(filepath.Join(pub, "x.php")); err == nil {
		t.Fatal("code was unpacked into a read-only site")
	}
	// The folders WordPress writes to stay usable.
	if _, err := fmCall(e, FMExtract, `{"domain":"blog.example.com","path":"wp-content/uploads/pack.zip","to":"wp-content/uploads/new"}`); err != nil {
		t.Fatalf("uploads must stay writable: %v", err)
	}
}

func TestDownloadReadsAFileInPieces(t *testing.T) {
	e, pub, outside := fmEnv(t, wpSite)
	data := bytes.Repeat([]byte("0123456789"), 30000) // 300 KB, more than one piece and more than the edit limit
	write(t, filepath.Join(pub, "big.bin"), string(data), 0o644)
	var got []byte
	for off := int64(0); ; {
		body, _ := json.Marshal(map[string]any{"domain": "blog.example.com", "path": "big.bin", "offset": off, "length": DownloadChunk})
		res, err := fmCall(e, FMDownload, string(body))
		if err != nil {
			t.Fatal(err)
		}
		m := res.(map[string]any)
		b, _ := base64.StdEncoding.DecodeString(m["data"].(string))
		got = append(got, b...)
		off += int64(len(b))
		if m["eof"].(bool) {
			break
		}
		if len(b) == 0 {
			t.Fatal("no progress")
		}
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
	if err := os.Symlink(outside, filepath.Join(pub, "link.txt")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"domain":"blog.example.com","path":"link.txt","offset":0,"length":10}`,
		`{"domain":"blog.example.com","path":"big.bin","offset":0,"length":0}`,
		`{"domain":"blog.example.com","path":"big.bin","offset":-1,"length":10}`,
		`{"domain":"blog.example.com","path":"big.bin","offset":0,"length":196609}`,
		`{"domain":"blog.example.com","path":"big.bin","offset":9999999,"length":10}`,
		`{"domain":"blog.example.com","path":"../secret.txt","offset":0,"length":10}`,
	} {
		if _, err := fmCall(e, FMDownload, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// chmod must not follow a link, even one inside the site, to a file the site's
// code mode protects (wp-config.php).
func TestFMChmodRefusesALinkToAProtectedFile(t *testing.T) {
	e, pub, _ := fmEnv(t, wpSite)
	if err := os.WriteFile(filepath.Join(pub, "wp-config.php"), []byte("<?php"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../wp-config.php", filepath.Join(pub, "wp-content", "uploads", "a.txt")); err != nil {
		t.Fatal(err)
	}
	r, err := e.siteFiles().OpenRoot(webRoot + "/blog.example.com/public")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.Chmod("wp-content/uploads/a.txt", 0o644); err == nil {
		t.Error("chmod went through a link")
	}
	if fi, _ := os.Stat(filepath.Join(pub, "wp-config.php")); fi.Mode().Perm() != 0o600 {
		t.Errorf("wp-config.php is now %v", fi.Mode().Perm())
	}
	if err := os.WriteFile(filepath.Join(pub, "ok.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Chmod("ok.txt", 0o644); err != nil {
		t.Errorf("a normal chmod failed: %v", err)
	}
}

// An archive may hold wp-config.php and lives in the web root, so the web
// server must not be able to read it.
func TestFMZipIsNotReadableByTheWebServer(t *testing.T) {
	e, pub, _ := fmEnv(t, wpSite)
	if err := os.WriteFile(filepath.Join(pub, "wp-config.php"), []byte("<?php secret"), 0o640); err != nil {
		t.Fatal(err)
	}
	r, err := e.siteFiles().OpenRoot(webRoot + "/blog.example.com/public")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	own := Owner{UID: -1, GID: -1, FileMode: 0o640, DirMode: 0o750}
	if _, err := r.Zip([]string{"wp-config.php"}, "backup.zip", own, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(pub, "backup.zip"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("the zip is %v; it must be 0600", fi.Mode().Perm())
	}
}
