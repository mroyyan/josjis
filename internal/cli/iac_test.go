package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writesSeen(p *fakePanel) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var w []string
	for _, s := range p.seen {
		if !strings.HasPrefix(s, "GET ") && !strings.HasPrefix(s, "POST /api/v1/auth/") {
			w = append(w, s)
		}
	}
	return w
}

func TestApplyIsADryRunByDefault(t *testing.T) {
	p := newPanel(t)
	file := filepath.Join(t.TempDir(), "josjis.json")
	doc := `{"josjis_iac":1,"managed":{"sites":["b.example.com"],"tasks":[],"processes":[]},"sites":[{"domain":"a.example.com","kind":"static"},{"domain":"c.example.com","kind":"static"}]}`
	if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("apply", "--file", file, "--prune"); err != nil {
		t.Fatal(err)
	}
	out := r.out.String()
	if !strings.Contains(out, "create-site c.example.com") || !strings.Contains(out, "delete-site b.example.com") || !strings.Contains(out, "Nothing was changed") {
		t.Errorf("output:\n%s", out)
	}
	if w := writesSeen(p); len(w) != 0 {
		t.Errorf("dry run wrote: %v", w)
	}

	// A real run with a token still never writes: the steps are the owner's.
	r = newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("apply", "--file", file, "--prune", "--dry-run=false", "--yes"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.out.String(), "owner") {
		t.Errorf("output:\n%s", r.out.String())
	}
	if w := writesSeen(p); len(w) != 0 {
		t.Errorf("token run wrote: %v", w)
	}

	// Deleting needs --yes.
	r = newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("apply", "--file", file, "--prune", "--dry-run=false"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("err = %v", err)
	}
	// --prune without a managed list is refused.
	if err := os.WriteFile(file, []byte(`{"josjis_iac":1,"sites":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r = newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("apply", "--file", file, "--prune"); err == nil || !strings.Contains(err.Error(), "managed") {
		t.Errorf("err = %v", err)
	}
}

func TestExportWritesFileOnceAndRefusesHostileInput(t *testing.T) {
	p := newPanel(t)
	file := filepath.Join(t.TempDir(), "josjis.json")
	r := newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("export", "--out", file); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(b), `"a.example.com"`) || !strings.Contains(string(b), `"managed"`) {
		t.Fatalf("file = %s, %v", b, err)
	}
	if err := r.do("export", "--out", file); err == nil || !strings.Contains(err.Error(), "--overwrite") {
		t.Errorf("err = %v", err)
	}
	if err := r.do("export", "--out", file, "--overwrite"); err != nil {
		t.Error(err)
	}
	// An exported file applies as an empty plan.
	r = newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("apply", "--file", file); err != nil || !strings.Contains(r.out.String(), "Nothing to do") {
		t.Errorf("err=%v out=%s", err, r.out.String())
	}
	// A hostile file stops before any panel call.
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte(`{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","password":"x"}]}`), 0o600)
	p.mu.Lock()
	p.seen = nil
	p.mu.Unlock()
	r = newRun(t, p, map[string]string{"JOSJIS_TOKEN": "jj_testtoken"}, "", false)
	if err := r.do("apply", "--file", bad); err == nil {
		t.Error("hostile file accepted")
	}
	if len(p.seen) != 0 {
		t.Errorf("calls before validation: %v", p.seen)
	}
}
