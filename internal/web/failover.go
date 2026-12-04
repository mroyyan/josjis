package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"

	"josjis/internal/store"
	"josjis/internal/wire"
)

// Assisted failover for the PostgreSQL replica. Nothing here promotes by
// itself: two primaries would diverge, and a closed list of actions cannot
// power a machine off. What it does is look at the primary from several places,
// say plainly when it believes the primary is gone, and make the one
// promotion a deliberate, fenced step: refused while anything still answers as
// the old primary, and confirmed by a person who says it is off.
//
// The places it looks from: the replica's own server (its walreceiver and a TCP
// probe of the primary's PostgreSQL port), this panel's server (the same probe)
// and the primary's own agent through its relay (is the host up, is PostgreSQL
// running, does it say it is a primary).

const (
	failoverPlanKey  = "repl.failover.plan"
	failoverStateKey = "repl.failover.state"
	// The primary must look gone, from every place, for this long before an alert.
	failoverConfirm = 2 * time.Minute
	failoverTick    = 30 * time.Second
)

// FailoverPlan says which two servers to watch.
type FailoverPlan struct {
	Enabled     bool   `json:"enabled"`      // watch and alert
	Primary     string `json:"primary"`      // "local" or a registered server's name
	Replica     string `json:"replica"`      // "local" or a registered server's name
	PrimaryAddr string `json:"primary_addr"` // the primary's private address, as the replica reaches it
}

// FailoverState is what the watcher remembers between checks.
type FailoverState struct {
	DownSince int64 `json:"down_since,omitempty"` // first check of the current run of "down"
	Notified  bool  `json:"notified,omitempty"`
	Promoted  int64 `json:"promoted_at,omitempty"`
}

// ProbeResult is one TCP probe of the primary's PostgreSQL port.
type ProbeResult struct {
	From      string `json:"from"`
	Answered  bool   `json:"answered"`
	Reason    string `json:"reason,omitempty"` // refused, timeout, unreachable
	Error     string `json:"error,omitempty"`  // the probe itself could not run
	Attempted bool   `json:"attempted"`
}

// NodeStatus is one server's pgrepl.status, or why there is none.
type NodeStatus struct {
	Name          string `json:"name"`
	AgentAnswers  bool   `json:"agent_answers"`
	Installed     bool   `json:"installed"`
	Running       bool   `json:"running"`
	Role          string `json:"role"`
	Receiver      string `json:"receiver,omitempty"`
	BacklogBytes  *int64 `json:"backlog_bytes,omitempty"`
	LastChangeSec *int   `json:"last_change_seconds,omitempty"`
	Replicas      int    `json:"replicas,omitempty"`
}

// Evidence is everything one check saw.
type Evidence struct {
	At           int64       `json:"at"`
	Primary      NodeStatus  `json:"primary"`
	Replica      NodeStatus  `json:"replica"`
	ReplicaProbe ProbeResult `json:"replica_probe"`
	PanelProbe   ProbeResult `json:"panel_probe"`
	// SameHost is true when the panel runs on the replica's server, so the two probes are one vantage point.
	SameHost bool `json:"same_host"`
}

// Assessment is what the evidence adds up to.
type Assessment struct {
	Verdict    string   `json:"verdict"` // healthy, suspect, down, unknown
	Summary    string   `json:"summary"`
	CanPromote bool     `json:"can_promote"`
	Blockers   []string `json:"blockers"`
	Notes      []string `json:"notes"`
}

var (
	failoverMu sync.Mutex
	// panelDial is the panel server's own probe; tests replace it.
	panelDial = func(ctx context.Context, addr string) error {
		d := net.Dialer{Timeout: 3 * time.Second}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		return c.Close()
	}
	failoverNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }
	failoverActor  = wire.Actor{User: "monitor", Role: "operator"}
)

func privateV4Addr(s string) error {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.String() != s || (!a.IsPrivate() && !a.IsLoopback()) {
		return errors.New("use a private IPv4 address such as 10.0.0.2")
	}
	return nil
}

func (p FailoverPlan) validate() error {
	if p.Primary == "" || p.Replica == "" || p.Primary == p.Replica {
		return errors.New("choose two different servers")
	}
	return privateV4Addr(p.PrimaryAddr)
}

