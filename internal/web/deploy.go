package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/validate"
)

func (s *Server) deploySite(w http.ResponseWriter, r *http.Request) (string, bool) {
	d := r.PathValue("domain")
	if validate.Domain(d) != nil {
		writeError(w, http.StatusNotFound, "no such site")
		return "", false
	}
	return d, true
}

func (s *Server) handleDeployList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	res, ok := s.callAgent(w, r, "deploy.list", map[string]string{"domain": d})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleDeployKey(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	res, ok := s.callAgent(w, r, "deploy.key", map[string]string{"domain": d})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type rollbackRequest struct {
	Release string `json:"release"`
}

func (s *Server) handleDeployRollback(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req rollbackRequest
	if !decode(w, r, &req) {
		return
	}
	res, ok := s.callAgent(w, r, "deploy.rollback", map[string]string{"domain": d, "release": req.Release})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type deployRequest struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
	Dir  string `json:"dir"`
}

// handleDeploy starts a download in the background, like a package install:
// it can take a while, and only one such task runs at a time.
func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req deployRequest
	if !decode(w, r, &req) {
		return
	}
	// Reject obviously bad input here too; the agent checks again.
	if validate.RepoURL(req.Repo) != nil || validate.GitRef(req.Ref) != nil || (req.Dir != "" && validate.RelPath(req.Dir) != nil) {
		writeError(w, http.StatusBadRequest, "check the repository address, the branch and the folder")
		return
	}
	if s.cfg.Agent == nil {
		writeError(w, http.StatusServiceUnavailable, "the agent is not configured")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	user, sess := userFrom(r), sessionFrom(r)
	now := s.cfg.DB.Now()
	jb, ok := s.jobs.begin("deploy.run", d, now)
	if !ok {
		writeError(w, http.StatusConflict, "another task is already running")
		return
	}
	actor, reauth, ip := actorOf(r), sess.ReauthAt, clientIP(r)
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "deploy.run", d, ip, "started", req.Ref); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		_, err := s.cfg.Agent.Do(ctx, "deploy.run", map[string]string{"domain": d, "repo": req.Repo, "ref": req.Ref, "dir": req.Dir}, actor, reauth)
		msg := ""
		if err != nil {
			var re *agentclient.RemoteError
			if errors.As(err, &re) {
				msg = re.Message
			} else {
				msg = "the agent is not reachable"
			}
		}
		res := "ok"
		if msg != "" {
			res = "failed"
		}
		s.audit(context.Background(), user.Username, "deploy.run", d, ip, res, req.Ref)
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), msg)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
}
