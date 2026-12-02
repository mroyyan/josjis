package web

import (
	"net/http"

	"josjis/internal/store"
)

// Long-running processes of a site (workers, queues). The agent validates
// everything again; the panel only maps routes to actions.

type procRequest struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Script  string   `json:"script"`
	Args    []string `json:"args"`
	Memory  int      `json:"memory"`
	Enabled bool     `json:"enabled"`
}

func writeRaw(w http.ResponseWriter, res []byte) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleProcList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "proc.list", map[string]string{"domain": d}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleProcSave(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req procRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Args == nil {
		req.Args = []string{}
	}
	if res, ok := s.callAgent(w, r, "proc.save", map[string]any{"id": req.ID, "domain": d, "name": req.Name, "script": req.Script,
		"args": req.Args, "memory": req.Memory, "enabled": req.Enabled}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleProcDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "proc.delete", map[string]string{"id": r.PathValue("id"), "domain": d}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleProcControl(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	op := r.PathValue("op")
	if op != "start" && op != "stop" && op != "restart" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if res, ok := s.callAgent(w, r, "proc.control", map[string]string{"id": r.PathValue("id"), "domain": d, "op": op}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleProcLog(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	lines, ok := intQuery(r, "lines")
	if !ok {
		writeError(w, http.StatusBadRequest, "lines must be a number")
		return
	}
	if res, ok := s.callAgent(w, r, "proc.log", map[string]any{"id": r.PathValue("id"), "domain": d, "lines": lines}); ok {
		writeRaw(w, res)
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/processes", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleProcList)))
		mux.Handle("POST /api/v1/sites/{domain}/processes", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleProcSave)))
		mux.Handle("DELETE /api/v1/sites/{domain}/processes/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleProcDelete)))
		mux.Handle("POST /api/v1/sites/{domain}/processes/{id}/{op}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleProcControl)))
		mux.Handle("GET /api/v1/sites/{domain}/processes/{id}/log", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleProcLog)))
		mux.HandleFunc("GET /sites/{domain}/processes", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "processes.html") })
	})
}
