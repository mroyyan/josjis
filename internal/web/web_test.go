package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/accounts"
	"josjis/internal/agentclient"
	"josjis/internal/auth"
	"josjis/internal/ratelimit"
	"josjis/internal/remote"
	"josjis/internal/secretbox"
	"josjis/internal/session"
	"josjis/internal/store"
	"josjis/internal/wire"
)

const host = "127.0.0.1:8888"

type fakeAgent struct {
	mu    sync.Mutex
	calls []string
	err   error
	// replies overrides the answer for an action name.
	replies map[string]string
}

func (f *fakeAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(params)
	f.calls = append(f.calls, action+" "+string(b)+" by "+actor.User+"/"+actor.Role)
	if f.err != nil {
		return nil, f.err
	}
	if r, ok := f.replies[action]; ok {
		return json.RawMessage(r), nil
	}
	return json.RawMessage(`{"ok":true}`), nil
}

// deadlineRecorder records the write deadlines a handler asks for through
// http.ResponseController, as the real server would apply them.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	f *fixture
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.f.dlMu.Lock()
	defer d.f.dlMu.Unlock()
	d.f.deadlines = append(d.f.deadlines, time.Until(t))
	return nil
}

// longestDeadline is the longest write deadline asked for since the last call.
func (f *fixture) longestDeadline() time.Duration {
	f.dlMu.Lock()
	defer f.dlMu.Unlock()
	var m time.Duration
	for _, d := range f.deadlines {
		if d > m {
			m = d
		}
	}
	f.deadlines = nil
	return m
}

type fixture struct {
	dlMu      sync.Mutex
	deadlines []time.Duration
	t         *testing.T
	s         *Server
	h         http.Handler
	db        *store.DB
	box       *secretbox.Box
	agent     *fakeAgent
	now       *time.Time
	pass      map[string]string
	// remote is set by tests that manage other servers.
	remote *remote.Manager
	// remoteAnswers overrides what a fake remote server answers for an action.
	remoteAnswers map[string]string
	remoteMu      sync.Mutex
	remoteCalls   []string
}

func setup(t *testing.T, secure bool) *fixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Unix(1_800_000_000, 0)
	f := &fixture{t: t, db: db, agent: &fakeAgent{}, now: &now, pass: map[string]string{}}
	db.SetClock(func() time.Time { return *f.now })
	f.box, _ = secretbox.New(bytes.Repeat([]byte{5}, 32))
	f.s = New(Config{
		DB: db, Box: f.box, Sessions: session.NewManager(db), Agent: f.agent,
		AllowedHosts: []string{host, "localhost:8888"}, CookieSecure: secure,
	})
	// Generous limits by default so that unrelated tests are not throttled.
	f.s.ipLimit = ratelimit.New(100000, 100000, 1000)
	f.s.userLimit = ratelimit.New(100000, 100000, 1000)
	f.s.apiLimit = ratelimit.New(1000000, 1000000, 1000)
	f.h = f.s.Handler()
	f.addUser("owner", store.RoleAdmin)
	f.addUser("ops", store.RoleOperator)
	f.addUser("reader", store.RoleViewer)
	return f
}

func (f *fixture) addUser(name string, role store.Role) {
	f.t.Helper()
	pw := "correct horse battery 42"
	if _, err := accounts.Create(context.Background(), f.db, f.box, "JosJis", name, pw, role); err != nil {
		f.t.Fatal(err)
	}
	f.pass[name] = pw
}

