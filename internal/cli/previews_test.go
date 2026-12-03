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

func TestPreviewCreateKeepsTheOneTimePasswordAndPrintsIt(t *testing.T) {
	var polls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/sites/example.com/previews":
			_, _ = w.Write([]byte(`{"job":"j1"}`))
		case r.URL.Path == "/api/v1/jobs/j1":
			polls++
			// The panel shows the secret on the first read of the ended task only.
			if polls == 1 {
				_, _ = w.Write([]byte(`{"state":"ok","result":{"url":"https://a.preview.example.com","expires":1900000000},"secret":{"user":"staging","password":"pw-once"}}`))
			} else {
				_, _ = w.Write([]byte(`{"state":"ok","result":{"url":"https://a.preview.example.com"}}`))
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	var out bytes.Buffer
	e := Env{Stdout: &out, Stderr: io.Discard, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_TOKEN": "jj_t", "JOSJIS_URL": srv.URL}[k]
	}}
	if err := Run(context.Background(), e, []string{"previews", "create", "example.com", "feature/x"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "https://a.preview.example.com") || !strings.Contains(out.String(), "pw-once") {
		t.Fatalf("%q", out.String())
	}
}

func TestPreviewConfigNeedsADomainOrOff(t *testing.T) {
	e := Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_TOKEN": "jj_t", "JOSJIS_URL": "http://127.0.0.1:1"}[k]
	}}
	if err := Run(context.Background(), e, []string{"previews", "config"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("%v", err)
	}
}
