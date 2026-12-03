package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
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
	// A PHP site in release mode is checked over HTTP after a rollback, which
	// takes longer than the usual quick call (the server writes for 60 s at most).
	res, ok := s.callAgentFor(w, r, "deploy.rollback", map[string]string{"domain": d, "release": req.Release}, 55*time.Second)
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
	// Prepare stops a PHP release before its switch (release mode only).
	Prepare bool `json:"prepare"`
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
	params := map[string]any{"domain": d, "repo": req.Repo, "ref": req.Ref, "dir": req.Dir}
	detail := req.Ref
	if req.Prepare {
		params["prepare"] = true
		detail += " (prepare only)"
	}
	s.startAgentJob(w, r, "deploy.run", d, params, detail, true, 6*time.Minute)
}

// startAgentJob runs one agent action in the background and answers with the
// job id. It is used for work that takes longer than a request. Only one such
// task runs at a time; a fresh second factor is required when needReauth is
// set; the start is audited before anything happens.
func (s *Server) startAgentJob(w http.ResponseWriter, r *http.Request, action, target string, params any, detail string, needReauth bool, limit time.Duration) {
	s.startAgentJobWith(w, r, action, target, params, detail, needReauth, limit, nil)
}

// jobAfter runs in the task, after the agent's action succeeded. It returns the
// result to keep with the task, a secret to hand to the administrator once (a
// password; it is not part of the result), and a failure text if the follow-up
// work could not be done.
type jobAfter func(out json.RawMessage) (result, secret json.RawMessage, failure string)

// startAgentJobWith is startAgentJob with panel-side follow-up work after the
// agent's answer: the staging copy's environment is recorded in the panel, for
// instance. Everything the follow-up needs is captured before the task starts,
// because the request is over by then.
func (s *Server) startAgentJobWith(w http.ResponseWriter, r *http.Request, action, target string, params any, detail string, needReauth bool, limit time.Duration, after jobAfter) {
	s.startAgentJobFull(w, r, action, target, params, detail, needReauth, limit, after, nil)
}

// startAgentJobFull is startAgentJobWith with a detail for the closing audit
// line taken from the agent's answer (a release command's exit code; never
// its output).
func (s *Server) startAgentJobFull(w http.ResponseWriter, r *http.Request, action, target string, params any, detail string, needReauth bool, limit time.Duration, after jobAfter, endDetail func(out json.RawMessage) string) {
	ag, ok := s.agentFor(w, r)
	if !ok {
		return
	}
	if needReauth && !s.needReauth(w, r) {
		return
	}
	user, sess := userFrom(r), sessionFrom(r)
	jb, ok := s.jobs.begin(action, target, s.cfg.DB.Now())
	if !ok {
		writeError(w, http.StatusConflict, "another task is already running")
		return
	}
	actor, reauth, ip := actorOf(r), sess.ReauthAt, clientIP(r)
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, action, target, ip, "started", detail); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		out, err := ag.Do(ctx, action, params, actor, reauth)
		msg := ""
		if err != nil {
			var re *agentclient.RemoteError
			if errors.As(err, &re) {
				msg = re.Message
			} else {
				msg = "the agent is not reachable"
			}
		}
		var secret json.RawMessage
		if msg == "" && after != nil {
			var failure string
			out, secret, failure = after(out)
			msg = failure
		}
		res := "ok"
		if msg != "" {
			res = "failed"
		}
		end := detail
		if endDetail != nil && len(out) > 0 {
			if d := endDetail(out); d != "" {
				end = strings.TrimSpace(detail + " " + d)
			}
		}
		s.audit(context.Background(), user.Username, action, target, ip, res, end)
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), msg, out)
		if len(secret) > 0 {
			s.jobs.setSecret(jb.ID, secret)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
}

func (s *Server) handleWordPress(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Title         string `json:"title"`
		AdminUser     string `json:"admin_user"`
		AdminPassword string `json:"admin_password"`
		AdminEmail    string `json:"admin_email"`
	}
	if !decodeLimit(w, r, &req, 8*1024) {
		return
	}
	// The password goes to the agent and nowhere else: it is not in the audit
	// detail, the task name or the task's result.
	s.startAgentJob(w, r, "wordpress.install", d, map[string]string{"domain": d, "title": req.Title, "admin_user": req.AdminUser, "admin_password": req.AdminPassword, "admin_email": req.AdminEmail}, "", true, 12*time.Minute)
}
