package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"josjis/internal/ratelimit"
	"josjis/internal/store"
	"josjis/internal/uptime"
	"josjis/internal/wire"
)

// Uptime monitoring. Monitors (an HTTP(S) check, a TCP check or a ping of one
// of this server's sites or of a public host name) are run by a scheduler in the
// panel, which keeps the last 100 checks and 90 days of daily results in the
// panel's settings. A monitor that fails twice in a row is down and sends
// monitor.down; its first success after that sends monitor.up. The checks are
// made by internal/uptime, which refuses every non-public address.
// The optional public status page is in uptime_status.go.

const (
	uptimeConfigKey = "uptime.config"
	uptimeStateKey  = "uptime.state"
	// A manual check of the same monitor is allowed this often.
	uptimeManualGap = 10 * time.Second
	uptimeWorkers   = 4
)

// uptimeRuntime is the part of Server that belongs to this feature.
type uptimeRuntime struct {
	mu sync.Mutex
	// check runs one check; nil uses the real, SSRF-safe checker. Tests replace it.
	check func(ctx context.Context, t uptime.Target) uptime.Result
	real  uptime.Checker
	// pingAvail says whether this system lets the panel send ICMP echo requests;
	// nil uses uptime.PingAvailable. Tests replace it.
	pingAvail func() error

	limOnce sync.Once
	lim     *ratelimit.Limiter // public status page requests per address

	cacheAt   time.Time
	cacheHTML []byte
	cacheJSON []byte
}

// uptimeNotify sends an alert; tests replace it.
var uptimeNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }

func (s *Server) uptimeRun(ctx context.Context, t uptime.Target) uptime.Result {
	if s.uptime.check != nil {
		return s.uptime.check(ctx, t)
	}
	return s.uptime.real.Check(ctx, t)
}

func (s *Server) uptimePingAvailable() bool {
	if s.uptime.pingAvail != nil {
		return s.uptime.pingAvail() == nil
	}
	return uptime.PingAvailable() == nil
}

func (s *Server) loadUptime(ctx context.Context) (uptime.Config, uptime.State) {
	var cfg uptime.Config
	st := uptime.State{}
	if b, err := s.cfg.DB.GetSetting(ctx, uptimeConfigKey); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &cfg)
	}
	if b, err := s.cfg.DB.GetSetting(ctx, uptimeStateKey); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &st)
	}
	if st == nil {
		st = uptime.State{}
	}
	return cfg, st
}

func (s *Server) saveUptimeConfig(ctx context.Context, cfg uptime.Config) error {
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	s.uptime.cacheAt = time.Time{}
	return s.cfg.DB.SetSetting(ctx, uptimeConfigKey, b)
}

