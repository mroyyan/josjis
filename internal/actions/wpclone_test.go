package actions

import (
	"context"
	"io"
	"strings"
	"testing"
)

// cloneRunner can also stream and pipe, as the real runner does.
type cloneRunner struct {
	wpmRunner
	fs      *memFS
	piped   []string
	failDB  bool
	failTar bool
}

func (c *cloneRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return c.RunInput(ctx, bin, nil, args...)
}

func (c *cloneRunner) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	c.calls = append(c.calls, "stream "+bin+" "+strings.Join(args, " "))
	if bin == tarBinary || (bin == systemdRun && strings.Contains(strings.Join(args, " "), " "+tarBinary+" ")) {
		if c.failTar {
			return io.ErrUnexpectedEOF
		}
		cfg := c.fs.files["/var/www/blog.example.com/public/wp-config.php"]
		_, err := w.Write(cfg)
		return err
	}
	_, err := w.Write([]byte("-- dump\n"))
	return err
}

func (c *cloneRunner) RunPipe(ctx context.Context, bin string, r io.Reader, args ...string) error {
	b, _ := io.ReadAll(r)
	c.calls = append(c.calls, "pipe "+bin+" "+strings.Join(args, " "))
	if bin == tarBinary {
		for i, a := range args {
			if a == "-C" {
				c.fs.files[args[i+1]+"/public/wp-config.php"] = b
				c.fs.files[args[i+1]+"/public/index.php"] = []byte("<?php")
			}
		}
		return nil
	}
	if c.failDB {
		return io.ErrUnexpectedEOF
	}
	c.piped = append(c.piped, bin+" "+strings.Join(args, " ")+": "+string(b))
	return nil
}

func cloneEnv() (*Env, *memFS, *cloneRunner) {
	e, fs, base := wpmEnv()
	c := &cloneRunner{wpmRunner: *base, fs: fs}
	e.Run = c
	db := wpDBName("blog.example.com")
	fs.files["/var/www/blog.example.com/public/wp-config.php"] = []byte(wpConfig(db, db, "oldpassword", map[string]string{
		"AUTH_KEY": "a", "SECURE_AUTH_KEY": "b", "LOGGED_IN_KEY": "c", "NONCE_KEY": "d", "AUTH_SALT": "e", "SECURE_AUTH_SALT": "f", "LOGGED_IN_SALT": "g", "NONCE_SALT": "h"}))
	return e, fs, c
}

func TestWPCloneBuildsAnIndependentCopyWithItsOwnDatabaseAndAddresses(t *testing.T) {
	e, fs, c := cloneEnv()
	res, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"staging.example.com","staging":true}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	dst := wpDBName("staging.example.com")
	if m["domain"] != "staging.example.com" || m["database"] != dst || m["staging"] != true || dst == wpDBName("blog.example.com") {
		t.Fatalf("%v", m)
	}
	if !strings.Contains(string(fs.files[sitesPath]), "staging.example.com") {
		t.Fatal("the copy is not a site")
	}
	cfg := string(fs.files["/var/www/staging.example.com/public/wp-config.php"])
	for _, want := range []string{"define('DB_NAME', '" + dst + "');", "define('DB_USER', '" + dst + "');"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("wp-config lacks %q", want)
		}
	}
	for _, old := range []string{"oldpassword", "'a');", "'h');", wpDBName("blog.example.com")} {
		if strings.Contains(cfg, old) {
			t.Errorf("the copy kept %q from the original", old)
		}
	}
	joined := strings.Join(c.calls, "\n")
	// The dump is of one database, without CREATE DATABASE, so it fills the new one.
	if !strings.Contains(joined, "stream "+mariadbDump+" --single-transaction --quick --routines "+wpDBName("blog.example.com")) || strings.Contains(joined, "--databases") {
		t.Fatalf("dump: %s", joined)
	}
	if len(c.piped) != 1 || !strings.HasPrefix(c.piped[0], mariadbBin+" --defaults-extra-file="+dbImportDir+"/"+dst+".cnf --user="+dst+" --binary-mode --local-infile=0 "+dst+":") {
		t.Fatalf("import: %v", c.piped)
	}
	for _, want := range []string{
		"search-replace //blog.example.com //staging.example.com --all-tables --skip-columns=guid --report=false",
		`search-replace \/\/blog.example.com \/\/staging.example.com --all-tables`,
		"option update blog_public 0",
		"--property=User=" + siteUser("staging.example.com"),
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q\n%s", want, joined)
		}
	}
	// The original is only read.
	if string(fs.files["/var/www/blog.example.com/public/wp-config.php"]) == "" || !strings.Contains(string(fs.files["/var/www/blog.example.com/public/wp-config.php"]), "oldpassword") {
		t.Error("the original's configuration changed")
	}
	if WPClone.MinRole != RoleAdmin || !WPClone.Sensitive {
		t.Error("role")
	}
}