func (f *fixture) secret(name string) []byte {
	u, err := f.db.UserByName(context.Background(), name)
	if err != nil {
		f.t.Fatal(err)
	}
	s, err := f.box.Open(u.TOTPSecret, accounts.TOTPContext(u.ID))
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// code returns a valid code for the fixture's current time plus offset steps.
func (f *fixture) code(name string, steps int) string {
	return auth.TOTPCode(f.secret(name), f.now.Add(time.Duration(steps)*30*time.Second))
}

// browser is a tiny cookie-keeping client that talks to the handler directly.
type browser struct {
	f       *fixture
	cookies map[string]*http.Cookie
	csrf    string
	ip      string
	// host overrides the Host header (default: the 127.0.0.1 test host).
	host string
}

func (f *fixture) browser() *browser {
	return &browser{f: f, cookies: map[string]*http.Cookie{}, ip: "192.0.2.10:5555"}
}

type opts struct {
	headers map[string]string
	noOrig  bool
}

func (b *browser) do(method, path string, body any, o ...opts) *httptest.ResponseRecorder {
	b.f.t.Helper()
	var rdr io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(v)
	case []byte:
		rdr = bytes.NewReader(v)
	default:
		j, _ := json.Marshal(v)
		rdr = bytes.NewReader(j)
	}
	h := host
	if b.host != "" {
		h = b.host
	}
	r := httptest.NewRequest(method, "http://"+h+path, rdr)
	r.RemoteAddr = b.ip
	r.Header.Set("User-Agent", "TestUA/1")
	if rdr != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		r.Header.Set("Origin", "http://"+h)
	}
	for _, c := range b.cookies {
		r.AddCookie(c)
	}
	if b.csrf != "" && method != http.MethodGet {
		r.Header.Set("X-CSRF-Token", b.csrf)
	}
	for _, x := range o {
		for k, v := range x.headers {
			if v == "" {
				r.Header.Del(k)
			} else {
				r.Header.Set(k, v)
			}
		}
	}
	w := httptest.NewRecorder()
	b.f.h.ServeHTTP(&deadlineRecorder{ResponseRecorder: w, f: b.f}, r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return w
}

func (b *browser) cookie(suffix string) *http.Cookie {
	for n, c := range b.cookies {
		if strings.HasSuffix(n, suffix) {
			return c
		}
	}
	return nil
}

func (b *browser) password(user string) *httptest.ResponseRecorder {
	return b.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": b.f.pass[user]})
}

func (b *browser) signIn(user string) {
	b.f.t.Helper()
	if w := b.password(user); w.Code != 200 {
		b.f.t.Fatalf("password step: %d %s", w.Code, w.Body)
	}
	b.f.now2() // keep the clock moving so repeat sign ins use a fresh TOTP step
	w := b.do("POST", "/api/v1/auth/totp", map[string]string{"code": b.f.code(user, 0)})
	if w.Code != 200 {
		b.f.t.Fatalf("totp step: %d %s", w.Code, w.Body)
	}
	var out struct{ CSRF string }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	b.csrf = out.CSRF
}

// now2 advances the fake clock by one TOTP period so each sign in uses a new step.
func (f *fixture) now2() { *f.now = f.now.Add(31 * time.Second) }

func body(w *httptest.ResponseRecorder) string { return strings.TrimSpace(w.Body.String()) }

// ---------------------------------------------------------------------------

func TestHostHeaderIsEnforced(t *testing.T) {
	f := setup(t, false)
	for _, h := range []string{"evil.example.com", "127.0.0.1", "127.0.0.1:8888.evil.com", "localhost", "[::1]:8888", "", "127.0.0.1:9999", "LOCALHOST:8888.evil.com"} {
		r := httptest.NewRequest("GET", "http://x/healthz", nil)
		r.Host = h
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != http.StatusMisdirectedRequest {
			t.Errorf("Host %q: got %d, want 421", h, w.Code)
		}
	}
	for _, h := range []string{host, "localhost:8888", "LOCALHOST:8888"} {
		r := httptest.NewRequest("GET", "http://x/healthz", nil)
		r.Host = h
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("Host %q: got %d", h, w.Code)
		}
	}
}

func TestSecurityHeadersEverywhere(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	for _, p := range []string{"/", "/login", "/healthz", "/api/v1/me", "/api/v1/nope", "/static/app.css"} {
		w := b.do("GET", p, nil)
		h := w.Header()
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
			strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "*") {
			t.Errorf("%s: weak CSP %q", p, csp)
		}
		for k, want := range map[string]string{
			"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
			"Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Resource-Policy": "same-origin",
		} {
			if h.Get(k) != want {
				t.Errorf("%s: header %s = %q", p, k, h.Get(k))
			}
		}
		if strings.HasPrefix(p, "/api/") && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: API responses must not be cached", p)
		}
		if h.Get("Strict-Transport-Security") != "" {
			t.Errorf("%s: HSTS must only be sent when serving HTTPS", p)
		}
	}
}

