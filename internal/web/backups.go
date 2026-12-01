package web

import (
	"net/http"
	"time"
)

func (s *Server) handleBackupList(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "backup.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type backupRequest struct {
	Scope  string `json:"scope"`
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

// handleBackupCreate starts a backup in the background. Making a backup is
// allowed for operators without a second factor, so it can also be scheduled.
func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	var req backupRequest
	if !decode(w, r, &req) {
		return
	}
	target := req.Scope
	if req.Scope == "database" {
		target = req.Engine + "/" + req.Name
	}
	s.startAgentJob(w, r, "backup.create", target, req, "", false, 35*time.Minute)
}

func (s *Server) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	f := r.PathValue("file")
	s.startAgentJob(w, r, "backup.verify", f, map[string]string{"file": f}, "", false, 35*time.Minute)
}

func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "backup.delete", map[string]string{"file": r.PathValue("file")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleBackupKey shows the key that decrypts backups. It needs a fresh second
// factor (the agent enforces it) and is never cached.
func (s *Server) handleBackupKey(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "backup.key", nil)
	if !ok {
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "backup.key.reveal", "", clientIP(r), "ok", "")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
