package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/store"
	"josjis/internal/wire"
)

// MariaDB primary/replica replication (docs/replication.md, MariaDB section).
// The panel sets the pair up through closed agent actions, keeps the
// replication password sealed, shows the state, and runs the one assisted,
// fenced, manual promote. Nothing here promotes by itself; the verdict logic
// (assessMariaPromote) is a pure function kept apart from the handlers.

const (
	mdbPairKey     = "mdbrepl.pair"
	mdbPassContext = "mdbrepl.password"
)

var mdbFailoverMu sync.Mutex

// MariaPair is the one MariaDB pair the panel set up.
type MariaPair struct {
	Primary     string `json:"primary"`
	Replica     string `json:"replica"`
	PrimaryAddr string `json:"primary_addr"`
	ReplicaAddr string `json:"replica_addr"`
	SetAt       int64  `json:"set_at"`
	PromotedAt  int64  `json:"promoted_at,omitempty"`
	// Password is the replication password, sealed; never shown.
	Password []byte `json:"password,omitempty"`
}

func (p MariaPair) public() map[string]any {
	return map[string]any{"primary": p.Primary, "replica": p.Replica, "primary_addr": p.PrimaryAddr, "replica_addr": p.ReplicaAddr, "set_at": p.SetAt, "promoted_at": p.PromotedAt}
}

// MariaNode is one server's mdbrepl.status, or why there is none.
type MariaNode struct {
	Name          string `json:"name"`
	AgentAnswers  bool   `json:"agent_answers"`
	Installed     bool   `json:"installed"`
	Running       bool   `json:"running"`
	Role          string `json:"role"`
	ReadOnly      bool   `json:"read_only"`
	IORunning     string `json:"io_running,omitempty"`
	SQLRunning    string `json:"sql_running,omitempty"`
	SecondsBehind *int   `json:"seconds_behind,omitempty"`
	LastIOError   string `json:"last_io_error,omitempty"`
	LastSQLError  string `json:"last_sql_error,omitempty"`
	GTIDIOPos     string `json:"gtid_io_pos,omitempty"`
	GTIDSlavePos  string `json:"gtid_slave_pos,omitempty"`
	GTIDBinlogPos string `json:"gtid_binlog_pos,omitempty"`
}

// MariaEvidence is everything one look at the pair saw.
type MariaEvidence struct {
	At           int64       `json:"at"`
	Primary      MariaNode   `json:"primary"`
	Replica      MariaNode   `json:"replica"`
	ReplicaProbe ProbeResult `json:"replica_probe"`
	PanelProbe   ProbeResult `json:"panel_probe"`
	SameHost     bool        `json:"same_host"`
}

// MariaAssessment is what the evidence adds up to, and which promote plan
// would be used.
type MariaAssessment struct {
	Verdict string `json:"verdict"` // healthy, down, suspect, unknown
	Summary string `json:"summary"`
	// Plan: "fence" (make the old primary read-only, wait for its last
	// position, promote: the lag is known) or "down" (the old primary is gone:
	// the lag is unknown), "" when nothing may be promoted.
	Plan              string   `json:"plan"`
	CanPromote        bool     `json:"can_promote"`
	LagKnown          bool     `json:"lag_known"`
	NeedsConfirmOff   bool     `json:"needs_confirm_off"`
	NeedsTypedConfirm bool     `json:"needs_typed_confirm"`
	Blockers          []string `json:"blockers"`
	Notes             []string `json:"notes"`
}

