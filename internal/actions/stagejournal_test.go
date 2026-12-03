package actions

import (
	"maps"
	"os"
	"strings"
	"testing"
)

// A crash in the middle of a push is simulated by copying the whole fake
// server (files, folders, links, databases) just before the k-th thing the
// push does, letting the push run on, and then putting the copy back: that is
// what the disk holds if the agent died at that moment. Every k is tried.

type crashFS struct {
	FS
	before func()
}

func (c *crashFS) WriteAtomic(p string, d []byte, m os.FileMode) error {
	c.before()
	return c.FS.WriteAtomic(p, d, m)
}
func (c *crashFS) Rename(from, to string) error   { c.before(); return c.FS.Rename(from, to) }
func (c *crashFS) Symlink(target, l string) error { c.before(); return c.FS.Symlink(target, l) }
func (c *crashFS) Remove(p string) error          { c.before(); return c.FS.Remove(p) }
func (c *crashFS) RemoveAll(p string) error       { c.before(); return c.FS.RemoveAll(p) }
func (c *crashFS) MkdirAll(p string, m os.FileMode) error {
	c.before()
	return c.FS.MkdirAll(p, m)
}

type worldCopy struct {
	files map[string][]byte
	dirs  map[string]bool
	links map[string]string
	owner map[string][2]int
	modes map[string]os.FileMode
	dbs   map[string]map[string]string
	objs  map[string][]string
	pg    map[string]map[string]string
}

func copyWorld(w *stageWorld) worldCopy {
	c := worldCopy{files: map[string][]byte{}, dirs: maps.Clone(w.fs.dirs), links: maps.Clone(w.fs.links), owner: maps.Clone(w.fs.owner),
		modes: maps.Clone(w.fs.modes), dbs: map[string]map[string]string{}, objs: map[string][]string{}, pg: map[string]map[string]string{}}
	for k, v := range w.fs.files {
		c.files[k] = append([]byte(nil), v...)
	}
	for k, v := range w.r.dbs {
		c.dbs[k] = maps.Clone(v)
	}
	for k, v := range w.r.objs {
		c.objs[k] = append([]string(nil), v...)
	}
	for k, v := range w.r.pg {
		c.pg[k] = maps.Clone(v)
	}
	return c
}

func (c worldCopy) restore(w *stageWorld) {
	w.fs.files, w.fs.dirs, w.fs.links, w.fs.owner, w.fs.modes = c.files, c.dirs, c.links, c.owner, c.modes
	w.r.dbs, w.r.objs, w.r.pg = c.dbs, c.objs, c.pg
}

// crashWorld is a live site with one finished push behind it and a staging
// copy that changed again since.
func crashWorld(t *testing.T, kind string) (*stageWorld, map[string]any, liveState, map[string]string) {
	t.Helper()
	w, _ := stagedWorld(t, kind)
	changeStaging(w)
	if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err != nil {
		t.Fatalf("first push: %v", err)
	}
	// The staging copy changes again.
	switch kind {
	case "php":
		w.fs.files[webRoot+"/"+sStg+"/public/second.php"] = []byte("second push")
	case "static":
		cur, _ := w.fs.Readlink(webRoot + "/" + sStg + "/current")
		w.fs.files[webRoot+"/"+sStg+"/"+cur+"/second.html"] = []byte("second push")
	}
	body := fullPush(w)
	if kind != "static" {
		w.r.dbs[stageDBName(sStg)]["users"] = "dave"
		env := body["env"].(map[string]string)
		env["FEATURE"] = "second"
	}
	return w, body, snapshotLive(t, w), treeOf(w.fs, webRoot+"/.push-prev-"+sLive)
}

