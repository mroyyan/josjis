package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"josjis/internal/ratelimit"
	"josjis/internal/wire"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The database browser (Adminer) runs on a loopback port in a sandbox of its
// own, behind a secret key. The browser never talks to it directly. A session
// is opened by an administrator with a fresh second factor; the panel signs in
// for them (the temporary database password never reaches the browser) and
// hands out an unguessable address. Requests to that address are passed on with
// the session's cookies, which stay here. The pages are served inside a
// browser sandbox with no origin, so nothing in them can reach the panel.

const (
	adminerPrefix   = "/adminer/"
	adminerMaxBody  = 64 << 20
	maxAdminerLinks = 8
)

type adminerLink struct {
	id      string
	port    int
	key     string
	client  *http.Client
	expires time.Time
	user    string
	session string // the panel session that opened it; the link dies with it
	// The address is a bearer capability, so it also works only from where it was opened: the
	// opener's address bucket and browser. (The panel session cookie cannot be asked for: the pages
	// run in a sandbox without an origin, so the browser does not send it with their requests.)
	bucket string
	ua     string
	end    time.Time // the agent's own end of the session: the address never outlives it
}

const (
	// An address nobody has opened yet is good for a few minutes only; one in use lives while it
	// is used and ends after this much idle time (and never after the session's own end).
	adminerFirstUse = 3 * time.Minute
	adminerIdle     = 10 * time.Minute
)

// touch extends a link that is in use, up to the end of its session.
func (a *adminerLinks) touch(tok string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if l, ok := a.m[tok]; ok {
		n := time.Now().Add(adminerIdle)
		if !l.end.IsZero() && n.After(l.end) {
			n = l.end
		}
		if n.After(l.expires) {
			l.expires = n
		}
	}
}

type adminerLinks struct {
	mu sync.Mutex
	m  map[string]*adminerLink
}

func (a *adminerLinks) add(tok string, l *adminerLink) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil {
		a.m = map[string]*adminerLink{}
	}
	now := time.Now()
	for k, v := range a.m {
		if now.After(v.expires) {
			delete(a.m, k)
		}
	}
	a.m[tok] = l
}

// live counts the links that have not run out, forgetting the ones that have.
func (a *adminerLinks) live() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, v := range a.m {
		if now.After(v.expires) {
			delete(a.m, k)
		}
	}
	return len(a.m)
}

func (a *adminerLinks) get(tok string) (*adminerLink, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.m[tok]
	if !ok {
		return nil, false
	}
	if time.Now().After(l.expires) {
		delete(a.m, tok)
		return nil, false
	}
	return l, true
}

func (a *adminerLinks) drop(tok string) (*adminerLink, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.m[tok]
	delete(a.m, tok)
	return l, ok
}

var adminerTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
var adminerFormToken = regexp.MustCompile(`name=['"]token['"] value=['"]([^'"]+)['"]`)

func newAdminerToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// signInAdminer signs in to the new Adminer with the temporary user, keeping
// the session cookies in the client's jar.
func signInAdminer(ctx context.Context, port int, key string, fields url.Values) (*http.Client, string, error) {
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := fmt.Sprintf("http://127.0.0.1:%d/", port)
	var page []byte
	var err error
	for try := 0; try < 20; try++ {
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("X-Josjis-Key", key)
		var res *http.Response
		if res, err = cl.Do(req); err == nil {
			page, _ = io.ReadAll(io.LimitReader(res.Body, 1<<20))
			res.Body.Close()
			if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusForbidden && strings.Contains(string(page), "Adminer") {
				break
			}
			err = fmt.Errorf("status %d", res.StatusCode)
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, "", errors.New("the database browser did not start")
	}
	m := adminerFormToken.FindSubmatch(page)
	if m == nil {
		return nil, "", errors.New("the database browser did not show its sign-in page")
	}
	fields.Set("token", string(m[1]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base, strings.NewReader(fields.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Josjis-Key", key)
	res, err := cl.Do(req)
	if err != nil {
		return nil, "", errors.New("the database browser did not answer")
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther && res.StatusCode != http.StatusFound {
		return nil, "", errors.New("the database browser did not accept the temporary sign-in")
	}
	// Where Adminer sent the browser after signing in: the database's own page.
	landing := rewriteAdminerLocation(res.Header.Get("Location"), port, "")
	if !strings.HasPrefix(landing, "?") && !strings.HasPrefix(landing, "/?") {
		landing = ""
	}
	return cl, strings.TrimPrefix(landing, "/"), nil
}

type adminerStartResult struct {
	ID       string `json:"id"`
	Port     int    `json:"port"`
	Key      string `json:"key"`
	Driver   string `json:"driver"`
	Server   string `json:"server"`
	Username string `json:"username"`
	Password string `json:"password"`
	DB       string `json:"db"`
	Expires  int64  `json:"expires"`
}

// handleAdminerStart opens a session for one database.
func (s *Server) handleAdminerStart(w http.ResponseWriter, r *http.Request) {
	engine, name := r.PathValue("engine"), r.PathValue("name")
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusBadRequest, "the database browser opens for this server's own databases only; choose this server first")
		return
	}
	if s.adminer.live() >= maxAdminerLinks {
		writeError(w, http.StatusTooManyRequests, "too many database sessions are open")
		return
	}
	res, ok := s.callAgent(w, r, "db.adminer.start", map[string]string{"engine": engine, "name": name})
	if !ok {
		return
	}
	var st adminerStartResult
	if json.Unmarshal(res, &st) != nil || st.Port == 0 {
		writeError(w, http.StatusBadGateway, "unexpected answer from the agent")
		return
	}
	closeAgent := func() {
		if ag, ok := s.agentFor(nil, r); ok {
			cctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			_, _ = ag.Do(cctx, "db.adminer.stop", map[string]string{"id": st.ID}, actorOf(r), 0)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	cl, landing, err := signInAdminer(ctx, st.Port, st.Key, url.Values{"auth[driver]": {st.Driver}, "auth[server]": {st.Server}, "auth[username]": {st.Username}, "auth[password]": {st.Password}, "auth[db]": {st.DB}})
	st.Password = "" // it is not needed again, and not kept
	if err != nil {
		closeAgent()
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	tok, err := newAdminerToken()
	if err != nil {
		closeAgent()
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	end := time.Unix(st.Expires, 0)
	exp := time.Now().Add(adminerFirstUse)
	if exp.After(end) {
		exp = end
	}
	s.adminer.add(tok, &adminerLink{id: st.ID, port: st.Port, key: st.Key, client: cl, expires: exp, end: end, user: userFrom(r).Username, session: sessionFrom(r).ID,
		bucket: ratelimit.Bucket(clientIP(r)), ua: r.UserAgent()})
	s.audit(r.Context(), userFrom(r).Username, "db.adminer.open", engine+"/"+name, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"url": adminerPrefix + tok + "/" + landing, "token": tok, "expires": st.Expires})
}

// endAdminerLink forgets a link and has the agent stop its session.
func (s *Server) endAdminerLink(tok string, l *adminerLink) {
	s.adminer.drop(tok)
	if s.cfg.Agent != nil { // sessions are opened for this server's own databases only
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		_, _ = s.cfg.Agent.Do(ctx, "db.adminer.stop", map[string]string{"id": l.id}, wire.Actor{User: l.user, Role: "admin"}, 0)
	}
}

// handleAdminerClose ends a session.
func (s *Server) handleAdminerClose(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	if !adminerTokenRe.MatchString(tok) {
		writeError(w, http.StatusBadRequest, "that is not a session")
		return
	}
	l, ok := s.adminer.drop(tok)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]string{"result": "closed"})
		return
	}
	if _, ok := s.callAgent(w, r, "db.adminer.stop", map[string]string{"id": l.id}); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"result": "closed"})
}

const adminerSandboxCSP = "sandbox allow-scripts allow-forms allow-modals allow-downloads; img-src 'self' data:; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'; object-src 'none'"

var hopHeaders = map[string]bool{"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true, "Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true}

// handleAdminerProxy passes a request on to the session's Adminer.
func (s *Server) handleAdminerProxy(w http.ResponseWriter, r *http.Request) {
	tok := r.PathValue("token")
	h := w.Header()
	h.Del("Content-Security-Policy") // the panel's own policy is for the panel's pages, not Adminer's
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// The page runs without an origin (see the Content-Security-Policy below), so its own
	// style sheet and scripts are "cross-origin" to the browser.
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.apiLimit.AllowAddr(clientIP(r)) {
		w.Header().Set("Retry-After", "10")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	var l *adminerLink
	if adminerTokenRe.MatchString(tok) {
		l, _ = s.adminer.get(tok)
	}
	// Only from where it was opened: the address alone is not enough. A request from elsewhere
	// is answered like an ended session and leaves the real one alone.
	if l != nil && (ratelimit.Bucket(clientIP(r)) != l.bucket || r.UserAgent() != l.ua) {
		s.cfg.Log.Warn("an adminer address was used from another address or browser", "link", l.id)
		http.Error(w, "This database session has ended. Open it again from the Databases page.", http.StatusGone)
		return
	}
	// The address is only good while the panel session that opened it is: signing out,
	// revoking the session or removing the user ends it too.
	if l != nil {
		if row, err := s.cfg.DB.SessionByID(r.Context(), l.session); err != nil || s.cfg.DB.Now().Unix() >= row.ExpiresAt {
			s.endAdminerLink(tok, l)
			l = nil
		}
	}
	if l == nil {
		http.Error(w, "This database session has ended. Open it again from the Databases page.", http.StatusGone)
		return
	}
	s.adminer.touch(tok)
	rest := strings.TrimPrefix(r.URL.Path, adminerPrefix+tok)
	if rest == "" {
		rest = "/"
	}
	target := fmt.Sprintf("http://127.0.0.1:%d%s", l.port, rest)
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	var body io.Reader
	if r.Method == http.MethodPost {
		body = http.MaxBytesReader(w, r.Body, adminerMaxBody)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	for _, k := range []string{"Content-Type", "Accept", "Accept-Language", "User-Agent", "Accept-Encoding"} {
		if v := r.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	req.ContentLength = r.ContentLength
	req.Header.Set("X-Josjis-Key", l.key)
	// Adminer must not see the panel's own address or cookies.
	req.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", l.port))
	req.Header.Set("Referer", fmt.Sprintf("http://127.0.0.1:%d/", l.port))
	cl := *l.client
	cl.Timeout = 0
	res, err := cl.Do(req)
	if err != nil {
		http.Error(w, "The database browser did not answer. Its session may have ended.", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for k, vv := range res.Header {
		if hopHeaders[k] || k == "Set-Cookie" || k == "Content-Length" || k == "Strict-Transport-Security" || k == "Referrer-Policy" || k == "Cross-Origin-Resource-Policy" || strings.HasPrefix(k, "X-Frame") {
			continue
		}
		for _, v := range vv {
			h.Add(k, v)
		}
	}
	if loc := res.Header.Get("Location"); loc != "" {
		h.Set("Location", rewriteAdminerLocation(loc, l.port, adminerPrefix+tok))
	}
	if cl := res.Header.Get("Content-Length"); cl != "" {
		h.Set("Content-Length", cl)
	}
	// Adminer's own policy (scripts only with its nonce) stays; this one is added, and the
	// browser enforces both. It gives the page no origin and nowhere to send data but here.
	h.Add("Content-Security-Policy", adminerSandboxCSP)
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// rewriteAdminerLocation keeps a redirect inside the session's address.
func rewriteAdminerLocation(loc string, port int, prefix string) string {
	u, err := url.Parse(loc)
	if err != nil {
		return prefix + "/"
	}
	if u.IsAbs() || u.Host != "" {
		if u.Host != fmt.Sprintf("127.0.0.1:%d", port) {
			return prefix + "/" // never send a visitor elsewhere
		}
		u.Scheme, u.Host = "", ""
	}
	if strings.HasPrefix(u.Path, "/") {
		u.Path = prefix + u.Path
	}
	return u.String()
}
