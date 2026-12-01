package web

import "net/http"

func (s *Server) fwCall(action string, params func(r *http.Request) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var p any
		if params != nil {
			p = params(r)
		}
		res, ok := s.callAgent(w, r, action, p)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(res)
	}
}

type fwRuleRequest struct {
	Proto  string `json:"proto"`
	Port   int    `json:"port"`
	Source string `json:"source"`
	Label  string `json:"label"`
}

func (s *Server) handleFirewallAdd(w http.ResponseWriter, r *http.Request) {
	var req fwRuleRequest
	if !decode(w, r, &req) {
		return
	}
	s.fwCall("firewall.add", func(*http.Request) any { return req })(w, r)
}
