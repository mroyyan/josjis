package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"josjis/internal/actions"
	"josjis/internal/store"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

// Per-branch previews (docs/artifact-deploy-design.md). The agent does the work
// (preview.*); this file maps the routes to it, remembers what only the panel
// knows (the environment of a new preview is empty, so any variables the panel
// still holds under that name are dropped), and runs the expiry.
//
// A preview is only ever made by an administrator with a fresh second factor.
// It is removed by hand (same), when its branch is deleted (the signed webhook,
// operator level, only for previews of exactly that site and branch) or when it
// is old (the scheduler's preview.expire).

var previewActor = wire.Actor{User: "scheduler", Role: "operator"}

// previewSweepEvery is how often the panel asks the agent to remove old previews.
const previewSweepEvery = time.Hour

type previewRequest struct {
	Branch string `json:"branch"`
	// SHA256 builds the preview from a waiting artifact of this site; left out,
	// the preview is built from the site's own Git repository.
	SHA256 string `json:"sha256"`
}

func (s *Server) handlePreviewStatus(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "preview.status", map[string]string{"domain": d}); ok {
		writeRaw(w, res)
	}
}

type previewConfigRequest struct {
	Domain string `json:"domain"`
	Max    int    `json:"max"`
	Days   int    `json:"days"`
}

func (s *Server) handlePreviewConfig(w http.ResponseWriter, r *http.Request) {
	var req previewConfigRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Domain != "" && validate.Domain(req.Domain) != nil {
		writeError(w, http.StatusBadRequest, "the preview domain is not valid")
		return
	}
	res, ok := s.callAgent(w, r, "preview.config", map[string]any{"domain": req.Domain, "max": req.Max, "days": req.Days})
	if !ok {
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "preview.config", req.Domain, clientIP(r), "ok", "max "+strconv.Itoa(req.Max)+", days "+strconv.Itoa(req.Days))
	writeRaw(w, res)
}

func (s *Server) handlePreviewCreate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req previewRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.Branch) > 100 || validate.GitRef(req.Branch) != nil {
		writeError(w, http.StatusBadRequest, "the branch name is not valid")
		return
	}
	if req.SHA256 != "" {
		if !actions.ArtifactSHARe.MatchString(req.SHA256) {
			writeError(w, http.StatusBadRequest, "the hash must be 64 lowercase hexadecimal characters")
			return
		}
		// A waiting build is a file on the server that runs the panel.
		if s.selectedServer(r) != "" {
			writeError(w, http.StatusConflict, "waiting builds are kept on the server that holds the site; choose this server in the header")
			return
		}
		if !hasArtifact(s.waitingArtifacts(s.artifactDir(d)), req.SHA256) {
			writeError(w, http.StatusNotFound, "no such build is waiting for this site")
			return
		}
	}
	params := map[string]string{"domain": d, "branch": req.Branch}
	if req.SHA256 != "" {
		params["sha256"] = req.SHA256
	}
	sel := s.selectedServer(r) // the request is over by the time the task ends
	after := func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
		var res map[string]any
		if json.Unmarshal(out, &res) != nil {
			return out, nil, "the preview was made, but the agent's answer could not be read"
		}
		var secret json.RawMessage
		if pw, ok := res["password"].(string); ok && pw != "" {
			secret, _ = json.Marshal(map[string]string{"user": "staging", "password": pw})
		}
		delete(res, "password")
		delete(res, "env")
		if name, ok := res["domain"].(string); ok && validate.Domain(name) == nil {
			// Variables the panel still holds under this name belong to a site that was removed.
			key := name
			if sel != "" {
				key = sel + "/" + name
			}
			_ = s.envReplace(context.Background(), key, map[string]string{})
		}
		clean, _ := json.Marshal(res)
		return clean, secret, ""
	}
	s.startAgentJobWith(w, r, "preview.create", d, params, req.Branch, true, 51*time.Minute, after)
}

func (s *Server) handlePreviewRemove(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	pv := r.PathValue("preview")
	if validate.Domain(pv) != nil {
		writeError(w, http.StatusNotFound, "no such preview")
		return
	}
	s.startAgentJobWith(w, r, "preview.remove", d, map[string]string{"domain": d, "preview": pv}, pv, true, 4*time.Minute, func(out json.RawMessage) (json.RawMessage, json.RawMessage, string) {
		s.forgetSite(context.Background(), pv)
		return out, nil, ""
	})
}

// forgetRemovedPreviews drops what the panel keeps by site name for previews the
// agent removed, and writes down who removed them.
func (s *Server) forgetRemovedPreviews(ctx context.Context, out json.RawMessage, actor, action, ip, detail string) int {
	var res struct {
		Removed []string `json:"removed"`
	}
	if json.Unmarshal(out, &res) != nil {
		return 0
	}
	for _, d := range res.Removed {
		if validate.Domain(d) != nil {
			continue
		}
		s.forgetSite(ctx, d)
		s.audit(ctx, actor, action, d, ip, "ok", detail)
	}
	return len(res.Removed)
}

// previewSweep asks the agent to remove previews that are past their time.
func (s *Server) previewSweep(ctx context.Context) {
	if s.cfg.Agent == nil {
		return
	}
	c, cancel := context.WithTimeout(ctx, 11*time.Minute)
	defer cancel()
	out, err := s.cfg.Agent.Do(c, "preview.expire", nil, previewActor, 0)
	if err != nil {
		return // no agent, or nothing to do: the next round tries again
	}
	s.forgetRemovedPreviews(ctx, out, "scheduler", "preview.expire", "", "past its time")
}

// PreviewScheduler removes old previews until ctx ends.
func (s *Server) PreviewScheduler(ctx context.Context) {
	t := time.NewTicker(previewSweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.previewSweep(ctx)
		}
	}
}

// previewBranchDeleted is called by the webhook when a branch was deleted.
func (s *Server) previewBranchDeleted(ctx context.Context, ag Agent, domain, branch, ip string) int {
	if validate.GitRef(branch) != nil || len(branch) > 100 {
		return 0
	}
	c, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	out, err := ag.Do(c, "preview.branchgone", map[string]string{"domain": domain, "branch": branch}, wire.Actor{User: "webhook", Role: "operator", IP: ip}, 0)
	if err != nil {
		return 0
	}
	return s.forgetRemovedPreviews(ctx, out, "webhook", "preview.branchgone", ip, "branch "+branch+" was deleted")
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/previews", s.api(store.RoleOperator, "deployments:read", http.HandlerFunc(s.handlePreviewStatus)))
		mux.Handle("POST /api/v1/sites/{domain}/previews", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePreviewCreate)))
		mux.Handle("DELETE /api/v1/sites/{domain}/previews/{preview}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePreviewRemove)))
		mux.Handle("POST /api/v1/previews/config", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePreviewConfig)))
	})
}
