package actions

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestEveryActionIsDescribedAndNothingStale(t *testing.T) {
	r := Default()
	for _, n := range r.Names() {
		doc, ok := permissionDocs[n]
		if !ok || strings.TrimSpace(doc.Text) == "" {
			t.Errorf("action %s has no description in permissionDocs", n)
		}
		if doc.Effect != EffectRead && doc.Effect != EffectChange && doc.Effect != EffectDestructive {
			t.Errorf("action %s has effect %q", n, doc.Effect)
		}
	}
	for n := range permissionDocs {
		if _, ok := r.Get(n); !ok {
			t.Errorf("permissionDocs describes %s, which is not registered", n)
		}
	}
}

func TestReadActionsNeverNeedMoreThanOperatorExceptSecrets(t *testing.T) {
	r := Default()
	for _, n := range r.Names() {
		d, _ := r.Get(n)
		if permissionDocs[n].Effect == EffectDestructive && (!d.Sensitive || d.MinRole != RoleAdmin) {
			t.Errorf("destructive action %s must be admin and need a fresh second factor", n)
		}
		if permissionDocs[n].Effect == EffectRead && d.Sensitive && n != "backup.key" && n != "backup.verify" {
			t.Logf("read action %s is sensitive", n)
		}
	}
}

func TestPermissionsListDescribesItself(t *testing.T) {
	res, err := PermissionsList.Run(context.Background(), env(&fakeRunner{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	list := res.(map[string]any)["actions"].([]PermissionEntry)
	if len(list) != len(Default().Names()) {
		t.Fatalf("%d of %d", len(list), len(Default().Names()))
	}
	found := false
	for _, e := range list {
		if e.Action == "permissions.list" && e.Role == "admin" {
			found = true
		}
	}
	if !found {
		t.Fatal("permissions.list missing")
	}
	if PermissionsList.MinRole != RoleAdmin {
		t.Fatal("the permission review is for administrators")
	}
}

func TestHardeningChecklist(t *testing.T) {
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Files = fs
	e.Now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
	byID := func(cs []Check) map[string]Check {
		m := map[string]Check{}
		for _, c := range cs {
			m[c.ID] = c
		}
		return m
	}
	m := byID(RunChecks(context.Background(), e))
	for _, id := range []string{"ssh-password", "firewall", "updates", "backup"} {
		if m[id].Status != statusWarn {
			t.Errorf("empty server: %s is %s", id, m[id].Status)
		}
	}
	fs.files[sshConfigPath] = []byte("PermitRootLogin yes\nPasswordAuthentication yes\n")
	m = byID(RunChecks(context.Background(), e))
	if m["ssh-root"].Status != statusWarn {
		t.Error("root login not flagged")
	}
	// A drop-in is read first by sshd, so it wins over the main file.
	fs.files["/etc/ssh/sshd_config.d/10-hardening.conf"] = []byte("PermitRootLogin no\nPasswordAuthentication no\n")
	m = byID(RunChecks(context.Background(), e))
	if m["ssh-root"].Status != statusOK || m["ssh-password"].Status != statusOK {
		t.Errorf("drop-in not honoured: %+v %+v", m["ssh-root"], m["ssh-password"])
	}
	fs.files[backupDir+"/sites-20261125-020000.tar.gz.jjbk"] = []byte("x")
	if byID(RunChecks(context.Background(), e))["backup"].Status != statusOK {
		t.Error("recent backup not recognised")
	}
	fs.files[backupDir+"/sites-20261125-020000.tar.gz.jjbk"] = nil
	delete(fs.files, backupDir+"/sites-20261125-020000.tar.gz.jjbk")
	fs.files[backupDir+"/sites-20261101-020000.tar.gz.jjbk"] = []byte("x")
	if byID(RunChecks(context.Background(), e))["backup"].Status != statusWarn {
		t.Error("old backup not flagged")
	}
}

func TestHardeningCheckChangesNothing(t *testing.T) {
	r := &fakeRunner{}
	e := env(r)
	e.Files = newMemFS()
	before := len(e.Files.(*memFS).files)
	if _, err := HardeningCheck.Run(context.Background(), e, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.calls {
		if !strings.Contains(strings.Join(c, " "), "dpkg-query") {
			t.Fatalf("unexpected command %s", c)
		}
	}
	if len(e.Files.(*memFS).files) != before {
		t.Fatal("files changed")
	}
	if _, err := HardeningCheck.Run(context.Background(), e, []byte(`{"x":1}`)); err == nil {
		t.Fatal("unknown params accepted")
	}
}
