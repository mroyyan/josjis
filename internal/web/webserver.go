package web

import (
	"net/http"
	"strconv"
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
	// Method is "http" (default) or "dns-cloudflare" (a wildcard certificate).
	Method string `json:"method"`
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
	params := map[string]any{"domain": d, "email": req.Email, "agree": req.Agree}
	switch req.Method {
	case "", "http":
	case "dns-cloudflare":
		params["method"] = req.Method
	default:
		writeError(w, http.StatusBadRequest, "the method must be http or dns-cloudflare")
		return
	}
	s.startAgentJob(w, r, "tls.issue", d, params, req.Method, true, 8*time.Minute)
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

// ---- Scheduled tasks of a site ---------------------------------------------

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "cron.list", map[string]string{"domain": r.PathValue("domain")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type taskRequest struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Script   string   `json:"script"`
	Args     []string `json:"args"`
	Preset   string   `json:"preset"`
	Schedule struct {
		Every   string `json:"every"`
		Minutes int    `json:"minutes"`
		Hour    int    `json:"hour"`
		Minute  int    `json:"minute"`
		Day     string `json:"day"`
	} `json:"schedule"`
	Timeout int  `json:"timeout"`
	Enabled bool `json:"enabled"`
}

func (s *Server) handleTaskSave(w http.ResponseWriter, r *http.Request) {
	var req taskRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "cron.save", map[string]any{"id": req.ID, "domain": r.PathValue("domain"), "name": req.Name, "kind": req.Kind,
		"script": req.Script, "args": req.Args, "preset": req.Preset, "schedule": req.Schedule, "timeout": req.Timeout, "enabled": req.Enabled})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) taskCall(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// The site in the path goes along, so the agent refuses a task id that belongs to another site.
		res, ok := s.callAgent(w, r, action, map[string]string{"id": r.PathValue("id"), "domain": r.PathValue("domain")})
		if !ok {
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(res)
	}
}

// ---- Traffic and logs ------------------------------------------------------

func intQuery(r *http.Request, key string) (int, bool) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return 0, true
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

func (s *Server) handleSiteStats(w http.ResponseWriter, r *http.Request) {
	hours, ok := intQuery(r, "hours")
	if !ok {
		writeError(w, http.StatusBadRequest, "hours must be a number")
		return
	}
	res, ok := s.callAgent(w, r, "site.stats", map[string]any{"domain": r.PathValue("domain"), "hours": hours})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleSiteLogs(w http.ResponseWriter, r *http.Request) {
	lines, ok := intQuery(r, "lines")
	if !ok {
		writeError(w, http.StatusBadRequest, "lines must be a number")
		return
	}
	res, ok := s.callAgent(w, r, "site.logs", map[string]any{"domain": r.PathValue("domain"), "kind": r.URL.Query().Get("kind"), "lines": lines})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleTraffic(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "traffic.summary", nil)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
