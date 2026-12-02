package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAdminerUpstream behaves like Adminer behind the router: it wants the key, a login
// with the form token, and then its own session cookie.
type fakeAdminerUpstream struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []string
	seen map[string]string // header values seen on the last request
}

func newFakeAdminer(t *testing.T, key string) *fakeAdminerUpstream {
	t.Helper()
	u := &fakeAdminerUpstream{seen: map[string]string{}}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.reqs = append(u.reqs, r.Method+" "+r.URL.RequestURI())
		for _, h := range []string{"Cookie", "Origin", "Referer", "X-Josjis-Key"} {
			u.seen[h] = r.Header.Get(h)
		}
		u.mu.Unlock()
		if r.Header.Get("X-Josjis-Key") != key {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, "forbidden")
			return
		}
		w.Header().Set("Content-Security-Policy", "script-src 'nonce-x'")
		switch {
		case r.Method == "GET" && r.URL.Path == "/" && r.URL.RawQuery == "":
			http.SetCookie(w, &http.Cookie{Name: "adminer_sid", Value: "s1", Path: "/", HttpOnly: true})
			_, _ = io.WriteString(w, `<html>Adminer <form><input type='hidden' name='token' value='tok123:abc'></form></html>`)
		case r.Method == "POST" && r.URL.Path == "/":
			_ = r.ParseForm()
			if r.PostForm.Get("token") != "tok123:abc" || r.PostForm.Get("auth[username]") != "jjadm_abcd1234" || r.PostForm.Get("auth[password]") != "TEMP-pass" {
				w.WriteHeader(200)
				_, _ = io.WriteString(w, "Login failed")
				return
			}
			w.Header().Set("Location", "?server=127.0.0.1&username=jjadm_abcd1234&db=shop")
			w.WriteHeader(303)
		case r.Method == "POST" && r.URL.Path == "/query":
			b, _ := io.ReadAll(r.Body)
			_, _ = fmt.Fprintf(w, "ran: %s", b)
		case r.URL.Path == "/go":
			w.Header().Set("Location", "/?server=x")
			w.WriteHeader(302)
		case r.URL.Path == "/away":
			w.Header().Set("Location", "https://evil.example/steal")
			w.WriteHeader(302)
		default:
			c, err := r.Cookie("adminer_sid")
			if err != nil || c.Value != "s1" {
				w.WriteHeader(403)
				_, _ = io.WriteString(w, "Login - Adminer")
				return
			}
			_, _ = io.WriteString(w, "Database: shop")
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *fakeAdminerUpstream) port() int {
	var p int
	_, _ = fmt.Sscanf(u.srv.URL[strings.LastIndex(u.srv.URL, ":")+1:], "%d", &p)
	return p
}

func startReply(port int) string {
	return fmt.Sprintf(`{"id":"abcd1234","port":%d,"key":"KEY-secret","driver":"server","server":"127.0.0.1","username":"jjadm_abcd1234","password":"TEMP-pass","db":"shop","expires":%d}`, port, time.Now().Add(30*time.Minute).Unix())
}

