package web

import (
	"net/http"

	"josjis/internal/store"
)

// Release mode of a PHP site (docs/php-deploy-design.md, phase 1). Reading the
// settings is for operators; changing them is admin-only, and the agent asks
// for a fresh second factor. An API token can read, never change; an artifact
// key reaches neither route.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/releases", s.api(store.RoleOperator, "deployments:read", http.HandlerFunc(s.handleReleasesInfo)))
		mux.Handle("POST /api/v1/sites/{domain}/releases", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReleasesSet)))
	})
}

func (s *Server) handleReleasesInfo(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	s.perfCall(w, r, "site.releases.info", map[string]string{"domain": d})
}

// releasesRequest: enabled is required; an absent web_dir, links or
// health_path keeps the site's (or takes the preset's default when release
// mode is turned on).
type releasesRequest struct {
	Enabled    bool     `json:"enabled"`
	Preset     string   `json:"preset"`
	WebDir     *string  `json:"web_dir"`
	Links      []string `json:"links"`
	HealthPath *string  `json:"health_path"`
}

func (s *Server) handleReleasesSet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req releasesRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Links) > 8 {
		writeError(w, http.StatusBadRequest, "too many persistent paths")
		return
	}
	params := map[string]any{"domain": d, "enabled": req.Enabled}
	if req.Preset != "" {
		params["preset"] = req.Preset
	}
	if req.WebDir != nil {
		params["web_dir"] = *req.WebDir
	}
	if req.Links != nil {
		params["links"] = req.Links
	}
	if req.HealthPath != nil {
		params["health_path"] = *req.HealthPath
	}
	s.perfCall(w, r, "site.releases", params)
}
