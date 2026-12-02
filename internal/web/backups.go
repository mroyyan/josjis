package web

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"josjis/internal/validate"
)

func (s *Server) handleBackupList(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "backup.list", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type backupRequest struct {
	Scope  string `json:"scope"`
	Engine string `json:"engine"`
	Name   string `json:"name"`
}

// handleBackupCreate starts a backup in the background. Making a backup is
// allowed for operators without a second factor, so it can also be scheduled.
func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	var req backupRequest
	if !decode(w, r, &req) {
		return
	}
	target := req.Scope
	if req.Scope == "database" {
		target = req.Engine + "/" + req.Name
	}
	// A site's backup is recorded under the site, so it shows in its activity.
	if req.Scope == "site" && validate.Domain(req.Name) == nil {
		target = "site/" + req.Name
	}
	s.startAgentJob(w, r, "backup.create", target, req, "", false, 35*time.Minute)
}

func (s *Server) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	f := r.PathValue("file")
	s.startAgentJob(w, r, "backup.verify", f, map[string]string{"file": f}, "", false, 35*time.Minute)
}

func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "backup.delete", map[string]string{"file": r.PathValue("file")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleBackupKey shows the key that decrypts backups. It needs a fresh second
// factor (the agent enforces it) and is never cached.
func (s *Server) handleBackupKey(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "backup.key", nil)
	if !ok {
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "backup.key.reveal", "", clientIP(r), "ok", "")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// ---- Remote storage and the daily schedule ---------------------------------

func (s *Server) handleRemoteGet(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "remote.get", nil)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type remoteRequest struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	PathStyle bool   `json:"path_style"`
	Enabled   bool   `json:"enabled"`
}

func (s *Server) handleRemoteSet(w http.ResponseWriter, r *http.Request) {
	var req remoteRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "remote.set", req)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleRemoteClear(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "remote.clear", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleRemoteTest(w http.ResponseWriter, r *http.Request) {
	s.startAgentJob(w, r, "remote.test", "s3", map[string]string{}, "", false, 3*time.Minute)
}

func (s *Server) handleBackupUpload(w http.ResponseWriter, r *http.Request) {
	f := r.PathValue("file")
	s.startAgentJob(w, r, "remote.push", f, map[string]string{"file": f}, "", false, 60*time.Minute)
}

// BackupSchedule is the daily backup, kept in the panel's settings.
type BackupSchedule struct {
	Enabled bool   `json:"enabled"`
	Time    string `json:"time"` // HH:MM, local time
}

const scheduleKey = "backup.schedule"

// LoadBackupSchedule reads the saved schedule; ok is false when none was saved.
func (s *Server) LoadBackupSchedule(ctx context.Context) (BackupSchedule, bool) {
	b, err := s.cfg.DB.GetSetting(ctx, scheduleKey)
	if err != nil || len(b) == 0 {
		return BackupSchedule{}, false
	}
	var sc BackupSchedule
	if json.Unmarshal(b, &sc) != nil {
		return BackupSchedule{}, false
	}
	return sc, true
}

func (s *Server) handleScheduleGet(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.LoadBackupSchedule(r.Context())
	if !ok {
		sc = BackupSchedule{Time: "03:00"}
	}
	writeJSON(w, http.StatusOK, sc)
}

var clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

func (s *Server) handleSchedulePut(w http.ResponseWriter, r *http.Request) {
	var sc BackupSchedule
	if !decode(w, r, &sc) {
		return
	}
	if !clockRe.MatchString(sc.Time) {
		writeError(w, http.StatusBadRequest, "use the form HH:MM, for example 03:00")
		return
	}
	b, _ := json.Marshal(sc)
	if err := s.cfg.DB.SetSetting(r.Context(), scheduleKey, b); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := "off"
	if sc.Enabled {
		state = sc.Time
	}
	s.audit(r.Context(), userFrom(r).Username, "backup.schedule", state, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, sc)
}