func TestAdminerSessionIsSignedInByThePanelAndServedInASandbox(t *testing.T) {
	f := setup(t, false)
	up := newFakeAdminer(t, "KEY-secret")
	f.agent.replies = map[string]string{"db.adminer.start": startReply(up.port())}
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	if w := op.do("POST", "/api/v1/databases/mariadb/shop/adminer", ""); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	w := admin.do("POST", "/api/v1/databases/mariadb/shop/adminer", "")
	if w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, body(w))
	}
	out := body(w)
	for _, secret := range []string{"TEMP-pass", "KEY-secret"} {
		if strings.Contains(out, secret) {
			t.Fatalf("a secret reached the browser: %s", out)
		}
	}
	var res struct{ URL string }
	if err := jsonUnmarshal(out, &res); err != nil || !strings.HasPrefix(res.URL, "/adminer/") || !strings.HasSuffix(res.URL, "/?server=127.0.0.1&username=jjadm_abcd1234&db=shop") {
		t.Fatalf("url %q", res.URL)
	}
	base := res.URL[:strings.Index(res.URL, "?")]
	// The page, through the proxy.
	page := admin.do("GET", res.URL, nil, opts{headers: map[string]string{"Cookie": "", "Referer": "http://panel/"}})
	if page.Code != 200 || body(page) != "Database: shop" {
		t.Fatalf("page: %d %s", page.Code, body(page))
	}
	h := page.Header()
	csps := h.Values("Content-Security-Policy")
	if len(csps) != 2 || csps[0] != "script-src 'nonce-x'" {
		t.Errorf("Adminer's own policy must stay and ours be added: %q", csps)
	}
	if csp := strings.Join(csps, ";"); !strings.Contains(csp, "sandbox allow-scripts allow-forms") || strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, "allow-top-navigation") || strings.Contains(csp, "allow-popups") {
		t.Errorf("CSP %q", csp)
	}
	if h.Get("Cross-Origin-Resource-Policy") != "cross-origin" {
		t.Errorf("the sandboxed page could not load its own style sheet: %q", h.Get("Cross-Origin-Resource-Policy"))
	}
	if h.Get("Set-Cookie") != "" || h.Get("Referrer-Policy") != "no-referrer" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", h)
	}
	up.mu.Lock()
	seen := up.seen
	up.mu.Unlock()
	if seen["X-Josjis-Key"] != "KEY-secret" || seen["Cookie"] != "adminer_sid=s1" || strings.Contains(seen["Origin"]+seen["Referer"], "panel") {
		t.Errorf("what Adminer saw: %v", seen)
	}
	// The panel's own cookies are not passed on.
	if strings.Contains(seen["Cookie"], "jj") || strings.Contains(seen["Cookie"], "session") {
		t.Errorf("panel cookies leaked: %q", seen["Cookie"])
	}
	// A form post (a query) goes through with its body.
	post := admin.do("POST", base+"query", "sql=SELECT+1", opts{headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}})
	if post.Code != 200 || body(post) != "ran: sql=SELECT+1" {
		t.Fatalf("post: %d %s", post.Code, body(post))
	}
	// Redirects stay inside the session.
	if loc := admin.do("GET", base+"go", nil).Header().Get("Location"); loc != base+"?server=x" {
		t.Errorf("redirect %q", loc)
	}
	if loc := admin.do("GET", base+"away", nil).Header().Get("Location"); strings.Contains(loc, "evil") {
		t.Errorf("an outside redirect was passed on: %q", loc)
	}
	// Closing stops it at the agent and the address stops working.
	tok := strings.TrimPrefix(base, "/adminer/")
	tok = strings.TrimSuffix(tok, "/")
	if c := admin.do("POST", "/api/v1/adminer/"+tok+"/close", ""); c.Code != 200 {
		t.Fatalf("close: %d %s", c.Code, body(c))
	}
	if !strings.Contains(f.agentCalls(), `db.adminer.stop {"id":"abcd1234"}`) {
		t.Errorf("calls: %s", f.agentCalls())
	}
	if gone := admin.do("GET", res.URL, nil); gone.Code != 410 {
		t.Errorf("after close: %d", gone.Code)
	}
}

func TestAdminerAddressesAreSecretAndSessionsExpire(t *testing.T) {
	f := setup(t, false)
	up := newFakeAdminer(t, "KEY-secret")
	f.agent.replies = map[string]string{"db.adminer.start": startReply(up.port())}
	admin := f.browser()
	admin.signIn("owner")
	before := len(up.reqs)
	for _, p := range []string{"/adminer/", "/adminer/short/", "/adminer/" + strings.Repeat("A", 43) + "/", "/adminer/../api/v1/me", "/adminer/" + strings.Repeat("A", 43) + "/..%2f..%2fapi"} {
		anon := f.browser()
		if w := anon.do("GET", p, nil); w.Code == 200 {
			t.Errorf("%s answered 200", p)
		}
	}
	if len(up.reqs) != before {
		t.Error("a guess reached Adminer")
	}
	// A session whose time ran out is gone, whatever the address.
	w := admin.do("POST", "/api/v1/databases/mariadb/shop/adminer", "")
	var res struct{ URL string }
	_ = jsonUnmarshal(body(w), &res)
	tok := strings.TrimSuffix(strings.TrimPrefix(res.URL[:strings.Index(res.URL, "?")], "/adminer/"), "/")
	f.s.adminer.mu.Lock()
	f.s.adminer.m[tok].expires = time.Now().Add(-time.Second)
	f.s.adminer.mu.Unlock()
	if gone := f.browser().do("GET", res.URL, nil); gone.Code != 410 {
		t.Errorf("expired: %d", gone.Code)
	}
}

