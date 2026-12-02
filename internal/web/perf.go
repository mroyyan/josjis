package web

import (
	"net/http"
	"time"

	"josjis/internal/store"
)

// The Performance tab of a site: php.ini settings, the page cache, the
// WordPress object cache and the app preset. Reads are for operators; every
// change is admin-only and the agent asks for a fresh second factor.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/perf", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handlePerf)))
		mux.Handle("POST /api/v1/sites/{domain}/phpini", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePHPIni)))
		mux.Handle("POST /api/v1/sites/{domain}/preset", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePreset)))
		mux.Handle("POST /api/v1/sites/{domain}/cache", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCache)))
		mux.Handle("POST /api/v1/sites/{domain}/cache/purge", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCachePurge)))
		mux.Handle("POST /api/v1/sites/{domain}/redis", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRedis)))
	})
}

func (s *Server) perfCall(w http.ResponseWriter, r *http.Request, action string, params any) {
	res, ok := s.callAgent(w, r, action, params)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handlePerf(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	s.perfCall(w, r, "site.perf", map[string]string{"domain": d})
}

// phpIniRequest: an absent field keeps the site's value; "default" or 0 resets it.
type phpIniRequest struct {
	DisplayErrors   *string `json:"display_errors"`
	ErrorReporting  *string `json:"error_reporting"`
	MaxInputVars    *int    `json:"max_input_vars"`
	MaxInputTime    *int    `json:"max_input_time"`
	SessionLifetime *int    `json:"session_gc_maxlifetime"`
	Timezone        *string `json:"date_timezone"`
	OPcache         *string `json:"opcache_enable"`
}

func (s *Server) handlePHPIni(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req phpIniRequest
	if !decode(w, r, &req) {
		return
	}
	s.perfCall(w, r, "site.phpini", map[string]any{"domain": d, "display_errors": req.DisplayErrors, "error_reporting": req.ErrorReporting,
		"max_input_vars": req.MaxInputVars, "max_input_time": req.MaxInputTime, "session_gc_maxlifetime": req.SessionLifetime,
		"date_timezone": req.Timezone, "opcache_enable": req.OPcache})
}

func (s *Server) handlePreset(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Preset string `json:"preset"`
	}
	if !decode(w, r, &req) {
		return
	}
	s.perfCall(w, r, "site.preset", map[string]string{"domain": d, "preset": req.Preset})
}

func (s *Server) handleCache(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
		TTL     int  `json:"ttl"`
	}
	if !decode(w, r, &req) {
		return
	}
	s.perfCall(w, r, "site.cache", map[string]any{"domain": d, "enabled": req.Enabled, "ttl": req.TTL})
}

func (s *Server) handleCachePurge(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	s.perfCall(w, r, "site.cache.purge", map[string]string{"domain": d})
}

// handleRedis runs as a task: turning it on downloads the plugin from wordpress.org.
func (s *Server) handleRedis(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if !decode(w, r, &req) {
		return
	}
	detail := "off"
	if req.Enabled {
		detail = "on"
	}
	s.startAgentJob(w, r, "wp.redis", d, map[string]any{"domain": d, "enabled": req.Enabled}, detail, true, 12*time.Minute)
}