func (s *Server) saveUptimeState(ctx context.Context, cfg uptime.Config, st uptime.State) error {
	// History of removed monitors goes with them.
	keep := map[string]bool{}
	for _, m := range cfg.Monitors {
		keep[m.ID] = true
	}
	for id := range st {
		if !keep[id] {
			delete(st, id)
		}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	s.uptime.cacheAt = time.Time{}
	return s.cfg.DB.SetSetting(ctx, uptimeStateKey, b)
}

func newUptimeID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// ---- Scheduler ----------------------------------------------------------------

type uptimeOutcome struct {
	m    uptime.Monitor
	res  uptime.Result
	note string // set instead of a result when the check was not made
}

// siteHosts lists the host names (domains and aliases) of this server's sites.
func (s *Server) siteHosts(ctx context.Context) (map[string]bool, bool) {
	if s.cfg.Agent == nil {
		return nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(cctx, "site.list", nil, wire.Actor{User: "monitor", Role: "viewer"}, 0)
	if err != nil {
		return nil, false
	}
	return parseSiteHosts(res)
}

func parseSiteHosts(res json.RawMessage) (map[string]bool, bool) {
	var list struct {
		Sites []struct {
			Domain  string   `json:"domain"`
			Aliases []string `json:"aliases"`
		} `json:"sites"`
	}
	if json.Unmarshal(res, &list) != nil {
		return nil, false
	}
	out := map[string]bool{}
	for _, x := range list.Sites {
		out[x.Domain] = true
		for _, a := range x.Aliases {
			out[a] = true
		}
	}
	return out, true
}

// uptimeTick runs every check that is due, a few at a time, and records the results.
func (s *Server) uptimeTick(ctx context.Context, now time.Time) {
	s.uptime.mu.Lock()
	cfg, st := s.loadUptime(ctx)
	s.uptime.mu.Unlock()
	due := uptime.Due(cfg, st, now)
	if len(due) == 0 {
		return
	}
	var sites map[string]bool
	sitesOK := false
	for _, m := range due {
		if m.Source == "site" {
			sites, sitesOK = s.siteHosts(ctx)
			break
		}
	}
	outs := make([]uptimeOutcome, len(due))
	var wg sync.WaitGroup
	sem := make(chan struct{}, uptimeWorkers)
	for i, m := range due {
		outs[i].m = m
		if m.Source == "site" {
			if !sitesOK {
				// The agent could not say which sites exist; that is not a site being down.
				outs[i].note = "the list of sites could not be read; the check was skipped"
				continue
			}
			if !sites[m.Host] {
				outs[i].note = "this site is not on this server (any more); the check was skipped"
				continue
			}
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, m uptime.Monitor) {
			defer wg.Done()
			defer func() { <-sem }()
			outs[i].res = s.uptimeRun(ctx, m.Target())
		}(i, m)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	s.uptimeApply(ctx, now, outs)
}

type uptimeAlert struct{ event, subject, text string }

// uptimeApply stores the outcomes and sends the alerts they cause.
func (s *Server) uptimeApply(ctx context.Context, now time.Time, outs []uptimeOutcome) []uptime.Check {
	var alerts []uptimeAlert
	var recorded []uptime.Check
	s.uptime.mu.Lock()
	cfg, st := s.loadUptime(ctx)
	for _, o := range outs {
		var cur *uptime.Monitor
		for i := range cfg.Monitors {
			if cfg.Monitors[i].ID == o.m.ID {
				cur = &cfg.Monitors[i]
			}
		}
		// A monitor that was removed or pointed elsewhere while its check ran gets nothing.
		if cur == nil || cur.Host != o.m.Host || cur.Type != o.m.Type || cur.Port != o.m.Port || cur.Scheme != o.m.Scheme || cur.Direct != o.m.Direct || cur.Path != o.m.Path {
			continue
		}
		ms := st[cur.ID]
		if ms == nil {
			ms = &uptime.MonState{}
			st[cur.ID] = ms
		}
		// A ping that this system does not allow says nothing about the target:
		// it is a note on the monitor, never a failed check (and never an alert).
		if o.note == "" && o.res.Unavailable {
			o.note = uptime.ErrPingUnavailable
		}
		if o.note != "" {
			ms.Note, ms.LastRun = o.note, now.Unix()
			continue
		}
		since := ms.Since
		switch ms.Record(now, o.res) {
		case "down":
			alerts = append(alerts, uptimeAlert{"monitor.down", cur.ID, fmt.Sprintf("Monitor %q (%s) is down: %s.", cur.Name, uptimeTargetText(*cur), o.res.Err)})
		case "up":
			alerts = append(alerts, uptimeAlert{"monitor.up", cur.ID, fmt.Sprintf("Monitor %q (%s) is up again after %s.", cur.Name, uptimeTargetText(*cur), uptimeDuration(now.Unix()-since))})
		}
		recorded = append(recorded, ms.Checks[len(ms.Checks)-1])
	}
	if err := s.saveUptimeState(ctx, cfg, st); err != nil {
		s.cfg.Log.Warn("uptime: results not stored", "err", err)
	}
	s.uptime.mu.Unlock()
	for _, a := range alerts {
		uptimeNotify(s, a.event, a.subject, a.text)
	}
	return recorded
}

func uptimeTargetText(m uptime.Monitor) string {
	switch m.Type {
	case "tcp":
		return fmt.Sprintf("tcp %s:%d", m.Host, m.Port)
	case "ping":
		return "ping " + m.Host
	}
	p := ""
	if m.Port != 0 {
		p = fmt.Sprintf(":%d", m.Port)
	}
	return m.Scheme + "://" + m.Host + p + m.Path
}

func uptimeDuration(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f h", d.Hours())
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// UptimeScheduler runs the monitors until ctx ends. The plan is read at every
// tick, so a change on the page takes effect at once.
func (s *Server) UptimeScheduler(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.uptimeTick(ctx, now)
		}
	}
}

// ---- API ----------------------------------------------------------------------

type uptimeMonitorView struct {
	uptime.Monitor
	Status  string            `json:"status"` // up, down, unknown or paused
	Since   int64             `json:"since,omitempty"`
	LastRun int64             `json:"last_run,omitempty"`
	LastMs  int64             `json:"last_ms,omitempty"`
	Note    string            `json:"note,omitempty"`
	Uptime  float64           `json:"uptime"` // percent over 90 days, -1 without data
	Days    []uptime.DayPoint `json:"days"`
	Checks  []uptime.Check    `json:"checks"`
}

func (s *Server) uptimeLocal(w http.ResponseWriter, r *http.Request) bool {
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "uptime monitoring is set on the server itself; choose this server in the header")
		return false
	}
	return true
}

