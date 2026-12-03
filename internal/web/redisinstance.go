package web

import (
	"net/http"
	"time"

	"josjis/internal/store"
)

// Per-site Redis instances: a site's object cache in a Redis server of its
// own, so an endless Lua script blocks only that site. Reads and changes are
// admin-only; a change runs as a task (it starts a service and rewrites the
// site's wp-config.php) and the agent asks for a fresh second factor.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/redis/instances", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRedisInstances)))
		mux.Handle("GET /api/v1/sites/{domain}/redis/instance", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRedisInstance)))
		mux.Handle("POST /api/v1/sites/{domain}/redis/instance", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRedisInstanceSet)))
	})
}

func (s *Server) handleRedisInstances(w http.ResponseWriter, r *http.Request) {
	s.perfCall(w, r, "redis.instance.status", map[string]any{})
}

func (s *Server) handleRedisInstance(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	s.perfCall(w, r, "redis.instance.status", map[string]any{"domain": d})
}

// handleRedisInstanceSet creates the instance ({"enabled":true}, with an
// optional "memory_mb" and "force") or removes it and puts the site back on
// the shared Redis ({"enabled":false}).
func (s *Server) handleRedisInstanceSet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled  bool `json:"enabled"`
		MemoryMB int  `json:"memory_mb"`
		Force    bool `json:"force"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !req.Enabled {
		if req.MemoryMB != 0 || req.Force {
			writeError(w, http.StatusBadRequest, "memory_mb and force are for creating an instance")
			return
		}
		s.startAgentJob(w, r, "redis.instance.remove", d, map[string]any{"domain": d}, "off", true, 12*time.Minute)
		return
	}
	s.startAgentJob(w, r, "redis.instance.create", d, map[string]any{"domain": d, "memory_mb": req.MemoryMB, "force": req.Force}, "on", true, 12*time.Minute)
}
