package web

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"josjis/internal/store"
	"josjis/internal/validate"
)

// Team access: an administrator limits a viewer or an operator to some sites.
// The check itself is in sitescope.go.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/user-sites", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUserSitesList)))
		mux.Handle("PUT /api/v1/users/{name}/sites", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUserSitesSet)))
	})
}

const maxLimitSites = 200

// cleanSites validates a list of site names and returns it sorted, without
// repeats. Every name must be exactly a valid site name: no upper case, no
// trailing dot, no spaces.
func cleanSites(in []string) ([]string, bool) {
	if len(in) > maxLimitSites {
		return nil, false
	}
	seen := map[string]bool{}
	out := []string{}
	for _, d := range in {
		if validate.Domain(d) != nil {
			return nil, false
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out, true
}

// handleUserSitesList answers {"users": {"alex": ["shop.example"]}} for every
// limited user; a user who is not listed has every site of their role.
func (s *Server) handleUserSitesList(w http.ResponseWriter, r *http.Request) {
	users, err := s.cfg.DB.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	lim, err := s.cfg.DB.AllUserSites(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := map[string][]string{}
	for _, u := range users {
		if l, ok := lim[u.ID]; ok {
			out[u.Username] = l
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

// handleUserSitesSet limits a user to sites ({"sites": ["a.example"]}) or
// lifts the limit ({"sites": null}). Administrators are never limited.
func (s *Server) handleUserSitesSet(w http.ResponseWriter, r *http.Request) {
	admin, ip := userFrom(r), clientIP(r)
	var req struct {
		Sites json.RawMessage `json:"sites"`
	}
	if !decodeLimit(w, r, &req, 64*1024) {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	u, ok := s.targetUser(w, r)
	if !ok {
		return
	}
	if u.ID == admin.ID || u.Role == store.RoleAdmin {
		writeError(w, http.StatusConflict, "an administrator always has every site; change the role first")
		return
	}
	// "sites" must be given: null lifts the limit, a list sets it.
	limited := string(req.Sites) != "null"
	if len(req.Sites) == 0 {
		writeError(w, http.StatusBadRequest, "give sites: a list of site names, or null for every site")
		return
	}
	detail := "every site"
	var sites []string
	if limited {
		var in []string
		if json.Unmarshal(req.Sites, &in) != nil || in == nil {
			writeError(w, http.StatusBadRequest, "each site must be a site name, at most 200")
			return
		}
		var ok bool
		sites, ok = cleanSites(in)
		if !ok {
			writeError(w, http.StatusBadRequest, "each site must be a site name, at most 200")
			return
		}
		detail = "sites " + strings.Join(sites, ",")
	}
	if err := s.cfg.DB.SetUserSites(r.Context(), u.ID, sites, limited); err != nil {
		writeError(w, http.StatusConflict, "could not change the sites of this user")
		return
	}
	s.audit(r.Context(), admin.Username, "user.sites", u.Username, ip, "ok", detail)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sites": sites})
}
