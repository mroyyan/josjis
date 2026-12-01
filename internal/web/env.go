package web

import (
	"context"
	"net/http"
	"time"

	"josjis/internal/actions"
	"josjis/internal/validate"
)

const maxEnvPerSite = 100

// needReauth answers 403 reauth_required unless the session confirmed its
// second factor recently. It reports whether the caller may continue.
func (s *Server) needReauth(w http.ResponseWriter, r *http.Request) bool {
	sess := sessionFrom(r)
	if sess.ReauthAt == 0 || s.cfg.DB.Now().Unix()-sess.ReauthAt > int64(actions.ReauthWindow.Seconds()) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "confirm with your second factor first", "code": actions.CodeReauth})
		return false
	}
	return true
}

func envContext(site, name string) string { return "env:" + site + ":" + name }

func (s *Server) envSite(w http.ResponseWriter, r *http.Request) (string, bool) {
	d := r.PathValue("domain")
	if validate.Domain(d) != nil {
		writeError(w, http.StatusNotFound, "no such site")
		return "", false
	}
	return d, true
}

// handleEnvList returns names and times only. Values are never listed.
func (s *Server) handleEnvList(w http.ResponseWriter, r *http.Request) {
	site, ok := s.envSite(w, r)
	if !ok {
		return
	}
	key := s.scoped(r, site)
	vars, err := s.cfg.DB.EnvVars(r.Context(), key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Name    string `json:"name"`
		Updated int64  `json:"updated"`
	}
	out := make([]row, 0, len(vars))
	for _, v := range vars {
		out = append(out, row{v.Name, v.Updated})
	}
	writeJSON(w, http.StatusOK, map[string]any{"site": site, "vars": out})
}

type envSetRequest struct {
	Value string `json:"value"`
}

func (s *Server) handleEnvSet(w http.ResponseWriter, r *http.Request) {
	site, ok := s.envSite(w, r)
	if !ok {
		return
	}
	key := s.scoped(r, site)
	name := r.PathValue("name")
	if validate.EnvName(name) != nil {
		writeError(w, http.StatusBadRequest, "the name must be capital letters, digits and underscores")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	var req envSetRequest
	if !decode(w, r, &req) {
		return
	}
	if validate.EnvValue(req.Value) != nil {
		writeError(w, http.StatusBadRequest, "the value is too long or contains a line break")
		return
	}
	cur, err := s.cfg.DB.EnvVars(r.Context(), key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	exists := false
	for _, v := range cur {
		if v.Name == name {
			exists = true
		}
	}
	if !exists && len(cur) >= maxEnvPerSite {
		writeError(w, http.StatusConflict, "too many variables for this site")
		return
	}
	sealed, err := s.cfg.Box.Seal([]byte(req.Value), envContext(key, name))
	if err != nil || s.cfg.DB.SetEnvVar(r.Context(), key, name, sealed) != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The name is recorded, the value never is.
	s.audit(r.Context(), userFrom(r).Username, "env.set", key+"/"+name, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "applied": s.pushEnv(r, site)})
}

func (s *Server) handleEnvDelete(w http.ResponseWriter, r *http.Request) {
	site, ok := s.envSite(w, r)
	if !ok {
		return
	}
	key := s.scoped(r, site)
	name := r.PathValue("name")
	if validate.EnvName(name) != nil || !s.needReauth(w, r) {
		if validate.EnvName(name) != nil {
			writeError(w, http.StatusNotFound, "no such variable")
		}
		return
	}
	found, err := s.cfg.DB.DeleteEnvVar(r.Context(), key, name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "no such variable")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "env.delete", key+"/"+name, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "applied": s.pushEnv(r, site)})
}

// handleEnvReveal shows one value. It needs a fresh second factor and is
// always logged.
func (s *Server) handleEnvReveal(w http.ResponseWriter, r *http.Request) {
	site, ok := s.envSite(w, r)
	if !ok {
		return
	}
	key := s.scoped(r, site)
	name := r.PathValue("name")
	if validate.EnvName(name) != nil {
		writeError(w, http.StatusNotFound, "no such variable")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	v, err := s.cfg.DB.EnvVar(r.Context(), key, name)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such variable")
		return
	}
	plain, err := s.cfg.Box.Open(v.Sealed, envContext(key, name))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The reveal is on record before the value leaves the server.
	if _, err := s.cfg.DB.AuditAppend(r.Context(), userFrom(r).Username, "env.reveal", key+"/"+name, clientIP(r), "ok", ""); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"value": string(plain)})
}

// pushEnv writes the site's variables to its folder through the agent. It
// reports whether that worked; the variables are saved either way.
func (s *Server) pushEnv(r *http.Request, site string) bool {
	ag, ok := s.agentFor(nil, r)
	if !ok {
		return false
	}
	key := s.scoped(r, site)
	vars, err := s.cfg.DB.EnvVars(r.Context(), key)
	if err != nil {
		return false
	}
	plain := make(map[string]string, len(vars))
	for _, v := range vars {
		b, err := s.cfg.Box.Open(v.Sealed, envContext(key, v.Name))
		if err != nil {
			return false
		}
		plain[v.Name] = string(b)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	_, err = ag.Do(ctx, "env.apply", map[string]any{"domain": site, "vars": plain}, actorOf(r), sessionFrom(r).ReauthAt)
	return err == nil
}
