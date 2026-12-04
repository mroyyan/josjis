package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

func (s *Server) handleSites(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "site.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type siteRequest struct {
	Domain  string `json:"domain"`
	Kind    string `json:"kind"`
	Port    int    `json:"port"`
	Runtime string `json:"runtime"`
	Entry   string `json:"entry"`

	Upstreams  []string `json:"upstreams,omitempty"`
	LB         string   `json:"lb,omitempty"`
	HealthPath string   `json:"health_path,omitempty"`
	Weights    []int    `json:"weights,omitempty"`

	PHPVersion string `json:"php_version,omitempty"`
}

// handleSiteAdd forwards a typed request; the agent validates every field.
func (s *Server) handleSiteAdd(w http.ResponseWriter, r *http.Request) {
	var req siteRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "site.add", req)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type optionsRequest struct {
	Isolation string `json:"isolation"`
	AllowExec bool   `json:"allow_exec"`
	Egress    string `json:"egress"`
	// PHPVersion: empty keeps it, "default" returns to the default version.
	PHPVersion string `json:"php_version"`
	PHPMemory  *int   `json:"php_memory"`
	PHPUpload  *int   `json:"php_upload"`
	PHPTime    *int   `json:"php_time"`
}

// handleSiteOptions changes a site's isolation and limits.
func (s *Server) handleSiteOptions(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req optionsRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "site.options", map[string]any{"domain": d, "isolation": req.Isolation, "allow_exec": req.AllowExec, "egress": req.Egress, "php_version": req.PHPVersion, "php_memory": req.PHPMemory, "php_upload": req.PHPUpload, "php_time": req.PHPTime})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// siteRemoveRequest is the optional body of a site's removal. Without a body,
// or with delete_files false, the site's folder, user and logs are kept.
type siteRemoveRequest struct {
	DeleteFiles bool `json:"delete_files"`
}

func (s *Server) handleSiteRemove(w http.ResponseWriter, r *http.Request) {
	var req siteRemoveRequest
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid request")
			return
		}
	}
	params := map[string]any{"domain": r.PathValue("domain")}
	limit := 30 * time.Second
	if req.DeleteFiles {
		// The agent allows five minutes to delete a large site's files.
		params["delete_files"] = true
		limit = 6 * time.Minute
	}
	res, ok := s.callAgentFor(w, r, "site.remove", params, limit)
	if !ok {
		return
	}
	// Nothing the panel kept about the site may pass to a new site that gets the same name.
	s.forgetSite(r.Context(), r.PathValue("domain"))
	// On another server the hook's key is "server/domain"; forgetSite cleared the local one.
	if scoped := s.scoped(r, r.PathValue("domain")); scoped != r.PathValue("domain") {
		_ = s.cfg.DB.DeleteSetting(r.Context(), hookKey(scoped))
	}
	s.forgetArtifacts(r.Context(), r.PathValue("domain"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// forgetSite removes a deleted site from what the panel keeps by site name: the
// sites users are limited to, its webhook secret, and the schedule and results of its malware scans.
// (An API token's list is fixed when it is made and cannot change; a token limited
// to a site that no longer exists reaches nothing until the name is used again.)
func (s *Server) forgetSite(ctx context.Context, domain string) {
	// The webhook secret of a removed site must not outlive it: a new site with the same name
	// would otherwise be deployable with the old secret.
	_ = s.cfg.DB.DeleteSetting(ctx, hookKey(domain))
	if all, err := s.cfg.DB.AllUserSites(ctx); err == nil {
		for id, list := range all {
			keep := make([]string, 0, len(list))
			for _, d := range list {
				if d != domain {
					keep = append(keep, d)
				}
			}
			if len(keep) != len(list) {
				_ = s.cfg.DB.SetUserSites(ctx, id, keep, true)
			}
		}
	}
	for _, key := range []string{scanScheduleKey, scanResultsKey} {
		m := map[string]json.RawMessage{}
		s.loadScanMap(ctx, key, &m)
		if _, ok := m[domain]; ok {
			delete(m, domain)
			_ = s.saveScanMap(ctx, key, m)
		}
	}
}
