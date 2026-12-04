package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"josjis/internal/actions"
	"josjis/internal/session"
	"josjis/internal/store"
)

// tokenScopes are the permissions a token can carry. Each one names an API
// area a token may reach. Anything that needs administrator rights or a second
// factor is not available to tokens at all.
var tokenScopes = map[string]store.Role{
	"system:read":     store.RoleViewer,
	"services:read":   store.RoleViewer,
	"services:write":  store.RoleOperator,
	"components:read": store.RoleViewer,
	"sites:read":      store.RoleViewer,

	"deployments:read": store.RoleOperator,
	"databases:read":   store.RoleOperator,
	"backups:read":     store.RoleOperator,
	"firewall:read":    store.RoleViewer,
	"security:read":    store.RoleOperator,
	"update:read":      store.RoleOperator,

	// metrics:read is for a Prometheus scraper and nothing else: it reaches only
	// GET /api/v1/metrics/prometheus and cannot be mixed with another scope.
	scopeMetricsRead: store.RoleViewer,
}

const (
	tokenPrefix      = "jj_"
	maxActiveTokens  = 50
	defaultTokenDays = 90
	maxTokenDays     = 365
)

var tokenNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// capRole limits what a token can do: never more than an operator, and never
// more than its owner.
func capRole(owner store.Role) store.Role {
	if owner.Rank() > store.RoleOperator.Rank() {
		return store.RoleOperator
	}
	return owner
}

func hasScope(t *store.APIToken, scope string) bool {
	for _, s := range t.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// api wraps a route that a bearer token may call, if it has the scope. The
// same route still works with a browser session. Tokens never reach routes
// that are not wrapped with api.
func (s *Server) api(min store.Role, scope string, next http.Handler) http.Handler {
	viaSession := s.authed(min, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		if h == "" {
			viaSession.ServeHTTP(w, r)
			return
		}
		ip := clientIP(r)
		if !s.apiLimit.AllowAddr(ip) {
			w.Header().Set("Retry-After", "10")
			writeError(w, http.StatusTooManyRequests, "too many requests")
			return
		}
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || !strings.HasPrefix(tok, tokenPrefix) || len(tok) > 100 {
			s.badToken(w, ip)
			return
		}
		rec, err := s.cfg.DB.TokenByHash(r.Context(), hashToken(tok))
		now := s.cfg.DB.Now().Unix()
		if err != nil || rec.Revoked || (rec.ExpiresAt != 0 && now >= rec.ExpiresAt) {
			s.badToken(w, ip)
			return
		}
		user, err := s.cfg.DB.UserByID(r.Context(), rec.UserID)
		if err != nil || user.Disabled {
			s.badToken(w, ip)
			return
		}
		if !hasScope(rec, scope) || !capRole(user.Role).AtLeast(min) || !capRole(user.Role).AtLeast(tokenScopes[scope]) {
			s.audit(r.Context(), user.Username, "token.forbidden", r.Method+" "+r.URL.Path, ip, "denied", "token "+rec.Name)
			writeError(w, http.StatusForbidden, "this token may not do that")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.ContentLength != 0 && !jsonContent(r) {
				writeError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
				return
			}
			// Every change made with a token is on record before it happens.
			if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "token.use", r.Method+" "+r.URL.Path, ip, "ok", "token "+rec.Name); err != nil {
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		_ = s.cfg.DB.TouchToken(r.Context(), rec.ID, now)
		eff := *user
		eff.Role = capRole(user.Role)
		ctx := context.WithValue(r.Context(), keyUser, &eff)
		// A token has no browser session: no CSRF token and never a recent second factor.
		ctx = context.WithValue(ctx, keySession, &session.Session{UserID: user.ID, Kind: session.KindFull})
		ctx = context.WithValue(ctx, keyViaToken, true)
		s.scopeServe(w, r.WithContext(ctx), user, rec, next)
	})
}

func (s *Server) badToken(w http.ResponseWriter, ip string) {
	if !s.ipLimit.AllowAddr(ip) { // failed guesses draw from the sign-in budget
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
		return
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "invalid token")
}

type tokenView struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Prefix   string   `json:"prefix"`
	Owner    string   `json:"owner"`
	Scopes   []string `json:"scopes"`
	Created  int64    `json:"created"`
	LastUsed int64    `json:"last_used"`
	Expires  int64    `json:"expires"`
	Active   bool     `json:"active"`
	// Sites is the list a token is limited to; null means every site its scopes reach.
	Sites []string `json:"sites"`
}

