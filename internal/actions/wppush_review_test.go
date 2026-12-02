package actions

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const dbPush = `"scope":"database","uploads":false,"skip_users":false}`

func TestWPPushReadsSiteTreesAsTheSiteInASandbox(t *testing.T) {
	w := pushEnv(t)
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"files","uploads":true}`); err != nil {
		t.Fatal(err)
	}
	// No tar of a site's tree runs as root: every one of them is inside a unit.
	for _, c := range w.r.calls {
		if strings.HasPrefix(c, "stream "+tarBinary+" ") && strings.Contains(c, "/public") {
			t.Errorf("a site tree was read as root: %s", c)
		}
	}
	want := map[string]string{ // source site -> a unit run as its own user
		stgD:  siteUser(stgD),
		liveD: siteUser(liveD),
	}
	for dom, user := range want {
		found := false
		for _, u := range w.r.units {
			if strings.Contains(u, "--property=User="+user+" ") && strings.Contains(u, "--property=BindReadOnlyPaths="+webRoot+"/"+dom+" ") {
				found = true
				for _, p := range []string{"NoNewPrivileges=yes", "CapabilityBoundingSet=", "ProtectSystem=strict", "PrivateNetwork=yes", "TemporaryFileSystem=/var/www:ro", "PrivateTmp=yes"} {
					if !strings.Contains(u, "--property="+p) {
						t.Errorf("unit for %s lacks %s: %s", dom, p, u)
					}
				}
				if strings.Contains(u, "ReadWritePaths") || strings.Contains(u, "BindPaths="+webRoot) {
					t.Errorf("unit for %s can write: %s", dom, u)
				}
			}
		}
		if !found {
			t.Errorf("no sandboxed tar as %s for %s; units: %v", user, dom, w.r.units)
		}
	}
	// The extraction is still root's, into the root-only folder.
	if indexOf(w.r.calls, "pipe "+tarBinary+" --extract --file - -C /var/www/.push-"+liveD) < 0 {
		t.Error("the extraction changed")
	}
}

func TestWPPushDumpsWithoutTriggersOrRoutines(t *testing.T) {
	w := pushEnv(t)
	sd := wpDBName(stgD)
	w.r.objs = map[string][]string{sd: {"TRIGGER\tspy\t" + sd + "@localhost", "PROCEDURE\tp\t" + sd + "@localhost", "FUNCTION\tf\t" + sd + "@localhost"}}
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`",`+dbPush); err != nil {
		t.Fatal(err)
	}
	if n := len(w.r.objs[wpDBName(liveD)]); n != 0 {
		t.Errorf("the live database got %v", w.r.objs[wpDBName(liveD)])
	}
	dump := ""
	for _, c := range w.r.calls {
		if strings.HasPrefix(c, "stream "+mariadbDump+" ") && strings.HasSuffix(c, " "+sd) {
			dump = c
		}
	}
	if dump == "" || !strings.Contains(dump, "--skip-triggers") || strings.Contains(dump, "--routines") {
		t.Errorf("the staging dump: %q", dump)
	}
	if indexOf(w.r.calls, "pipe "+mariadbBin+" --binary-mode "+wpDBName(liveD)) < 0 {
		t.Errorf("the import is not binary-mode:\n%s", strings.Join(w.r.calls, "\n"))
	}
}

func TestWPPushRefusesAStagingViewOfAnotherUserBeforeAnyChange(t *testing.T) {
	w := pushEnv(t)
	sd := wpDBName(stgD)
	w.r.objs = map[string][]string{sd: {"VIEW\tv\t" + sd + "@localhost"}}
	_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`",`+dbPush)
	if err == nil || !strings.Contains(err.Error(), "another database user") {
		t.Fatalf("err = %v", err)
	}
	noChange(t, w, "a staging view")
}

