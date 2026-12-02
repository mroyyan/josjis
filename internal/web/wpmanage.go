package web

import (
	"net/http"
	"strings"
	"time"
)

// handleWPRead returns the state of a WordPress site: info, plugins, themes,
// users or available updates.
func (s *Server) handleWPRead(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	res, ok := s.callAgent(w, r, "wp.read", map[string]string{"domain": d, "what": r.PathValue("what")})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type wpChangeRequest struct {
	Op       string `json:"op"`
	Slug     string `json:"slug"`
	UserID   int    `json:"user_id"`
	On       bool   `json:"on"`
	Password string `json:"password"`
}

// handleWPChange changes plugins, themes and settings. Work that downloads
// from wordpress.org runs as a task; the rest answers at once. The password of
// a reset is passed on and never recorded.
func (s *Server) handleWPChange(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req wpChangeRequest
	if !decodeLimit(w, r, &req, 8*1024) {
		return
	}
	params := map[string]any{"domain": d, "op": req.Op, "slug": req.Slug, "user_id": req.UserID, "on": req.On, "password": req.Password}
	if strings.HasSuffix(req.Op, "-update") || strings.HasSuffix(req.Op, "-install") || strings.HasSuffix(req.Op, "-update-all") {
		s.startAgentJob(w, r, "wp.change", d, params, req.Op, true, 12*time.Minute)
		return
	}
	res, ok := s.callAgent(w, r, "wp.change", params)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleWPLogin prepares a one-time login for a user of the site.
func (s *Server) handleWPLogin(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		UserID int `json:"user_id"`
	}
	if !decodeLimit(w, r, &req, 1024) {
		return
	}
	res, ok := s.callAgent(w, r, "wp.login", map[string]any{"domain": d, "user_id": req.UserID})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleWPClone copies a WordPress site to a new domain, as a task.
func (s *Server) handleWPClone(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Target  string `json:"target"`
		Staging bool   `json:"staging"`
	}
	if !decodeLimit(w, r, &req, 2*1024) {
		return
	}
	s.startAgentJob(w, r, "wp.clone", d, map[string]any{"domain": d, "target": req.Target, "staging": req.Staging}, req.Target, true, 45*time.Minute)
}

// handleWPSnapshot backs up a WordPress site's files and database before a change.
func (s *Server) handleWPSnapshot(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	s.startAgentJob(w, r, "wp.snapshot", d, map[string]string{"domain": d}, "", false, 45*time.Minute)
}