// assessMariaPromote turns evidence into a verdict and a plan. It is pure so
// every combination can be tested and so a later, optional automatic mode can
// reuse it; it never acts.
func assessMariaPromote(ev MariaEvidence) MariaAssessment {
	a := MariaAssessment{Blockers: []string{}, Notes: []string{}}
	block := func(s string) { a.Blockers = append(a.Blockers, s) }
	rep, pri := ev.Replica, ev.Primary
	if !rep.AgentAnswers {
		a.Verdict, a.Summary = "unknown", "The replica's server does not answer, so nothing can be checked or promoted."
		block("the replica's server does not answer")
		return a
	}
	if rep.Role != "replica" {
		a.Verdict, a.Summary = "unknown", "The server chosen as the replica is not a replica ("+rep.Role+")."
		block("that server is not a replica: it is " + rep.Role)
		return a
	}
	if rep.SQLRunning != "Yes" && rep.LastSQLError != "" {
		a.Verdict, a.Summary = "suspect", "The replica's SQL thread stopped with an error. Fix replication first: promoting now would drop every change it could not apply."
		block("the replica's SQL thread has an error: " + rep.LastSQLError)
		return a
	}
	receiving := rep.IORunning == "Yes"
	switch {
	case pri.AgentAnswers && pri.Running && pri.Role == "primary":
		if !receiving {
			a.Verdict, a.Summary = "suspect", "The primary answers but the replica is not receiving from it. This is a replication or network problem, not a lost primary; fencing now would stop the sites' writes with no replica able to catch up."
			block("the replica is not receiving from a primary that still runs")
			return a
		}
		a.Verdict, a.Plan, a.CanPromote, a.LagKnown = "healthy", "fence", true, true
		a.Summary = "The primary answers and the replica receives from it. A promote is a planned switch: the primary is made read-only first, the replica waits until it has every change, then it is promoted. No writes are lost."
		if pri.ReadOnly {
			a.Notes = append(a.Notes, "The primary is already read-only (fenced earlier).")
		}
		return a
	case pri.AgentAnswers && pri.Running && pri.Role != "primary":
		a.Verdict, a.Summary = "unknown", "The server named as the primary is not a primary ("+pri.Role+")."
		block("the server named as the primary is " + pri.Role)
		return a
	}
	// The primary's agent is silent, or MariaDB is stopped there: nothing can
	// make it read-only live, so anything that still answers blocks.
	if ev.ReplicaProbe.Answered {
		block("the primary's MariaDB port still answers from the replica's server")
	}
	if ev.PanelProbe.Answered {
		block("the primary's MariaDB port still answers from the panel's server")
	}
	if receiving {
		block("the replica is still receiving from the primary")
	}
	if len(a.Blockers) > 0 {
		a.Verdict, a.Summary = "suspect", "Something still answers as the primary, but it cannot be made read-only through its agent. Do not promote: two writers would diverge."
		return a
	}
	a.Verdict, a.Plan, a.CanPromote, a.NeedsConfirmOff, a.NeedsTypedConfirm = "down", "down", true, true, true
	a.Summary = "The primary does not answer from any place the panel can look, and the replica is not receiving from it. How far behind the replica is cannot be known: the old primary's last writes may be lost."
	if !pri.AgentAnswers {
		a.Notes = append(a.Notes, "The primary's agent does not answer either: its server is down or cut off from this panel. Make sure it is switched off or cut off from the sites before promoting.")
	} else {
		a.Notes = append(a.Notes, "The primary's server is up but MariaDB is not running there. It is fenced in its settings file before the promote, so it starts read-only; keep it stopped.")
	}
	if ev.SameHost {
		a.Notes = append(a.Notes, "The panel runs on the replica's server, so there is only one place the primary was checked from, plus its agent.")
	}
	return a
}

func mariaNodeFrom(name string, res json.RawMessage, err error) MariaNode {
	n := MariaNode{Name: name}
	if err != nil || json.Unmarshal(res, &n) != nil {
		return MariaNode{Name: name}
	}
	n.Name, n.AgentAnswers = name, true
	return n
}

func (s *Server) gatherMariaEvidence(ctx context.Context, p MariaPair) MariaEvidence {
	ev := MariaEvidence{At: s.cfg.DB.Now().Unix(), SameHost: p.Replica == "local"}
	ask := func(a Agent, action string, params any) (json.RawMessage, error) {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return a.Do(c, action, params, failoverActor, 0)
	}
	ev.Replica, ev.Primary = MariaNode{Name: p.Replica}, MariaNode{Name: p.Primary}
	if rep, ok := s.agentByName(ctx, p.Replica); ok {
		res, err := ask(rep, "mdbrepl.status", nil)
		ev.Replica = mariaNodeFrom(p.Replica, res, err)
		ev.ReplicaProbe = ProbeResult{From: "the replica's server", Attempted: true}
		pr, perr := ask(rep, "mdbrepl.probe", map[string]string{"addr": p.PrimaryAddr})
		var out struct {
			Reachable bool   `json:"reachable"`
			Reason    string `json:"reason"`
		}
		switch {
		case perr != nil:
			ev.ReplicaProbe.Error = "the probe could not run"
		case json.Unmarshal(pr, &out) != nil:
			ev.ReplicaProbe.Error = "the probe answered in an unexpected way"
		default:
			ev.ReplicaProbe.Answered, ev.ReplicaProbe.Reason = out.Reachable, out.Reason
		}
	}
	if pri, ok := s.agentByName(ctx, p.Primary); ok {
		res, err := ask(pri, "mdbrepl.status", nil)
		ev.Primary = mariaNodeFrom(p.Primary, res, err)
	}
	ev.PanelProbe = panelProbe(ctx, p.PrimaryAddr, 3306)
	return ev
}

