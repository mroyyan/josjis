package web

import (
	"net/http"
	"regexp"
	"time"

	"josjis/internal/store"
)

// One-click apps from pinned releases (Joomla, Nextcloud, n8n). The install is a background
// job that needs a fresh second factor; the admin password goes to the agent
// only, never into the job record or the audit log.

type appInstallRequest struct {
	App           string `json:"app"`
	Title         string `json:"title"`
	AdminUser     string `json:"admin_user"`
	AdminPassword string `json:"admin_password"`
	AdminEmail    string `json:"admin_email"`
}

var appIDRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,19}$`)

func (s *Server) handleAppInstall(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req appInstallRequest
	if !decodeLimit(w, r, &req, 8*1024) {
		return
	}
	// The app's id is the only part that goes into the audit log.
	if !appIDRe.MatchString(req.App) {
		writeError(w, http.StatusBadRequest, "choose one of the listed apps")
		return
	}
	s.startAgentJob(w, r, "oneclick.install", d, map[string]string{"domain": d, "app": req.App, "title": req.Title,
		"admin_user": req.AdminUser, "admin_password": req.AdminPassword, "admin_email": req.AdminEmail}, req.App, true, 21*time.Minute)
}

func (s *Server) handleAppCatalog(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.callAgent(w, r, "oneclick.list", nil); ok {
		writeRaw(w, res)
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/apps", s.api(store.RoleViewer, "sites:read", http.HandlerFunc(s.handleAppCatalog)))
		mux.Handle("POST /api/v1/sites/{domain}/apps", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleAppInstall)))
	})
}
