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

func TestReleasesRunSendsOneIdAndPrintsTheOutputEvenOnFailure(t *testing.T) {
	var got []string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		got = append(got, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/sites/shop.example.com/releases":
			_, _ = w.Write([]byte(`{"releases":true,"release":"20261201-103002"}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/run"):
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"job":"j1"}`))
		case r.URL.Path == "/api/v1/jobs/j1":
			_, _ = w.Write([]byte(`{"state":"failed","error":"the command exited with code 1 (see its output)","result":{"runs":"php artisan migrate --force","exit_code":1,"output":"SQLSTATE[42S01] table exists","backup":"db-mariadb-shop-20261201-110000.sql.gz.jjbk"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	var out bytes.Buffer
	e := Env{Stdout: &out, Stderr: io.Discard, Stdin: strings.NewReader(""), Getenv: func(k string) string {
		return map[string]string{"JOSJIS_TOKEN": "jj_t", "JOSJIS_URL": srv.URL}[k]
	}}
	err := Run(context.Background(), e, []string{"releases", "run", "shop.example.com", "migrate", "--live", "--backup-db", "mariadb:shop"})
	if err == nil || !strings.Contains(err.Error(), "exited with code 1") {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(out.String(), "SQLSTATE[42S01]") || !strings.Contains(out.String(), "db-mariadb-shop-") {
		t.Fatalf("%s", out.String())
	}
	b, _ := json.Marshal(body)
	if string(b) != `{"backup_database":{"engine":"mariadb","name":"shop"},"command":"migrate","live":true}` {
		t.Fatalf("%s", b)
	}
	if !strings.Contains(strings.Join(got, "\n"), "POST /api/v1/sites/shop.example.com/releases/20261201-103002/run") {
		t.Fatalf("%v", got)
	}
	for _, bad := range [][]string{
		{"releases", "run", "shop.example.com", "migrate"},
		{"releases", "run", "shop.example.com", "migrate", "--live", "--release", "20261201-103002"},
		{"releases", "run", "shop.example.com", "migrate", "--release", "20261201-103002", "--backup-db", "shop"},
		{"releases", "prepare", "shop.example.com"},
	} {
		if err := Run(context.Background(), e, bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
