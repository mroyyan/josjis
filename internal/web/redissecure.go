package web

import (
	"net/http"
	"time"

	"josjis/internal/store"
)

// Locking the server's Redis down: an ACL file with no anonymous access and
// a login of its own for each WordPress site with the object cache on. It
// runs as a task, because the first time it restarts Redis and then writes
// every such site's wp-config.php.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("POST /api/v1/redis/secure", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleRedisSecure)))
	})
}

func (s *Server) handleRedisSecure(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !decode(w, r, &req) {
		return
	}
	s.startAgentJob(w, r, "redis.secure", "redis", map[string]any{}, "", true, 35*time.Minute)
}
