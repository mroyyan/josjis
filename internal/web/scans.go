package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/store"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

// Scheduled malware scans. Each site can have a daily or weekly scan of its
// files, with ClamAV or the built-in scanner. The schedule and the last result
// are kept in the panel's settings; the scan itself is the agent's site.scan,
// called as the "scheduler" user with the operator role, one site at a time
// (ClamAV holds its whole signature set in memory). When something is found,
// a scan.found alert goes to the webhook.

const (
	scanScheduleKey = "scan.schedule"
	scanResultsKey  = "scan.results"
	maxScanSites    = 100
	maxScanFindings = 20
	// A scan that is due runs within this long after its time, so a panel
	// restart or a long scan of another site does not skip it.
	scanWindow = 6 * time.Hour
)

// ScanPlan is when one site is scanned.
type ScanPlan struct {
	Enabled bool   `json:"enabled"`
	Engine  string `json:"engine"` // clamav or builtin
	Every   string `json:"every"`  // daily or weekly
	Day     string `json:"day,omitempty"`
	Time    string `json:"time"` // HH:MM, server time
}

// ScanFinding is one suspicious file.
type ScanFinding struct {
	Path     string `json:"path"`
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
}

// ScanResult is the last scheduled scan of one site.
type ScanResult struct {
	At       int64         `json:"at"`
	Engine   string        `json:"engine,omitempty"`
	Clean    bool          `json:"clean"`
	Count    int           `json:"count"`
	Findings []ScanFinding `json:"findings,omitempty"`
	Error    string        `json:"error,omitempty"`
	Note     string        `json:"note,omitempty"`
}

var (
	scanMu   sync.Mutex
	scanDays = map[string]time.Weekday{"Sun": time.Sunday, "Mon": time.Monday, "Tue": time.Tuesday, "Wed": time.Wednesday, "Thu": time.Thursday, "Fri": time.Friday, "Sat": time.Saturday}
	// scanNotify sends an alert; tests replace it.
	scanNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }
)

func (p ScanPlan) validate() error {
	if p.Engine != "clamav" && p.Engine != "builtin" {
		return errors.New("the engine must be clamav or builtin")
	}
	if !clockRe.MatchString(p.Time) {
		return errors.New("use the form HH:MM, for example 03:00")
	}
	switch p.Every {
	case "daily":
		if p.Day != "" {
			return errors.New("a daily scan has no day")
		}
	case "weekly":
		if _, ok := scanDays[p.Day]; !ok {
			return errors.New("choose a day of the week")
		}
	default:
		return errors.New("the scan runs daily or weekly")
	}
	return nil
}

func (s *Server) loadScanMap(ctx context.Context, key string, v any) {
	if b, err := s.cfg.DB.GetSetting(ctx, key); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, v)
	}
}

func (s *Server) saveScanMap(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.cfg.DB.SetSetting(ctx, key, b)
}

func (s *Server) scanPlans(ctx context.Context) map[string]ScanPlan {
	m := map[string]ScanPlan{}
	s.loadScanMap(ctx, scanScheduleKey, &m)
	return m
}

func (s *Server) scanResults(ctx context.Context) map[string]ScanResult {
	m := map[string]ScanResult{}
	s.loadScanMap(ctx, scanResultsKey, &m)
	return m
}

// scanSite checks the site in the path; scheduled scans are for the sites of
// this server only, because the scheduler talks to the local agent.
func (s *Server) scanSite(w http.ResponseWriter, r *http.Request) (string, bool) {
	d := r.PathValue("domain")
	if validate.Domain(d) != nil {
		writeError(w, http.StatusNotFound, "no such site")
		return "", false
	}
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "scheduled scans are set on the server itself; choose this server in the header")
		return "", false
	}
	return d, true
}

