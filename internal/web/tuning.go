package web

import "net/http"

func (s *Server) handleTuning(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "tune.plan", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleTuningApply(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "tune.apply", map[string]string{"component": r.PathValue("component")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
