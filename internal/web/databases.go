package web

import "net/http"

func (s *Server) handleDatabases(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "db.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type dbRequest struct {
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

func (s *Server) handleDatabaseCreate(w http.ResponseWriter, r *http.Request) {
	var req dbRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "db.create", req)
	if !ok {
		return
	}
	// The generated password is in this answer and nowhere else.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleDatabaseDrop(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm string `json:"confirm"`
	}
	if !decode(w, r, &body) {
		return
	}
	res, ok := s.callAgent(w, r, "db.drop", map[string]string{
		"engine": r.PathValue("engine"), "name": r.PathValue("name"), "confirm": body.Confirm,
	})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleDatabasePassword sets a new random password. It is in the answer once and stored nowhere.
func (s *Server) handleDatabasePassword(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "db.password", map[string]string{"engine": r.PathValue("engine"), "name": r.PathValue("name")})
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