func (s *Server) handleTokenList(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.DB.ListTokens(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	limits, err := s.cfg.DB.AllTokenSites(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	now := s.cfg.DB.Now().Unix()
	out := make([]tokenView, 0, len(list))
	for _, t := range list {
		sc := t.Scopes
		if sc == nil {
			sc = []string{}
		}
		out = append(out, tokenView{t.ID, t.Name, t.Prefix, t.Owner, sc, t.CreatedAt, t.LastUsed, t.ExpiresAt,
			!t.Revoked && (t.ExpiresAt == 0 || t.ExpiresAt > now), limits[t.ID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

type tokenRequest struct {
	Name        string   `json:"name"`
	Scopes      []string `json:"scopes"`
	ExpiresDays int      `json:"expires_days"`
	// Sites limits the token to these sites. It is set once, here, and never
	// changes; left out, the token reaches every site its scopes reach.
	Sites *[]string `json:"sites"`
}

func (s *Server) handleTokenCreate(w http.ResponseWriter, r *http.Request) {
	user, sess := userFrom(r), sessionFrom(r)
	now := s.cfg.DB.Now()
	if sess.ReauthAt == 0 || now.Unix()-sess.ReauthAt > int64(actions.ReauthWindow.Seconds()) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "confirm with your second factor first", "code": actions.CodeReauth})
		return
	}
	var req tokenRequest
	if !decode(w, r, &req) {
		return
	}
	if !tokenNameRe.MatchString(req.Name) {
		writeError(w, http.StatusBadRequest, "the name must be 1 to 40 letters, digits, spaces, dots, dashes or underscores")
		return
	}
	if len(req.Scopes) == 0 || len(req.Scopes) > len(tokenScopes) {
		writeError(w, http.StatusBadRequest, "choose at least one scope")
		return
	}
	seen := map[string]bool{}
	for _, sc := range req.Scopes {
		if sc == scopeMetricsRead && (len(req.Scopes) != 1 || req.Sites != nil) {
			writeError(w, http.StatusBadRequest, "a metrics:read token is for scraping only: it takes no other scope and no site limit")
			return
		}
		need, ok := tokenScopes[sc]
		if !ok || seen[sc] {
			writeError(w, http.StatusBadRequest, "unknown or repeated scope")
			return
		}
		if !user.Role.AtLeast(need) { // never more than the creator may do
			writeError(w, http.StatusForbidden, "a token cannot exceed your own role")
			return
		}
		seen[sc] = true
	}
	var sites []string
	if req.Sites != nil {
		var ok bool
		if sites, ok = cleanSites(*req.Sites); !ok || len(sites) == 0 {
			writeError(w, http.StatusBadRequest, "sites must be 1 to 200 site names")
			return
		}
	}
	// A token never reaches more sites than the person who makes it.
	if own := sitesFrom(r); own != nil {
		if req.Sites == nil {
			writeError(w, http.StatusForbidden, "a token cannot exceed your own sites")
			return
		}
		for _, d := range sites {
			if !own[d] {
				writeError(w, http.StatusForbidden, "a token cannot exceed your own sites")
				return
			}
		}
	}
	days := req.ExpiresDays
	if days == 0 {
		days = defaultTokenDays
	}
	if days < 1 || days > maxTokenDays {
		writeError(w, http.StatusBadRequest, "expiry must be between 1 and "+strconv.Itoa(maxTokenDays)+" days")
		return
	}
	if n, err := s.cfg.DB.CountActiveTokens(r.Context(), user.ID); err != nil || n >= maxActiveTokens {
		writeError(w, http.StatusConflict, "too many active tokens")
		return
	}
	tok, err := newToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	exp := now.Add(time.Duration(days) * 24 * time.Hour).Unix()
	var id int64
	if req.Sites != nil {
		id, err = s.cfg.DB.CreateTokenForSites(r.Context(), user.ID, req.Name, tok[:len(tokenPrefix)+4], hashToken(tok), req.Scopes, exp, sites)
	} else {
		id, err = s.cfg.DB.CreateToken(r.Context(), user.ID, req.Name, tok[:len(tokenPrefix)+4], hashToken(tok), req.Scopes, exp)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	detail := strings.Join(req.Scopes, ",")
	if req.Sites != nil {
		detail += "; sites " + strings.Join(sites, ",")
	}
	s.audit(r.Context(), user.Username, "token.create", req.Name, clientIP(r), "ok", detail)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "token": tok, "prefix": tok[:len(tokenPrefix)+4], "expires": exp})
}

func (s *Server) handleTokenRevoke(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusNotFound, "no such token")
		return
	}
	ok, err := s.cfg.DB.RevokeToken(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no such token")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "token.revoke", strconv.FormatInt(id, 10), clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
