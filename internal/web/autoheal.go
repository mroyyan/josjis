package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/store"
	"josjis/internal/wire"
)

// Auto-heal. An administrator may switch it on for single services. Once a
// minute the panel asks the agent whether each of those services is running;
// when one is stopped or failed it calls the agent's ordinary service.restart
// as the "scheduler" user with the operator role, at most three times in 15
// minutes with a growing pause, and then stops and sends an alert. It touches
// only the fixed list below (web server, PHP-FPM, databases, Redis, CrowdSec),
// changes no configuration, and writes every attempt to the audit log. It is
// off by default and per service.

const (
	healKey         = "autoheal.rules"
	healPausedKey   = "autoheal.paused"
	healMaxAttempts = 3
	healWindow      = 15 * time.Minute
	healEvery       = time.Minute
)

// healBackoff is the least pause before attempt n+1 (index n) after attempt n.
var healBackoff = [healMaxAttempts]time.Duration{0, 2 * time.Minute, 5 * time.Minute}

var (
	// healSettle is how long to wait after a restart before looking again.
	healSettle = 5 * time.Second
	// healNotify sends an alert; tests replace it.
	healNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }
)

var healActor = wire.Actor{User: "scheduler", Role: "operator"}

// healServices is the closed list of services auto-heal may ever restart,
// each with the component it belongs to. It is derived from the catalog:
// web servers, databases and Redis, PHP-FPM versions and CrowdSec.
func healServices() map[string]string {
	out := map[string]string{}
	for _, c := range actions.Catalog() {
		// MongoDB is left out: it is the heaviest component, and the usual
		// reason it stops on a small server is the kernel's out-of-memory
		// killer, which restarting it in a loop would only feed.
		if c.Service == "" || c.ID == "mongodb" {
			continue
		}
		switch {
		case c.Kind == actions.KindWebServer, c.Kind == actions.KindDatabase,
			c.Service == "crowdsec", strings.HasPrefix(c.Service, "php") && strings.HasSuffix(c.Service, "-fpm"):
			out[c.Service] = c.ID
		}
	}
	return out
}

// loadPaused returns the services an administrator put in maintenance: auto-heal leaves them alone until
// they are started again from the panel or resumed. Only names on the fixed list count.
func (s *Server) loadPaused(ctx context.Context) map[string]bool {
	var c healConfig
	if b, err := s.cfg.DB.GetSetting(ctx, healPausedKey); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	out := map[string]bool{}
	list := healServices()
	for k, v := range c.Services {
		if _, ok := list[k]; ok && v {
			out[k] = true
		}
	}
	return out
}

func (s *Server) savePaused(ctx context.Context, m map[string]bool) error {
	b, _ := json.Marshal(healConfig{Services: m})
	return s.cfg.DB.SetSetting(ctx, healPausedKey, b)
}

// healSetPaused puts a service in maintenance or takes it out; it reports whether anything changed.
func (s *Server) healSetPaused(ctx context.Context, name string, paused bool) (bool, error) {
	s.heal.pauseMu.Lock()
	defer s.heal.pauseMu.Unlock()
	m := s.loadPaused(ctx)
	if m[name] == paused {
		return false, nil
	}
	if paused {
		m[name] = true
	} else {
		delete(m, name)
	}
	return true, s.savePaused(ctx, m)
}

// healResumeAfterStart is called when a service was started or restarted from the panel: that ends its
// maintenance state.
func (s *Server) healResumeAfterStart(ctx context.Context, user, name string) {
	if _, ok := healServices()[name]; !ok {
		return
	}
	if changed, err := s.healSetPaused(ctx, name, false); err == nil && changed {
		s.audit(ctx, user, "autoheal.resume", name, "", "ok", "service started from the panel")
	}
}

type healConfig struct {
	Services map[string]bool `json:"services"`
}

