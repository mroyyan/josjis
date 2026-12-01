package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u, sess := userFrom(r), sessionFrom(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"user": map[string]string{"username": u.Username, "role": string(u.Role)},
		"csrf": sess.CSRF,
	})
}

func actorOf(r *http.Request) wire.Actor {
	u := userFrom(r)
	return wire.Actor{User: u.Username, Role: string(u.Role), IP: clientIP(r)}
}

// callAgent maps agent failures to safe HTTP answers.
func (s *Server) callAgent(w http.ResponseWriter, r *http.Request, action string, params any) (json.RawMessage, bool) {
	if s.cfg.Agent == nil {
		writeError(w, http.StatusServiceUnavailable, "the agent is not configured")
		return nil, false
	}
	// Quick calls are bounded here; long package jobs use runJob instead.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(ctx, action, params, actorOf(r), sessionFrom(r).ReauthAt)
	if err == nil {
		return res, true
	}
	var re *agentclient.RemoteError
	switch {
	case errors.As(err, &re):
		status := http.StatusBadGateway
		switch re.Code {
		case actions.CodeInvalidParams, actions.CodeBadRequest:
			status = http.StatusBadRequest
		case actions.CodeForbidden:
			status = http.StatusForbidden
		case actions.CodeReauth:
			status = http.StatusForbidden
		case actions.CodeUnknown:
			status = http.StatusNotFound
		case actions.CodeTimeout:
			status = http.StatusGatewayTimeout
		}
		writeJSON(w, status, map[string]string{"error": re.Message, "code": re.Code})
	default:
		s.cfg.Log.Warn("agent unreachable", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the agent is not reachable")
	}
	return nil, false
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "system.info", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleServiceStatus(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "service.status", map[string]string{"service": r.PathValue("service")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "service.restart", map[string]string{"service": r.PathValue("service")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.DB.AuditList(r.Context(), 100)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Seq    int64  `json:"seq"`
		TS     int64  `json:"ts"`
		Actor  string `json:"actor"`
		Action string `json:"action"`
		Target string `json:"target"`
		IP     string `json:"ip"`
		Result string `json:"result"`
	}
	out := make([]row, 0, len(list))
	for _, e := range list {
		out = append(out, row{e.Seq, e.TS, e.Actor, e.Action, e.Target, e.IP, e.Result})
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.serveHTML(w, r, "index.html")
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	s.serveHTML(w, r, "login.html")
}

func (s *Server) serveHTML(w http.ResponseWriter, r *http.Request, name string) {
	b, err := fsReadFile(s, name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.DB.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Username string `json:"username"`
		Role     string `json:"role"`
		MFA      bool   `json:"mfa"`
		Disabled bool   `json:"disabled"`
		Created  int64  `json:"created"`
	}
	out := make([]row, 0, len(list))
	for _, u := range list {
		out = append(out, row{u.Username, string(u.Role), u.TOTPEnabled, u.Disabled, u.CreatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	port := ""
	if _, p, err := net.SplitHostPort(r.Host); err == nil {
		port = p
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mfa_required": true,
		"https":        s.cfg.CookieSecure,
		"port":         port,
		"version":      s.cfg.Version,
	})
}
