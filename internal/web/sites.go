package web

import "net/http"

func (s *Server) handleSites(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "site.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type siteRequest struct {
	Domain  string `json:"domain"`
	Kind    string `json:"kind"`
	Port    int    `json:"port"`
	Runtime string `json:"runtime"`
	Entry   string `json:"entry"`
}

// handleSiteAdd forwards a typed request; the agent validates every field.
func (s *Server) handleSiteAdd(w http.ResponseWriter, r *http.Request) {
	var req siteRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "site.add", req)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleSiteRemove(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "site.remove", map[string]string{"domain": r.PathValue("domain")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
