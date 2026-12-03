package actions

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

const tid = "0123456789abcdef0123456789abcdef"

// trRunner is a runner that can stream and pipe, for the transfer actions.
type trRunner struct {
	calls []string
	piped []string
	tar   string
	pkgs  string // more installed packages
}

func (t *trRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte("mariadb-server ii  10\n" + t.pkgs), nil
	}
	t.calls = append(t.calls, bin+" "+strings.Join(args, " "))
	return nil, nil
}
func (t *trRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	t.calls = append(t.calls, "stream "+bin+" "+strings.Join(args, " "))
	if bin == tarBinary {
		_, err := w.Write([]byte(t.tar))
		return err
	}
	_, err := w.Write([]byte("-- dump\n"))
	return err
}
func (t *trRunner) RunPipe(ctx context.Context, bin string, r io.Reader, args ...string) error {
	b, _ := io.ReadAll(r)
	t.piped = append(t.piped, bin+" "+strings.Join(args, " ")+": "+string(b))
	return nil
}
func (t *trRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	t.calls = append(t.calls, "input "+bin)
	return nil, nil
}

func trEnv(r *trRunner) (*Env, *memFS) {
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Run, e.Files, e.WebServer = r, fs, "caddy"
	e.LookupUser = func(string) (int, int, error) { return 990, 989, nil }
	return e, fs
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestTransferPartsAreValidatedAndOnlyPackFilesAreReachable(t *testing.T) {
	e, fs := trEnv(&trRunner{})
	fs.files["/etc/passwd"] = []byte("root")
	fs.files[transferDir+"/"+tid+".files.tar.gz"] = []byte("data")
	for _, b := range []string{
		`{"id":"../../etc/passwd","part":"files","length":10}`, `{"id":"` + tid + `/../x","part":"files","length":10}`, `{"id":"short","part":"files","length":10}`,
		`{"id":"` + strings.ToUpper(tid) + `","part":"files","length":10}`, `{"id":"` + tid + `","part":"../../etc/passwd","length":10}`, `{"id":"` + tid + `","part":"other","length":10}`,
		`{"id":"` + tid + `","part":"files","length":0}`, `{"id":"` + tid + `","part":"files","length":99999999}`, `{"id":"` + tid + `","part":"files","length":10,"offset":-5}`,
		`{"id":"` + tid + `","part":"files","length":10,"domain":"x.com"}`, `{"id":"` + tid + `","part":"files","length":10,"data":"eA=="}`,
	} {
		if _, err := run(TransferRead, e, b); err == nil {
			t.Errorf("read accepted %s", b)
		}
	}
	res, err := run(TransferRead, e, `{"id":"`+tid+`","part":"files","length":10}`)
	if err != nil || res.(map[string]any)["data"] != base64.StdEncoding.EncodeToString([]byte("data")) || res.(map[string]any)["eof"] != true {
		t.Fatalf("%v %v", res, err)
	}
	if _, err := run(TransferRead, e, `{"id":"`+tid+`","part":"db","length":10}`); err == nil {
		t.Fatal("read a part that does not exist")
	}
}

func TestTransferPiecesMustArriveInOrder(t *testing.T) {
	e, fs := trEnv(&trRunner{})
	put := func(off int, data string) error {
		_, err := run(TransferWrite, e, fmt.Sprintf(`{"id":"%s","part":"files","offset":%d,"data":"%s"}`, tid, off, base64.StdEncoding.EncodeToString([]byte(data))))
		return err
	}
	if err := put(0, "hello "); err != nil {
		t.Fatal(err)
	}
	if err := put(6, "world"); err != nil {
		t.Fatal(err)
	}
	if string(fs.files[transferDir+"/"+tid+".files.tar.gz"]) != "hello world" {
		t.Fatalf("%q", fs.files[transferDir+"/"+tid+".files.tar.gz"])
	}
	if err := put(3, "xx"); err == nil {
		t.Error("an out-of-order piece was accepted")
	}
	if err := put(20, "xx"); err == nil {
		t.Error("a gap was accepted")
	}
	// Starting again at 0 replaces the part.
	if err := put(0, "fresh"); err != nil || string(fs.files[transferDir+"/"+tid+".files.tar.gz"]) != "fresh" {
		t.Fatalf("restart: %v", err)
	}
	for _, b := range []string{`{"id":"` + tid + `","part":"files","offset":0,"data":"!!notbase64"}`, `{"id":"` + tid + `","part":"files","offset":0,"data":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("a"), maxChunkBytes+1)) + `"}`, `{"id":"` + tid + `","part":"files","offset":0,"length":5,"data":"eA=="}`} {
		if _, err := run(TransferWrite, e, b); err == nil {
			t.Errorf("accepted %.60s", b)
		}
	}
	if _, err := run(TransferDiscard, e, `{"id":"`+tid+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := fs.files[transferDir+"/"+tid+".files.tar.gz"]; ok {
		t.Fatal("not discarded")
	}
}

func TestTransferPackMakesAHashedPackAndRefusesWhatItCannotMove(t *testing.T) {
	r := &trRunner{tar: "TARDATA"}
	e, fs := trEnv(r)
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"},{"domain":"api.example.com","kind":"proxy","port":3000},{"domain":"static.example.com","kind":"static"}]`)
	fs.files["/var/www/blog.example.com/public/wp-config.php"] = []byte("<?php\ndefine('DB_NAME', '" + wpDBName("blog.example.com") + "');\ndefine('DB_PASSWORD', 'oldpass');\n")
	res, err := run(TransferPack, e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	id := res.(map[string]any)["id"].(string)
	meta := res.(map[string]any)["meta"].(transferMeta)
	files := fs.files[transferDir+"/"+id+".files.tar.gz"]
	if meta.FilesSH != sum(files) || meta.Files != int64(len(files)) || meta.DB != wpDBName("blog.example.com") {
		t.Fatalf("%+v", meta)
	}
	if meta.DBSH != sum(fs.files[transferDir+"/"+id+".db.sql.gz"]) {
		t.Fatal("database hash")
	}
	if !strings.Contains(strings.Join(r.calls, "\n"), "--exclude=./acme") {
		t.Fatalf("calls %v", r.calls)
	}
	// The php site's files were read by its own user in a sandbox, never as root.
	assertSandboxedAs(t, r.calls, "blog.example.com")
	noRootSiteTar(t, r.calls)
	// A static site has no database part.
	res, err = run(TransferPack, e, `{"domain":"static.example.com"}`)
	if err != nil || res.(map[string]any)["meta"].(transferMeta).DB != "" {
		t.Fatalf("%v %v", res, err)
	}
	for _, b := range []string{`{"domain":"api.example.com"}`, `{"domain":"nosuch.example.com"}`, `{"domain":"../x"}`, `{"domain":"blog.example.com","id":"` + tid + `"}`} {
		if _, err := run(TransferPack, e, b); err == nil {
			t.Errorf("packed %s", b)
		}
	}
	// A WordPress site whose database JosJis did not create is not moved.
	fs.files["/var/www/blog.example.com/public/wp-config.php"] = []byte("<?php\ndefine('DB_NAME', 'someoneelses');\n")
	if _, err := run(TransferPack, e, `{"domain":"blog.example.com"}`); err == nil {
		t.Fatal("moved a site with a foreign database")
	}
	for f := range fs.files {
		if strings.HasPrefix(f, transferDir) && strings.Count(f, ".") > 0 && strings.Contains(f, ".json") {
			// only packs that finished may keep a meta file; a failed pack leaves nothing
			continue
		}
	}
}

func receive(fs *memFS, id string, meta transferMeta, files, db []byte) {
	fs.files[transferDir+"/"+id+".files.tar.gz"] = files
	if db != nil {
		fs.files[transferDir+"/"+id+".db.sql.gz"] = db
	}
	b, _ := json.Marshal(meta)
	fs.files[transferDir+"/"+id+".json"] = b
}

func TestTransferImportChecksIntegrityAndNeverOverwrites(t *testing.T) {
	files := gz("tar")
	good := transferMeta{Domain: "static.example.com", Kind: "static", Files: int64(len(files)), FilesSH: sum(files)}
	body := `{"id":"` + tid + `","domain":"static.example.com"}`

	// Damaged files.
	r := &trRunner{}
	e, fs := trEnv(r)
	fs.files[sitesPath] = []byte(`[]`)
	bad := good
	bad.FilesSH = strings.Repeat("0", 64)
	receive(fs, tid, bad, files, nil)
	if _, err := run(TransferImport, e, body); err == nil {
		t.Fatal("imported damaged files")
	}
	if strings.Contains(string(fs.files[sitesPath]), "static.example.com") {
		t.Fatal("a site was created from damaged data")
	}
	if _, ok := fs.files[transferDir+"/"+tid+".json"]; ok {
		t.Fatal("a failed import must discard the pack")
	}
	// The pack is for another domain.
	receive(fs, tid, good, files, nil)
	if _, err := run(TransferImport, e, `{"id":"`+tid+`","domain":"other.example.com"}`); err == nil {
		t.Fatal("imported under another name")
	}
	// Hostile meta.
	for _, m := range []transferMeta{{Domain: "static.example.com", Kind: "app", Files: good.Files, FilesSH: good.FilesSH}, {Domain: "../x", Kind: "static"}, {Domain: "static.example.com", Kind: "static", Files: good.Files, FilesSH: good.FilesSH, DB: "mysql"}} {
		receive(fs, tid, m, files, gz("x"))
		if _, err := run(TransferImport, e, body); err == nil {
			t.Errorf("accepted %+v", m)
		}
	}
	// An existing site is never replaced.
	fs.files[sitesPath] = []byte(`[{"domain":"static.example.com","kind":"static"}]`)
	receive(fs, tid, good, files, nil)
	before := string(fs.files[sitesPath])
	if _, err := run(TransferImport, e, body); err == nil {
		t.Fatal("overwrote an existing site")
	}
	if string(fs.files[sitesPath]) != before || len(r.piped) != 0 {
		t.Fatal("an existing site was touched")
	}
	// Nothing arrived.
	if _, err := run(TransferImport, e, `{"id":"`+strings.Repeat("a", 32)+`","domain":"static.example.com"}`); err == nil {
		t.Fatal("imported a transfer that never arrived")
	}
}

func TestTransferImportBuildsAStaticSite(t *testing.T) {
	r := &trRunner{}
	e, fs := trEnv(r)
	fs.files[sitesPath] = []byte(`[]`)
	files := gz("TARBYTES")
	receive(fs, tid, transferMeta{Domain: "static.example.com", Kind: "static", Files: int64(len(files)), FilesSH: sum(files)}, files, nil)
	res, err := run(TransferImport, e, `{"id":"`+tid+`","domain":"static.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["domain"] != "static.example.com" || !strings.Contains(string(fs.files[sitesPath]), "static.example.com") {
		t.Fatalf("%v", res)
	}
	if len(r.piped) != 1 || !strings.HasSuffix(r.piped[0], ": TARBYTES") {
		t.Fatalf("tar did not receive the unpacked stream: %v", r.piped)
	}
	if _, ok := fs.files[transferDir+"/"+tid+".files.tar.gz"]; ok {
		t.Fatal("the pack was not removed")
	}
	// The unpack is told not to keep foreign ownership.
	if !strings.Contains(r.piped[0], "--no-same-owner") || !strings.Contains(r.piped[0], "--no-same-permissions") {
		t.Fatalf("the unpack must drop foreign ownership and setuid bits: %s", r.piped[0])
	}
}

func TestTransferActionsAreAdminOnlyAndTheRightOnesNeedASecondFactor(t *testing.T) {
	for _, d := range []*Def{TransferPack, TransferRead, TransferWrite, TransferDiscard, TransferImport} {
		if d.MinRole != RoleAdmin {
			t.Errorf("%s", d.Name)
		}
	}
	if !TransferPack.Sensitive || !TransferImport.Sensitive {
		t.Error("packing a site and building one need a fresh second factor")
	}
	if TransferRead.Sensitive || TransferWrite.Sensitive || TransferDiscard.Sensitive {
		t.Error("moving pieces must not need a code each time")
	}
}

// A compromised source server sends a dump that tries to leave its database.
// The load signs in as the new database's own user, the guard refuses the
// statement before the client sees it, and the new site is removed.
func TestTransferImportRefusesADumpThatReachesBeyondItsDatabase(t *testing.T) {
	const dom = "blog.example.com"
	db := wpDBName(dom)
	for name, dump := range map[string]string{
		"shell":        "CREATE TABLE `t` (a int);\n\\! id > /root/x\n",
		"grant":        "GRANT ALL ON *.* TO '" + db + "'@'localhost';\n",
		"other db":     "USE `mysql`;\nUPDATE user SET plugin='';\n",
		"root trigger": "/*!50003 CREATE*/ /*!50017 DEFINER=`root`@`localhost`*/ /*!50003 TRIGGER `x` BEFORE INSERT ON `t` FOR EACH ROW SET @a=1 */;\n",
	} {
		r := &trRunner{pkgs: "php-fpm ii  2:8.4\nphp-cli ii  2:8.4\n"}
		e, fs := trEnv(r)
		fs.files[sitesPath] = []byte(`[]`)
		fs.dirs["/etc/php/8.4/fpm/pool.d"] = true
		files, dgz := gz("TARBYTES"), gz(dump)
		receive(fs, tid, transferMeta{Domain: dom, Kind: "php", DB: db, Files: int64(len(files)), FilesSH: sum(files), DBSize: int64(len(dgz)), DBSH: sum(dgz)}, files, dgz)
		_, err := run(TransferImport, e, `{"id":"`+tid+`","domain":"`+dom+`"}`)
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %v", name, err)
		}
		if strings.Contains(string(fs.files[sitesPath]), dom) {
			t.Errorf("%s: the site was kept", name)
		}
		load := ""
		for _, p := range r.piped {
			if strings.HasPrefix(p, mariadbBin+" ") {
				load = p
			}
		}
		if !strings.HasPrefix(load, mariadbBin+" --defaults-extra-file="+dbImportDir+"/"+db+".cnf --user="+db+" --binary-mode --local-infile=0 "+db+": ") {
			t.Errorf("%s: the load is not the new database's own user: %q", name, load)
		}
		if strings.Contains(load, "\\!") || strings.Contains(load, "GRANT") || strings.Contains(load, "USE `mysql`") || strings.Contains(load, "`root`") {
			t.Errorf("%s: the hostile statement reached the client: %q", name, load)
		}
	}
}