func TestHTTPSMode(t *testing.T) {
	f := setup(t, true)
	b := f.browser()
	w := b.password("owner")
	if w.Header().Get("Strict-Transport-Security") == "" {
		t.Error("HSTS missing in HTTPS mode")
	}
	c := b.cookie("jj_pending")
	if c == nil || !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("pending cookie not hardened: %+v", c)
	}
	b.f.now2()
	b.do("POST", "/api/v1/auth/totp", map[string]string{"code": f.code("owner", 0)})
	s := b.cookie("jj_session")
	if s == nil || !strings.HasPrefix(s.Name, "__Host-") || !s.Secure || !s.HttpOnly || s.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie not hardened: %+v", s)
	}
}

func TestHappyPathLoginAndLogout(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	w := b.password("owner")
	if w.Code != 200 || !strings.Contains(body(w), `"mfa_required":true`) {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	p := b.cookie("jj_pending")
	if p == nil || !p.HttpOnly || p.SameSite != http.SameSiteStrictMode {
		t.Fatalf("pending cookie: %+v", p)
	}
	if b.cookie("jj_session") != nil {
		t.Fatal("no full session may exist after the password step")
	}
	// The pending session cannot reach the API.
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatalf("pending session reached the API: %d", w.Code)
	}
	b.f.now2()
	w = b.do("POST", "/api/v1/auth/totp", map[string]string{"code": f.code("owner", 0)})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if b.cookie("jj_pending") != nil {
		t.Fatal("pending cookie must be cleared")
	}
	full := b.cookie("jj_session")
	if full == nil || full.Value == p.Value {
		t.Fatal("a new token must be issued after the second factor (session fixation)")
	}
	var me struct {
		User struct{ Username, Role string }
		CSRF string
	}
	_ = json.Unmarshal(b.do("GET", "/api/v1/me", nil).Body.Bytes(), &me)
	if me.User.Username != "owner" || me.User.Role != "admin" || len(me.CSRF) < 40 {
		t.Fatalf("%+v", me)
	}
	// The old pending token is dead.
	old := f.browser()
	old.cookies["jj_pending"] = p
	if w := old.do("POST", "/api/v1/auth/totp", map[string]string{"code": "000000"}); w.Code != 401 {
		t.Fatalf("old pending token still accepted: %d", w.Code)
	}
	b.csrf = me.CSRF
	if w := b.do("POST", "/api/v1/auth/logout", ""); w.Code != 200 {
		t.Fatalf("logout %d %s", w.Code, body(w))
	}
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatal("session usable after logout")
	}
	replay := f.browser()
	replay.cookies["jj_session"] = full
	if w := replay.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatal("a stolen cookie must not work after logout")
	}
}

func TestCredentialFailuresAreIndistinguishable(t *testing.T) {
	f := setup(t, false)
	cases := []map[string]string{
		{"username": "owner", "password": "wrong-password-here"},
		{"username": "ghost", "password": "wrong-password-here"},
		{"username": "OWNER;DROP", "password": "x"},
		{"username": "", "password": ""},
		{"username": "ow", "password": "x"},
		{"username": "owner", "password": strings.Repeat("a", 5000)},
	}
	var first string
	for i, c := range cases {
		w := f.browser().do("POST", "/api/v1/auth/login", c)
		if w.Code != 401 {
			t.Fatalf("case %d: status %d", i, w.Code)
		}
		if first == "" {
			first = body(w)
		}
		if body(w) != first {
			t.Errorf("case %d: body differs: %q vs %q", i, body(w), first)
		}
	}
}

func TestUnknownUserCostsTheSameTimeAsAWrongPassword(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	f := setup(t, false)
	measure := func(user string) time.Duration {
		var total time.Duration
		for i := 0; i < 4; i++ {
			st := time.Now()
			f.browser().do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": "wrong-password-here"})
			total += time.Since(st)
		}
		return total
	}
	known, unknown := measure("owner"), measure("ghost")
	if unknown < known/2 {
		t.Fatalf("unknown users answer much faster (%v vs %v): account names can be enumerated", unknown, known)
	}
}

