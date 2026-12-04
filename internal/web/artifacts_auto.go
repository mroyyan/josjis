package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

// Opt-in auto-activation of a build from CI (docs/artifact-deploy-design.md).
//
// The setting is the agent's (Site.AutoActivate): this file only carries an
// administrator's change to it (PUT .../artifacts/auto, admin session, fresh
// second factor, typed domain; no token and no artifact key reaches the route)
// and, when a tagged build has just been stored, asks the agent to activate it.
// The agent decides: it refuses unless the site opted in for exactly the
// build's branch. Nothing here can enable the setting or name another branch.

// autoState is what the agent keeps for a site.
type autoState struct {
	Enabled  bool   `json:"enabled"`
	Branch   string `json:"branch"`
	Failures int    `json:"failures"`
	Reason   string `json:"reason,omitempty"`
}

func (s *Server) autoStatus(ctx context.Context, ag Agent, domain string, actor wire.Actor) (autoState, error) {
	var st autoState
	res, err := ag.Do(ctx, "artifact.auto.status", map[string]string{"domain": domain}, actor, 0)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(res, &st); err != nil {
		return autoState{}, err
	}
	return st, nil
}

// handleArtifactAuto turns auto-activation on for one branch, or off.
func (s *Server) handleArtifactAuto(w http.ResponseWriter, r *http.Request) {
	d, ok := s.artifactSite(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled bool   `json:"enabled"`
		Branch  string `json:"branch"`
		Confirm string `json:"confirm"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Enabled {
		if req.Branch == "" || len(req.Branch) > maxBranchLen || validate.GitRef(req.Branch) != nil {
			writeError(w, http.StatusBadRequest, "a valid branch name is needed: only builds uploaded with that branch go live by themselves")
			return
		}
		if req.Confirm != d {
			writeError(w, http.StatusBadRequest, "type the site's domain to confirm")
			return
		}
	} else {
		req.Branch = ""
	}
	if !s.needReauth(w, r) {
		return
	}
	user, ip := userFrom(r), clientIP(r)
	detail := "off"
	if req.Enabled {
		detail = "on, branch " + req.Branch
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "artifact.auto.set", d, ip, "started", detail); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	res, ok := s.callAgent(w, r, "artifact.auto.set", map[string]any{"domain": d, "enabled": req.Enabled, "branch": req.Branch, "confirm": req.Confirm})
	if !ok {
		s.audit(r.Context(), user.Username, "artifact.auto.set", d, ip, "refused", detail)
		return
	}
	s.audit(r.Context(), user.Username, "artifact.auto.set", d, ip, "ok", detail)
	writeJSON(w, http.StatusOK, json.RawMessage(res))
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// autoActivate runs after a build tagged with a branch was stored. It never
// fails the upload: whatever happens here, the build is either live or waiting.
//
// Every attempt is audited as "artifact key <name>" with the build's hash and
// branch. A site that has not opted in is left alone without a trace beyond the
// upload's own audit rows; a site that has, but for another branch, gets a
// refusal on record; a busy server (another task holds the one slot) leaves
// the build waiting with a notice instead of queueing or failing.
func (s *Server) autoActivate(ag Agent, domain, sha, branch, keyName, ip string) {
	ctx, cancel := context.WithTimeout(context.Background(), 17*time.Minute)
	defer cancel()
	who := "artifact key " + keyName
	actor := wire.Actor{User: who, Role: "operator", IP: ip}
	detail := "sha256 " + sha + ", branch " + branch
	st, err := s.autoStatus(ctx, ag, domain, actor)
	if err != nil || !st.Enabled {
		return
	}
	if st.Branch != branch {
		s.audit(ctx, who, "artifact.activate.auto", domain, ip, "refused", detail+": auto-activation is set for branch "+st.Branch+"; the build stays waiting")
		return
	}
	jb, ok := s.jobs.begin("artifact.activate.auto", domain, s.cfg.DB.Now())
	if !ok {
		s.audit(ctx, who, "artifact.activate.auto", domain, ip, "skipped", detail+": another task is running; the build stays waiting for an administrator")
		s.notifier.Notify("artifact.auto_waiting", domain+":"+shortSHA(sha), "A build for "+domain+" (branch "+branch+", "+shortSHA(sha)+") was not activated automatically because another task was running. It is waiting for an administrator.")
		return
	}
	if _, err := s.cfg.DB.AuditAppend(ctx, who, "artifact.activate.auto", domain, ip, "started", detail); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		return
	}
	out, err := ag.Do(ctx, "artifact.activate.auto", map[string]string{"domain": domain, "sha256": sha, "branch": branch}, actor, 0)
	if err == nil {
		s.artifacts.mu.Lock()
		s.removeArtifact(domain, sha)
		s.artifacts.mu.Unlock()
		s.audit(ctx, who, "artifact.activate.auto", domain, ip, "ok", detail)
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "", out)
		s.notifier.Notify("artifact.auto_activated", domain+":"+shortSHA(sha), "A build for "+domain+" (branch "+branch+", "+shortSHA(sha)+", uploaded with the artifact key "+keyName+") went live automatically.")
		return
	}
	msg := "the agent is not reachable"
	refused := false
	var re *agentclient.RemoteError
	if errors.As(err, &re) {
		msg, refused = re.Message, re.Code == actions.CodeForbidden
	}
	res := "failed"
	if refused {
		res = "refused"
	}
	s.audit(ctx, who, "artifact.activate.auto", domain, ip, res, detail+": "+msg)
	s.jobs.finish(jb.ID, s.cfg.DB.Now(), "build "+shortSHA(sha)+" (branch "+branch+") was not activated: "+msg, nil)
	// The agent counts failures and switches the setting off after three in a
	// row; say so where an administrator will see it.
	if !refused {
		if after, err := s.autoStatus(ctx, ag, domain, actor); err == nil && !after.Enabled && st.Enabled {
			s.audit(ctx, who, "artifact.auto.brake", domain, ip, "ok", strings.TrimSpace("auto-activation switched itself off for branch "+after.Branch+": "+after.Reason))
			s.notifier.Notify("artifact.auto_off", domain, "Automatic activation of builds for "+domain+" switched itself off after 3 failed activations in a row. Builds now wait for an administrator. Fix the build, then turn it on again.")
		}
	}
}