func TestAPushThatCrashesAtAnyPointIsPutBackByUndo(t *testing.T) {
	for _, kind := range []string{"php", "static", "app"} {
		// Count what a push does.
		w, body, _, _ := crashWorld(t, kind)
		ops := 0
		w.r.onLog = func() { ops++ }
		w.e.Files = &crashFS{FS: w.e.Files, before: func() { ops++ }}
		if _, err := w.call(SitePush, pushBody(w, body)); err != nil {
			t.Fatalf("%s: the second push: %v", kind, err)
		}
		if ops < 20 {
			t.Fatalf("%s: only %d operations counted", kind, ops)
		}
		journaled := 0
		seen := map[string]bool{}
		for k := 1; k <= ops; k++ {
			w, body, before, prevTree := crashWorld(t, kind)
			n := 0
			var at *worldCopy
			hook := func() {
				if n++; n == k {
					c := copyWorld(w)
					at = &c
				}
			}
			w.r.onLog = hook
			files := w.e.Files
			w.e.Files = &crashFS{FS: files, before: hook}
			_, _ = w.call(SitePush, pushBody(w, body))
			w.r.onLog, w.e.Files = nil, files
			if at == nil {
				t.Fatalf("%s/%d: no crash point", kind, k)
			}
			at.restore(w) // the agent died here

			lp := w.site(t, sLive).LastPush
			if lp == nil || !lp.InProgress {
				now := snapshotLive(t, w)
				if now.lastPush != before.lastPush {
					// Died after the push recorded itself: it is a finished push.
					if lp == nil || lp.Undone || now.maintenance {
						t.Errorf("%s/%d: the push ended in a strange record: %+v", kind, k, lp)
					}
					continue
				}
				// Died before the journal: nothing on the live site changed.
				if !before.same(now) {
					t.Errorf("%s/%d: no journal, but the live site changed", kind, k)
				}
				continue
			}
			journaled++
			j := *lp
			seen["db"] = seen["db"] || j.DBTouched
			seen["swap"] = seen["swap"] || j.Swapped || j.LinkFlipped
			seen["env"] = seen["env"] || j.EnvWritten
			seen["finishing"] = seen["finishing"] || j.Finishing
			seen["maintenance"] = seen["maintenance"] || (j.MaintOn && w.site(t, sLive).Maintenance)
			if _, err := w.call(SitePush, pushBody(w, body)); err == nil || !strings.Contains(err.Error(), "did not finish") {
				t.Errorf("%s/%d: a new push over an unfinished one: %v", kind, k, err)
			}
			undo := `{"domain":"` + sLive + `"}`
			if j.DBTouched {
				_, err := w.call(SitePushUndo, undo)
				if err == nil || !strings.Contains(err.Error(), "half loaded") {
					t.Errorf("%s/%d: undo without the database over a half-loaded one: %v", kind, k, err)
				}
				if w.site(t, sLive).Maintenance != before.maintenance && !j.MaintOn {
					t.Errorf("%s/%d: the refusal changed maintenance mode", kind, k)
				}
				undo = `{"domain":"` + sLive + `","database":true,"confirm":"` + sLive + `"}`
			}
			res, err := w.call(SitePushUndo, undo)
			if err != nil {
				t.Errorf("%s/%d: undo: %v (journal %+v)", kind, k, err, j)
				continue
			}
			if res["recovered"] != true {
				t.Errorf("%s/%d: the undo did not use the journal: %v", kind, k, res)
			}
			now := snapshotLive(t, w)
			if !sameMap(before.tree, now.tree) || !sameMap(before.db, now.db) || !sameMap(before.env, now.env) || before.current != now.current || now.maintenance {
				t.Errorf("%s/%d (journal %+v): not put back:\nfiles %v db %v env %v link %q/%q maintenance %v", kind, k, j,
					sameMap(before.tree, now.tree), sameMap(before.db, now.db), sameMap(before.env, now.env), before.current, now.current, now.maintenance)
			}
			got := w.site(t, sLive).LastPush
			if j.Finishing {
				if got != nil {
					t.Errorf("%s/%d: a push that had replaced the previous one's way back left it: %+v", kind, k, got)
				}
			} else {
				if now.lastPush != before.lastPush {
					t.Errorf("%s/%d: the previous push is not the last push again:\n%s\n%s", kind, k, before.lastPush, now.lastPush)
				}
				if kind == "php" && !sameMap(prevTree, treeOf(w.fs, webRoot+"/.push-prev-"+sLive)) {
					t.Errorf("%s/%d: the previous push's kept files changed", kind, k)
				}
			}
			if w.fs.Exists(stageEnvJournal(sLive)) {
				t.Errorf("%s/%d: the journal's environment copy was left", kind, k)
			}
			// And the site can be pushed to again.
			if _, err := w.call(SitePush, pushBody(w, body)); err != nil {
				t.Errorf("%s/%d: push after the undo: %v", kind, k, err)
			}
		}
		if journaled == 0 {
			t.Errorf("%s: no crash point was after the journal", kind)
		}
		want := []string{"swap", "finishing"}
		if kind != "static" {
			want = append(want, "db", "env", "maintenance")
		}
		for _, s := range want {
			if !seen[s] {
				t.Errorf("%s: no crash point with %s in the journal", kind, s)
			}
		}
	}
}

