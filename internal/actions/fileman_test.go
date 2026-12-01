package actions

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tempSites maps /var/www/... onto a temporary folder so the real os.Root
// code runs in tests.
type tempSites struct{ base string }

func (t tempSites) OpenRoot(dir string) (SiteRoot, error) {
	return OSSiteFiles{}.OpenRoot(filepath.Join(t.base, strings.TrimPrefix(dir, webRoot)))
}

func fmEnv(t *testing.T, siteJSON string) (*Env, string, string) {
	t.Helper()
	base := t.TempDir()
	pub := filepath.Join(base, "blog.example.com", "public")
	if err := os.MkdirAll(filepath.Join(pub, "wp-content", "uploads"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "secret.txt")
	if err := os.WriteFile(outside, []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := env(&fakeRunner{})
	fs := newMemFS()
	fs.files[sitesPath] = []byte(siteJSON)
	e.Files, e.Sites, e.WebServer = fs, tempSites{base}, "caddy"
	e.LookupUser = func(string) (int, int, error) { return os.Getuid(), os.Getgid(), nil }
	return e, pub, outside
}

const wpSite = `[{"domain":"blog.example.com","kind":"php"}]`

func TestFileManagerRoundTrip(t *testing.T) {
	e, pub, _ := fmEnv(t, wpSite)
	if _, err := run(FMMkdir, e, `{"domain":"blog.example.com","path":"assets"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMWrite, e, `{"domain":"blog.example.com","path":"assets/app.css","content":"body{color:red}\n"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMWrite, e, `{"domain":"blog.example.com","path":"assets/app.css","content":"x"}`); err == nil {
		t.Fatal("overwrote without permission")
	}
	if _, err := run(FMWrite, e, `{"domain":"blog.example.com","path":"assets/app.css","content":"body{color:blue}\n","overwrite":true}`); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(pub, "assets", "app.css"))
	if string(b) != "body{color:blue}\n" {
		t.Fatalf("%q", b)
	}
	if fi, _ := os.Stat(filepath.Join(pub, "assets", "app.css")); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode())
	}
	res, err := run(FMRead, e, `{"domain":"blog.example.com","path":"assets/app.css"}`)
	if err != nil || res.(map[string]any)["content"] != "body{color:blue}\n" {
		t.Fatalf("%v %v", res, err)
	}
	ls, _ := run(FMList, e, `{"domain":"blog.example.com","path":"assets"}`)
	ents := ls.(map[string]any)["entries"].([]FileEntry)
	if len(ents) != 1 || ents[0].Name != "app.css" || ents[0].Kind != "file" {
		t.Fatalf("%+v", ents)
	}
	root, _ := run(FMList, e, `{"domain":"blog.example.com"}`)
	if len(root.(map[string]any)["entries"].([]FileEntry)) != 2 {
		t.Fatalf("%+v", root)
	}
	if _, err := run(FMRename, e, `{"domain":"blog.example.com","path":"assets/app.css","to":"assets/site.css"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMDelete, e, `{"domain":"blog.example.com","path":"assets"}`); err == nil {
		t.Fatal("deleted a non-empty folder without recursive")
	}
	if _, err := run(FMDelete, e, `{"domain":"blog.example.com","path":"assets","recursive":true}`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(pub, "assets")); err == nil {
		t.Fatal("not deleted")
	}
	data := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n binary"))
	if _, err := run(FMUpload, e, `{"domain":"blog.example.com","path":"wp-content/uploads/a.png","data":"`+data+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMRead, e, `{"domain":"blog.example.com","path":"wp-content/uploads/a.png"}`); err == nil {
		t.Fatal("a binary file was returned as text")
	}
}

func TestNothingEscapesTheSiteFolder(t *testing.T) {
	e, pub, outside := fmEnv(t, wpSite)
	// A site user can plant links; the root agent must never follow them out.
	if err := os.Symlink("../../secret.txt", filepath.Join(pub, "link-rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pub, "link-abs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(pub, "up")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc", filepath.Join(pub, "etc")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		d    *Def
		body string
	}{
		{FMRead, `{"domain":"blog.example.com","path":"link-rel"}`},
		{FMRead, `{"domain":"blog.example.com","path":"link-abs"}`},
		{FMRead, `{"domain":"blog.example.com","path":"up/secret.txt"}`},
		{FMRead, `{"domain":"blog.example.com","path":"etc/passwd"}`},
		{FMWrite, `{"domain":"blog.example.com","path":"link-abs","content":"pwned","overwrite":true}`},
		{FMWrite, `{"domain":"blog.example.com","path":"etc/evil","content":"pwned"}`},
		{FMWrite, `{"domain":"blog.example.com","path":"up/evil","content":"pwned"}`},
		{FMMkdir, `{"domain":"blog.example.com","path":"up/evil"}`},
		{FMDelete, `{"domain":"blog.example.com","path":"up/secret.txt"}`},
		{FMDelete, `{"domain":"blog.example.com","path":"link-abs"}`},
		{FMRename, `{"domain":"blog.example.com","path":"link-abs","to":"x"}`},
		{FMList, `{"domain":"blog.example.com","path":"up"}`},
		{FMList, `{"domain":"blog.example.com","path":"etc"}`},
		{FMRead, `{"domain":"blog.example.com","path":"../secret.txt"}`},
		{FMRead, `{"domain":"blog.example.com","path":"/etc/passwd"}`},
		{FMWrite, `{"domain":"blog.example.com","path":"a/../../x","content":"x"}`},
		{FMRead, `{"domain":"../x","path":"a"}`},
	} {
		res, err := run(c.d, e, c.body)
		if err == nil && c.d != FMDelete && c.d != FMRename {
			t.Errorf("%s accepted %s -> %v", c.d.Name, c.body, res)
		}
		if err == nil && strings.Contains(strings.ToLower(toString(res)), "secret") {
			t.Errorf("leaked: %v", res)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "TOP SECRET" {
		t.Fatalf("a file outside the site was changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(pub), "evil")); err == nil {
		t.Fatal("wrote outside")
	}
	if _, err := os.Stat("/etc/evil"); err == nil {
		t.Fatal("wrote to /etc")
	}
	// Deleting or renaming a link touches the link itself, never what it points to.
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("the target of a deleted link was removed")
	}
}

func toString(v any) string {
	b, _ := marshalForTest(v)
	return string(b)
}

func TestReadOnlyCodeModeLimitsWrites(t *testing.T) {
	e, _, _ := fmEnv(t, `[{"domain":"blog.example.com","kind":"php","readonly_code":true}]`)
	for _, b := range []string{
		`{"domain":"blog.example.com","path":"index.php","content":"x"}`,
		`{"domain":"blog.example.com","path":"wp-config.php","content":"x"}`,
		`{"domain":"blog.example.com","path":"wp-content/plugins","content":"x"}`,
		`{"domain":"blog.example.com","path":".josjis-readonly","content":"x"}`,
	} {
		if _, err := run(FMWrite, e, b); err == nil {
			t.Errorf("wrote under read-only code: %s", b)
		}
	}
	if _, err := run(FMWrite, e, `{"domain":"blog.example.com","path":"wp-content/uploads/note.txt","content":"ok"}`); err != nil {
		t.Fatalf("uploads must stay writable: %v", err)
	}
	if _, err := run(FMDelete, e, `{"domain":"blog.example.com","path":"index.php"}`); err == nil {
		t.Fatal("deleted code under read-only mode")
	}
}

func TestFileManagerLimitsAndInputChecks(t *testing.T) {
	e, _, _ := fmEnv(t, wpSite)
	big := strings.Repeat("a", MaxFileBytes+1)
	if _, err := run(FMWrite, e, `{"domain":"blog.example.com","path":"big.txt","content":"`+big+`"}`); err == nil {
		t.Fatal("accepted a file over the limit")
	}
	if _, err := run(FMWrite, e, `{"domain":"blog.example.com","path":"bad.txt","content":"\ud800"}`); err == nil {
		t.Log("lone surrogate decoded to replacement char (fine)")
	}
	for _, b := range []string{
		`{"domain":"blog.example.com","path":"a","content":"x","data":"eA=="}`,
		`{"domain":"blog.example.com","path":"a","to":"b","content":"x"}`,
		`{"domain":"blog.example.com","path":"","content":"x"}`,
		`{"domain":"static.example.com","path":"a","content":"x"}`,
		`{"domain":"blog.example.com","path":"a","data":"!!!notbase64"}`,
	} {
		if _, err := run(FMWrite, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
	if _, err := run(FMUpload, e, `{"domain":"blog.example.com","path":"a.bin","data":""}`); err == nil {
		t.Error("accepted an empty upload")
	}
	if _, err := run(FMList, e, `{"domain":"blog.example.com","path":"nosuch"}`); err == nil {
		t.Error("listed a missing folder")
	}
}

func TestFileManagerRolesAndSensitivity(t *testing.T) {
	for _, d := range []*Def{FMList, FMRead, FMWrite, FMUpload, FMMkdir, FMDelete, FMRename} {
		if d.MinRole != RoleAdmin {
			t.Errorf("%s is for administrators", d.Name)
		}
		if d != FMList && !d.Sensitive {
			t.Errorf("%s needs a fresh second factor", d.Name)
		}
	}
}

func marshalForTest(v any) ([]byte, error) { return json.Marshal(v) }

func TestStaticSitesGetTheFileManagerToo(t *testing.T) {
	e, _, outside := fmEnv(t, `[{"domain":"blog.example.com","kind":"php"},{"domain":"static.example.com","kind":"static"}]`)
	base := filepath.Dir(outside)
	cur := filepath.Join(base, "static.example.com", "current")
	if err := os.MkdirAll(cur, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cur, "index.html"), []byte("<p>hi</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMWrite, e, `{"domain":"static.example.com","path":"index.html","content":"<p>edited</p>","overwrite":true}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMMkdir, e, `{"domain":"static.example.com","path":"img"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMWrite, e, `{"domain":"static.example.com","path":"img/note.txt","content":"x"}`); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(cur, "img", "note.txt"))
	di, _ := os.Stat(filepath.Join(cur, "img"))
	if fi.Mode().Perm() != 0o644 || di.Mode().Perm() != 0o755 {
		t.Fatalf("a static site's files must stay readable by the web server: %v %v", fi.Mode(), di.Mode())
	}
	b, _ := os.ReadFile(filepath.Join(cur, "index.html"))
	if string(b) != "<p>edited</p>" {
		t.Fatalf("%q", b)
	}
	// The same confinement applies.
	if err := os.Symlink(outside, filepath.Join(cur, "leak")); err != nil {
		t.Fatal(err)
	}
	if _, err := run(FMRead, e, `{"domain":"static.example.com","path":"leak"}`); err == nil {
		t.Fatal("followed a link out of a static site")
	}
	// Other kinds are still refused.
	if _, err := run(FMList, e, `{"domain":"nosuch.example.com"}`); err == nil {
		t.Fatal("listed a site that does not exist")
	}
}
