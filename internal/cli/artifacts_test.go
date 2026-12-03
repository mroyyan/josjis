package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArtifactUploadSendsTheKeyAndTheHashAndNothingElse(t *testing.T) {
	var gotPath, gotAuth, gotCookie, gotType string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotCookie, gotType = r.URL.RequestURI(), r.Header.Get("Authorization"), r.Header.Get("Cookie"), r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"state":"waiting"}`))
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "build.tar.gz")
	content := []byte("not really a tar, the panel checks that")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	e := Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_ARTIFACT_KEY": "jja_secretsecretsecret", "JOSJIS_URL": srv.URL, "JOSJIS_TOKEN": "jj_apitoken"}[k]
	}}
	if err := Run(context.Background(), e, []string{"artifacts", "upload", "example.com", file, "--branch", "feature/x"}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	if gotPath != "/api/v1/sites/example.com/artifacts/"+sha+"?branch=feature%2Fx" {
		t.Fatalf("path %q", gotPath)
	}
	if gotAuth != "Bearer jja_secretsecretsecret" || gotCookie != "" || gotType != "application/gzip" || !bytes.Equal(gotBody, content) {
		t.Fatalf("auth %q cookie %q type %q", gotAuth, gotCookie, gotType)
	}
	if strings.Contains(out.String()+errb.String(), "jja_secret") {
		t.Fatal("the key was printed")
	}
}

func TestArtifactUploadRefusesAnAPITokenInPlaceOfAKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "b.tar.gz")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	e := Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_ARTIFACT_KEY": "jj_apitoken"}[k]
	}}
	if err := Run(context.Background(), e, []string{"artifacts", "upload", "example.com", file}); err == nil || !strings.Contains(err.Error(), "jja_") {
		t.Fatalf("%v", err)
	}
}

func TestArtifactUploadNeverSendsAKeyToAPublicAddressOverHTTP(t *testing.T) {
	file := filepath.Join(t.TempDir(), "b.tar.gz")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	e := Env{Stdout: io.Discard, Stderr: io.Discard, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_ARTIFACT_KEY": "jja_abc", "JOSJIS_URL": "http://203.0.113.5:8888"}[k]
	}}
	if err := Run(context.Background(), e, []string{"artifacts", "upload", "example.com", file}); err == nil {
		t.Fatal("a key was sent over plain http to a public address")
	}
}
