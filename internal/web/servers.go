package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"josjis/internal/relay"
	"josjis/internal/remote"
	"josjis/internal/store"
	"josjis/internal/wire"
)

func (s *Server) serverCookieName() string { return s.cookieName + "_server" }

// selectedServer is the registered server the signed-in user chose, or "" for
// this one. The cookie only selects a target; it grants nothing.
func (s *Server) selectedServer(r *http.Request) string {
	n := s.cookieValue(r, s.serverCookieName())
	if n == "" || n == "local" {
		return ""
	}
	return n
}

// agentFor returns the agent of the selected server. w may be nil when the
// caller handles the failure itself.
func (s *Server) agentFor(w http.ResponseWriter, r *http.Request) (Agent, bool) {
	name := s.selectedServer(r)
	if name == "" {
		if s.cfg.Agent == nil {
			if w != nil {
				writeError(w, http.StatusServiceUnavailable, "the agent is not configured")
			}
			return nil, false
		}
		return s.cfg.Agent, true
	}
	if s.cfg.Remote == nil {
		if w != nil {
			writeError(w, http.StatusConflict, "no other servers are set up")
		}
		return nil, false
	}
	c, err := s.cfg.Remote.Client(r.Context(), name)
	if err != nil {
		if w != nil {
			writeError(w, http.StatusConflict, "the selected server is not registered any more; choose another")
		}
		return nil, false
	}
	return c, true
}

func (s *Server) handleServerList(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"selected": "local", "servers": []any{}, "enabled": s.cfg.Remote != nil}
	if sel := s.selectedServer(r); sel != "" {
		out["selected"] = sel
	}
	if s.cfg.Remote == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["panel_fingerprint"] = s.cfg.Remote.Fingerprint()
	list, err := s.cfg.DB.ListServers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	rows := make([]map[string]any, 0, len(list))
	for _, x := range list {
		rows = append(rows, map[string]any{"name": x.Name, "addr": x.Addr, "fingerprint": x.Fingerprint, "created": x.CreatedAt})
	}
	out["servers"] = rows
	writeJSON(w, http.StatusOK, out)
}

type serverRequest struct {
	Name        string `json:"name"`
	Addr        string `json:"addr"`
	Fingerprint string `json:"fingerprint"`
}

// handleServerAdd registers another server after proving the connection works:
// the pinned certificate must match and this panel must be authorized there.
func (s *Server) handleServerAdd(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Remote == nil {
		writeError(w, http.StatusConflict, "managing other servers is not available here")
		return
	}
	var req serverRequest
	if !decode(w, r, &req) {
		return
	}
	if err := remote.ValidateName(req.Name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := remote.ValidateAddr(req.Addr); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	fp, err := relay.NormalizeFingerprint(req.Fingerprint)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	srv := store.Server{Name: req.Name, Addr: req.Addr, Fingerprint: fp}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if _, err := s.cfg.Remote.ClientFor(srv).Do(ctx, "system.info", nil, wire.Actor{User: userFrom(r).Username, Role: "viewer", IP: clientIP(r)}, 0); err != nil {
		s.audit(r.Context(), userFrom(r).Username, "server.add", req.Name, clientIP(r), "failed", "")
		writeError(w, http.StatusBadGateway, "could not connect: check the address, the fingerprint, that the relay is running, and that this panel's fingerprint is authorized there")
		return
	}
	if err := s.cfg.DB.AddServer(r.Context(), srv); err != nil {
		if errors.Is(err, store.ErrExists) {
			writeError(w, http.StatusConflict, "that name is already used")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "server.add", req.Name, clientIP(r), "ok", req.Addr)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleServerDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.needReauth(w, r) {
		return
	}
	ok, err := s.cfg.DB.DeleteServer(r.Context(), name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no such server")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "server.remove", name, clientIP(r), "ok", "")
	if s.selectedServer(r) == name {
		s.clearCookie(w, s.serverCookieName())
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleServerSelect chooses which server the pages act on.
func (s *Server) handleServerSelect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Name == "" || req.Name == "local" {
		s.clearCookie(w, s.serverCookieName())
		writeJSON(w, http.StatusOK, map[string]string{"selected": "local"})
		return
	}
	if _, err := s.cfg.DB.GetServer(r.Context(), req.Name); err != nil {
		writeError(w, http.StatusNotFound, "no such server")
		return
	}
	s.setCookie(w, s.serverCookieName(), req.Name, int(s.cfg.Sessions.Absolute.Seconds()))
	s.audit(r.Context(), userFrom(r).Username, "server.select", req.Name, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]string{"selected": req.Name})
}

// scoped names a site's panel-side data (environment variables, webhook
// secrets) for the server it lives on. This server's keys are the plain site
// name, as before; another server's are "server/site", so two servers that
// both have a site called shop never share or overwrite each other's data.
func (s *Server) scoped(r *http.Request, site string) string {
	if n := s.selectedServer(r); n != "" {
		return n + "/" + site
	}
	return site
}