func TestAdminerThatCannotSignInIsStoppedAgain(t *testing.T) {
	f := setup(t, false)
	up := newFakeAdminer(t, "OTHER-key") // the key does not match: the router refuses
	f.agent.replies = map[string]string{"db.adminer.start": startReply(up.port())}
	admin := f.browser()
	admin.signIn("owner")
	w := admin.do("POST", "/api/v1/databases/mariadb/shop/adminer", "")
	if w.Code == 200 {
		t.Fatalf("started although Adminer would not sign in: %s", body(w))
	}
	if !strings.Contains(f.agentCalls(), "db.adminer.stop") {
		t.Errorf("the temporary session was left running: %s", f.agentCalls())
	}
}

func TestRewriteLocation(t *testing.T) {
	p := "/adminer/TOKEN"
	for in, want := range map[string]string{
		"?server=a&db=b":              "?server=a&db=b",
		"/?x=1":                       "/adminer/TOKEN/?x=1",
		"http://127.0.0.1:4321/?x=1":  "/?x=1",
		"https://evil.example/steal":  "/adminer/TOKEN/",
		"http://127.0.0.1:9999/other": "/adminer/TOKEN/",
		"//evil.example/x":            "/adminer/TOKEN/",
	} {
		if got := rewriteAdminerLocation(in, 4321, p); got != want && !(strings.HasPrefix(in, "http://127.0.0.1:4321") && got == "/adminer/TOKEN/?x=1") {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func jsonUnmarshal(s string, v any) error {
	return jsonDecode(strings.NewReader(s), v)
}

var _ = url.Values{}

func jsonDecode(r io.Reader, v any) error {
	return json.NewDecoder(r).Decode(v)
}

func TestAdminerLinkDiesWithThePanelSessionAndExpiredLinksDoNotBlockNewOnes(t *testing.T) {
	f := setup(t, false)
	up := newFakeAdminer(t, "KEY-secret")
	f.agent.replies = map[string]string{"db.adminer.start": startReply(up.port())}
	admin := f.browser()
	admin.signIn("owner")
	w := admin.do("POST", "/api/v1/databases/mariadb/shop/adminer", "")
	var res struct{ URL string }
	_ = jsonUnmarshal(body(w), &res)
	if p := f.browser().do("GET", res.URL, nil); p.Code != 200 {
		t.Fatalf("while the session lives: %d", p.Code)
	}
	// Signing out ends the address everywhere, whoever holds it.
	if out := admin.do("POST", "/api/v1/auth/logout", ""); out.Code != 200 {
		t.Fatalf("logout: %d", out.Code)
	}
	if p := f.browser().do("GET", res.URL, nil); p.Code != 410 {
		t.Errorf("after sign-out: %d", p.Code)
	}
	if !strings.Contains(f.agentCalls(), "db.adminer.stop") {
		t.Error("the session was not stopped at the agent")
	}
	// Links that ran out do not count against the limit.
	f.s.adminer.mu.Lock()
	for i := 0; i < maxAdminerLinks; i++ {
		f.s.adminer.m[fmt.Sprintf("expired%d", i)] = &adminerLink{expires: time.Now().Add(-time.Minute)}
	}
	f.s.adminer.mu.Unlock()
	admin2 := f.browser()
	admin2.signIn("owner")
	if w := admin2.do("POST", "/api/v1/databases/mariadb/shop/adminer", ""); w.Code != 200 {
		t.Errorf("expired links blocked a new session: %d %s", w.Code, body(w))
	}
}
