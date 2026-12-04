package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/store"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

// One-way site file sync. A site on this server can be pushed to a managed
// server by hand or on a schedule. The panel only carries the pack between the
// two agents (sitesync.pack on this server, sitesync.receive on the other); the
// copy lands in a root-only, versioned folder there, is checked against hashes
// made at the source and never becomes a live site by itself. The plan and the
// last result are kept in the panel's settings, like the scheduled scans.

const (
	syncPlansKey   = "sitesync.plans"
	syncResultsKey = "sitesync.results"
	maxSyncSites   = 100
	// A failed run is tried again after this long, or the interval if shorter.
	syncRetryAfter = 30 * time.Minute
)

// SyncPlan is where and how often one site is pushed.
type SyncPlan struct {
	Enabled    bool   `json:"enabled"`
	Target     string `json:"target"`      // a registered server's name
	Uploads    bool   `json:"uploads"`     // include the uploads folders
	EveryHours int    `json:"every_hours"` // 1, 6, 12 or 24
}

// SyncResult is the last run for one site.
type SyncResult struct {
	At       int64  `json:"at"`
	Target   string `json:"target"`
	OK       bool   `json:"ok"`
	Manual   bool   `json:"manual,omitempty"`
	Release  string `json:"release,omitempty"`
	Files    int    `json:"files,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	Verified bool   `json:"verified,omitempty"`
	Skipped  int    `json:"skipped,omitempty"`
	Uploads  bool   `json:"uploads,omitempty"`
	Error    string `json:"error,omitempty"`
}

var (
	syncMu    sync.Mutex // the settings
	syncRunMu sync.Mutex // one sync at a time: a pack can be a gigabyte
	// syncNotify sends an alert; tests replace it.
	syncNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }
	syncActor  = wire.Actor{User: "scheduler", Role: "operator"}
)

func (p SyncPlan) validate() error {
	switch p.EveryHours {
	case 1, 6, 12, 24:
	default:
		return errors.New("choose every 1, 6, 12 or 24 hours")
	}
	if p.Target == "" || p.Target == "local" {
		return errors.New("choose another server to copy to")
	}
	return nil
}

func (s *Server) syncPlans(ctx context.Context) map[string]SyncPlan {
	m := map[string]SyncPlan{}
	s.loadScanMap(ctx, syncPlansKey, &m)
	return m
}

func (s *Server) syncResults(ctx context.Context) map[string]SyncResult {
	m := map[string]SyncResult{}
	s.loadScanMap(ctx, syncResultsKey, &m)
	return m
}

// dueSyncs lists the sites whose sync is due: never run, or the interval has
// passed, or the last run failed and the retry time has passed.
func dueSyncs(plans map[string]SyncPlan, results map[string]SyncResult, now time.Time) []string {
	var due []string
	for d, p := range plans {
		if !p.Enabled || p.validate() != nil || validate.Domain(d) != nil {
			continue
		}
		every := time.Duration(p.EveryHours) * time.Hour
		last, ok := results[d]
		wait := every
		if ok && !last.OK && syncRetryAfter < wait {
			wait = syncRetryAfter
		}
		if ok && now.Sub(time.Unix(last.At, 0)) < wait {
			continue
		}
		due = append(due, d)
	}
	sort.Strings(due)
	return due
}

// runSyncPush packs the site on src, copies the pack to dst in pieces, has dst
// unpack and verify it, and always removes the packs again.
func runSyncPush(ctx context.Context, src, dst Agent, actor wire.Actor, reauth int64, domain string, uploads bool) (json.RawMessage, error) {
	res, err := src.Do(ctx, "sitesync.pack", map[string]any{"domain": domain, "uploads": uploads}, actor, reauth)
	if err != nil {
		return nil, err
	}
	var pack struct {
		ID   string          `json:"id"`
		Meta json.RawMessage `json:"meta"`
	}
	if err := json.Unmarshal(res, &pack); err != nil || pack.ID == "" || len(pack.Meta) == 0 {
		return nil, errors.New("the source answered in an unexpected way")
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = src.Do(c, "sitesync.discard", map[string]string{"id": pack.ID}, actor, reauth)
		_, _ = dst.Do(c, "sitesync.discard", map[string]string{"id": pack.ID}, actor, reauth)
	}()
	if err := copyParts(ctx, src, dst, actor, reauth, "sitesync", pack.ID, []string{"files"}); err != nil {
		return nil, err
	}
	if _, err := dst.Do(ctx, "sitesync.write", map[string]any{"id": pack.ID, "part": "meta", "offset": 0, "data": base64.StdEncoding.EncodeToString(pack.Meta)}, actor, reauth); err != nil {
		return nil, err
	}
	return dst.Do(ctx, "sitesync.receive", map[string]string{"id": pack.ID, "domain": domain}, actor, reauth)
}

func remoteMessage(err error) string {
	var re *agentclient.RemoteError
	if errors.As(err, &re) {
		return re.Message
	}
	return err.Error()
}

// syncOne runs one sync and returns the result to record. The caller holds
// syncRunMu.
func (s *Server) syncOne(ctx context.Context, domain string, plan SyncPlan, actor wire.Actor, reauth int64, manual bool, now time.Time) (SyncResult, json.RawMessage) {
	rec := SyncResult{At: now.Unix(), Target: plan.Target, Manual: manual, Uploads: plan.Uploads}
	dst, ok := s.agentByName(ctx, plan.Target)
	if !ok || plan.Target == "local" {
		rec.Error = "the target server is not registered any more"
		return rec, nil
	}
	if s.cfg.Agent == nil {
		rec.Error = "the agent is not configured"
		return rec, nil
	}
	cctx, cancel := context.WithTimeout(ctx, 50*time.Minute)
	defer cancel()
	out, err := runSyncPush(cctx, s.cfg.Agent, dst, actor, reauth, domain, plan.Uploads)
	if err != nil {
		rec.Error = remoteMessage(err)
		return rec, nil
	}
	var r struct {
		Release  string `json:"release"`
		Files    int    `json:"files"`
		Bytes    int64  `json:"bytes"`
		Verified bool   `json:"verified"`
		Skipped  int    `json:"skipped"`
	}
	if json.Unmarshal(out, &r) != nil || !r.Verified {
		rec.Error = "the target did not confirm that the copy was verified"
		return rec, out
	}
	rec.OK, rec.Release, rec.Files, rec.Bytes, rec.Verified, rec.Skipped = true, r.Release, r.Files, r.Bytes, true, r.Skipped
	return rec, out
}

// recordSync stores a result and alerts on a change: the first failure of a
// streak, and the first success after one.
func (s *Server) recordSync(ctx context.Context, domain string, rec SyncResult) {
	syncMu.Lock()
	all := s.syncResults(ctx)
	prev, had := all[domain]
	all[domain] = rec
	plans := s.syncPlans(ctx)
	for k := range all {
		if _, ok := plans[k]; !ok {
			delete(all, k)
		}
	}
	_ = s.saveScanMap(ctx, syncResultsKey, all)
	syncMu.Unlock()
	switch {
	case !rec.OK && (!had || prev.OK):
		s.cfg.Log.Warn("site sync failed", "site", domain, "target", rec.Target, "err", rec.Error)
		syncNotify(s, "sync.failed", domain, "Syncing "+domain+" to "+rec.Target+" failed: "+rec.Error)
	case rec.OK && had && !prev.OK:
		syncNotify(s, "sync.recovered", domain, "Syncing "+domain+" to "+rec.Target+" works again.")
	}
}

func (s *Server) syncTick(ctx context.Context, now time.Time) {
	if s.cfg.Agent == nil || s.cfg.Remote == nil {
		return
	}
	syncMu.Lock()
	plans, results := s.syncPlans(ctx), s.syncResults(ctx)
	syncMu.Unlock()
	for _, d := range dueSyncs(plans, results, now) {
		if ctx.Err() != nil {
			return
		}
		syncRunMu.Lock()
		rec, _ := s.syncOne(ctx, d, plans[d], syncActor, 0, false, now)
		syncRunMu.Unlock()
		s.recordSync(ctx, d, rec)
	}
}

// SyncScheduler runs the scheduled syncs until ctx ends. The plans are read
// every half minute, so a change on the page takes effect at once.
func (s *Server) SyncScheduler(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.syncTick(ctx, now)
		}
	}
}

// syncSite checks the site in the path; sync pushes the sites of the server the
// panel runs on, so another server must not be selected.
func (s *Server) syncSite(w http.ResponseWriter, r *http.Request) (string, bool) {
	d := r.PathValue("domain")
	if validate.Domain(d) != nil {
		writeError(w, http.StatusNotFound, "no such site")
		return "", false
	}
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "site sync is set on the server that holds the site; choose this server in the header")
		return "", false
	}
	return d, true
}

func (s *Server) serverNames(ctx context.Context) []string {
	names := []string{}
	if list, err := s.cfg.DB.ListServers(ctx); err == nil {
		for _, x := range list {
			names = append(names, x.Name)
		}
	}
	return names
}

func (s *Server) handleSyncGet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.syncSite(w, r)
	if !ok {
		return
	}
	syncMu.Lock()
	plan, has := s.syncPlans(r.Context())[d]
	res, ran := s.syncResults(r.Context())[d]
	syncMu.Unlock()
	if !has {
		plan = SyncPlan{EveryHours: 24}
	}
	out := map[string]any{"domain": d, "plan": plan, "servers": s.serverNames(r.Context())}
	if ran {
		out["last"] = res
	}
	if has {
		// What the target holds, as the target says it (best effort).
		if dst, ok := s.agentByName(r.Context(), plan.Target); ok {
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			if b, err := dst.Do(ctx, "sitesync.list", map[string]string{"domain": d}, actorOf(r), 0); err == nil {
				var l struct {
					Copies []struct {
						Domain   string          `json:"domain"`
						Current  string          `json:"current"`
						Releases json.RawMessage `json:"releases"`
					} `json:"copies"`
				}
				if json.Unmarshal(b, &l) == nil && len(l.Copies) == 1 {
					out["copy"] = l.Copies[0]
				}
			} else {
				out["copy_error"] = "the target server did not answer"
			}
			cancel()
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSyncPut(w http.ResponseWriter, r *http.Request) {
	d, ok := s.syncSite(w, r)
	if !ok {
		return
	}
	var p SyncPlan
	if !decode(w, r, &p) {
		return
	}
	if err := p.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.cfg.DB.GetServer(r.Context(), p.Target); err != nil {
		writeError(w, http.StatusBadRequest, "that server is not registered")
		return
	}
	// The site must exist here and have files that can be synced.
	res, ok := s.callAgent(w, r, "site.list", nil)
	if !ok {
		return
	}
	var list struct {
		Sites []struct{ Domain, Kind string } `json:"sites"`
	}
	found := false
	if json.Unmarshal(res, &list) == nil {
		for _, x := range list.Sites {
			if x.Domain == d && (x.Kind == "php" || x.Kind == "static" || x.Kind == "app") {
				found = true
			}
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "no such site, or it has no files to sync (only PHP, static and app sites)")
		return
	}
	// Sending a site's files to another server is a decision to confirm.
	if !s.needReauth(w, r) {
		return
	}
	// The target takes copies of a site only after an administrator accepted it there.
	if p.Enabled {
		dst, ok := s.agentByName(r.Context(), p.Target)
		if !ok {
			writeError(w, http.StatusBadRequest, "that server is not registered")
			return
		}
		if _, err := dst.Do(r.Context(), "sitesync.accept", map[string]string{"domain": d}, actorOf(r), sessionFrom(r).ReauthAt); err != nil {
			writeError(w, http.StatusBadGateway, "the target server did not accept copies of this site: "+err.Error())
			return
		}
	}
	syncMu.Lock()
	plans := s.syncPlans(r.Context())
	if _, had := plans[d]; !had && len(plans) >= maxSyncSites {
		syncMu.Unlock()
		writeError(w, http.StatusBadRequest, "too many synced sites")
		return
	}
	plans[d] = p
	err := s.saveScanMap(r.Context(), syncPlansKey, plans)
	syncMu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := "off"
	if p.Enabled {
		state = "to " + p.Target
		if p.Uploads {
			state += " with uploads"
		}
	}
	s.audit(r.Context(), userFrom(r).Username, "sitesync.schedule", d, clientIP(r), "ok", state)
	writeJSON(w, http.StatusOK, map[string]any{"domain": d, "plan": p})
}

// handleSyncRun pushes the site now, in the background, with the saved target.
func (s *Server) handleSyncRun(w http.ResponseWriter, r *http.Request) {
	d, ok := s.syncSite(w, r)
	if !ok {
		return
	}
	syncMu.Lock()
	plan, has := s.syncPlans(r.Context())[d]
	syncMu.Unlock()
	if !has || plan.validate() != nil {
		writeError(w, http.StatusBadRequest, "choose a server and save the sync first")
		return
	}
	if _, ok := s.agentByName(r.Context(), plan.Target); !ok {
		writeError(w, http.StatusBadRequest, "the target server is not registered any more")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	actor, reauth := actorOf(r), sess.ReauthAt
	target := d + " -> " + plan.Target
	jb, ok := s.jobs.begin("sitesync.run", target, s.cfg.DB.Now())
	if !ok {
		writeError(w, http.StatusConflict, "another task is already running")
		return
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "sitesync.run", target, ip, "started", ""); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	go func() {
		syncRunMu.Lock()
		rec, out := s.syncOne(context.Background(), d, plan, actor, reauth, true, s.cfg.DB.Now())
		syncRunMu.Unlock()
		s.recordSync(context.Background(), d, rec)
		result := "ok"
		if !rec.OK {
			result = "failed"
		}
		s.audit(context.Background(), user.Username, "sitesync.run", target, ip, result, "")
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), rec.Error, out)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
}

// handleSyncDrop deletes the target's copy of the site (every release).
func (s *Server) handleSyncDrop(w http.ResponseWriter, r *http.Request) {
	d, ok := s.syncSite(w, r)
	if !ok {
		return
	}
	syncMu.Lock()
	plan, has := s.syncPlans(r.Context())[d]
	syncMu.Unlock()
	if !has || plan.Target == "" {
		writeError(w, http.StatusBadRequest, "this site has no sync target")
		return
	}
	dst, ok := s.agentByName(r.Context(), plan.Target)
	if !ok {
		writeError(w, http.StatusBadRequest, "the target server is not registered any more")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	extendWriteDeadline(w, 2*time.Minute+15*time.Second)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	_, err := dst.Do(ctx, "sitesync.drop", map[string]string{"domain": d}, actorOf(r), sessionFrom(r).ReauthAt)
	res := "ok"
	if err != nil {
		res = "failed"
	}
	s.audit(r.Context(), userFrom(r).Username, "sitesync.drop", d+" on "+plan.Target, clientIP(r), res, "")
	if err != nil {
		writeError(w, http.StatusBadGateway, remoteMessage(err))
		return
	}
	syncMu.Lock()
	all := s.syncResults(r.Context())
	delete(all, d)
	_ = s.saveScanMap(r.Context(), syncResultsKey, all)
	syncMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"domain": d, "result": "deleted"})
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/sync", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleSyncGet)))
		mux.Handle("PUT /api/v1/sites/{domain}/sync", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSyncPut)))
		mux.Handle("POST /api/v1/sites/{domain}/sync/run", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSyncRun)))
		mux.Handle("DELETE /api/v1/sites/{domain}/sync/copy", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSyncDrop)))
	})
}