func TestWPCloneWithoutStagingKeepsSearchEnginesAlone(t *testing.T) {
	e, _, c := cloneEnv()
	if _, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"copy.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(c.calls, "\n"), "blog_public") {
		t.Fatal("a plain copy was hidden from search engines")
	}
}

func TestAFailedCloneRemovesEverythingItMade(t *testing.T) {
	for name, set := range map[string]func(*cloneRunner){
		"database":       func(c *cloneRunner) { c.failDB = true },
		"search-replace": func(c *cloneRunner) { c.failOn = " search-replace " },
	} {
		e, fs, c := cloneEnv()
		set(c)
		if _, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"staging.example.com","staging":true}`); err == nil {
			t.Fatalf("%s: expected failure", name)
		}
		if strings.Contains(string(fs.files[sitesPath]), "staging.example.com") {
			t.Errorf("%s: the copy is still a site", name)
		}
		for k := range fs.files {
			if strings.HasPrefix(k, "/var/www/staging.example.com") {
				t.Errorf("%s: left %s", name, k)
			}
		}
		if !strings.Contains(strings.Join(c.stdin, "\n"), "DROP DATABASE IF EXISTS `"+wpDBName("staging.example.com")+"`") {
			t.Errorf("%s: the new database was not dropped", name)
		}
		if !strings.Contains(string(fs.files["/var/www/blog.example.com/public/wp-config.php"]), "oldpassword") {
			t.Errorf("%s: the original was touched", name)
		}
	}
}

func TestWPCloneRefusesWrongRequests(t *testing.T) {
	bad := []string{
		`{"domain":"blog.example.com","target":"blog.example.com"}`, `{"domain":"blog.example.com","target":"../x"}`, `{"domain":"blog.example.com","target":""}`,
		`{"domain":"blog.example.com"}`, `{"domain":"other.example.com","target":"copy.example.com"}`, `{"domain":"blog.example.com","target":"copy.example.com","x":1}`,
	}
	for _, b := range bad {
		e, _, c := cloneEnv()
		before := len(c.calls)
		if _, err := wpCall(WPClone, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(c.calls) != before {
			t.Errorf("%s had side effects: %v", b, c.calls)
		}
	}
	// Already a site, or a folder is in the way.
	e, fs, _ := cloneEnv()
	fs.files[sitesPath] = []byte(`[{"domain":"blog.example.com","kind":"php"},{"domain":"copy.example.com","kind":"static"}]`)
	if _, err := wpCall(WPClone, e, `{"domain":"blog.example.com","target":"copy.example.com"}`); err == nil {
		t.Error("cloned onto an existing site")
	}
	e2, fs2, _ := cloneEnv()
	fs2.dirs["/var/www/copy.example.com"] = true
	if _, err := wpCall(WPClone, e2, `{"domain":"blog.example.com","target":"copy.example.com"}`); err == nil {
		t.Error("cloned into a folder that is already there")
	}
	// A database JosJis did not create is never copied.
	e3, fs3, _ := cloneEnv()
	fs3.files["/var/www/blog.example.com/public/wp-config.php"] = []byte(wpConfig("mine", "mine", "p", map[string]string{}))
	if _, err := wpCall(WPClone, e3, `{"domain":"blog.example.com","target":"copy.example.com"}`); err == nil || !strings.Contains(err.Error(), "did not create") {
		t.Errorf("err %v", err)
	}
}

func TestWPSnapshotBacksUpFilesAndDatabase(t *testing.T) {
	e, fs, c := cloneEnv()
	fs.dirs["/var/www/blog.example.com"] = true
	// BackupCreate needs a stream runner and a recorded database.
	fs.files[databasesJSON] = []byte(`[{"engine":"mariadb","name":"` + wpDBName("blog.example.com") + `","user":"x","created":1}]`)
	res, err := wpCall(WPSnapshot, e, `{"domain":"blog.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["files"] == nil || m["database"] == nil {
		t.Fatalf("%v", m)
	}
	joined := strings.Join(c.calls, "\n")
	if !strings.Contains(joined, "stream "+systemdRun) || !strings.Contains(joined, " "+tarBinary+" --create") || !strings.Contains(joined, "stream "+mariadbDump) {
		t.Fatalf("calls: %s", joined)
	}
	for _, bad := range []string{`{"domain":"other.example.com"}`, `{"domain":"blog.example.com","x":1}`, `{"domain":"../x"}`} {
		if _, err := wpCall(WPSnapshot, e, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if WPSnapshot.MinRole != RoleAdmin {
		t.Error("role")
	}
}
