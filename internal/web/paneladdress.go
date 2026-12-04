package web

import (
	"net/http"
	"time"
)

type panelAddressRequest struct {
	Name    string `json:"name"`
	Confirm string `json:"confirm"`
}

// handlePanelAddress reports how the panel is reached and its certificate (see docs/api.md). The
// optional ?name= says whether a candidate name points to this server.
func (s *Server) handlePanelAddress(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgentFor(w, r, "panel.public.status", panelAddressRequest{Name: r.URL.Query().Get("name")}, 45*time.Second)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(res)
}

// handlePanelAddressSet changes the name of a panel that is already public. A session of an
// administrator with a fresh second factor, never a token; the agent checks it all again and
// refuses to make a private panel public. The panel service is restarted by the agent a few seconds
// after this answer, so the answer carries the new address.
func (s *Server) handlePanelAddressSet(w http.ResponseWriter, r *http.Request) {
	var req panelAddressRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgentFor(w, r, "panel.public.set_name", req, 250*time.Second)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handlePanelAccess reports how the panel is reached: an SSH tunnel, a public address, WireGuard or
// Tailscale (see docs/api.md). It only reads. The way is changed on the server (sudo josjis access ...),
// never from the panel. A session or a token with the security:read scope.
func (s *Server) handlePanelAccess(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgentFor(w, r, "panel.access.status", struct{}{}, 45*time.Second)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(res)
}