func (s *Server) loadHeal(ctx context.Context) healConfig {
	c := healConfig{Services: map[string]bool{}}
	if b, err := s.cfg.DB.GetSetting(ctx, healKey); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if c.Services == nil {
		c.Services = map[string]bool{}
	}
	// Whatever is stored, only the fixed list can ever be acted on.
	list := healServices()
	for k, v := range c.Services {
		if _, ok := list[k]; !ok || !v {
			delete(c.Services, k)
		}
	}
	return c
}

// healSvc is what the scheduler remembers about one service.
type healSvc struct {
	state      string
	down       bool
	gaveUp     bool
	attempts   []time.Time
	lastResult string
}

type healState struct {
	tick    sync.Mutex // one pass at a time
	pauseMu sync.Mutex // serialises changes to the maintenance list
	mu      sync.Mutex
	svc     map[string]*healSvc
	// restarts remembers when each service was restarted, also after it came back, so a service that
	// keeps stopping cannot be restarted more than healMaxAttempts times in healWindow.
	restarts map[string][]time.Time
}

// recentRestarts returns how many restarts of the service fall inside the window, dropping older ones.
func (h *healState) recentRestarts(name string, now time.Time) int {
	if h.restarts == nil {
		h.restarts = map[string][]time.Time{}
	}
	kept := h.restarts[name][:0]
	for _, t := range h.restarts[name] {
		if now.Sub(t) < healWindow {
			kept = append(kept, t)
		}
	}
	h.restarts[name] = kept
	return len(kept)
}

func (h *healState) get(name string) *healSvc {
	if h.svc == nil {
		h.svc = map[string]*healSvc{}
	}
	if h.svc[name] == nil {
		h.svc[name] = &healSvc{}
	}
	return h.svc[name]
}

func (s *Server) healStatus(ctx context.Context, name string) string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(cctx, "service.status", map[string]string{"service": name}, healActor, 0)
	if err != nil {
		return "unknown"
	}
	var st struct {
		State string `json:"state"`
	}
	if json.Unmarshal(res, &st) != nil {
		return "unknown"
	}
	return st.State
}

func (s *Server) healInstalled(ctx context.Context) (map[string]bool, bool) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(cctx, "component.list", nil, healActor, 0)
	if err != nil {
		return nil, false
	}
	var out struct {
		Components []struct {
			ID        string `json:"id"`
			Installed bool   `json:"installed"`
		} `json:"components"`
	}
	if json.Unmarshal(res, &out) != nil {
		return nil, false
	}
	m := map[string]bool{}
	for _, c := range out.Components {
		if c.Installed {
			m[c.ID] = true
		}
	}
	return m, true
}

