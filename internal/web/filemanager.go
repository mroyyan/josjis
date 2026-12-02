package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"time"

	"josjis/internal/actions"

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
	// Paths and Mode are for zip and chmod.
	Paths []string `json:"paths,omitempty"`
	Mode  string   `json:"mode,omitempty"`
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
		if len(req.Paths) > 200 {
			writeError(w, http.StatusBadRequest, "too many items")
			return
		}
		for _, x := range req.Paths {
			if validate.RelPath(x) != nil {
				writeError(w, http.StatusBadRequest, "the path is not valid")
				return
			}
		}
		params := map[string]any{"domain": d, "path": req.Path}
		if len(req.Paths) > 0 {
			params["paths"] = req.Paths
		}
		if req.Mode != "" {
			params["mode"] = req.Mode
		}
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

// handleFileDownload sends one file to the browser as an attachment. The agent
// hands it over in pieces and asks for a fresh second factor (the first piece
// fails with reauth_required if there is none), so nothing is sent unchecked.
func (s *Server) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if p == "" || validate.RelPath(p) != nil {
		writeError(w, http.StatusBadRequest, "the path is not valid")
		return
	}
	piece := func(off int64) (data []byte, size int64, eof bool, err error) {
		ag, ok := s.agentFor(nil, r)
		if !ok {
			return nil, 0, false, errors.New("agent")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		res, err := ag.Do(ctx, "fm.download", map[string]any{"domain": d, "path": p, "offset": off, "length": actions.DownloadChunk}, actorOf(r), sessionFrom(r).ReauthAt)
		if err != nil {
			return nil, 0, false, err
		}
		var out struct {
			Size int64  `json:"size"`
			Data string `json:"data"`
			EOF  bool   `json:"eof"`
		}
		if json.Unmarshal(res, &out) != nil {
			return nil, 0, false, errors.New("answer")
		}
		b, derr := base64.StdEncoding.DecodeString(out.Data)
		return b, out.Size, out.EOF, derr
	}
	// The first piece goes through callAgent's error mapping.
	res, ok := s.callAgent(w, r, "fm.download", map[string]any{"domain": d, "path": p, "offset": 0, "length": actions.DownloadChunk})
	if !ok {
		return
	}
	var first struct {
		Size int64  `json:"size"`
		Data string `json:"data"`
		EOF  bool   `json:"eof"`
	}
	var data []byte
	var derr error
	if json.Unmarshal(res, &first) != nil {
		writeError(w, http.StatusBadGateway, "unexpected answer from the agent")
		return
	}
	if data, derr = base64.StdEncoding.DecodeString(first.Data); derr != nil {
		writeError(w, http.StatusBadGateway, "unexpected answer from the agent")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
	h.Set("Content-Length", strconv.FormatInt(first.Size, 10))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	rc := http.NewResponseController(w)
	sent := int64(0)
	for {
		_ = rc.SetWriteDeadline(time.Now().Add(60 * time.Second))
		if _, err := w.Write(data); err != nil {
			return
		}
		sent += int64(len(data))
		if first.EOF || len(data) == 0 || sent >= first.Size {
			return
		}
		var eof bool
		var err error
		if data, _, eof, err = piece(sent); err != nil {
			return // the connection is cut short; the length no longer matches, so the browser reports a failed download
		}
		first.EOF = eof
	}
}
