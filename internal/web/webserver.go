package web

import (
	"net/http"
	"time"
)

func (s *Server) handleWebServer(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "webserver.status", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleWebServerSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "webserver.set", map[string]string{"id": req.ID})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type tlsRequest struct {
	Email string `json:"email"`
	Agree bool   `json:"agree"`
}

// handleTLS gets a certificate in the background. The request must carry the
// subscriber's consent to the Let's Encrypt agreement.
func (s *Server) handleTLS(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req tlsRequest
	if !decode(w, r, &req) {
		return
	}
	s.startAgentJob(w, r, "tls.issue", d, map[string]any{"domain": d, "email": req.Email, "agree": req.Agree}, "", true, 8*time.Minute)
}

type hostsRequest struct {
	Aliases   []string `json:"aliases"`
	Redirects []string `json:"redirects"`
}

// handleSiteHosts sets a site's alias and redirect host names.
func (s *Server) handleSiteHosts(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req hostsRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Aliases == nil {
		req.Aliases = []string{}
	}
	if req.Redirects == nil {
		req.Redirects = []string{}
	}
	res, ok := s.callAgent(w, r, "site.hosts", map[string]any{"domain": d, "aliases": req.Aliases, "redirects": req.Redirects})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
