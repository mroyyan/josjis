package actions

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func packID(i int) string { return fmt.Sprintf("%032x", i+1) }

func writePiece(def *Def, e *Env, id, part string) error {
	_, err := run(def, e, `{"id":"`+id+`","part":"`+part+`","offset":0,"data":"`+base64.StdEncoding.EncodeToString([]byte("x"))+`"}`)
	return err
}

func TestPackStoresHoldAFewPacksAndSweepOldOnes(t *testing.T) {
	for _, c := range []struct {
		def *Def
		dir string
	}{{SiteSyncWrite, syncOutDir}, {TransferWrite, transferDir}} {
		e, _, _ := syncEnv(t, nil)
		ages := map[string]time.Time{}
		old := packModTime
		packModTime = func(p string) (time.Time, error) {
			if t, ok := ages[p]; ok {
				return t, nil
			}
			return syncNow(e), nil
		}
		for i := 0; i < packMaxWaiting; i++ {
			if err := writePiece(c.def, e, packID(i), "files"); err != nil {
				t.Fatalf("%s: pack %d: %v", c.def.Name, i, err)
			}
		}
		// A further part of a waiting pack is fine; a new pack is not.
		if err := writePiece(c.def, e, packID(0), "meta"); err != nil {
			t.Errorf("%s: a part of a waiting pack: %v", c.def.Name, err)
		}
		err := writePiece(c.def, e, packID(99), "files")
		if err == nil || !strings.Contains(err.Error(), "already waiting") {
			t.Fatalf("%s: a pack over the limit: %v", c.def.Name, err)
		}
		// A pack nobody touched for a day is swept, and makes room.
		ages[c.dir+"/"+packID(0)+".files.tar.gz"] = syncNow(e).Add(-25 * time.Hour)
		ages[c.dir+"/"+packID(0)+".json"] = syncNow(e).Add(-25 * time.Hour)
		if err := writePiece(c.def, e, packID(99), "files"); err != nil {
			t.Fatalf("%s: after the sweep: %v", c.def.Name, err)
		}
		if e.Files.Exists(c.dir + "/" + packID(0) + ".files.tar.gz") {
			t.Errorf("%s: the old pack was not swept", c.def.Name)
		}
		// A pack written to an hour ago stays.
		if !e.Files.Exists(c.dir + "/" + packID(1) + ".files.tar.gz") {
			t.Errorf("%s: a young pack was swept", c.def.Name)
		}
		packModTime = old
	}
}

func TestPackWritesKeepAGigabyteFree(t *testing.T) {
	e, _, _ := syncEnv(t, nil)
	syncFree = func(string) (uint64, error) { return uint64(packFreeReserve), nil }
	for _, def := range []*Def{SiteSyncWrite, TransferWrite} {
		err := writePiece(def, e, packID(1), "files")
		if err == nil || !strings.Contains(err.Error(), "free disk space") {
			t.Errorf("%s: %v", def.Name, err)
		}
	}
	if _, err := run(SiteSyncPack, e, `{"domain":"blog.example.com"}`); err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Errorf("pack: %v", err)
	}
}

func TestMakingAPackStopsAtItsLimitAndAtTheReserve(t *testing.T) {
	fs := newMemFS()
	out, _ := fs.Create("/x", 0o600)
	hw := &hashWriter{w: out, h: sha256.New(), limit: 10}
	if _, err := hw.Write([]byte("12345")); err != nil {
		t.Fatal(err)
	}
	if _, err := hw.Write([]byte("123456")); err == nil || hw.err == nil {
		t.Fatal("wrote past the limit")
	}
	old := syncFree
	t.Cleanup(func() { syncFree = old })
	syncFree = func(string) (uint64, error) { return uint64(packFreeReserve), nil }
	out2, _ := fs.Create("/y", 0o600)
	hw = &hashWriter{w: out2, h: sha256.New(), limit: maxPackBytes, dir: syncOutDir}
	if _, err := hw.Write([]byte("abc")); err == nil || hw.err == nil || !strings.Contains(hw.err.Message, "free disk space") {
		t.Fatalf("wrote into the reserve: %v", err)
	}
}

func TestReceiveTakesOnlySitesAnAdministratorAccepted(t *testing.T) {
	e, _, _ := syncEnv(t, buildTar(t, goodTar...))
	d, dfs := peer(e)
	delete(dfs.files, syncAcceptPath)
	id, _ := pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	_, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`)
	if err == nil || !strings.Contains(err.Error(), "not been told") {
		t.Fatalf("an unaccepted domain was received: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(syncRoot, "blog.example.com", "releases")); err == nil {
		t.Error("a folder was made for an unaccepted domain")
	}
	for p := range dfs.files {
		if strings.HasPrefix(p, syncOutDir+"/"+id) {
			t.Errorf("the refused pack was kept: %s", p)
		}
	}
	// The administrator accepts it (a fresh code), then it is received.
	if !SiteSyncAccept.Sensitive || SiteSyncAccept.MinRole != RoleAdmin {
		t.Fatal("accepting a site must need an administrator with a fresh code")
	}
	for _, bad := range []string{`{}`, `{"domain":"../x"}`, `{"domain":"a.example.com","id":"` + id + `"}`, `{"domain":"a.example.com","uploads":true}`} {
		if _, err := run(SiteSyncAccept, d, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := run(SiteSyncAccept, d, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	id, _ = pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	// A copy that already exists keeps being taken even off the list (a copy
	// made before the list existed).
	delete(dfs.files, syncAcceptPath)
	id, _ = pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err != nil {
		t.Fatalf("an existing copy: %v", err)
	}
	// Dropping the copy also stops taking it.
	if _, err := run(SiteSyncAccept, d, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(SiteSyncDrop, d, `{"domain":"blog.example.com"}`); err != nil {
		t.Fatal(err)
	}
	if loadSyncAccepted(d)["blog.example.com"] {
		t.Error("the dropped domain is still accepted")
	}
	id, _ = pack(t, e, `{"domain":"blog.example.com"}`)
	ship(t, e, d, id)
	if _, err := run(SiteSyncReceive, d, `{"id":"`+id+`","domain":"blog.example.com"}`); err == nil {
		t.Error("a dropped domain was received again")
	}
}