func (s *Server) handleUptimeGet(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	s.uptime.mu.Lock()
	cfg, st := s.loadUptime(r.Context())
	s.uptime.mu.Unlock()
	now := s.cfg.DB.Now()
	mons := make([]uptimeMonitorView, 0, len(cfg.Monitors))
	for _, m := range cfg.Monitors {
		v := uptimeMonitorView{Monitor: m, Status: "unknown", Uptime: -1, Days: (&uptime.MonState{}).Series(now), Checks: []uptime.Check{}}
		if ms := st[m.ID]; ms != nil {
			if ms.Status != "" {
				v.Status = ms.Status
			}
			v.Since, v.LastRun, v.Note, v.Uptime, v.Days = ms.Since, ms.LastRun, ms.Note, ms.Uptime(now), ms.Series(now)
			if len(ms.Checks) > 0 {
				v.LastMs = ms.Checks[len(ms.Checks)-1].Ms
				v.Checks = ms.Checks
			}
		}
		if !m.Enabled {
			v.Status = "paused"
		}
		mons = append(mons, v)
	}
	if cfg.Incidents == nil {
		cfg.Incidents = []uptime.Incident{}
	}
	page := cfg.Page
	if page.Title == "" {
		page.Title = "Service status"
	}
	writeNoStore(w, map[string]any{
		"monitors": mons, "page": page, "incidents": cfg.Incidents, "status_path": "/status",
		"limits": map[string]int{"monitors": uptime.MaxMonitors, "incidents": uptime.MaxIncidents},
		"ping":   uptimePingInfo(s.uptimePingAvailable()),
	})
}

func uptimePingInfo(ok bool) map[string]any {
	out := map[string]any{"available": ok, "count": uptime.PingCount}
	if !ok {
		out["reason"] = uptime.ErrPingUnavailable
	}
	return out
}

// checkPingAllowed refuses a new ping monitor on a system where the panel cannot ping.
func (s *Server) checkPingAllowed(w http.ResponseWriter, m uptime.Monitor) bool {
	if m.Type != "ping" || s.uptimePingAvailable() {
		return true
	}
	writeError(w, http.StatusBadRequest, uptime.ErrPingUnavailable+"; see docs/uptime.md")
	return false
}

func writeNoStore(w http.ResponseWriter, v any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}

// checkSiteSource refuses a "site" monitor whose host is not a site of this server.
func (s *Server) checkSiteSource(w http.ResponseWriter, r *http.Request, m uptime.Monitor) bool {
	if m.Source != "site" {
		return true
	}
	res, ok := s.callAgent(w, r, "site.list", nil)
	if !ok {
		return false
	}
	hosts, ok := parseSiteHosts(res)
	if !ok || !hosts[m.Host] {
		writeError(w, http.StatusBadRequest, "that is not a site of this server; choose \"a public host name\" for other hosts")
		return false
	}
	return true
}

func (s *Server) handleUptimeMonitorAdd(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	var m uptime.Monitor
	if !decode(w, r, &m) {
		return
	}
	m.ID = ""
	if err := m.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.checkSiteSource(w, r, m) || !s.checkPingAllowed(w, m) {
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, _ := s.loadUptime(r.Context())
	if len(cfg.Monitors) >= uptime.MaxMonitors {
		writeError(w, http.StatusBadRequest, "too many monitors")
		return
	}
	for {
		m.ID = newUptimeID("m")
		clash := false
		for _, x := range cfg.Monitors {
			clash = clash || x.ID == m.ID
		}
		if !clash {
			break
		}
	}
	cfg.Monitors = append(cfg.Monitors, m)
	if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "uptime.monitor.add", m.ID, clientIP(r), "ok", m.Type+" "+uptimeTargetText(m))
	writeJSON(w, http.StatusOK, map[string]any{"monitor": m})
}

