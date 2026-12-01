package actions

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type modeFS struct {
	*memFS
	modes map[string]os.FileMode
}

func (m *modeFS) WriteAtomic(p string, d []byte, mode os.FileMode) error {
	m.modes[p] = mode
	return m.memFS.WriteAtomic(p, d, mode)
}

func envCall(t *testing.T, e *Env, body string) error {
	t.Helper()
	_, err := EnvApply.Run(context.Background(), e, json.RawMessage(body))
	return err
}

func TestEnvFileIsPrivateAndQuoted(t *testing.T) {
	fs := &modeFS{memFS: newMemFS(), modes: map[string]os.FileMode{}}
	fs.dirs["/var/www/example.com"] = true
	e := env(&fakeRunner{})
	e.Files = fs
	body := `{"domain":"example.com","vars":{"B":"two words","A":"say \"hi\" \\ done","C":"$HOME` + "`id`" + `"}}`
	if err := envCall(t, e, body); err != nil {
		t.Fatal(err)
	}
	if fs.modes["/var/www/example.com/shared/.env"] != 0o600 {
		t.Fatalf("mode %v", fs.modes["/var/www/example.com/shared/.env"])
	}
	got := string(fs.files["/var/www/example.com/shared/.env"])
	want := "A=\"say \\\"hi\\\" \\\\ done\"\nB=\"two words\"\nC=\"$HOME`id`\"\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestHostileEnvParamsAreRefused(t *testing.T) {
	bad := []string{
		`{"domain":"../x","vars":{}}`, `{"domain":"nosuch.example.com","vars":{}}`,
		`{"domain":"example.com","vars":{"lower":"x"}}`, `{"domain":"example.com","vars":{"A B":"x"}}`,
		`{"domain":"example.com","vars":{"A=B":"x"}}`, `{"domain":"example.com","vars":{"A":"line1\nline2"}}`,
		`{"domain":"example.com","vars":{"A":"x\u0000y"}}`, `{"domain":"example.com","vars":{"A":"x"},"extra":1}`,
		`{"domain":"example.com","vars":{"1A":"x"}}`, `{"domain":"example.com"} {}`,
	}
	for _, b := range bad {
		fs := newMemFS()
		fs.dirs["/var/www/example.com"] = true
		e := env(&fakeRunner{})
		e.Files = fs
		if err := envCall(t, e, b); err == nil {
			t.Errorf("accepted %s", b)
		}
		if len(fs.files) != 0 {
			t.Errorf("%s wrote files", b)
		}
	}
	// Too many variables.
	vars := map[string]string{}
	for i := 0; i < maxEnvVars+1; i++ {
		vars["V"+strings.Repeat("A", i%5)+string(rune('A'+i%26))+strings.Repeat("B", i/26)] = "x"
	}
	b, _ := json.Marshal(map[string]any{"domain": "example.com", "vars": vars})
	fs := newMemFS()
	fs.dirs["/var/www/example.com"] = true
	e := env(&fakeRunner{})
	e.Files = fs
	if err := envCall(t, e, string(b)); err == nil {
		t.Error("accepted too many variables")
	}
}

func TestEnvAuditTargetNeverContainsValues(t *testing.T) {
	got := EnvApply.Target(json.RawMessage(`{"domain":"example.com","vars":{"STRIPE_KEY":"sk_live_secret"}}`))
	if got != "example.com" {
		t.Fatalf("target %q", got)
	}
	if got := EnvApply.Target(json.RawMessage(`{"domain":"bad domain","vars":{"A":"secret"}}`)); got != "invalid" {
		t.Fatalf("target %q", got)
	}
	if EnvApply.MinRole != RoleAdmin || !EnvApply.Sensitive {
		t.Fatal("env.apply must be admin only and need a second factor")
	}
}
