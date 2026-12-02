package web

import (
	"net/http"

	"josjis/internal/store"
)

// SFTP-only accounts of a website. The agent validates everything again; the
// panel only maps routes to actions, with the site taken from the path.

type sftpRequest struct {
	Name   string `json:"name"`
	Add    string `json:"add"`
	Remove string `json:"remove"`
}

func (s *Server) handleSFTPList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "sftp.list", map[string]string{"domain": d}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleSFTPSave(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req sftpRequest
	if !decode(w, r, &req) {
		return
	}
	p := map[string]string{"domain": d, "name": req.Name}
	if req.Add != "" {
		p["add"] = req.Add
	}
	if req.Remove != "" {
		p["remove"] = req.Remove
	}
	if res, ok := s.callAgent(w, r, "sftp.save", p); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleSFTPDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "sftp.delete", map[string]string{"domain": d, "name": r.PathValue("name")}); ok {
		writeRaw(w, res)
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/sftp", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleSFTPList)))
		mux.Handle("POST /api/v1/sites/{domain}/sftp", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSFTPSave)))
		mux.Handle("DELETE /api/v1/sites/{domain}/sftp/{name}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSFTPDelete)))
		mux.HandleFunc("GET /sites/{domain}/sftp", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "sftp.html") })
	})
}
