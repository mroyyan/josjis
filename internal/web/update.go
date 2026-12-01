package web

import (
	"net/http"
	"regexp"
	"time"
)

var tagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "update.check", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleUpdateApply installs a newer release. A copy of the panel database is
// taken first, because a newer program may change its layout and going back
// needs the old one.
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !tagPattern.MatchString(req.Version) {
		writeError(w, http.StatusBadRequest, "the version is not valid")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	if err := s.cfg.DB.Snapshot(r.Context()); err != nil {
		s.cfg.Log.Error("pre-update snapshot failed", "err", err)
		writeError(w, http.StatusInternalServerError, "the panel database could not be backed up, so nothing was changed")
		return
	}
	s.startAgentJob(w, r, "update.apply", req.Version, map[string]string{"version": req.Version}, "", true, 7*time.Minute)
}

func (s *Server) handleUpdateRollback(w http.ResponseWriter, r *http.Request) {
	s.startAgentJob(w, r, "update.rollback", "previous", nil, "", true, 2*time.Minute)
}
