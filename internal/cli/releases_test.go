package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReleasesOnSendsOnlyTheTypedSettings(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && r.URL.Path == "/api/v1/sites/shop.example.com/releases" {
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write([]byte(`{"releases":true}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	var out bytes.Buffer
	e := Env{Stdout: &out, Stderr: io.Discard, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_TOKEN": "jj_t", "JOSJIS_URL": srv.URL}[k]
	}}
	if err := Run(context.Background(), e, []string{"releases", "on", "shop.example.com", "--preset", "laravel", "--link", "public/uploads", "--link", "resources/lang", "--health-path", "/up"}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if string(b) != `{"enabled":true,"health_path":"/up","links":["public/uploads","resources/lang"],"preset":"laravel"}` {
		t.Fatalf("%s", b)
	}
	got = nil
	if err := Run(context.Background(), e, []string{"releases", "on", "shop.example.com", "--web-dir", "root"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(got); string(b) != `{"enabled":true,"web_dir":""}` {
		t.Fatalf("%s", b)
	}
	if err := Run(context.Background(), e, []string{"releases", "on", "shop.example.com", "--web-dir", "/etc"}); err == nil {
		t.Fatal("a web folder that is not public or root was sent")
	}
	if err := Run(context.Background(), e, []string{"releases"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("%v", err)
	}
}
