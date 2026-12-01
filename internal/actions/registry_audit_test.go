package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// tripwire records anything that would touch the system.
type tripwire struct {
	mu    sync.Mutex
	calls []string
}

func (t *tripwire) hit(s string) { t.mu.Lock(); t.calls = append(t.calls, s); t.mu.Unlock() }
func (t *tripwire) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	t.hit(bin + " " + strings.Join(args, " "))
	return nil, errors.New("tripwire")
}
func (t *tripwire) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	t.hit(bin)
	return nil, errors.New("tripwire")
}
func (t *tripwire) RunStream(ctx context.Context, bin string, w io.Writer, args ...string) error {
	t.hit(bin)
	return errors.New("tripwire")
}
func (t *tripwire) RunPipe(ctx context.Context, bin string, r io.Reader, args ...string) error {
	t.hit(bin)
	return errors.New("tripwire")
}

func auditEnv() (*Env, *tripwire, *memFS) {
	tw := &tripwire{}
	fs := newMemFS()
	e := env(&fakeRunner{})
	e.Run, e.Files = tw, fs
	e.WebServer = "caddy"
	return e, tw, fs
}

func snapshotFS(fs *memFS) string {
	b, _ := json.Marshal([]any{fs.files, fs.dirs, fs.links, fs.owner, fs.modes})
	return string(b)
}

// hostile documents that no action may accept: wrong shapes, unknown fields,
// trailing data, oversized input, injection and traversal attempts, wrong types.
func hostileParams() map[string]string {
	big := `{"domain":"` + strings.Repeat("a", MaxParamsBytes+10) + `"}`
	return map[string]string{
		"array":            `[]`,
		"string":           `"x"`,
		"number":           `123`,
		"bool":             `true`,
		"unknown field":    `{"definitely_not_a_field":1}`,
		"proto":            `{"__proto__":{"admin":true}}`,
		"trailing":         `{} {"a":1}`,
		"trailing garbage": `{}x`,
		"oversized":        big,
		"traversal":        `{"domain":"../../etc/passwd","file":"../../x","name":"../../x","id":"../../x"}`,
		"wrong types":      `{"domain":123,"service":["a"],"enabled":"yes","port":"80","scope":{}}`,
		"truncated":        `{"domain":`,
	}
}

func TestEveryActionRefusesHostileInputWithoutSideEffects(t *testing.T) {
	r := Default()
	for _, name := range r.Names() {
		d, _ := r.Get(name)
		for label, p := range hostileParams() {
			e, tw, fs := auditEnv()
			before := snapshotFS(fs)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			var err error
			func() {
				defer func() {
					if v := recover(); v != nil {
						t.Errorf("%s with %s panicked: %v", name, label, v)
						err = errors.New("panic")
					}
				}()
				_, err = d.Run(ctx, e, json.RawMessage(p))
			}()
			cancel()
			if err == nil {
				t.Errorf("%s accepted %s: %s", name, label, short(p))
			}
			if len(tw.calls) != 0 {
				t.Errorf("%s ran commands for %s: %v", name, label, tw.calls)
			}
			if snapshotFS(fs) != before {
				t.Errorf("%s changed files for %s", name, label)
			}
		}
	}
}

func short(s string) string {
	if len(s) > 60 {
		return s[:60] + "..."
	}
	return s
}

func TestTargetsNeverPanicOrLeakSecretValues(t *testing.T) {
	const marker = "S3CR3T-MARKER-VALUE"
	secretKeys := []string{"value", "password", "pass", "token", "secret", "key", "content", "url", "email", "repo", "private_key", "data", "text", "code", "confirm", "label", "entry", "ref", "branch"}
	doc := map[string]any{"domain": "example.com", "name": "shop", "engine": "mariadb", "service": "nginx", "id": "abc", "scope": "sites", "file": "sites-20261201-000000.tar.gz.jjbk", "version": "v9.9.9", "enabled": true, "port": 80, "proto": "tcp"}
	for _, k := range secretKeys {
		doc[k] = marker
	}
	good, _ := json.Marshal(doc)
	r := Default()
	for _, name := range r.Names() {
		d, _ := r.Get(name)
		if d.Target == nil {
			continue
		}
		inputs := []string{string(good), ``, `null`, `[]`, `{`}
		for _, p := range hostileParams() {
			inputs = append(inputs, p)
		}
		for _, p := range inputs {
			func() {
				defer func() {
					if v := recover(); v != nil {
						t.Errorf("Target of %s panicked on %s: %v", name, short(p), v)
					}
				}()
				if got := d.Target(json.RawMessage(p)); strings.Contains(got, marker) {
					t.Errorf("Target of %s leaks a secret: %q", name, got)
				}
			}()
		}
	}
}

func TestRegistryInvariants(t *testing.T) {
	r := Default()
	seen := map[string]bool{}
	for _, n := range r.Names() {
		d, _ := r.Get(n)
		if seen[n] || d.Name != n {
			t.Errorf("name %s", n)
		}
		seen[n] = true
		if d.Run == nil {
			t.Errorf("%s has no Run", n)
		}
		if d.MinRole.Rank() == 0 {
			t.Errorf("%s has an invalid role", n)
		}
		if d.Timeout <= 0 || d.Timeout > time.Hour {
			t.Errorf("%s timeout %v", n, d.Timeout)
		}
		if !strings.Contains(n, ".") || strings.ToLower(n) != n {
			t.Errorf("%s: names are lower-case area.verb", n)
		}
		// Anything that changes the server or reveals a secret is for administrators.
		if d.Sensitive && d.MinRole != RoleAdmin {
			t.Errorf("%s needs a second factor but is open to %s", n, d.MinRole)
		}
	}
	// Nothing in the registry may offer a way to run arbitrary commands or paths.
	for n := range seen {
		for _, bad := range []string{"exec", "shell", "command", "eval", "sh"} {
			if strings.HasSuffix(n, "."+bad) {
				t.Errorf("%s looks like a generic command runner", n)
			}
		}
	}
}

// Every field an action accepts is part of its typed parameters. This test
// finds actions whose parameter struct could carry arbitrary command lines or
// paths by name, so a reviewer looks at them.
func TestNoParameterIsNamedLikeACommandLine(t *testing.T) {
	banned := map[string]bool{"cmd": true, "command": true, "args": true, "argv": true, "shell": true, "script": true, "exec": true, "path": true, "bin": true}
	for _, st := range []any{wpParams{}, serviceParams{}, fwParams{}, updateParams{}, wpCronParams{}} {
		rt := reflect.TypeOf(st)
		for i := 0; i < rt.NumField(); i++ {
			tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
			if banned[tag] {
				t.Errorf("%s has a field %q", rt.Name(), tag)
			}
		}
	}
	_ = fmt.Sprint
}
