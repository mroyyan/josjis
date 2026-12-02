package web

// Team access: one central check for users and API tokens that are limited to
// a list of sites. authed and api call scopeServe for every guarded route, so
// no handler has to remember it.
//
// The rule for a limited user or token is default deny:
//   - a route under /api/v1/sites/{domain} is allowed only when {domain} is,
//     exactly, one of its sites (roles still apply within the site);
//   - the site list (GET /api/v1/sites) is filtered to its sites;
//   - a background task (/api/v1/jobs/{id}) is visible only when it is a site
//     task of one of its sites;
//   - its own account, sign-out and second-factor routes, /me, /settings
//     (the version) and /openapi.json are allowed;
//   - everything else, every server-wide page and action, is refused and the
//     attempt is written to the audit log.
//
// A limited user works on this server only: a selected other server is refused.
// An administrator is never limited (the database refuses it); if a limit is
// ever found on one, every request is refused rather than guessed at.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"josjis/internal/store"
	"josjis/internal/validate"
)

const keySites ctxKey = 100

// siteLimit is the set of sites a request may reach. nil means not limited.
type siteLimit map[string]bool

func (l siteLimit) list() []string {
	out := make([]string, 0, len(l))
	for d := range l {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func limitOf(sites []string) siteLimit {
	l := make(siteLimit, len(sites))
	for _, d := range sites {
		l[d] = true
	}
	return l
}

// sitesFrom returns the limit of the request; nil means not limited.
func sitesFrom(r *http.Request) siteLimit {
	l, _ := r.Context().Value(keySites).(siteLimit)
	return l
}

// limitFor works out the sites a user, or a token of that user, may reach:
// the user's own limit, narrowed further by the token's.
func (s *Server) limitFor(ctx context.Context, owner *store.User, tok *store.APIToken) (lim siteLimit, userLimited bool, err error) {
	us, ul, err := s.cfg.DB.UserSites(ctx, owner.ID)
	if err != nil {
		return nil, false, err
	}
	if ul {
		lim = limitOf(us)
	}
	if tok != nil {
		ts, tl, err := s.cfg.DB.TokenSites(ctx, tok.ID)
		if err != nil {
			return nil, false, err
		}
		if tl {
			t := limitOf(ts)
			if lim == nil {
				lim = t
			} else {
				both := siteLimit{}
				for d := range lim {
					if t[d] {
						both[d] = true
					}
				}
				lim = both
			}
		}
	}
	return lim, ul, nil
}

// limitedAllowed are the routes outside a site that a limited user or token
// may use: its own account and session, and facts that hold nothing of other
// sites. Anything not listed here (and not a site route) is refused.
var limitedAllowed = map[string]bool{
	"POST /api/v1/auth/reauth":                    true,
	"POST /api/v1/auth/logout":                    true,
	"GET /api/v1/me":                              true,
	"GET /api/v1/settings":                        true,
	"GET /api/v1/openapi.json":                    true,
	"GET /api/v1/account":                         true,
	"POST /api/v1/account/password":               true,
	"POST /api/v1/account/recovery":               true,
	"GET /api/v1/account/sessions":                true,
	"POST /api/v1/account/sessions/revoke-others": true,
	"DELETE /api/v1/account/sessions/{id}":        true,
	// A limited user manages their own passkeys like their own password.
	"GET /api/v1/account/passkeys":                   true,
	"POST /api/v1/account/passkeys/register/options": true,
	"POST /api/v1/account/passkeys/register":         true,
	"POST /api/v1/account/passkeys/{id}/delete":      true,
	"POST /api/v1/account/passkeys/login":            true,
}

// siteJobActions are the background tasks whose target is one site. A limited
// user may follow such a task of one of its sites, whoever started it, and no
// other task. Features with site tasks of their own add them in init().
var siteJobActions = map[string]bool{
	"wordpress.install": true, "wordpress.update": true, "wordpress.verify": true, "wordpress.plugins": true,
	"site.scan": true, "wp.change": true, "wp.clone": true, "wp.snapshot": true,
	"deploy.run": true, "deploy.auto": true, "tls.issue": true,
}

// siteRoute reports whether a route pattern acts on one site, and which part
// of the path follows the site's name.
func siteRoute(pattern string) (method, rest string, ok bool) {
	method, path, found := strings.Cut(pattern, " ")
	if !found {
		return "", "", false
	}
	const base = "/api/v1/sites/{domain}"
	if path == base {
		return method, "", true
	}
	if r, ok := strings.CutPrefix(path, base+"/"); ok {
		return method, r, true
	}
	return "", "", false
}

// selfAudited are site routes whose handlers already write their own audit
// entry; the others are recorded by scopeServe after they succeed.
var selfAudited = map[string]bool{
	"POST /api/v1/sites/{domain}/webhook":           true,
	"DELETE /api/v1/sites/{domain}/webhook":         true,
	"PUT /api/v1/sites/{domain}/env/{name}":         true,
	"DELETE /api/v1/sites/{domain}/env/{name}":      true,
	"POST /api/v1/sites/{domain}/env/{name}/reveal": true,
}

// scopeServe applies the site limit of the signed-in user (and of the token,
// for a token request), then runs next. owner is the account itself, before
// a token's role cap.
func (s *Server) scopeServe(w http.ResponseWriter, r *http.Request, owner *store.User, tok *store.APIToken, next http.Handler) {
	lim, userLimited, err := s.limitFor(r.Context(), owner, tok)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	method, rest, onSite := siteRoute(r.Pattern)
	if lim != nil {
		deny := func(why string) {
			detail := why
			if tok != nil {
				detail += "; token " + tok.Name
			}
			target := r.Method + " " + r.URL.EscapedPath()
			if len(target) > 300 {
				target = target[:300]
			}
			s.audit(r.Context(), owner.Username, "scope.denied", target, clientIP(r), "denied", detail)
			writeError(w, http.StatusForbidden, "not allowed: you have access to some sites only")
		}
		switch {
		case userLimited && owner.Role == store.RoleAdmin:
			deny("an administrator is limited to sites")
			return
		case s.selectedServer(r) != "":
			deny("another server is selected")
			return
		case onSite:
			d := r.PathValue("domain")
			if validate.Domain(d) != nil || !lim[d] {
				deny("not one of the allowed sites")
				return
			}
		case r.Pattern == "GET /api/v1/sites":
			r = r.WithContext(context.WithValue(r.Context(), keySites, lim))
			s.serveFilteredSites(w, r, lim, next)
			return
		case r.Pattern == "GET /api/v1/jobs/{id}" || r.Pattern == "GET /api/v1/jobs/{id}/events":
			if jb, ok := s.jobs.get(r.PathValue("id")); ok && (!siteJobActions[jb.Action] || !lim[jb.Target]) {
				deny("a task of another site or of the server")
				return
			}
		case limitedAllowed[r.Pattern]:
		default:
			deny("a server-wide page or action")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), keySites, lim))
	}
	if !onSite || method == http.MethodGet || method == http.MethodHead || selfAudited[r.Pattern] {
		next.ServeHTTP(w, r)
		return
	}
	// A change to a site is recorded under the site's name once it is done,
	// so it shows in the site's activity. Background tasks (202) record
	// themselves, and a refused or invalid request (4xx) changed nothing.
	sw := &statusWriter{ResponseWriter: w}
	next.ServeHTTP(sw, r)
	code := sw.code
	if code == 0 {
		code = http.StatusOK
	}
	if code == http.StatusAccepted || (code >= 400 && code < 500) {
		return
	}
	result := "ok"
	if code >= 500 {
		result = "failed"
	}
	s.audit(context.WithoutCancel(r.Context()), owner.Username, "site."+method+":"+rest, s.scoped(r, r.PathValue("domain")), clientIP(r), result, "")
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) {
	if w.code == 0 {
		w.code = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// bufferWriter keeps a whole answer so it can be filtered before it is sent.
type bufferWriter struct {
	h    http.Header
	code int
	buf  bytes.Buffer
}

func (b *bufferWriter) Header() http.Header { return b.h }
func (b *bufferWriter) WriteHeader(c int) {
	if b.code == 0 {
		b.code = c
	}
}
func (b *bufferWriter) Write(p []byte) (int, error) {
	if b.code == 0 {
		b.code = http.StatusOK
	}
	if b.buf.Len()+len(p) > 8<<20 {
		return 0, http.ErrContentLength
	}
	return b.buf.Write(p)
}

// serveFilteredSites runs the site list and passes on only the allowed sites.
// An answer it does not understand is not passed on at all.
func (s *Server) serveFilteredSites(w http.ResponseWriter, r *http.Request, lim siteLimit, next http.Handler) {
	bw := &bufferWriter{h: http.Header{}}
	next.ServeHTTP(bw, r)
	if bw.code == 0 {
		bw.code = http.StatusOK
	}
	if bw.code != http.StatusOK {
		for k, v := range bw.h {
			w.Header()[k] = v
		}
		w.WriteHeader(bw.code)
		_, _ = w.Write(bw.buf.Bytes())
		return
	}
	out, err := filterSiteList(bw.buf.Bytes(), lim)
	if err != nil {
		writeError(w, http.StatusBadGateway, "unexpected answer from the agent")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(out)
}

// filterSiteList keeps the sites in lim and the name of the web server, and
// drops every other field.
func filterSiteList(body []byte, lim siteLimit) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	var list []json.RawMessage
	if err := json.Unmarshal(doc["sites"], &list); err != nil {
		return nil, err
	}
	keep := []json.RawMessage{}
	for _, one := range list {
		var s struct {
			Domain string `json:"domain"`
		}
		if err := json.Unmarshal(one, &s); err != nil {
			return nil, err
		}
		if lim[s.Domain] {
			keep = append(keep, one)
		}
	}
	out := map[string]any{"sites": keep}
	if ws, ok := doc["webserver"]; ok {
		out["webserver"] = ws
	}
	return json.Marshal(out)
}

// pageGate sends a limited user who opens a server-wide page, or the page of a
// site that is not theirs, to their list of sites. The pages hold no data (the
// API checks every request); this keeps them from asking for what would be
// refused.
func (s *Server) pageGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || p == "/healthz" || p == "/login" || p == "/status" || p == "/status.json" ||
			strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/static/") || strings.HasPrefix(p, "/adminer/") || strings.HasPrefix(p, "/hooks/") {
			next.ServeHTTP(w, r)
			return
		}
		tok := s.cookieValue(r, s.cookieName)
		if tok == "" {
			next.ServeHTTP(w, r)
			return
		}
		sess, err := s.cfg.Sessions.Lookup(r.Context(), tok, r.UserAgent())
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		user, err := s.cfg.DB.UserByID(r.Context(), sess.UserID)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		lim, _, err := s.limitFor(r.Context(), user, nil)
		if err == nil && (lim == nil || pageAllowed(p, r.URL.EscapedPath(), lim)) {
			next.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, "/sites", http.StatusSeeOther)
	})
}

func pageAllowed(p, esc string, lim siteLimit) bool {
	if p == "/sites" || p == "/account" {
		return true
	}
	rest, ok := strings.CutPrefix(p, "/sites/")
	if !ok {
		return false
	}
	// The name is read from the escaped path and unescaped once, as the router does.
	rest, ok = strings.CutPrefix(esc, "/sites/")
	if !ok {
		return false
	}
	seg, _, _ := strings.Cut(rest, "/")
	d, err := url.PathUnescape(seg)
	return err == nil && validate.Domain(d) == nil && lim[d]
}
