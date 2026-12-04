package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"josjis/internal/auth"
	"josjis/internal/session"
	"josjis/internal/store"
)

type ctxKey int

const (
	keySession ctxKey = iota
	keyUser
	keyViaToken
)

const maxBody = 8 * 1024

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func dummyHash() string { return auth.DummyHash() }

// loggablePath is a request path that may be written to a log: the address of a database
// browser session is a bearer secret, so only its prefix is kept.
func loggablePath(p string) string {
	if strings.HasPrefix(p, adminerPrefix) {
		return adminerPrefix + "[redacted]"
	}
	return p
}

// recoverer turns a panic into a plain 500 without leaking details.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.cfg.Log.Error("panic in handler", "path", loggablePath(r.URL.Path))
				writeError(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// headers adds the security headers to every response.
func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; object-src 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		if s.cfg.CookieSecure {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// hostCheck refuses requests whose Host header is not one we serve. A page on
// an attacker's domain that re-points its DNS name at 127.0.0.1 therefore
// cannot talk to the panel.
func (s *Server) hostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.hosts[strings.ToLower(r.Host)] {
			writeError(w, http.StatusMisdirectedRequest, "unknown host")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin checks the browser supplied provenance of a state changing
// request. A request from another site is refused even if it carries cookies.
func (s *Server) sameOrigin(r *http.Request) bool {
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
		return true
	}
	// No Origin: only acceptable if the browser says it is same origin.
	return r.Header.Get("Sec-Fetch-Site") == "same-origin" || r.Header.Get("X-Requested-With") == "josjis"
}

// public wraps endpoints used before a session exists.
func (s *Server) public(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.apiLimit.AllowAddr(clientIP(r)) {
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		if !s.sameOrigin(r) {
			writeError(w, http.StatusForbidden, "cross-site request refused")
			return
		}
		if !jsonContent(r) {
			writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func jsonContent(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// decode reads a small JSON body strictly.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	return true
}

func (s *Server) cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// authed requires a full session, a minimum role and, for anything that is not
// a plain read, a matching CSRF token and same-origin provenance.
func (s *Server) authed(min store.Role, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if !s.apiLimit.AllowAddr(ip) {
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		token := s.cookieValue(r, s.cookieName)
		sess, err := s.cfg.Sessions.Lookup(r.Context(), token, r.UserAgent())
		if err != nil || sess.Kind != session.KindFull {
			if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				// Say why, so a script author does not hunt for a bad token.
				writeError(w, http.StatusUnauthorized, "this route does not accept API tokens; it needs a signed-in session")
				return
			}
			writeError(w, http.StatusUnauthorized, "not signed in")
			return
		}
		user, err := s.cfg.DB.UserByID(r.Context(), sess.UserID)
		if err != nil || user.Disabled {
			_ = s.cfg.Sessions.Revoke(r.Context(), token)
			writeError(w, http.StatusUnauthorized, "not signed in")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.sameOrigin(r) {
				writeError(w, http.StatusForbidden, "cross-site request refused")
				return
			}
			got := r.Header.Get("X-CSRF-Token")
			if subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) != 1 {
				_, _ = s.cfg.DB.AuditAppend(r.Context(), user.Username, "csrf", r.URL.Path, ip, "denied", "")
				writeError(w, http.StatusForbidden, "missing or wrong CSRF token")
				return
			}
			if r.ContentLength != 0 && !jsonContent(r) {
				writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
				return
			}
		}
		if user.MustChange && !mustChangeAllowed[r.Method+" "+r.URL.Path] {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "choose a new password first", "code": "must_change_password"})
			return
		}
		if !user.Role.AtLeast(min) {
			_, _ = s.cfg.DB.AuditAppend(r.Context(), user.Username, "forbidden", r.Method+" "+r.URL.Path, ip, "denied", "")
			writeError(w, http.StatusForbidden, "not allowed for your role")
			return
		}
		ctx := context.WithValue(r.Context(), keySession, sess)
		ctx = context.WithValue(ctx, keyUser, user)
		s.scopeServe(w, r.WithContext(ctx), user, nil, next)
	})
}

func sessionFrom(r *http.Request) *session.Session {
	s, _ := r.Context().Value(keySession).(*session.Session)
	return s
}

func userFrom(r *http.Request) *store.User {
	u, _ := r.Context().Value(keyUser).(*store.User)
	return u
}