func (s *Server) handleScanScheduleGet(w http.ResponseWriter, r *http.Request) {
	d, ok := s.scanSite(w, r)
	if !ok {
		return
	}
	scanMu.Lock()
	plan, has := s.scanPlans(r.Context())[d]
	res, ran := s.scanResults(r.Context())[d]
	scanMu.Unlock()
	if !has {
		plan = ScanPlan{Engine: "clamav", Every: "weekly", Day: "Sun", Time: "04:00"}
	}
	out := map[string]any{"domain": d, "schedule": plan}
	if ran {
		out["last"] = res
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleScanSchedulePut(w http.ResponseWriter, r *http.Request) {
	d, ok := s.scanSite(w, r)
	if !ok {
		return
	}
	var p ScanPlan
	if !decode(w, r, &p) {
		return
	}
	if err := p.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// The site must exist on this server.
	res, ok := s.callAgent(w, r, "site.list", nil)
	if !ok {
		return
	}
	var list struct {
		Sites []struct{ Domain string } `json:"sites"`
	}
	found := false
	if json.Unmarshal(res, &list) == nil {
		for _, x := range list.Sites {
			found = found || x.Domain == d
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	scanMu.Lock()
	plans := s.scanPlans(r.Context())
	if _, had := plans[d]; !had && len(plans) >= maxScanSites {
		scanMu.Unlock()
		writeError(w, http.StatusBadRequest, "too many scheduled scans")
		return
	}
	plans[d] = p
	err := s.saveScanMap(r.Context(), scanScheduleKey, plans)
	scanMu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := "off"
	if p.Enabled {
		state = p.Engine + " " + p.Every + " " + p.Day + " " + p.Time
	}
	s.audit(r.Context(), userFrom(r).Username, "scan.schedule", d, clientIP(r), "ok", state)
	writeJSON(w, http.StatusOK, map[string]any{"domain": d, "schedule": p})
}

// dueScans lists the sites whose scan is due at now and has not run since its time.
func dueScans(plans map[string]ScanPlan, results map[string]ScanResult, now time.Time) []string {
	var due []string
	for d, p := range plans {
		if !p.Enabled || p.validate() != nil || validate.Domain(d) != nil {
			continue
		}
		var hh, mm int
		if _, err := fmt.Sscanf(p.Time, "%d:%d", &hh, &mm); err != nil {
			continue
		}
		at := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
		if p.Every == "weekly" && now.Weekday() != scanDays[p.Day] {
			continue
		}
		if now.Before(at) || now.Sub(at) >= scanWindow {
			continue
		}
		if last, ok := results[d]; ok && last.At >= at.Unix() {
			continue
		}
		due = append(due, d)
	}
	sort.Strings(due)
	return due
}

// runScan scans one site and records the result.
func (s *Server) runScan(ctx context.Context, domain string, plan ScanPlan, now time.Time) ScanResult {
	actor := wire.Actor{User: "scheduler", Role: "operator", IP: ""}
	call := func(engine string) (json.RawMessage, error) {
		cctx, cancel := context.WithTimeout(ctx, 22*time.Minute)
		defer cancel()
		return s.cfg.Agent.Do(cctx, "site.scan", map[string]string{"domain": domain, "engine": engine}, actor, 0)
	}
	rec := ScanResult{At: now.Unix(), Engine: plan.Engine}
	res, err := call(plan.Engine)
	var re *agentclient.RemoteError
	if err != nil && plan.Engine == "clamav" && errors.As(err, &re) && re.Code == actions.CodeInvalidParams {
		// ClamAV is not installed or the server has too little free memory for it:
		// fall back to the built-in scanner rather than not scanning at all.
		rec.Note = "ClamAV was not used (" + re.Message + "); the built-in scanner ran instead."
		rec.Engine = "builtin"
		res, err = call("builtin")
	}
	if err != nil {
		if errors.As(err, &re) {
			rec.Error = re.Message
		} else {
			rec.Error = "the agent is not reachable"
		}
		return rec
	}
	var out struct {
		Engine   string        `json:"engine"`
		Findings []ScanFinding `json:"findings"`
		Clean    bool          `json:"clean"`
	}
	if json.Unmarshal(res, &out) != nil {
		rec.Error = "the scan answer could not be read"
		return rec
	}
	if out.Engine != "" {
		rec.Engine = out.Engine
	}
	rec.Count = len(out.Findings)
	rec.Clean = rec.Count == 0
	if len(out.Findings) > maxScanFindings {
		out.Findings = out.Findings[:maxScanFindings]
	}
	rec.Findings = out.Findings
	return rec
}

// scanTick runs every scan that is due, one after another.
func (s *Server) scanTick(ctx context.Context, now time.Time) {
	if s.cfg.Agent == nil {
		return
	}
	scanMu.Lock()
	plans, results := s.scanPlans(ctx), s.scanResults(ctx)
	scanMu.Unlock()
	for _, d := range dueScans(plans, results, now) {
		if ctx.Err() != nil {
			return
		}
		rec := s.runScan(ctx, d, plans[d], now)
		scanMu.Lock()
		all := s.scanResults(ctx)
		all[d] = rec
		// Forget results of sites that no longer have a plan.
		cur := s.scanPlans(ctx)
		for k := range all {
			if _, ok := cur[k]; !ok {
				delete(all, k)
			}
		}
		_ = s.saveScanMap(ctx, scanResultsKey, all)
		scanMu.Unlock()
		switch {
		case rec.Error != "":
			s.cfg.Log.Warn("scheduled scan failed", "site", d, "err", rec.Error)
			scanNotify(s, "scan.failed", d, "The scheduled malware scan of "+d+" failed: "+rec.Error)
		case rec.Count > 0:
			var paths []string
			for i, f := range rec.Findings {
				if i == 5 {
					break
				}
				paths = append(paths, f.Path)
			}
			text := fmt.Sprintf("The scheduled malware scan (%s) of %s found %d suspicious file(s): %s", rec.Engine, d, rec.Count, strings.Join(paths, ", "))
			if rec.Count > len(paths) {
				text += ", …"
			}
			scanNotify(s, "scan.found", d, text+". Open the site's Protection page in the panel.")
		}
	}
}

// ScanScheduler runs the scheduled scans until ctx ends. The plan is read
// every half minute, so a change on the page takes effect at once.
func (s *Server) ScanScheduler(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.scanTick(ctx, now)
		}
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/sites/{domain}/scan/schedule", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleScanScheduleGet)))
		mux.Handle("PUT /api/v1/sites/{domain}/scan/schedule", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleScanSchedulePut)))
	})
}