func TestAccountLockoutAndRecovery(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	for i := 0; i < 5; i++ {
		if w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "wrong-password-here"}); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	// Correct password is now refused with the very same answer.
	w := b.password("owner")
	if w.Code != 401 || body(w) != body(f.browser().do("POST", "/api/v1/auth/login", map[string]string{"username": "ghost", "password": "x"})) {
		t.Fatalf("locked account must look like any failure: %d %s", w.Code, body(w))
	}
	if b.cookie("jj_pending") != nil {
		t.Fatal("a locked account must not receive a pending session")
	}
	// After the lock expires the account works again.
	*f.now = f.now.Add(2 * time.Minute)
	if w := b.password("owner"); w.Code != 200 {
		t.Fatalf("lock must expire: %d %s", w.Code, body(w))
	}
}

func TestLockDurationGrowsAndIsBounded(t *testing.T) {
	if lockDuration(4) != 0 || lockDuration(5) != time.Minute || lockDuration(6) != 2*time.Minute || lockDuration(7) != 4*time.Minute {
		t.Fatal("unexpected schedule")
	}
	if lockDuration(1000) != maxLockTime {
		t.Fatalf("lock must be capped at %v", maxLockTime)
	}
}

func TestLoginRateLimitPerAddress(t *testing.T) {
	f := setup(t, false)
	f.s.ipLimit = ratelimit.New(12, 6, 100)
	b := f.browser()
	got429 := false
	for i := 0; i < 12; i++ {
		w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "ghost", "password": "x"})
		if w.Code == 429 {
			got429 = true
			if w.Header().Get("Retry-After") == "" {
				t.Error("429 without Retry-After")
			}
			break
		}
	}
	if !got429 {
		t.Fatal("brute force from one address was not throttled")
	}
	// Another address is unaffected.
	other := f.browser()
	other.ip = "192.0.2.99:1"
	if w := other.do("POST", "/api/v1/auth/login", map[string]string{"username": "ghost", "password": "x"}); w.Code != 401 {
		t.Fatalf("other address got %d", w.Code)
	}
}

func TestPerAccountRateLimitIsPerSource(t *testing.T) {
	f := setup(t, false)
	f.s.userLimit = ratelimit.New(6, 3, 100)
	// One source spends its own budget on the account...
	b := f.browser()
	limited := false
	for i := 0; i < 8; i++ {
		if w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "guess-number-" + itoa(i)}); w.Code == 429 {
			limited = true
		}
	}
	if !limited {
		t.Fatal("guessing one account from one address was not throttled")
	}
	// ...which must not stop the owner from another address.
	o := f.browser()
	o.ip = "198.51.100.7:1"
	if w := o.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": f.pass["owner"]}); w.Code != 200 {
		t.Fatalf("a stranger spent the owner's rate limit: %d %s", w.Code, body(w))
	}
}

