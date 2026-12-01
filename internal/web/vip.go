package web

import "net/http"

type vipRequest struct {
	Enabled   bool   `json:"enabled"`
	Interface string `json:"interface,omitempty"`
	Address   string `json:"address,omitempty"`
	RouterID  int    `json:"router_id,omitempty"`
	Role      string `json:"role,omitempty"`
	Secret    string `json:"secret,omitempty"`
}

func (s *Server) handleVIPStatus(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "vip.status", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleVIPSet forwards the setting; the agent checks every field again and
// needs a fresh second factor. The secret is never kept by the panel.
func (s *Server) handleVIPSet(w http.ResponseWriter, r *http.Request) {
	var req vipRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "vip.set", req)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
