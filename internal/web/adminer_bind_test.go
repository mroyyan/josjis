package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"josjis/internal/ratelimit"
)

func openAdminer(t *testing.T) (*fixture, *browser, string, string) {
	t.Helper()
	f := setup(t, false)
	up := newFakeAdminer(t, "KEY-secret")
	f.agent.replies = map[string]string{"db.adminer.start": startReply(up.port())}
	admin := f.browser()
	admin.signIn("owner")
	w := admin.do("POST", "/api/v1/databases/mariadb/shop/adminer", "")
	if w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, body(w))
	}
	var res struct{ URL string }
	_ = jsonUnmarshal(body(w), &res)
	tok := strings.TrimSuffix(strings.TrimPrefix(res.URL[:strings.Index(res.URL, "?")], "/adminer/"), "/")
	return f, admin, res.URL, tok
}

func TestAdminerAddressWorksOnlyFromWhereItWasOpened(t *testing.T) {
	f, admin, url, _ := openAdminer(t)
	// A thief who learned the address, from elsewhere with the same browser string.
	thief := f.browser()
	thief.ip = "203.0.113.99:1"
	if w := thief.do("GET", url, nil); w.Code != http.StatusGone {
		t.Fatalf("another address: %d", w.Code)
	}
	// From the same address with another browser string, even holding the panel session cookie.
	r := httptest.NewRequest("GET", "http://"+host+url, nil)
	r.RemoteAddr = admin.ip
	r.Header.Set("User-Agent", "SomethingElse/9")
	for _, c := range admin.cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != http.StatusGone {
		t.Fatalf("another browser: %d", w.Code)
	}
	// Neither attempt ended the real session.
	if w := admin.do("GET", url, nil); w.Code != 200 {
		t.Fatalf("the owner lost the session to a stranger's try: %d", w.Code)
	}
}

func TestAdminerAddressShortLifeUntilUsedThenIdleLimited(t *testing.T) {
	f, admin, url, tok := openAdminer(t)
	f.s.adminer.mu.Lock()
	first := time.Until(f.s.adminer.m[tok].expires)
	f.s.adminer.mu.Unlock()
	if first > adminerFirstUse+time.Second || first < adminerFirstUse-5*time.Second {
		t.Fatalf("an unopened address lives %v", first)
	}
	if w := admin.do("GET", url, nil); w.Code != 200 {
		t.Fatal(w.Code)
	}
	f.s.adminer.mu.Lock()
	used := time.Until(f.s.adminer.m[tok].expires)
	end := f.s.adminer.m[tok].end
	f.s.adminer.mu.Unlock()
	if used < adminerIdle-5*time.Second || used > adminerIdle+time.Second {
		t.Fatalf("an address in use lives %v", used)
	}
	if time.Until(end) < 25*time.Minute {
		t.Fatalf("session end %v", time.Until(end))
	}
	// An unopened address that ran out is gone.
	f2, a2, url2, tok2 := openAdminer(t)
	f2.s.adminer.mu.Lock()
	f2.s.adminer.m[tok2].expires = time.Now().Add(-time.Second)
	f2.s.adminer.mu.Unlock()
	if w := a2.do("GET", url2, nil); w.Code != http.StatusGone {
		t.Fatalf("%d", w.Code)
	}
}

func TestAdminerRouteIsRateLimited(t *testing.T) {
	f, admin, url, _ := openAdminer(t)
	f.s.apiLimit = ratelimit.New(1, 3, 100)
	limited := false
	for i := 0; i < 10; i++ {
		if w := admin.do("GET", url, nil); w.Code == http.StatusTooManyRequests {
			limited = true
			if w.Header().Get("Retry-After") == "" {
				t.Error("no Retry-After")
			}
			break
		}
	}
	if !limited {
		t.Fatal("the adminer route is not behind the API limiter")
	}
}

func TestAdminerTokenIsNeverLogged(t *testing.T) {
	f := setup(t, false)
	var buf bytes.Buffer
	f.s.cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))
	tok := strings.Repeat("A", 43)
	h := f.s.recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://"+host+"/adminer/"+tok+"/index.php", nil))
	if !strings.Contains(buf.String(), "panic in handler") {
		t.Fatalf("nothing logged: %q", buf.String())
	}
	if strings.Contains(buf.String(), tok) {
		t.Fatalf("the token was logged: %s", buf.String())
	}
	if loggablePath("/api/v1/me") != "/api/v1/me" || loggablePath("/adminer/x/y") != "/adminer/[redacted]" {
		t.Fatal("loggablePath")
	}
}