func (s *Server) mariaPair(ctx context.Context) (MariaPair, bool) {
	var p MariaPair
	b, err := s.cfg.DB.GetSetting(ctx, mdbPairKey)
	if err != nil || len(b) == 0 || json.Unmarshal(b, &p) != nil {
		return MariaPair{}, false
	}
	if (FailoverPlan{Primary: p.Primary, Replica: p.Replica, PrimaryAddr: p.PrimaryAddr}).validate() != nil {
		return MariaPair{}, false
	}
	return p, true
}

func (s *Server) saveMariaPair(ctx context.Context, p MariaPair) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.cfg.DB.SetSetting(ctx, mdbPairKey, b)
}

func (s *Server) handleMariaStatus(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "mdbrepl.status", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleMariaDisable(w http.ResponseWriter, r *http.Request) {
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "mdbrepl.disable", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

type mariaAbandonRequest struct {
	// Confirm is the selected server's own host name, typed: the agent checks it.
	Confirm string `json:"confirm"`
}

// handleMariaAbandon takes the selected server out of replication for good
// (mdbrepl.abandon): the way out of a replica that can neither be promoted nor
// disabled. It never runs on the primary of the recorded pair, and the agent
// refuses it on any primary.
func (s *Server) handleMariaAbandon(w http.ResponseWriter, r *http.Request) {
	var req mariaAbandonRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Confirm == "" {
		writeError(w, http.StatusBadRequest, "type the server's name to confirm: this server stops being a replica and keeps only the data it has now")
		return
	}
	sel := s.selectedServer(r)
	if sel == "" {
		sel = "local"
	}
	pair, has := s.mariaPair(r.Context())
	if has && pair.PromotedAt == 0 && pair.Primary == sel {
		writeError(w, http.StatusBadRequest, "this server is the primary of the pair: a primary is never abandoned (use disable on it)")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgentFor(w, r, "mdbrepl.abandon", map[string]string{"confirm": req.Confirm}, 3*time.Minute)
	if !ok {
		return
	}
	if has && pair.Replica == sel {
		mdbFailoverMu.Lock()
		_ = s.cfg.DB.DeleteSetting(r.Context(), mdbPairKey)
		mdbFailoverMu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// mariaPrimaryAnswer is what mdbrepl.primary hands the panel once.
type mariaPrimaryAnswer struct {
	Password     string            `json:"password"`
	CopyPassword string            `json:"copy_password"`
	Cert         string            `json:"cert"`
	Databases    []json.RawMessage `json:"databases"`
}

// runMariaReplication prepares the primary, hands what it made straight to the
// replica, and always removes the copy account afterwards. It returns the
// replication password so the panel can keep it sealed.
func runMariaReplication(ctx context.Context, pri, rep Agent, actor wire.Actor, reauth int64, req replicationRequest) (string, error) {
	res, err := pri.Do(ctx, "mdbrepl.primary", map[string]string{"listen": req.PrimaryAddr, "replica": req.ReplicaAddr}, actor, reauth)
	if err != nil {
		return "", err
	}
	cleanup := func() error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, err := pri.Do(c, "mdbrepl.cleanup", nil, actor, reauth)
		return err
	}
	var out mariaPrimaryAnswer
	if json.Unmarshal(res, &out) != nil || out.Password == "" || out.CopyPassword == "" || out.Cert == "" || len(out.Databases) == 0 {
		_ = cleanup()
		return "", errors.New("the primary answered in an unexpected way")
	}
	_, rerr := rep.Do(ctx, "mdbrepl.replica", map[string]any{
		"primary": req.PrimaryAddr, "self": req.ReplicaAddr,
		"password": out.Password, "copy_password": out.CopyPassword, "cert": out.Cert, "databases": out.Databases,
	}, actor, reauth)
	cerr := cleanup()
	if rerr != nil {
		return out.Password, rerr
	}
	if cerr != nil {
		return out.Password, errors.New("the replica runs, but the copy account could not be removed from the primary; run setup again or remove josjis_copy there")
	}
	return out.Password, nil
}

func (s *Server) handleMariaSetup(w http.ResponseWriter, r *http.Request) {
	var req replicationRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Primary == "" {
		req.Primary = "local"
	}
	if req.Replica == "" || req.Primary == req.Replica {
		writeError(w, http.StatusBadRequest, "choose two different servers")
		return
	}
	if privateV4Addr(req.PrimaryAddr) != nil || privateV4Addr(req.ReplicaAddr) != nil || req.PrimaryAddr == req.ReplicaAddr {
		writeError(w, http.StatusBadRequest, "use two different private IPv4 addresses")
		return
	}
	pri, ok1 := s.agentByName(r.Context(), req.Primary)
	rep, ok2 := s.agentByName(r.Context(), req.Replica)
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "one of the servers is not registered")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	actor, reauth := actorOf(r), sess.ReauthAt
	target := req.Primary + "->" + req.Replica
	jb, ok := s.jobs.begin("mdbrepl.setup", target, s.cfg.DB.Now())
	if !ok {
		writeError(w, http.StatusConflict, "another task is already running")
		return
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "mdbrepl.setup", target, ip, "started", ""); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
		defer cancel()
		pass, err := runMariaReplication(ctx, pri, rep, actor, reauth, req)
		msg := ""
		if err != nil {
			msg = remoteMessage(err)
		}
		// The pair is kept whenever the replica ended up a replica, so the
		// state and the promote work even when the last step reported a problem.
		isReplica := err == nil
		if !isReplica && pass != "" {
			c, cc := context.WithTimeout(context.Background(), 15*time.Second)
			if res, serr := rep.Do(c, "mdbrepl.status", nil, failoverActor, 0); serr == nil {
				var st struct {
					Role string `json:"role"`
				}
				isReplica = json.Unmarshal(res, &st) == nil && st.Role == "replica"
			}
			cc()
		}
		if isReplica && pass != "" {
			pair := MariaPair{Primary: req.Primary, Replica: req.Replica, PrimaryAddr: req.PrimaryAddr, ReplicaAddr: req.ReplicaAddr, SetAt: s.cfg.DB.Now().Unix()}
			if s.cfg.Box != nil {
				if sealed, serr := s.cfg.Box.Seal([]byte(pass), mdbPassContext); serr == nil {
					pair.Password = sealed
				}
			}
			mdbFailoverMu.Lock()
			if perr := s.saveMariaPair(context.Background(), pair); perr != nil && msg == "" {
				msg = "the replica runs, but the panel could not record the pair"
			}
			mdbFailoverMu.Unlock()
		}
		result := "ok"
		if msg != "" {
			result = "failed"
		}
		s.audit(context.Background(), user.Username, "mdbrepl.setup", target, ip, result, "")
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), msg)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
}

func (s *Server) handleMariaFailoverGet(w http.ResponseWriter, r *http.Request) {
	pair, has := s.mariaPair(r.Context())
	out := map[string]any{"configured": has, "servers": append([]string{"local"}, s.serverNames(r.Context())...)}
	if has {
		out["pair"] = pair.public()
		if pair.PromotedAt != 0 {
			out["note"] = "The replica was promoted. Set up replication again, the other way round, to have a replica."
		} else if s.failoverServersOK(r.Context(), FailoverPlan{Primary: pair.Primary, Replica: pair.Replica}) {
			ev := s.gatherMariaEvidence(r.Context(), pair)
			out["evidence"] = ev
			out["assessment"] = assessMariaPromote(ev)
		} else {
			out["error"] = "one of the servers is not registered any more"
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

type mariaPromoteRequest struct {
	// ConfirmPrimaryOff is the person saying the old primary is switched off or
	// cut off from everything that writes to it (needed when it is down).
	ConfirmPrimaryOff bool `json:"confirm_primary_off"`
	// ConfirmUnknownLag is the replica's server name, typed, to accept that the
	// old primary's last writes may be lost (needed when it is down).
	ConfirmUnknownLag string `json:"confirm_unknown_lag"`
}

func remoteCode(err error) string {
	var re *agentclient.RemoteError
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// handleMariaPromote runs the assisted, fenced promote: it looks again, picks
// the plan, fences the old primary where it can and lets the replica's agent
// check its own side.
func (s *Server) handleMariaPromote(w http.ResponseWriter, r *http.Request) {
	var req mariaPromoteRequest
	if !decode(w, r, &req) {
		return
	}
	pair, ok := s.mariaPair(r.Context())
	if !ok {
		writeError(w, http.StatusBadRequest, "set up MariaDB replication first")
		return
	}
	if pair.PromotedAt != 0 {
		writeError(w, http.StatusBadRequest, "this replica was already promoted; set up replication again")
		return
	}
	pri, ok1 := s.agentByName(r.Context(), pair.Primary)
	rep, ok2 := s.agentByName(r.Context(), pair.Replica)
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "one of the servers is not registered any more")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	mdbFailoverMu.Lock()
	defer mdbFailoverMu.Unlock()
	ev := s.gatherMariaEvidence(r.Context(), pair)
	a := assessMariaPromote(ev)
	user, ip := userFrom(r).Username, clientIP(r)
	target := pair.Primary + "->" + pair.Replica
	const act = "mdbrepl.failover.promote"
	if !a.CanPromote {
		s.audit(r.Context(), user, act, target, ip, "refused", a.Summary)
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not promoting: " + a.Summary, "assessment": a, "evidence": ev})
		return
	}
	if a.NeedsConfirmOff && !req.ConfirmPrimaryOff {
		writeError(w, http.StatusBadRequest, "the old primary does not answer: confirm that it is switched off or cut off before promoting")
		return
	}
	if a.NeedsTypedConfirm && req.ConfirmUnknownLag != pair.Replica {
		writeError(w, http.StatusBadRequest, "how far behind the replica is cannot be known, so the old primary's last writes may be lost; type the replica's server name ("+pair.Replica+") to accept that")
		return
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user, act, target, ip, "started", a.Plan); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	extendWriteDeadline(w, 6*time.Minute+15*time.Second)
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	actor, reauth := actorOf(r), sessionFrom(r).ReauthAt
	bg := context.WithoutCancel(ctx)
	var promoteParams map[string]any
	switch a.Plan {
	case "fence":
		res, err := pri.Do(ctx, "mdbrepl.fence", nil, actor, reauth)
		if err != nil {
			s.audit(bg, user, act, target, ip, "failed", "fence")
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "the old primary could not be made read-only, so nothing was promoted: " + remoteMessage(err)})
			return
		}
		var f struct {
			Running bool   `json:"running"`
			Pos     string `json:"gtid_binlog_pos"`
		}
		if json.Unmarshal(res, &f) != nil || !f.Running {
			s.audit(bg, user, act, target, ip, "refused", "the primary stopped while it was fenced")
			writeJSON(w, http.StatusConflict, map[string]any{"error": "the old primary stopped while it was being made read-only; it stays read-only in its settings. Look again: the plan has changed"})
			return
		}
		promoteParams = map[string]any{"mode": "fenced", "wait_gtid": f.Pos}
	case "down":
		if ev.Primary.AgentAnswers {
			if _, err := pri.Do(ctx, "mdbrepl.fence", nil, actor, reauth); err != nil {
				s.audit(bg, user, act, target, ip, "failed", "fence")
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": "the old primary's agent answers but it could not be fenced, so nothing was promoted: " + remoteMessage(err)})
				return
			}
		}
		promoteParams = map[string]any{"mode": "unknown_lag", "accept_unknown_lag": true}
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	res, err := rep.Do(ctx, "mdbrepl.promote", promoteParams, actor, reauth)
	if err != nil {
		msg := remoteMessage(err)
		if remoteCode(err) == "invalid_params" {
			// The replica refused and changed nothing: one writer is safe again.
			if a.Plan == "fence" {
				if _, uerr := pri.Do(bg, "mdbrepl.unfence", nil, actor, reauth); uerr == nil {
					msg += ". The old primary is writable again."
				} else {
					msg += ". The old primary could not be made writable again and is still read-only: " + remoteMessage(uerr)
				}
			}
			s.audit(bg, user, act, target, ip, "refused", a.Plan)
			writeJSON(w, http.StatusConflict, map[string]any{"error": "the replica refused to promote: " + msg})
			return
		}
		s.audit(bg, user, act, target, ip, "failed", a.Plan)
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "the promote failed: " + msg + ". The old primary stays read-only; check both servers before anything else."})
		return
	}
	s.audit(bg, user, act, target, ip, "ok", a.Plan)
	pair.PromotedAt = s.cfg.DB.Now().Unix()
	_ = s.saveMariaPair(bg, pair)
	var out map[string]any
	_ = json.Unmarshal(res, &out)
	if out == nil {
		out = map[string]any{}
	}
	out["plan"] = a.Plan
	out["next"] = "Point your sites at the new primary. The old primary is read-only or off; rebuild it as a replica of the new one before it is used again (docs/replication.md)."
	writeJSON(w, http.StatusOK, out)
}

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/replication/mariadb", s.authed(store.RoleOperator, http.HandlerFunc(s.handleMariaStatus)))
		mux.Handle("POST /api/v1/replication/mariadb", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleMariaSetup)))
		mux.Handle("POST /api/v1/replication/mariadb/disable", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleMariaDisable)))
		mux.Handle("POST /api/v1/replication/mariadb/abandon", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleMariaAbandon)))
		mux.Handle("GET /api/v1/replication/mariadb/failover", s.authed(store.RoleOperator, http.HandlerFunc(s.handleMariaFailoverGet)))
		mux.Handle("POST /api/v1/replication/mariadb/promote", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleMariaPromote)))
	})
}
