package panelclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestSelectionCookieIsKeptWithoutMakingTheSessionNewer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JOSJIS_CONFIG_DIR", dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/servers/select" {
			http.SetCookie(w, &http.Cookie{Name: "jj_session_server", Value: "db2"})
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	old := time.Now().Add(-2 * time.Hour).Unix()
	b, _ := json.Marshal(saved{Base: srv.URL, Cookies: map[string]string{"jj_session": "abc"}, CSRF: "c", At: old})
	if err := os.WriteFile(dir+"/session.json", b, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(srv.URL, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !c.LoadSession() {
		t.Fatal("no session")
	}
	// Nothing changed: nothing is written.
	if err := c.Do(context.Background(), "GET", "/api/v1/me", nil, nil); err != nil {
		t.Fatal(err)
	}
	fi1, _ := os.Stat(dir + "/session.json")
	if err := c.SaveIfChanged(); err != nil {
		t.Fatal(err)
	}
	fi2, _ := os.Stat(dir + "/session.json")
	if !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Fatal("rewritten without a change")
	}
	// A cookie from the panel is kept, and the session keeps its original age.
	if err := c.Do(context.Background(), "POST", "/api/v1/servers/select", map[string]string{"name": "db2"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveIfChanged(); err != nil {
		t.Fatal(err)
	}
	var got saved
	raw, _ := os.ReadFile(dir + "/session.json")
	_ = json.Unmarshal(raw, &got)
	if got.Cookies["jj_session_server"] != "db2" || got.At != old {
		t.Fatalf("saved: %+v", got)
	}
	fi, _ := os.Stat(dir + "/session.json")
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	// A token never touches the session file.
	tc, _ := New(srv.URL, "jj_x", false)
	_ = tc.Do(context.Background(), "POST", "/api/v1/servers/select", map[string]string{"name": "x"}, nil)
	if err := tc.SaveIfChanged(); err != nil {
		t.Fatal(err)
	}
}
