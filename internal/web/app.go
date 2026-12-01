package web

import "net/http"

func (s *Server) appCall(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, ok := s.deploySite(w, r)
		if !ok {
			return
		}
		res, ok := s.callAgent(w, r, action, map[string]string{"domain": d})
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(res)
	}
}