// healTick looks at every service that has auto-heal switched on.
func (s *Server) healTick(ctx context.Context, now time.Time) {
	if s.cfg.Agent == nil {
		return
	}
	s.heal.tick.Lock()
	defer s.heal.tick.Unlock()
	cfg := s.loadHeal(ctx)
	s.heal.mu.Lock()
	for k := range s.heal.svc { // a rule that was switched off starts over when it is switched on again
		if !cfg.Services[k] {
			delete(s.heal.svc, k)
			delete(s.heal.restarts, k)
		}
	}
	s.heal.mu.Unlock()
	if len(cfg.Services) == 0 {
		return
	}
	// A package install or removal is in flight: services are stopped and started on purpose.
	if s.jobs.busy() {
		return
	}
	paused := s.loadPaused(ctx)
	installed, ok := s.healInstalled(ctx)
	if !ok {
		return
	}
	list := healServices()
	names := make([]string, 0, len(cfg.Services))
	for n := range cfg.Services {
		if paused[n] {
			s.heal.mu.Lock()
			delete(s.heal.svc, n) // resuming starts over
			delete(s.heal.restarts, n)
			s.heal.mu.Unlock()
			continue
		}
		if installed[list[n]] {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if ctx.Err() != nil {
			return
		}
		if s.jobs.busy() {
			return
		}
		s.healOne(ctx, n, now)
	}
}

func (s *Server) healOne(ctx context.Context, name string, now time.Time) {
	state := s.healStatus(ctx, name)
	s.heal.mu.Lock()
	st := s.heal.get(name)
	st.state = state
	s.heal.mu.Unlock()

	switch state {
	case "active":
		s.heal.mu.Lock()
		was, tried := st.down, len(st.attempts) > 0
		*st = healSvc{state: "active"}
		s.heal.mu.Unlock()
		if was && tried {
			healNotify(s, "service.healed", name, fmt.Sprintf("%s was down and is running again after auto-heal restarted it.", name))
		} else if was {
			healNotify(s, "service.healed", name, fmt.Sprintf("%s is running again.", name))
		}
		return
	case "failed", "inactive":
	default: // activating, deactivating, unknown: not a verdict
		return
	}

	s.heal.mu.Lock()
	first := !st.down
	st.down = true
	gaveUp := st.gaveUp
	kept := st.attempts[:0]
	for _, t := range st.attempts {
		if now.Sub(t) < healWindow {
			kept = append(kept, t)
		}
	}
	st.attempts = kept
	n := len(st.attempts)
	var last time.Time
	if n > 0 {
		last = st.attempts[n-1]
	}
	s.heal.mu.Unlock()

	if first {
		healNotify(s, "service.down", name, fmt.Sprintf("%s is %s. Auto-heal will try to restart it (up to %d times).", name, state, healMaxAttempts))
	}
	if gaveUp {
		return
	}
	if n >= healMaxAttempts {
		s.healGiveUp(ctx, name, st, now)
		return
	}
	if n > 0 && now.Sub(last) < healBackoff[n] {
		return
	}

	s.heal.mu.Lock()
	recent := s.heal.recentRestarts(name, now)
	s.heal.mu.Unlock()
	if recent >= healMaxAttempts { // it keeps stopping again after every restart
		s.healGiveUp(ctx, name, st, now)
		return
	}

	// The restart is the agent's own service.restart, nothing else.
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	_, err := s.cfg.Agent.Do(cctx, "service.restart", map[string]string{"service": name}, healActor, 0)
	cancel()
	result := "ok"
	if err != nil {
		result = "failed"
	}
	s.heal.mu.Lock()
	st.attempts = append(st.attempts, now)
	if s.heal.restarts == nil {
		s.heal.restarts = map[string][]time.Time{}
	}
	s.heal.restarts[name] = append(s.heal.restarts[name], now)
	n = len(st.attempts)
	st.lastResult = result
	s.heal.mu.Unlock()
	s.audit(ctx, healActor.User, "autoheal.restart", name, "", result, fmt.Sprintf("attempt %d of %d, found %s", n, healMaxAttempts, state))

	if err == nil {
		if healSettle > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(healSettle):
			}
		}
		if s.healStatus(ctx, name) == "active" {
			s.heal.mu.Lock()
			delete(s.heal.svc, name)
			s.heal.mu.Unlock()
			healNotify(s, "service.healed", name, fmt.Sprintf("%s was down and is running again after auto-heal restarted it (attempt %d).", name, n))
			return
		}
	}
	if n >= healMaxAttempts {
		s.healGiveUp(ctx, name, st, now)
	}
}

func (s *Server) healGiveUp(ctx context.Context, name string, st *healSvc, now time.Time) {
	s.heal.mu.Lock()
	already := st.gaveUp
	st.gaveUp = true
	s.heal.mu.Unlock()
	if already {
		return
	}
	s.audit(ctx, healActor.User, "autoheal.giveup", name, "", "failed", fmt.Sprintf("%d attempts did not bring it back", healMaxAttempts))
	healNotify(s, "service.heal_failed", name, fmt.Sprintf("%s is still down after %d automatic restarts. Auto-heal has stopped for it; look at the service and its logs.", name, healMaxAttempts))
}

// AutoHeal runs the checks until ctx ends. It does nothing while no rule is on.
func (s *Server) AutoHeal(ctx context.Context) {
	t := time.NewTicker(healEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.healTick(ctx, now)
		}
	}
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/autoheal", s.authed(store.RoleOperator, http.HandlerFunc(s.handleHealGet)))
		mux.Handle("PUT /api/v1/autoheal", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleHealSet)))
		mux.Handle("PUT /api/v1/autoheal/pause", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleHealPause)))
	})
}

