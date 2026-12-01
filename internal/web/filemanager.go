package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"josjis/internal/validate"
)

// maxFileBody leaves room for a 256 KB file, base64 and JSON.
const maxFileBody = 400 * 1024

func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request")
		return false
	}
	return true
}

type fileRequest struct {
	Path      string `json:"path"`
	To        string `json:"to,omitempty"`
	Content   string `json:"content,omitempty"`
	Data      string `json:"data,omitempty"`
	Recursive bool   `json:"recursive,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// fileAction forwards one file manager request to the agent. The panel checks
// the shape; the agent checks everything again and enforces the second factor.
func (s *Server) fileAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d, ok := s.deploySite(w, r)
		if !ok {
			return
		}
		var req fileRequest
		if !decodeLimit(w, r, &req, maxFileBody) {
			return
		}
		if (req.Path != "" && validate.RelPath(req.Path) != nil) || (req.To != "" && validate.RelPath(req.To) != nil) {
			writeError(w, http.StatusBadRequest, "the path is not valid")
			return
		}
		params := map[string]any{"domain": d, "path": req.Path}
		if req.To != "" {
			params["to"] = req.To
		}
		if req.Content != "" {
			params["content"] = req.Content
		}
		if req.Data != "" {
			params["data"] = req.Data
		}
		if req.Recursive {
			params["recursive"] = true
		}
		if req.Overwrite {
			params["overwrite"] = true
		}
		res, ok := s.callAgent(w, r, action, params)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(res)
	}
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if p != "" && validate.RelPath(p) != nil {
		writeError(w, http.StatusBadRequest, "the path is not valid")
		return
	}
	res, ok := s.callAgent(w, r, "fm.list", map[string]string{"domain": d, "path": p})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
