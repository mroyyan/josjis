package web

import (
	"net/http"
	"time"

	"josjis/internal/store"
	"josjis/internal/validate"
)

// Staging push to live (docs/staging-design.md). The push is a background job
// started on the STAGING site's address; the agent finds the live site from the
// recorded pair, never from the request, so a push cannot be aimed at an
// unrelated site.

type wpPushRequest struct {
	Scope     string `json:"scope"`
	Uploads   bool   `json:"uploads"`
	SkipUsers bool   `json:"skip_users"`
}

func (s *Server) handleWPPush(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req wpPushRequest
	if !decodeLimit(w, r, &req, 1024) {
		return
	}
	// Only the fixed choices reach the audit log; the agent checks again.
	switch req.Scope {
	case "database", "files", "both":
	default:
		writeError(w, http.StatusBadRequest, "the scope must be database, files or both")
		return
	}
	s.startAgentJob(w, r, "wp.push", d, map[string]any{"domain": d, "scope": req.Scope, "uploads": req.Uploads, "skip_users": req.SkipUsers}, req.Scope, true, 56*time.Minute)
}

// handleWPLink records that this site is the staging copy of another one (or,
// with an empty live, forgets it).
func (s *Server) handleWPLink(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Live string `json:"live"`
	}
	if !decodeLimit(w, r, &req, 1024) {
		return
	}
	if req.Live != "" && validate.Domain(req.Live) != nil {
		writeError(w, http.StatusBadRequest, "the live domain is not valid")
		return
	}
	if res, ok := s.callAgent(w, r, "wp.link", map[string]string{"domain": d, "live": req.Live}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleWPPairs(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.callAgent(w, r, "wp.pairs", nil); ok {
		writeRaw(w, res)
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/wp/pairs", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleWPPairs)))
		mux.Handle("POST /api/v1/sites/{domain}/wp/push", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPPush)))
		mux.Handle("POST /api/v1/sites/{domain}/wp/link", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleWPLink)))
	})
	siteJobActions["wp.push"] = true
	activityWords["wp.push"] = "Pushed this staging site to its live site"
	activityWords["wp.link"] = "Linked or unlinked a staging pair"
}