// assessFailover turns evidence into a verdict. It is a pure function so every
// combination can be tested.
//
//	healthy  the replica receives from the primary
//	down     nothing answers as the primary from any place we can look, and the
//	         replica is not receiving: safe to consider promoting
//	suspect  the signs disagree (for example the replica lost the primary but it
//	         still answers): never promote
//	unknown  the replica itself cannot be asked
func assessFailover(ev Evidence) Assessment {
	a := Assessment{Blockers: []string{}, Notes: []string{}}
	block := func(s string) { a.Blockers = append(a.Blockers, s) }
	if !ev.Replica.AgentAnswers {
		a.Verdict, a.Summary = "unknown", "The replica's server does not answer, so nothing can be checked or promoted."
		block("the replica's server does not answer")
		return a
	}
	if ev.Replica.Role != "replica" {
		a.Verdict, a.Summary = "unknown", "The server chosen as the replica is not a replica ("+ev.Replica.Role+")."
		block("that server is not a replica: it is " + ev.Replica.Role)
		return a
	}
	streaming := ev.Replica.Receiver == "streaming"
	// Anything that still answers as the old primary.
	if ev.ReplicaProbe.Answered {
		block("the primary's PostgreSQL port still answers from the replica's server")
	}
	if ev.PanelProbe.Answered {
		block("the primary's PostgreSQL port still answers from the panel's server")
	}
	if ev.Primary.AgentAnswers && ev.Primary.Running && ev.Primary.Role == "primary" {
		block("the primary's own agent answers and PostgreSQL there is running as a primary")
	}
	if streaming {
		block("the replica is still receiving from the primary")
	}
	answering := len(a.Blockers) > 0
	switch {
	case !answering:
		a.Verdict = "down"
		a.CanPromote = true
		a.Summary = "The primary does not answer from any place we can look, and the replica is not receiving from it."
	case streaming && !ev.ReplicaProbe.Answered && !ev.PanelProbe.Answered && !(ev.Primary.AgentAnswers && ev.Primary.Running):
		a.Verdict, a.Summary = "suspect", "The replica says it receives from the primary but the probes disagree; look again in a moment."
	case streaming:
		a.Verdict, a.Summary = "healthy", "The replica is receiving from the primary."
	default:
		a.Verdict, a.Summary = "suspect", "The replica is not receiving from the primary, but the primary still answers. Do not promote: this looks like a replication or network problem, not a lost primary."
	}
	if a.Verdict == "healthy" {
		// Not a failure: nothing to block.
		a.Blockers = []string{"the primary is healthy"}
	}
	if a.CanPromote {
		if !ev.Primary.AgentAnswers {
			a.Notes = append(a.Notes, "The primary's agent does not answer either. That means its server is down or cut off from this panel, not that PostgreSQL is stopped there. Make sure it is switched off or cut off from the sites before promoting.")
		} else {
			a.Notes = append(a.Notes, "The primary's server is up but PostgreSQL is not running there. Stop and disable it so it cannot come back as a second primary.")
		}
		if ev.SameHost {
			a.Notes = append(a.Notes, "The panel runs on the replica's server, so there is only one place the primary was checked from, plus its agent.")
		}
	}
	return a
}

func nodeFrom(name string, res json.RawMessage, err error) NodeStatus {
	n := NodeStatus{Name: name}
	if err != nil {
		return n
	}
	n.AgentAnswers = true
	var st struct {
		Installed     bool             `json:"installed"`
		Running       bool             `json:"running"`
		Role          string           `json:"role"`
		Receiver      string           `json:"receiver"`
		BacklogBytes  *int64           `json:"backlog_bytes"`
		LastChangeSec *int             `json:"last_change_seconds"`
		Replicas      []map[string]any `json:"replicas"`
	}
	if json.Unmarshal(res, &st) != nil {
		n.AgentAnswers = false
		return n
	}
	n.Installed, n.Running, n.Role, n.Receiver = st.Installed, st.Running, st.Role, st.Receiver
	n.BacklogBytes, n.LastChangeSec, n.Replicas = st.BacklogBytes, st.LastChangeSec, len(st.Replicas)
	return n
}

// gatherEvidence looks at the primary from every place. Each step has its own
// short timeout, so a dead server slows one step, not all of them.
func (s *Server) gatherEvidence(ctx context.Context, plan FailoverPlan) Evidence {
	ev := Evidence{At: s.cfg.DB.Now().Unix(), SameHost: plan.Replica == "local"}
	ask := func(a Agent, action string, params any) (json.RawMessage, error) {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return a.Do(c, action, params, failoverActor, 0)
	}
	if rep, ok := s.agentByName(ctx, plan.Replica); ok {
		res, err := ask(rep, "pgrepl.status", nil)
		ev.Replica = nodeFrom(plan.Replica, res, err)
		ev.ReplicaProbe = ProbeResult{From: "the replica's server", Attempted: true}
		pr, perr := ask(rep, "pgrepl.probe", map[string]string{"addr": plan.PrimaryAddr})
		if perr != nil {
			ev.ReplicaProbe.Error = "the probe could not run"
		} else {
			var p struct {
				Reachable bool   `json:"reachable"`
				Reason    string `json:"reason"`
			}
			if json.Unmarshal(pr, &p) == nil {
				ev.ReplicaProbe.Answered, ev.ReplicaProbe.Reason = p.Reachable, p.Reason
			} else {
				ev.ReplicaProbe.Error = "the probe answered in an unexpected way"
			}
		}
	} else {
		ev.Replica = NodeStatus{Name: plan.Replica}
	}
	if pri, ok := s.agentByName(ctx, plan.Primary); ok {
		res, err := ask(pri, "pgrepl.status", nil)
		ev.Primary = nodeFrom(plan.Primary, res, err)
	} else {
		ev.Primary = NodeStatus{Name: plan.Primary}
	}
	ev.PanelProbe = panelProbe(ctx, plan.PrimaryAddr, 5432)
	return ev
}

