package web

import (
	"net/http"
	"time"
)

func (s *Server) siteAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, ok := s.deploySite(w, r)
		if !ok {
			return
		}
		res, ok := s.callAgent(w, r, action, map[string]string{"domain": d})
		if !ok {
			return
		}
		if action == "site.isolate" {
			s.notifier.Notify("site.isolated", d, "Site "+d+" was isolated and taken offline by "+userFrom(r).Username+".")
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(res)
	}
}

func (s *Server) handleCodeMode(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "site.codemode", map[string]string{"domain": d, "mode": req.Mode})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleWPCron(w http.ResponseWriter, r *http.Request) {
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
	res, ok := s.callAgent(w, r, "site.wpcron", map[string]any{"domain": d, "enabled": req.Enabled})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// jobAction starts a site task in the background. Reports (verify, scan,
// plugins) need no second factor, because they change nothing.
func (s *Server) jobAction(action string, reauth bool, limit time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, ok := s.deploySite(w, r)
		if !ok {
			return
		}
		s.startAgentJob(w, r, action, d, map[string]string{"domain": d}, "", reauth, limit)
	}
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Engine string `json:"engine"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Engine == "" {
		req.Engine = "builtin"
	}
	s.startAgentJob(w, r, "site.scan", d, map[string]string{"domain": d, "engine": req.Engine}, req.Engine, false, 22*time.Minute)
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	f := r.PathValue("file")
	s.startAgentJob(w, r, "backup.restore", f, map[string]string{"file": f}, "", true, 45*time.Minute)
}