func (s *Server) handleUptimeMonitorPut(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	id := r.PathValue("id")
	if !uptime.ValidID(id) {
		writeError(w, http.StatusNotFound, "no such monitor")
		return
	}
	var m uptime.Monitor
	if !decode(w, r, &m) {
		return
	}
	m.ID = id
	if err := m.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.checkSiteSource(w, r, m) {
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, st := s.loadUptime(r.Context())
	idx := -1
	for i := range cfg.Monitors {
		if cfg.Monitors[i].ID == id {
			idx = i
		}
	}
	if idx < 0 {
		writeError(w, http.StatusNotFound, "no such monitor")
		return
	}
	old := cfg.Monitors[idx]
	// A monitor that already pings can still be renamed or paused when ping is
	// not possible (it then only shows a note); turning one into a ping cannot.
	if old.Type != "ping" && !s.checkPingAllowed(w, m) {
		return
	}
	cfg.Monitors[idx] = m
	// History of another target would be misleading: start over.
	if old.Host != m.Host || old.Type != m.Type || old.Port != m.Port || old.Scheme != m.Scheme || old.Path != m.Path {
		delete(st, id)
		if err := s.saveUptimeState(r.Context(), cfg, st); err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "uptime.monitor.change", id, clientIP(r), "ok", m.Type+" "+uptimeTargetText(m))
	writeJSON(w, http.StatusOK, map[string]any{"monitor": m})
}

func (s *Server) handleUptimeMonitorDelete(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	id := r.PathValue("id")
	if !uptime.ValidID(id) {
		writeError(w, http.StatusNotFound, "no such monitor")
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, st := s.loadUptime(r.Context())
	kept := cfg.Monitors[:0:0]
	for _, m := range cfg.Monitors {
		if m.ID != id {
			kept = append(kept, m)
		}
	}
	if len(kept) == len(cfg.Monitors) {
		writeError(w, http.StatusNotFound, "no such monitor")
		return
	}
	cfg.Monitors = kept
	if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	_ = s.saveUptimeState(r.Context(), cfg, st)
	s.audit(r.Context(), userFrom(r).Username, "uptime.monitor.delete", id, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleUptimeCheckNow(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	id := r.PathValue("id")
	if !uptime.ValidID(id) {
		writeError(w, http.StatusNotFound, "no such monitor")
		return
	}
	s.uptime.mu.Lock()
	cfg, st := s.loadUptime(r.Context())
	var m *uptime.Monitor
	for i := range cfg.Monitors {
		if cfg.Monitors[i].ID == id {
			m = &cfg.Monitors[i]
		}
	}
	now := s.cfg.DB.Now()
	tooSoon := m != nil && st[id] != nil && now.Unix()-st[id].LastRun < int64(uptimeManualGap/time.Second)
	s.uptime.mu.Unlock()
	if m == nil {
		writeError(w, http.StatusNotFound, "no such monitor")
		return
	}
	if tooSoon {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "this monitor was just checked; wait a few seconds")
		return
	}
	out := uptimeOutcome{m: *m}
	if m.Source == "site" {
		res, ok := s.callAgent(w, r, "site.list", nil)
		if !ok {
			return
		}
		if hosts, ok := parseSiteHosts(res); !ok || !hosts[m.Host] {
			out.note = "this site is not on this server (any more); the check was skipped"
		}
	}
	if out.note == "" {
		out.res = s.uptimeRun(r.Context(), m.Target())
		if out.res.Unavailable {
			out.note = uptime.ErrPingUnavailable
		}
	}
	rec := s.uptimeApply(r.Context(), now, []uptimeOutcome{out})
	s.audit(r.Context(), userFrom(r).Username, "uptime.monitor.check", id, clientIP(r), "ok", "")
	resp := map[string]any{"id": id}
	if out.note != "" {
		resp["note"] = out.note
	} else if len(rec) > 0 {
		resp["check"] = rec[0]
	}
	writeNoStore(w, resp)
}

func (s *Server) handleUptimePagePut(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	var p uptime.StatusPage
	if !decode(w, r, &p) {
		return
	}
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A public status page is an exposure: switching it on (or saving it on) needs a fresh second factor.
	if p.Enabled && !s.needReauth(w, r) {
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, _ := s.loadUptime(r.Context())
	cfg.Page = p
	if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := "off"
	if p.Enabled {
		state = "on"
	}
	s.audit(r.Context(), userFrom(r).Username, "uptime.page", "status", clientIP(r), "ok", state)
	writeJSON(w, http.StatusOK, map[string]any{"page": p})
}

func (s *Server) handleIncidentAdd(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	var in uptime.Incident
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, _ := s.loadUptime(r.Context())
	if len(cfg.Incidents) >= uptime.MaxIncidents {
		writeError(w, http.StatusBadRequest, "too many incident notes; delete old ones")
		return
	}
	now := s.cfg.DB.Now().Unix()
	in.ID, in.Created, in.Updated, in.Resolved = newUptimeID("i"), now, now, 0
	if in.Status == "resolved" {
		in.Resolved = now
	}
	cfg.Incidents = append([]uptime.Incident{in}, cfg.Incidents...)
	if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "uptime.incident.add", in.ID, clientIP(r), "ok", in.Status)
	writeJSON(w, http.StatusOK, map[string]any{"incident": in})
}

func (s *Server) handleIncidentPut(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	id := r.PathValue("id")
	if !uptime.ValidIncidentID(id) {
		writeError(w, http.StatusNotFound, "no such incident")
		return
	}
	var in uptime.Incident
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, _ := s.loadUptime(r.Context())
	for i := range cfg.Incidents {
		if cfg.Incidents[i].ID != id {
			continue
		}
		cur := &cfg.Incidents[i]
		now := s.cfg.DB.Now().Unix()
		cur.Title, cur.Body, cur.Status, cur.Updated = in.Title, in.Body, in.Status, now
		switch {
		case in.Status == "resolved" && cur.Resolved == 0:
			cur.Resolved = now
		case in.Status != "resolved":
			cur.Resolved = 0
		}
		if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		s.audit(r.Context(), userFrom(r).Username, "uptime.incident.change", id, clientIP(r), "ok", cur.Status)
		writeJSON(w, http.StatusOK, map[string]any{"incident": *cur})
		return
	}
	writeError(w, http.StatusNotFound, "no such incident")
}

func (s *Server) handleIncidentDelete(w http.ResponseWriter, r *http.Request) {
	if !s.uptimeLocal(w, r) {
		return
	}
	id := r.PathValue("id")
	if !uptime.ValidIncidentID(id) {
		writeError(w, http.StatusNotFound, "no such incident")
		return
	}
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	cfg, _ := s.loadUptime(r.Context())
	kept := make([]uptime.Incident, 0, len(cfg.Incidents))
	for _, i := range cfg.Incidents {
		if i.ID != id {
			kept = append(kept, i)
		}
	}
	if len(kept) == len(cfg.Incidents) {
		writeError(w, http.StatusNotFound, "no such incident")
		return
	}
	cfg.Incidents = kept
	if err := s.saveUptimeConfig(r.Context(), cfg); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "uptime.incident.delete", id, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("GET /uptime", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "uptime.html") })
		mux.Handle("GET /api/v1/uptime", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleUptimeGet)))
		mux.Handle("POST /api/v1/uptime/monitors", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUptimeMonitorAdd)))
		mux.Handle("PUT /api/v1/uptime/monitors/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUptimeMonitorPut)))
		mux.Handle("DELETE /api/v1/uptime/monitors/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUptimeMonitorDelete)))
		mux.Handle("POST /api/v1/uptime/monitors/{id}/check", s.authed(store.RoleOperator, http.HandlerFunc(s.handleUptimeCheckNow)))
		mux.Handle("PUT /api/v1/uptime/page", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUptimePagePut)))
		mux.Handle("POST /api/v1/uptime/incidents", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleIncidentAdd)))
		mux.Handle("PUT /api/v1/uptime/incidents/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleIncidentPut)))
		mux.Handle("DELETE /api/v1/uptime/incidents/{id}", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleIncidentDelete)))
		// The public status page: no sign-in, off unless an administrator turns it on.
		mux.HandleFunc("GET /status", s.handleStatusPage)
		mux.HandleFunc("GET /status.json", s.handleStatusJSON)
	})
}
