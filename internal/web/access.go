package web

import (
	"net/http"

	"josjis/internal/store"
)

// The Access tab of a site: password protection, address rules, rate limit,
// scanners, security headers, canonical host and hotlink protection. The panel
// only forwards typed values; the agent validates every one and hashes the
// passwords, which never come back.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/access", s.api(store.RoleViewer, "sites:read", http.HandlerFunc(s.handleAccessGet)))
		mux.Handle("PUT /api/v1/sites/{domain}/access", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleAccessSet)))
	})
}

type accessUserRequest struct {
	Name     string `json:"name"`
	Password string `json:"password,omitempty"`
}

type accessRequest struct {
	Auth *struct {
		Path  string              `json:"path"`
		Users []accessUserRequest `json:"users"`
	} `json:"auth"`
	IP *struct {
		Path string   `json:"path"`
		Mode string   `json:"mode"`
		List []string `json:"list"`
	} `json:"ip"`
	RateLimit      int    `json:"rate_limit"`
	BlockBots      bool   `json:"block_bots"`
	HSTS           string `json:"hsts"`
	HSTSSubdomains bool   `json:"hsts_subdomains"`
	FrameOptions   string `json:"frame_options"`
	NoSniff        bool   `json:"nosniff"`
	ReferrerPolicy string `json:"referrer_policy"`
	CSP            string `json:"csp"`
	Canonical      string `json:"canonical"`
	Hotlink        bool   `json:"hotlink"`
}

func (s *Server) handleAccessGet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	res, ok := s.callAgent(w, r, "site.access.get", map[string]string{"domain": d})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleAccessSet replaces the whole policy: every value is sent each time,
// passwords only for users that are new or get a new one.
func (s *Server) handleAccessSet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req accessRequest
	if !decode(w, r, &req) {
		return
	}
	params := map[string]any{"domain": d, "rate_limit": req.RateLimit, "block_bots": req.BlockBots, "hsts": req.HSTS, "hsts_subdomains": req.HSTSSubdomains,
		"frame_options": req.FrameOptions, "nosniff": req.NoSniff, "referrer_policy": req.ReferrerPolicy, "csp": req.CSP, "canonical": req.Canonical, "hotlink": req.Hotlink}
	if req.Auth != nil {
		users := make([]accessUserRequest, 0, len(req.Auth.Users))
		users = append(users, req.Auth.Users...)
		params["auth"] = map[string]any{"path": req.Auth.Path, "users": users}
	}
	if req.IP != nil {
		list := append([]string{}, req.IP.List...)
		params["ip"] = map[string]any{"path": req.IP.Path, "mode": req.IP.Mode, "list": list}
	}
	res, ok := s.callAgent(w, r, "site.access", params)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
