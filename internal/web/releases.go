package web

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"josjis/internal/actions"
	"josjis/internal/store"
	"josjis/internal/validate"
)

// Release mode of a PHP site (docs/php-deploy-design.md, phase 1). Reading the
// settings is for operators; changing them is admin-only, and the agent asks
// for a fresh second factor. An API token can read, never change; an artifact
// key reaches neither route.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/releases", s.api(store.RoleOperator, "deployments:read", http.HandlerFunc(s.handleReleasesInfo)))
		mux.Handle("POST /api/v1/sites/{domain}/releases", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReleasesSet)))
		// Phase 2: a prepared release is switched to, discarded, or has one
		// command of the closed list run on it. Administrators with a fresh
		// code only; never an API token, an artifact key or a webhook.
		mux.Handle("POST /api/v1/sites/{domain}/releases/{id}/switch", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReleaseSwitch)))
		mux.Handle("POST /api/v1/sites/{domain}/releases/{id}/run", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReleaseRun)))
		mux.Handle("DELETE /api/v1/sites/{domain}/releases/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleReleaseDiscard)))
	})
}

var releaseIDRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)

// releaseRoute reads the site and the release of a phase 2 route.
func (s *Server) releaseRoute(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return "", "", false
	}
	id := r.PathValue("id")
	if !releaseIDRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "no such release")
		return "", "", false
	}
	return d, id, true
}

func (s *Server) handleReleaseSwitch(w http.ResponseWriter, r *http.Request) {
	d, id, ok := s.releaseRoute(w, r)
	if !ok {
		return
	}
	s.startAgentJob(w, r, "release.switch", d, map[string]string{"domain": d, "release": id}, "release="+id, true, 4*time.Minute)
}

func (s *Server) handleReleaseDiscard(w http.ResponseWriter, r *http.Request) {
	d, id, ok := s.releaseRoute(w, r)
	if !ok {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	s.perfCall(w, r, "release.discard", map[string]string{"domain": d, "release": id})
}

// releaseRunRequest names one command of the closed list; nothing else of a
// command line can be sent.
type releaseRunRequest struct {
	Command        string `json:"command"`
	Live           bool   `json:"live"`
	BackupDatabase *struct {
		Engine string `json:"engine"`
		Name   string `json:"name"`
	} `json:"backup_database"`
}

var releaseCmdRe = regexp.MustCompile(`^[a-z][a-z-]{1,30}$`)

func (s *Server) handleReleaseRun(w http.ResponseWriter, r *http.Request) {
	d, id, ok := s.releaseRoute(w, r)
	if !ok {
		return
	}
	var req releaseRunRequest
	if !decodeLimit(w, r, &req, 4096) {
		return
	}
	if !releaseCmdRe.MatchString(req.Command) {
		writeError(w, http.StatusBadRequest, "the command must be one of the list")
		return
	}
	params := map[string]any{"domain": d, "release": id, "command": req.Command}
	detail := "release=" + id + " command=" + req.Command
	if req.Live {
		params["live"] = true
		detail += " live"
	}
	if req.BackupDatabase != nil {
		if validate.Identifier(req.BackupDatabase.Name) != nil || (req.BackupDatabase.Engine != "mariadb" && req.BackupDatabase.Engine != "postgresql") {
			writeError(w, http.StatusBadRequest, "the database to back up is not valid")
			return
		}
		params["backup_database"] = map[string]string{"engine": req.BackupDatabase.Engine, "name": req.BackupDatabase.Name}
		detail += " database=" + req.BackupDatabase.Engine + ":" + req.BackupDatabase.Name
	}
	// The closing audit line adds the exit code (and the backup's name), never
	// the output, which stays in the task's result for the administrator.
	end := func(out json.RawMessage) string {
		var res struct {
			ExitCode *int   `json:"exit_code"`
			TimedOut bool   `json:"timed_out"`
			Backup   string `json:"backup"`
		}
		if json.Unmarshal(out, &res) != nil || res.ExitCode == nil {
			return ""
		}
		x := "exit=" + strconv.Itoa(*res.ExitCode)
		if res.TimedOut {
			x += " timed-out"
		}
		if actions.BackupNameOK(res.Backup) {
			x += " backup=" + res.Backup
		}
		return x
	}
	// A command that exits with an error is a failed task; its output stays.
	after := func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
		var res struct {
			OK       bool `json:"ok"`
			ExitCode int  `json:"exit_code"`
			TimedOut bool `json:"timed_out"`
		}
		if json.Unmarshal(out, &res) == nil && !res.OK {
			if res.TimedOut {
				return out, nil, "the command was stopped at its time limit (see its output)"
			}
			return out, nil, "the command exited with code " + strconv.Itoa(res.ExitCode) + " (see its output)"
		}
		return out, nil, ""
	}
	s.startAgentJobFull(w, r, "release.run", d, params, detail, true, 46*time.Minute, after, end)
}

func (s *Server) handleReleasesInfo(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	s.perfCall(w, r, "site.releases.info", map[string]string{"domain": d})
}

// releasesRequest: enabled is required; an absent web_dir, links or
// health_path keeps the site's (or takes the preset's default when release
// mode is turned on).
type releasesRequest struct {
	Enabled    bool     `json:"enabled"`
	Preset     string   `json:"preset"`
	WebDir     *string  `json:"web_dir"`
	Links      []string `json:"links"`
	HealthPath *string  `json:"health_path"`
}

func (s *Server) handleReleasesSet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req releasesRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Links) > 8 {
		writeError(w, http.StatusBadRequest, "too many persistent paths")
		return
	}
	params := map[string]any{"domain": d, "enabled": req.Enabled}
	if req.Preset != "" {
		params["preset"] = req.Preset
	}
	if req.WebDir != nil {
		params["web_dir"] = *req.WebDir
	}
	if req.Links != nil {
		params["links"] = req.Links
	}
	if req.HealthPath != nil {
		params["health_path"] = *req.HealthPath
	}
	s.perfCall(w, r, "site.releases", params)
}
