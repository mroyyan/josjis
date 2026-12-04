package actions

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// sizeErrFS fails Size for one path with a real error (not "missing").
type sizeErrFS struct {
	*memFS
	badPath string
}

func (f *sizeErrFS) Size(p string) (int64, error) {
	if p == f.badPath {
		return 0, errors.New("input/output error")
	}
	return f.memFS.Size(p)
}

// strictDirFS reads a regular file or a link as a folder like the real FS does: it fails.
type strictDirFS struct{ *memFS }

func (f strictDirFS) ReadDir(p string) ([]string, error) {
	if _, ok := f.memFS.files[p]; ok {
		return nil, errors.New("not a directory")
	}
	if _, ok := f.memFS.links[p]; ok {
		return nil, errors.New("is a link")
	}
	return f.memFS.ReadDir(p)
}

func backfillRig(t *testing.T, sites string) (*Env, *memFS) {
	e, fs, _ := phpRig(t, sites)
	return e, fs
}

func pubOf(d string) string { return webRoot + "/" + d + "/public" }

func TestBackfillEachRule(t *testing.T) {
	e, fs := backfillRig(t, `{"domain":"wp.example.com","kind":"php"},{"domain":"nc.example.com","kind":"php","preset":"nextcloud"},{"domain":"jo.example.com","kind":"php"},{"domain":"plain.example.com","kind":"php"},{"domain":"half.example.com","kind":"php"},{"domain":"both.example.com","kind":"php"}`)
	fs.files[pubOf("wp.example.com")+"/wp-config.php"] = []byte("<?php")
	fs.files[pubOf("jo.example.com")+"/configuration.php"] = []byte("<?php")
	fs.dirs[pubOf("jo.example.com")+"/administrator"] = true
	fs.files[pubOf("half.example.com")+"/configuration.php"] = []byte("<?php") // no administrator folder
	fs.files[pubOf("both.example.com")+"/wp-config.php"] = []byte("<?php")
	fs.files[pubOf("both.example.com")+"/configuration.php"] = []byte("<?php")
	fs.dirs[pubOf("both.example.com")+"/administrator"] = true // two rules: ambiguous

	if n := BackfillSiteProducts(e, nil); n != 3 {
		t.Fatalf("set %d", n)
	}
	for d, want := range map[string]string{"wp.example.com": "wordpress", "nc.example.com": "nextcloud", "jo.example.com": "joomla", "plain.example.com": "", "half.example.com": "", "both.example.com": ""} {
		if got := readSite(t, fs, d).Product; got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

func TestBackfillIgnoresALinkAndAFolderPlantedAsTheMarker(t *testing.T) {
	e, fs := backfillRig(t, `{"domain":"a.example.com","kind":"php"},{"domain":"b.example.com","kind":"php"},{"domain":"c.example.com","kind":"php"}`)
	fs.links[pubOf("a.example.com")+"/wp-config.php"] = "/etc/passwd"     // a link
	fs.links[pubOf("b.example.com")+"/configuration.php"] = "/etc/passwd" // a link
	fs.dirs[pubOf("b.example.com")+"/administrator"] = true
	fs.files[pubOf("c.example.com")+"/configuration.php"] = []byte("<?php")
	fs.files[pubOf("c.example.com")+"/administrator"] = []byte("x") // a file, not a folder
	e.Files = strictDirFS{fs}
	if n := BackfillSiteProducts(e, nil); n != 0 {
		t.Fatalf("set %d", n)
	}
	for _, d := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if p := readSite(t, fs, d).Product; p != "" {
			t.Errorf("%s got %q", d, p)
		}
	}
}

func TestBackfillTouchesOnlyPHPSitesWithoutAProduct(t *testing.T) {
	e, fs := backfillRig(t, `{"domain":"st.example.com","kind":"static"},{"domain":"ap.example.com","kind":"app"},{"domain":"set.example.com","kind":"php","product":"joomla"},{"domain":"unk.example.com","kind":"php","product":"drupal"}`)
	for _, d := range []string{"st.example.com", "ap.example.com", "set.example.com", "unk.example.com"} {
		fs.files[pubOf(d)+"/wp-config.php"] = []byte("<?php")
	}
	before := string(fs.files[sitesPath])
	if n := BackfillSiteProducts(e, nil); n != 0 {
		t.Fatalf("set %d", n)
	}
	if string(fs.files[sitesPath]) != before {
		t.Fatal("the record was rewritten")
	}
	if readSite(t, fs, "set.example.com").Product != "joomla" || readSite(t, fs, "unk.example.com").Product != "drupal" {
		t.Fatal("a product was overwritten")
	}
}

func TestBackfillIsIdempotentAndWritesOnlyTheRecord(t *testing.T) {
	e, fs := backfillRig(t, `{"domain":"wp.example.com","kind":"php","aliases":["www.wp.example.com"]}`)
	fs.files[pubOf("wp.example.com")+"/wp-config.php"] = []byte("<?php")
	files := len(fs.files)
	if BackfillSiteProducts(e, nil) != 1 {
		t.Fatal("first run")
	}
	after := string(fs.files[sitesPath])
	if BackfillSiteProducts(e, nil) != 0 || string(fs.files[sitesPath]) != after {
		t.Fatal("second run changed something")
	}
	if len(fs.files) != files {
		t.Fatal("another file was written")
	}
	if got := readSite(t, fs, "wp.example.com"); got.Product != "wordpress" || len(got.Aliases) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestBackfillAFailingSiteIsLoggedAndTheOthersGoOn(t *testing.T) {
	e, fs := backfillRig(t, `{"domain":"bad.example.com","kind":"php"},{"domain":"wp.example.com","kind":"php"}`)
	fs.files[pubOf("wp.example.com")+"/wp-config.php"] = []byte("<?php")
	e.Files = &sizeErrFS{memFS: fs, badPath: pubOf("bad.example.com") + "/wp-config.php"}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	if n := BackfillSiteProducts(e, log); n != 1 {
		t.Fatalf("set %d", n)
	}
	if readSite(t, fs, "wp.example.com").Product != "wordpress" || readSite(t, fs, "bad.example.com").Product != "" {
		t.Fatal("wrong result")
	}
	if out := buf.String(); !strings.Contains(out, "bad.example.com") || !strings.Contains(out, "input/output error") {
		t.Fatalf("not logged: %s", out)
	}
}

func TestBackfillWithoutOrWithABrokenSiteList(t *testing.T) {
	e, fs := backfillRig(t, `{"domain":"x.example.com","kind":"php"}`)
	delete(fs.files, sitesPath)
	if BackfillSiteProducts(e, nil) != 0 {
		t.Fatal("no list")
	}
	fs.files[sitesPath] = []byte("{not json")
	if BackfillSiteProducts(e, nil) != 0 || string(fs.files[sitesPath]) != "{not json" {
		t.Fatal("a broken list was touched")
	}
}
