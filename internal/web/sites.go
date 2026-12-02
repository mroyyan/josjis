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

	Upstreams  []string `json:"upstreams,omitempty"`
	LB         string   `json:"lb,omitempty"`
	HealthPath string   `json:"health_path,omitempty"`
	Weights    []int    `json:"weights,omitempty"`

	PHPVersion string `json:"php_version,omitempty"`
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

type optionsRequest struct {
	Isolation string `json:"isolation"`
	AllowExec bool   `json:"allow_exec"`
	Egress    string `json:"egress"`
	// PHPVersion: empty keeps it, "default" returns to the default version.
	PHPVersion string `json:"php_version"`
	PHPMemory  *int   `json:"php_memory"`
	PHPUpload  *int   `json:"php_upload"`
	PHPTime    *int   `json:"php_time"`
}

// handleSiteOptions changes a site's isolation and limits.
func (s *Server) handleSiteOptions(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req optionsRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "site.options", map[string]any{"domain": d, "isolation": req.Isolation, "allow_exec": req.AllowExec, "egress": req.Egress, "php_version": req.PHPVersion, "php_memory": req.PHPMemory, "php_upload": req.PHPUpload, "php_time": req.PHPTime})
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