// panelProbe is one TCP connect from the panel's own server to a database
// port; it sends nothing.
func panelProbe(ctx context.Context, addr string, port int) ProbeResult {
	p := ProbeResult{From: "the panel's server", Attempted: true}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := panelDial(pctx, net.JoinHostPort(addr, strconv.Itoa(port)))
	cancel()
	switch {
	case err == nil:
		p.Answered = true
	case errors.Is(err, context.DeadlineExceeded):
		p.Reason = "timeout"
	default:
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			p.Reason = "timeout"
		} else if errors.Is(err, syscall.ECONNREFUSED) {
			p.Reason = "refused"
		} else {
			p.Reason = "unreachable"
		}
	}
	return p
}

func (s *Server) failoverPlan(ctx context.Context) (FailoverPlan, bool) {
	var p FailoverPlan
	b, err := s.cfg.DB.GetSetting(ctx, failoverPlanKey)
	if err != nil || len(b) == 0 || json.Unmarshal(b, &p) != nil || p.validate() != nil {
		return FailoverPlan{}, false
	}
	return p, true
}

func (s *Server) failoverState(ctx context.Context) FailoverState {
	var st FailoverState
	s.loadScanMap(ctx, failoverStateKey, &st)
	return st
}

// failoverStep applies one assessment to the state and returns the alert to
// send, if any. It is pure so the confirmation window can be tested.
func failoverStep(st FailoverState, a Assessment, now time.Time) (FailoverState, string) {
	switch a.Verdict {
	case "down":
		if st.DownSince == 0 {
			st.DownSince = now.Unix()
		}
		if !st.Notified && now.Sub(time.Unix(st.DownSince, 0)) >= failoverConfirm {
			st.Notified = true
			return st, "down"
		}
	case "healthy":
		was := st.Notified
		st.DownSince, st.Notified = 0, false
		if was {
			return st, "back"
		}
	case "suspect":
		// The signs disagree: the run of "down" is broken, and nothing is announced.
		st.DownSince = 0
	}
	// "unknown" (the replica cannot be asked) changes nothing.
	return st, ""
}

func (s *Server) failoverTick(ctx context.Context, now time.Time) {
	if s.cfg.Agent == nil {
		return
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	plan, ok := s.failoverPlan(ctx)
	if !ok || !plan.Enabled {
		return
	}
	a := assessFailover(s.gatherEvidence(ctx, plan))
	st, alert := failoverStep(s.failoverState(ctx), a, now)
	_ = s.saveScanMap(ctx, failoverStateKey, st)
	switch alert {
	case "down":
		s.cfg.Log.Warn("the PostgreSQL primary looks down", "primary", plan.Primary, "replica", plan.Replica)
		failoverNotify(s, "replication.primary_down", plan.Primary, "The PostgreSQL primary on "+plan.Primary+" has not answered from any place the panel can look for "+failoverConfirm.String()+", and the replica on "+plan.Replica+" is not receiving from it. Nothing was changed. Open Databases in the panel to see the state and, once you have made sure the old primary is off, promote the replica.")
	case "back":
		failoverNotify(s, "replication.primary_back", plan.Primary, "The PostgreSQL primary on "+plan.Primary+" answers again and the replica receives from it. Nothing was promoted.")
	}
}

// ReplicationWatch checks the primary every half minute while a failover plan
// is on, and alerts once when it has looked gone for the confirmation window.
func (s *Server) ReplicationWatch(ctx context.Context) {
	t := time.NewTicker(failoverTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.failoverTick(ctx, now)
		}
	}
}

func (s *Server) failoverServersOK(ctx context.Context, p FailoverPlan) bool {
	_, a := s.agentByName(ctx, p.Primary)
	_, b := s.agentByName(ctx, p.Replica)
	return a && b
}