type healRow struct {
	Service     string `json:"service"`
	Component   string `json:"component"`
	Installed   bool   `json:"installed"`
	Enabled     bool   `json:"enabled"`
	Paused      bool   `json:"paused"`
	State       string `json:"state,omitempty"`
	Down        bool   `json:"down"`
	GaveUp      bool   `json:"gave_up"`
	Attempts    int    `json:"attempts"`
	LastAttempt int64  `json:"last_attempt,omitempty"`
	LastResult  string `json:"last_result,omitempty"`
}

func (s *Server) handleHealGet(w http.ResponseWriter, r *http.Request) {
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "auto-heal runs on the panel's own server; choose this server in the header")
		return
	}
	res, ok := s.callAgent(w, r, "component.list", nil)
	if !ok {
		return
	}
	var have struct {
		Components []struct {
			ID        string `json:"id"`
			Installed bool   `json:"installed"`
		} `json:"components"`
	}
	if json.Unmarshal(res, &have) != nil {
		writeError(w, http.StatusBadGateway, "unexpected answer from the agent")
		return
	}
	inst := map[string]bool{}
	for _, c := range have.Components {
		inst[c.ID] = c.Installed
	}
	cfg := s.loadHeal(r.Context())
	list := healServices()
	names := make([]string, 0, len(list))
	for n := range list {
		names = append(names, n)
	}
	sort.Strings(names)
	paused := s.loadPaused(r.Context())
	rows := []healRow{}
	s.heal.mu.Lock()
	for _, n := range names {
		row := healRow{Service: n, Component: list[n], Installed: inst[list[n]], Enabled: cfg.Services[n], Paused: paused[n]}
		if st := s.heal.svc[n]; st != nil {
			row.State, row.Down, row.GaveUp, row.Attempts, row.LastResult = st.state, st.down, st.gaveUp, len(st.attempts), st.lastResult
			if len(st.attempts) > 0 {
				row.LastAttempt = st.attempts[len(st.attempts)-1].Unix()
			}
		}
		rows = append(rows, row)
	}
	s.heal.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"services": rows, "max_attempts": healMaxAttempts, "window_minutes": int(healWindow / time.Minute), "job_running": s.jobs.busy()})
}

func (s *Server) handleHealSet(w http.ResponseWriter, r *http.Request) {
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "auto-heal runs on the panel's own server; choose this server in the header")
		return
	}
	var req healConfig
	if !decode(w, r, &req) {
		return
	}
	list := healServices()
	clean := healConfig{Services: map[string]bool{}}
	var on []string
	for k, v := range req.Services {
		if _, ok := list[k]; !ok {
			writeError(w, http.StatusBadRequest, "unknown service")
			return
		}
		if v {
			clean.Services[k] = true
			on = append(on, k)
		}
	}
	sort.Strings(on)
	b, _ := json.Marshal(clean)
	if err := s.cfg.DB.SetSetting(r.Context(), healKey, b); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "autoheal.set", "", clientIP(r), "ok", strings.Join(on, ","))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "enabled": on})
}

// handleHealPause puts one service in maintenance (auto-heal skips it) or resumes it.
func (s *Server) handleHealPause(w http.ResponseWriter, r *http.Request) {
	if s.selectedServer(r) != "" {
		writeError(w, http.StatusConflict, "auto-heal runs on the panel's own server; choose this server in the header")
		return
	}
	var req struct {
		Service string `json:"service"`
		Paused  bool   `json:"paused"`
	}
	if !decode(w, r, &req) {
		return
	}
	if _, ok := healServices()[req.Service]; !ok {
		writeError(w, http.StatusBadRequest, "unknown service")
		return
	}
	if _, err := s.healSetPaused(r.Context(), req.Service, req.Paused); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	action := "autoheal.resume"
	if req.Paused {
		action = "autoheal.pause"
	}
	s.audit(r.Context(), userFrom(r).Username, action, req.Service, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": req.Service, "paused": req.Paused})
}