// A push whose own rollback fails keeps its journal; undo then finishes the job,
// and maintenance mode goes off only after the database is back.
func TestAFailedRollbackLeavesAJournalThatUndoCompletes(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	before := snapshotLive(t, w)
	w.r.failOn, w.r.failNth = " --binary-mode --local-infile=0", 0
	w.r.stuck = " --binary-mode --local-infile=0"
	if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err == nil || !strings.Contains(err.Error(), "Putting the live site back failed") {
		t.Fatalf("%v", err)
	}
	s := w.site(t, sLive)
	if s.LastPush == nil || !s.LastPush.InProgress || !s.LastPush.DBTouched || !s.Maintenance {
		t.Fatalf("journal %+v maintenance %v", s.LastPush, s.Maintenance)
	}
	w.r.failOn, w.r.stuck = "", ""
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`"}`); err == nil || !w.site(t, sLive).Maintenance {
		t.Fatalf("maintenance went off over the half-loaded database: %v", err)
	}
	// The database cannot be restored yet: maintenance stays on.
	w.r.stuck = " --binary-mode --local-infile=0"
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err == nil || !w.site(t, sLive).Maintenance {
		t.Fatalf("maintenance went off although the database was not restored: %v", err)
	}
	w.r.stuck = ""
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err != nil {
		t.Fatal(err)
	}
	now := snapshotLive(t, w)
	if !sameMap(before.db, now.db) || !sameMap(before.tree, now.tree) || !sameMap(before.env, now.env) || now.maintenance || w.site(t, sLive).LastPush != nil {
		t.Errorf("not put back: db %v tree %v env %v maintenance %v last %+v", sameMap(before.db, now.db), sameMap(before.tree, now.tree), sameMap(before.env, now.env), now.maintenance, w.site(t, sLive).LastPush)
	}
}

// Removing the staging copy keeps the live site's way back.
func TestRemovingTheStagingCopyKeepsTheLiveSitesLastPush(t *testing.T) {
	w, _ := stagedWorld(t, "php")
	changeStaging(w)
	if _, err := w.call(SitePush, pushBody(w, fullPush(w))); err != nil {
		t.Fatal(err)
	}
	if _, err := w.call(SiteRemove, `{"domain":"`+sStg+`"}`); err != nil {
		t.Fatal(err)
	}
	lp := w.site(t, sLive).LastPush
	if lp == nil || lp.BackupDB == "" {
		t.Fatalf("the live site lost its last push: %+v", lp)
	}
	if _, err := w.call(SitePushUndo, `{"domain":"`+sLive+`","database":true,"confirm":"`+sLive+`"}`); err != nil {
		t.Fatalf("undo after the copy was removed: %v", err)
	}
}