func (s *Server) handleFailoverGet(w http.ResponseWriter, r *http.Request) {
	plan, has := s.failoverPlan(r.Context())
	out := map[string]any{"configured": has, "servers": append([]string{"local"}, s.serverNames(r.Context())...)}
	if has {
		out["plan"] = plan
		out["state"] = s.failoverState(r.Context())
		if s.failoverServersOK(r.Context(), plan) {
			ev := s.gatherEvidence(r.Context(), plan)
			out["evidence"] = ev
			out["assessment"] = assessFailover(ev)
		} else {
			out["error"] = "one of the servers is not registered any more"
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleFailoverPut(w http.ResponseWriter, r *http.Request) {
	var p FailoverPlan
	if !decode(w, r, &p) {
		return
	}
	if err := p.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.failoverServersOK(r.Context(), p) {
		writeError(w, http.StatusBadRequest, "one of the servers is not registered")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	failoverMu.Lock()
	b, _ := json.Marshal(p)
	err := s.cfg.DB.SetSetting(r.Context(), failoverPlanKey, b)
	if err == nil {
		err = s.saveScanMap(r.Context(), failoverStateKey, FailoverState{})
	}
	failoverMu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := "off"
	if p.Enabled {
		state = "watching " + p.Primary + " -> " + p.Replica
	}
	s.audit(r.Context(), userFrom(r).Username, "replication.failover.set", p.Primary+"->"+p.Replica, clientIP(r), "ok", state)
	writeJSON(w, http.StatusOK, map[string]any{"plan": p})
}

type failoverPromoteRequest struct {
	// ConfirmPrimaryOff is the person saying the old primary is switched off or
	// cut off from everything that writes to it.
	ConfirmPrimaryOff bool `json:"confirm_primary_off"`
}

// handleFailoverPromote promotes the replica after fresh fencing checks. The
// replica's agent checks its own view of the primary again (fence) and the
// second factor is asked for by both the panel and the agent.
func (s *Server) handleFailoverPromote(w http.ResponseWriter, r *http.Request) {
	var req failoverPromoteRequest
	if !decode(w, r, &req) {
		return
	}
	plan, ok := s.failoverPlan(r.Context())
	if !ok {
		writeError(w, http.StatusBadRequest, "set the two servers first")
		return
	}
	rep, ok := s.agentByName(r.Context(), plan.Replica)
	if !ok || !s.failoverServersOK(r.Context(), plan) {
		writeError(w, http.StatusBadRequest, "one of the servers is not registered any more")
		return
	}
	if !req.ConfirmPrimaryOff {
		writeError(w, http.StatusBadRequest, "confirm that the old primary is switched off or cut off before promoting")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	failoverMu.Lock()
	defer failoverMu.Unlock()
	ev := s.gatherEvidence(r.Context(), plan)
	a := assessFailover(ev)
	user, ip := userFrom(r).Username, clientIP(r)
	target := plan.Primary + "->" + plan.Replica
	if !a.CanPromote {
		s.audit(r.Context(), user, "replication.failover.promote", target, ip, "refused", a.Summary)
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not promoting: " + a.Summary, "assessment": a, "evidence": ev})
		return
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user, "replication.failover.promote", target, ip, "started", ""); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	extendWriteDeadline(w, 3*time.Minute+15*time.Second)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	res, err := rep.Do(ctx, "pgrepl.promote", map[string]bool{"fence": true}, actorOf(r), sessionFrom(r).ReauthAt)
	if err != nil {
		s.audit(context.Background(), user, "replication.failover.promote", target, ip, "failed", "")
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": remoteMessage(err)})
		return
	}
	s.audit(context.Background(), user, "replication.failover.promote", target, ip, "ok", "")
	// The old plan watched a primary that is no longer the primary: stop alerting about it.
	plan.Enabled = false
	pb, _ := json.Marshal(plan)
	_ = s.cfg.DB.SetSetting(r.Context(), failoverPlanKey, pb)
	_ = s.saveScanMap(r.Context(), failoverStateKey, FailoverState{Promoted: s.cfg.DB.Now().Unix()})
	var out map[string]any
	_ = json.Unmarshal(res, &out)
	if out == nil {
		out = map[string]any{}
	}
	out["next"] = "Point your sites at the new primary. Rebuild the old primary as a replica of it before it is used again (docs/replication.md)."
	writeJSON(w, http.StatusOK, out)
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/replication/failover", s.authed(store.RoleOperator, http.HandlerFunc(s.handleFailoverGet)))
		mux.Handle("PUT /api/v1/replication/failover", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleFailoverPut)))
		mux.Handle("POST /api/v1/replication/failover/promote", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleFailoverPromote)))
	})
}
