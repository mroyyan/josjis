package web

import (
	"net/http"

	"josjis/internal/store"
)

// The request filter of a site (a card on the Access tab): a mode and rule
// groups chosen from the agent's fixed table. The panel forwards only the
// mode and the group ids; the agent checks both against its lists.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/filter", s.api(store.RoleViewer, "sites:read", http.HandlerFunc(s.handleFilterGet)))
		mux.Handle("PUT /api/v1/sites/{domain}/filter", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleFilterSet)))
	})
}

type filterRequest struct {
	Mode string `json:"mode"`
	// Groups absent or null takes the conservative default set.
	Groups *[]string `json:"groups"`
}

func (s *Server) handleFilterGet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	res, ok := s.callAgent(w, r, "site.filter.get", map[string]string{"domain": d})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleFilterSet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req filterRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Mode != "off" && req.Mode != "log" && req.Mode != "block" {
		writeError(w, http.StatusBadRequest, "the mode must be off, log or block")
		return
	}
	params := map[string]any{"domain": d, "mode": req.Mode}
	if req.Groups != nil {
		if len(*req.Groups) > 16 {
			writeError(w, http.StatusBadRequest, "too many filter groups")
			return
		}
		params["groups"] = append([]string{}, *req.Groups...)
	}
	res, ok := s.callAgent(w, r, "site.filter", params)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
