package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArtifactsAutoNeedsABranchAndAConfirmationAndSendsTheTypedDomain(t *testing.T) {
	var methods, bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		methods = append(methods, r.Method+" "+r.URL.Path)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`{"artifacts":[],"auto":{"enabled":true,"branch":"main","failures":1}}`))
			return
		}
		_, _ = w.Write([]byte(`{"enabled":true}`))
	}))
	defer srv.Close()
	run := func(args ...string) (string, string, error) {
		var out, errb bytes.Buffer
		e := Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string {
			return map[string]string{"JOSJIS_TOKEN": "jj_t", "JOSJIS_URL": srv.URL}[k]
		}}
		err := Run(context.Background(), e, append([]string{"artifacts", "auto"}, args...))
		return out.String(), errb.String(), err
	}
	// Nothing is sent without a branch, or without the confirmation.
	if _, _, err := run("example.com", "--on", "--yes"); err == nil || !strings.Contains(err.Error(), "--branch") {
		t.Fatalf("no branch: %v", err)
	}
	if _, errs, err := run("example.com", "--on", "--branch", "main"); err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(errs, "artifact key") {
		t.Fatalf("no confirmation: %v %q", err, errs)
	}
	if _, _, err := run("example.com", "--on", "--branch", "main", "--confirm", "other.com"); err == nil {
		t.Fatal("a wrong confirmation was accepted")
	}
	if _, _, err := run("example.com", "--on", "--off"); err == nil {
		t.Fatal("--on and --off together")
	}
	if len(methods) != 0 {
		t.Fatalf("requests were sent: %v", methods)
	}
	if out, _, err := run("example.com", "--on", "--branch", "main", "--yes"); err != nil || !strings.Contains(out, "ON for example.com, branch main") {
		t.Fatalf("%v %q", err, out)
	}
	if methods[0] != "PUT /api/v1/sites/example.com/artifacts/auto" || !strings.Contains(bodies[0], `"confirm":"example.com"`) || !strings.Contains(bodies[0], `"branch":"main"`) || !strings.Contains(bodies[0], `"enabled":true`) {
		t.Fatalf("%v %v", methods, bodies)
	}
	if out, _, err := run("example.com", "--off"); err != nil || !strings.Contains(out, "is off for example.com") || !strings.Contains(bodies[1], `"enabled":false`) {
		t.Fatalf("%v %q %v", err, out, bodies)
	}
	out, _, err := run("example.com")
	if err != nil || !strings.Contains(out, "ON for branch main") || !strings.Contains(out, "Failed activations in a row: 1") {
		t.Fatalf("%v %q", err, out)
	}
}