func TestWPPushRollsBackWhenTheImportLeavesAnotherUsersObjects(t *testing.T) {
	w := pushEnv(t)
	sd, ld := wpDBName(stgD), wpDBName(liveD)
	own := "TRIGGER\tlivetrg\t" + ld + "@localhost"
	w.r.objs = map[string][]string{ld: {own}, sd: {"TRIGGER\tspy\t" + sd + "@localhost"}}
	w.r.hostileDump = true // a dump that carries a trigger although it was told not to
	liveDB := dbCopy(w.r.dbs[ld])
	_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`",`+dbPush)
	if err == nil || !strings.Contains(err.Error(), "another database user") || !strings.Contains(err.Error(), "put back as it was") {
		t.Fatalf("err = %v", err)
	}
	if got := w.r.objs[ld]; len(got) != 1 || got[0] != own {
		t.Errorf("live objects after the rollback: %v", got)
	}
	if !sameMap(w.r.dbs[ld], liveDB) {
		t.Errorf("live tables after the rollback: %v", w.r.dbs[ld])
	}
	if indexOf(w.r.calls, "DROP TRIGGER IF EXISTS `"+ld+"`.`spy`;") < 0 {
		t.Errorf("the rollback did not drop the trigger:\n%s", strings.Join(w.r.calls, "\n"))
	}
}

func TestWPPushRefusesStagingTableNamesItCannotQuoteBeforeAnyChange(t *testing.T) {
	w := pushEnv(t)
	w.r.dbs[wpDBName(stgD)]["wp_x`; DROP DATABASE y; --"] = "x"
	_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`",`+dbPush)
	if err == nil || !strings.Contains(err.Error(), "does not handle") {
		t.Fatalf("err = %v", err)
	}
	noChange(t, w, "odd table name")
}

func TestQuoteIdentDoublesBackticks(t *testing.T) {
	if got := quoteIdent("a`b"); got != "`a``b`" {
		t.Errorf("got %s", got)
	}
}

func TestWPPushRefusesAWPConfigThatIsNotAFile(t *testing.T) {
	// Not a file from the start: refused before anything changes.
	w := pushEnv(t)
	w.sites.notRegularFrom = map[string]int{livePubPath() + "/wp-config.php": 1}
	if _, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"files","uploads":false}`); err == nil {
		t.Fatal("pushed to a live site whose wp-config.php is a link")
	}
	noChange(t, w, "a linked wp-config.php")

	// Swapped for a link after the first checks: stops before the swap, puts the live site back.
	w = pushEnv(t)
	liveTree := treeOf(w.fs, webRoot+"/"+liveD)
	w.sites.notRegularFrom = map[string]int{livePubPath() + "/wp-config.php": 2}
	_, err := wpCall(WPPush, w.e, `{"domain":"`+stgD+`","scope":"files","uploads":false}`)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") || !strings.Contains(err.Error(), "put back as it was") {
		t.Fatalf("err = %v", err)
	}
	if indexOf(w.r.calls, "rename "+livePubPath()) >= 0 {
		t.Error("the live files were swapped")
	}
	if got := treeOf(w.fs, webRoot+"/"+liveD); !sameMap(got, liveTree) {
		t.Error("live files changed")
	}
}

func TestSiteRootReadNeverBlocksOnAPipeOrFollowsALink(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "wp-config.php"), 0o600); err != nil {
		t.Skip("no fifo here:", err)
	}
	if err := os.Symlink("/dev/zero", filepath.Join(dir, "link.php")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ok.php"), []byte("<?php"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := OSSiteFiles{}.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	done := make(chan error, 3)
	go func() { _, _, err := root.Read("wp-config.php", 1<<20); done <- err }()
	go func() { _, _, err := root.Read("link.php", 1<<20); done <- err }()
	go func() { _, _, err := root.Read("ok.php", 1<<20); done <- err }()
	errs := 0
	for i := 0; i < 3; i++ {
		select {
		case err := <-done:
			if err != nil {
				errs++
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a read blocked")
		}
	}
	if errs != 2 {
		t.Errorf("%d of the reads failed, want the pipe and the link", errs)
	}
}