func TestTOTPReplayAndWindow(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.password("owner")
	code := f.code("owner", 0)
	if w := b.do("POST", "/api/v1/auth/totp", map[string]string{"code": code}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	// Same code, fresh password step, same time step: refused.
	b2 := f.browser()
	b2.password("owner")
	if w := b2.do("POST", "/api/v1/auth/totp", map[string]string{"code": code}); w.Code != 401 {
		t.Fatalf("a used code must not work twice: %d", w.Code)
	}
	// A code far in the past or future is refused.
	for _, off := range []int{-3, 3} {
		if w := b2.do("POST", "/api/v1/auth/totp", map[string]string{"code": f.code("owner", off)}); w.Code != 401 {
			t.Fatalf("offset %d accepted", off)
		}
	}
}

func TestConcurrentUseOfOneCodeSucceedsOnlyOnce(t *testing.T) {
	f := setup(t, false)
	code := f.code("owner", 0)
	var browsers []*browser
	for i := 0; i < 10; i++ {
		b := f.browser()
		b.ip = "192.0.2." + itoa(i+1) + ":1"
		b.password("owner")
		browsers = append(browsers, b)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for _, b := range browsers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each goroutine uses its own recorder, so only the handler is shared.
			w := b.do("POST", "/api/v1/auth/totp", map[string]string{"code": code})
			if w.Code == 200 {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d concurrent requests succeeded with one code, want 1", wins)
	}
}

func TestWrongCodesEndThePendingSession(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.password("owner")
	for i := 0; i < 5; i++ {
		if w := b.do("POST", "/api/v1/auth/totp", map[string]string{"code": "000000"}); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if b.cookie("jj_pending") != nil {
		t.Fatal("pending cookie must be dropped after repeated failures")
	}
	// Even the right code does not help without a new password step.
	b.f.now2()
	if w := b.do("POST", "/api/v1/auth/totp", map[string]string{"code": f.code("owner", 0)}); w.Code != 401 {
		t.Fatal("pending session survived")
	}
}

func TestRecoveryCodesWorkOnce(t *testing.T) {
	f := setup(t, false)
	// Create a user whose recovery codes we know.
	c, err := accounts.Create(context.Background(), f.db, f.box, "J", "rescue", "unrelated long passphrase", store.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	f.pass["rescue"] = "unrelated long passphrase"
	b := f.browser()
	b.password("rescue")
	if w := b.do("POST", "/api/v1/auth/recovery", map[string]string{"code": c.RecoveryCodes[0]}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	b2 := f.browser()
	b2.password("rescue")
	if w := b2.do("POST", "/api/v1/auth/recovery", map[string]string{"code": c.RecoveryCodes[0]}); w.Code != 401 {
		t.Fatal("a recovery code worked twice")
	}
	if w := b2.do("POST", "/api/v1/auth/recovery", map[string]string{"code": strings.ToLower(c.RecoveryCodes[1])}); w.Code != 200 {
		t.Fatalf("lower case code with dashes: %d", w.Code)
	}
}

func TestCrossSiteAndContentTypeProtection(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")

	// State changing request without the CSRF token.
	saved := b.csrf
	b.csrf = ""
	if w := b.do("POST", "/api/v1/auth/logout", ""); w.Code != 403 {
		t.Fatalf("missing CSRF token: %d", w.Code)
	}
	b.csrf = "wrong-token"
	if w := b.do("POST", "/api/v1/auth/logout", ""); w.Code != 403 {
		t.Fatalf("wrong CSRF token: %d", w.Code)
	}
	b.csrf = saved

	// Valid token but the request claims another origin.
	for name, h := range map[string]map[string]string{
		"foreign origin":      {"Origin": "https://evil.example"},
		"foreign host origin": {"Origin": "http://127.0.0.1:8889"},
		"cross-site fetch":    {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch":     {"Sec-Fetch-Site": "same-site"},
		"null origin":         {"Origin": "null"},
	} {
		if w := b.do("POST", "/api/v1/auth/logout", "", opts{headers: h}); w.Code != 403 {
			t.Errorf("%s: got %d", name, w.Code)
		}
	}
	// No Origin and no fetch metadata and no custom header: refused.
	if w := b.do("POST", "/api/v1/auth/logout", "", opts{headers: map[string]string{"Origin": ""}}); w.Code != 403 {
		t.Errorf("no provenance: got %d", w.Code)
	}
	// A GET with side effects does not exist: logout by GET is not routed.
	if w := b.do("GET", "/api/v1/auth/logout", nil); w.Code != 405 && w.Code != 404 {
		t.Errorf("GET logout: %d", w.Code)
	}
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatal("session should still be alive after the refused attempts")
	}
}

func TestLoginRefusesNonJSONAndOversizedBodies(t *testing.T) {
	f := setup(t, false)
	post := func(ct, body string) int {
		r := httptest.NewRequest("POST", "http://"+host+"/api/v1/auth/login", strings.NewReader(body))
		r.RemoteAddr = "192.0.2.50:1"
		r.Header.Set("Origin", "http://"+host)
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		return w.Code
	}
	good := `{"username":"owner","password":"x"}`
	if c := post("application/x-www-form-urlencoded", "username=owner&password=x"); c != 415 {
		t.Errorf("form post: %d", c)
	}
	if c := post("text/plain", good); c != 415 {
		t.Errorf("text/plain (the usual CSRF trick): %d", c)
	}
	if c := post("", good); c != 415 {
		t.Errorf("no content type: %d", c)
	}
	if c := post("application/json", good); c != 401 {
		t.Errorf("good: %d", c)
	}
	for name, b := range map[string]string{
		"unknown field": `{"username":"owner","password":"x","admin":true}`,
		"trailing":      good + good,
		"huge":          `{"username":"owner","password":"` + strings.Repeat("a", 20000) + `"}`,
		"not json":      `username=owner`,
		"array":         `[]`,
		"empty":         ``,
		"null":          `null`,
	} {
		if c := post("application/json; charset=utf-8", b); c != 400 && c != 401 {
			t.Errorf("%s: got %d", name, c)
		}
		if name == "unknown field" || name == "huge" || name == "trailing" {
			if c := post("application/json", b); c != 400 {
				t.Errorf("%s must be 400, got %d", name, c)
			}
		}
	}
}

func TestRoles(t *testing.T) {
	f := setup(t, false)
	viewer, op, admin := f.browser(), f.browser(), f.browser()
	viewer.signIn("reader")
	op.signIn("ops")
	admin.signIn("owner")

	if w := viewer.do("GET", "/api/v1/system", nil); w.Code != 200 {
		t.Fatalf("viewer system: %d", w.Code)
	}
	if w := viewer.do("POST", "/api/v1/services/nginx/restart", ""); w.Code != 403 {
		t.Fatalf("viewer restart: %d", w.Code)
	}
	if w := op.do("POST", "/api/v1/services/nginx/restart", ""); w.Code != 200 {
		t.Fatalf("operator restart: %d %s", w.Code, body(w))
	}
	if w := op.do("GET", "/api/v1/audit", nil); w.Code != 403 {
		t.Fatalf("operator audit: %d", w.Code)
	}
	if w := admin.do("GET", "/api/v1/audit", nil); w.Code != 200 || !strings.Contains(body(w), `"login"`) {
		t.Fatalf("admin audit: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/users", nil); w.Code != 403 {
		t.Fatalf("operator users: %d", w.Code)
	}
	w := admin.do("GET", "/api/v1/users", nil)
	if w.Code != 200 || !strings.Contains(body(w), `"owner"`) {
		t.Fatalf("admin users: %d %s", w.Code, body(w))
	}
	for _, secret := range []string{"pass_hash", "PassHash", "argon2", "totp", "secret"} {
		if strings.Contains(strings.ToLower(body(w)), strings.ToLower(secret)) {
			t.Fatalf("users listing leaks %q: %s", secret, body(w))
		}
	}
	if w := viewer.do("GET", "/api/v1/settings", nil); w.Code != 200 {
		t.Fatalf("viewer settings: %d", w.Code)
	}
	// Only the permitted call reached the agent, and it carried the right identity.
	calls := f.agent.calls
	joined := strings.Join(calls, "\n")
	if strings.Count(joined, "service.restart") != 1 || !strings.Contains(joined, "by ops/operator") {
		t.Fatalf("agent calls: %v", calls)
	}
	// Denied attempts are in the audit log.
	list, _ := f.db.AuditList(context.Background(), 200)
	found := false
	for _, e := range list {
		if e.Action == "forbidden" && e.Actor == "reader" && e.Result == "denied" {
			found = true
		}
	}
	if !found {
		t.Fatal("the denied attempt was not audited")
	}
}

func TestUnauthenticatedAccessIsRefusedEverywhere(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	for _, c := range [][2]string{
		{"GET", "/api/v1/me"}, {"GET", "/api/v1/system"}, {"GET", "/api/v1/audit"}, {"GET", "/api/v1/users"}, {"POST", "/api/v1/transfers"}, {"GET", "/api/v1/vip"}, {"POST", "/api/v1/vip"}, {"GET", "/api/v1/panel/address"}, {"PUT", "/api/v1/panel/address"}, {"GET", "/api/v1/panel/access"}, {"GET", "/api/v1/security/crowdsec"}, {"GET", "/api/v1/servers"}, {"POST", "/api/v1/servers"}, {"POST", "/api/v1/servers/select"}, {"DELETE", "/api/v1/servers/x"}, {"GET", "/api/v1/notifications"}, {"POST", "/api/v1/notifications"}, {"POST", "/api/v1/notifications/test"}, {"GET", "/api/v1/update"}, {"POST", "/api/v1/update/apply"}, {"POST", "/api/v1/update/rollback"}, {"GET", "/api/v1/security/hardening"}, {"GET", "/api/v1/security/permissions"}, {"POST", "/api/v1/users"}, {"POST", "/api/v1/users/ops"}, {"POST", "/api/v1/users/ops/reset"}, {"GET", "/api/v1/account"}, {"POST", "/api/v1/account/password"}, {"POST", "/api/v1/account/recovery"}, {"GET", "/api/v1/account/sessions"}, {"DELETE", "/api/v1/account/sessions/x"}, {"POST", "/api/v1/account/sessions/revoke-others"}, {"GET", "/api/v1/components"}, {"GET", "/api/v1/sites"}, {"POST", "/api/v1/sites/example.com/scan"}, {"POST", "/api/v1/sites/example.com/rotate"}, {"POST", "/api/v1/backups/x/restore"}, {"POST", "/api/v1/sites/example.com/options"}, {"GET", "/api/v1/webserver"}, {"POST", "/api/v1/sites/example.com/tls"}, {"GET", "/api/v1/firewall"}, {"POST", "/api/v1/firewall/enable"}, {"GET", "/api/v1/backups"}, {"POST", "/api/v1/backups"}, {"GET", "/api/v1/sites/example.com/app"}, {"POST", "/api/v1/sites/example.com/app/restart"}, {"POST", "/api/v1/sites/example.com/wordpress"}, {"GET", "/api/v1/tuning"}, {"POST", "/api/v1/tuning/mariadb/apply"}, {"GET", "/api/v1/sites/example.com/deployments"}, {"POST", "/api/v1/sites/example.com/deploy"}, {"GET", "/api/v1/sites/example.com/env"}, {"PUT", "/api/v1/sites/example.com/env/A"}, {"GET", "/api/v1/databases"}, {"POST", "/api/v1/databases"}, {"POST", "/api/v1/sites"}, {"DELETE", "/api/v1/sites/example.com"}, {"POST", "/api/v1/components/nginx/install"}, {"POST", "/api/v1/auth/reauth"}, {"GET", "/api/v1/settings"}, {"GET", "/api/v1/services/nginx"},
		{"POST", "/api/v1/services/nginx/restart"}, {"POST", "/api/v1/auth/logout"},
	} {
		if w := b.do(c[0], c[1], nil); w.Code != 401 {
			t.Errorf("%s %s: %d", c[0], c[1], w.Code)
		}
	}
	if len(f.agent.calls) != 0 {
		t.Fatal("the agent was called without a session")
	}
	// Forged and malformed cookies.
	for _, v := range []string{"", "garbage", strings.Repeat("A", 43), strings.Repeat("A", 5000), "' OR '1'='1"} {
		b.cookies["jj_session"] = &http.Cookie{Name: "jj_session", Value: v}
		if w := b.do("GET", "/api/v1/me", nil); w.Code != 401 {
			t.Errorf("forged cookie %.10q: %d", v, w.Code)
		}
	}
}

func TestAgentErrorsAreMappedWithoutLeaking(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("ops")
	cases := []struct {
		err    error
		status int
	}{
		{&agentclient.RemoteError{Code: "invalid_params", Message: "unknown service"}, 400},
		{&agentclient.RemoteError{Code: "forbidden", Message: "not allowed for this role"}, 403},
		{&agentclient.RemoteError{Code: "timeout", Message: "the action took too long"}, 504},
		{&agentclient.RemoteError{Code: "failed", Message: "the action failed"}, 502},
		{agentclient.ErrUnavailable, 503},
		{errors.New("dial unix /run/josjis/agent.sock: connect: permission denied"), 503},
	}
	for _, c := range cases {
		f.agent.err = c.err
		w := b.do("POST", "/api/v1/services/nginx/restart", "")
		if w.Code != c.status {
			t.Errorf("%v: got %d want %d", c.err, w.Code, c.status)
		}
		if strings.Contains(body(w), "/run/") || strings.Contains(body(w), "dial") {
			t.Errorf("internal detail leaked: %s", body(w))
		}
	}
}

func TestInjectionInPathParametersIsLeftForTheAgentToReject(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("ops")
	for _, p := range []string{"nginx%3Breboot", "..%2f..%2fetc%2fpasswd", "%24%28id%29", "nginx%0Areboot"} {
		b.do("POST", "/api/v1/services/"+p+"/restart", "")
	}
	for _, c := range f.agent.calls {
		// The panel never executes anything itself; whatever it forwards is data inside a JSON field.
		if !strings.HasPrefix(c, "service.restart {\"service\":") {
			t.Errorf("unexpected agent call shape: %s", c)
		}
	}
}

func TestDisabledUserLosesAccessImmediately(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("reader")
	if _, err := f.db.SQL().Exec(`UPDATE users SET disabled = 1 WHERE username = 'reader'`); err != nil {
		t.Fatal(err)
	}
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatalf("disabled user kept access: %d", w.Code)
	}
	if w := f.browser().password("reader"); w.Code != 401 {
		t.Fatalf("disabled user could start a login: %d", w.Code)
	}
}

func TestSessionsExpire(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	*f.now = f.now.Add(31 * time.Minute)
	if w := b.do("GET", "/api/v1/me", nil); w.Code != 401 {
		t.Fatalf("idle session did not expire: %d", w.Code)
	}
	// Pending step expires too.
	b2 := f.browser()
	b2.password("owner")
	*f.now = f.now.Add(6 * time.Minute)
	if w := b2.do("POST", "/api/v1/auth/totp", map[string]string{"code": f.code("owner", 0)}); w.Code != 401 {
		t.Fatalf("pending session did not expire: %d", w.Code)
	}
}

func TestStolenCookieFromAnotherBrowserIsRejected(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	thief := f.browser()
	thief.cookies["jj_session"] = b.cookie("jj_session")
	w := thief.do("GET", "/api/v1/me", nil, opts{headers: map[string]string{"User-Agent": "Evil/9"}})
	if w.Code != 401 {
		t.Fatalf("cookie replayed from another user agent: %d", w.Code)
	}
}

func TestSecretsNeverReachTheAuditLog(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "super-secret-wrong-pw"})
	b.signIn("owner")
	list, _ := f.db.AuditList(context.Background(), 500)
	dump, _ := json.Marshal(list)
	for _, secret := range []string{"super-secret-wrong-pw", f.pass["owner"], b.csrf, b.cookie("jj_session").Value} {
		if secret != "" && strings.Contains(string(dump), secret) {
			t.Fatalf("a secret value appears in the audit log: %q", secret)
		}
	}
	if n, err := f.db.AuditVerify(context.Background()); err != nil || n < 3 {
		t.Fatalf("audit chain: n=%d err=%v", n, err)
	}
}

func TestRoutingEdgeCases(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	if w := b.do("GET", "/api/v1/nope", nil); w.Code != 404 || !strings.Contains(w.Header().Get("Content-Type"), "json") {
		t.Errorf("unknown API path: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	if w := b.do("GET", "/api/v1/auth/login", nil); w.Code != 405 && w.Code != 404 {
		t.Errorf("GET login: %d", w.Code)
	}
	for _, m := range []string{"PUT", "DELETE", "PATCH", "OPTIONS", "TRACE"} {
		w := b.do(m, "/api/v1/auth/login", nil)
		if w.Code == 200 {
			t.Errorf("%s accepted", m)
		}
	}
	for _, p := range []string{"/static/../go.mod", "/static/%2e%2e/go.mod", "/static/..%2fgo.mod", "/static/login.html/../../go.mod"} {
		w := b.do("GET", p, nil)
		if w.Code == 200 && strings.Contains(w.Body.String(), "module josjis") {
			t.Errorf("path traversal worked on %s", p)
		}
	}
	if w := b.do("GET", "/", nil); w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("index: %d", w.Code)
	}
	// The HTML shell must not contain inline script or style (the CSP forbids both).
	for _, p := range []string{"/", "/login"} {
		html := b.do("GET", p, nil).Body.String()
		if strings.Contains(html, "<script>") || strings.Contains(html, " onclick=") || strings.Contains(html, "style=") || strings.Contains(html, "javascript:") {
			t.Errorf("%s contains inline code", p)
		}
	}
}

func TestPanicsDoNotLeak(t *testing.T) {
	f := setup(t, false)
	h := f.s.recoverer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("secret internal state") }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+host+"/x", nil))
	if w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAgentMissingIsHandled(t *testing.T) {
	f := setup(t, false)
	f.s.cfg.Agent = nil
	b := f.browser()
	b.signIn("reader")
	if w := b.do("GET", "/api/v1/system", nil); w.Code != 503 {
		t.Fatalf("%d", w.Code)
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	f := setup(t, false)
	srv := f.s.HTTPServer("127.0.0.1:0")
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 || srv.MaxHeaderBytes == 0 || srv.MaxHeaderBytes > 64*1024 {
		t.Fatalf("missing timeouts or limits: %+v", srv)
	}
}
