package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

type replicationRequest struct {
	Primary     string `json:"primary"`      // "local" or a registered server's name
	Replica     string `json:"replica"`      // a registered server's name
	PrimaryAddr string `json:"primary_addr"` // the primary's private address
	ReplicaAddr string `json:"replica_addr"` // the replica's private address
}

func (s *Server) handleReplicationStatus(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "pgrepl.status", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleReplicationPromote(w http.ResponseWriter, r *http.Request) {
	// Fail fast; the agent asks for the same fresh second factor again.
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "pgrepl.promote", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleReplicationDisable(w http.ResponseWriter, r *http.Request) {
	// Fail fast; the agent asks for the same fresh second factor again.
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "pgrepl.disable", nil)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// handleReplicationSetup sets up a primary and a replica on two servers in the
// background. The replication password is made on the primary, passed straight
// to the replica and kept nowhere: not in the job, the audit log or the panel's
// database. Both agents ask for the fresh second factor themselves.
func (s *Server) handleReplicationSetup(w http.ResponseWriter, r *http.Request) {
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
	jb, ok := s.jobs.begin("pgrepl.setup", target, s.cfg.DB.Now())
	if !ok {
		writeError(w, http.StatusConflict, "another task is already running")
		return
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "pgrepl.setup", target, ip, "started", ""); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		msg := ""
		err := runReplication(ctx, pri, rep, actor, reauth, req)
		if err != nil {
			var re *agentclient.RemoteError
			if errors.As(err, &re) {
				msg = re.Message
			} else {
				msg = err.Error()
			}
		}
		result := "ok"
		if msg != "" {
			result = "failed"
		}
		s.audit(context.Background(), user.Username, "pgrepl.setup", target, ip, result, "")
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), msg)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
}

// runReplication prepares the primary, then hands the password it made straight
// to the replica. The replica is not touched if the primary fails.
func runReplication(ctx context.Context, pri, rep Agent, actor wire.Actor, reauth int64, req replicationRequest) error {
	res, err := pri.Do(ctx, "pgrepl.primary", map[string]string{"listen": req.PrimaryAddr, "replica": req.ReplicaAddr}, actor, reauth)
	if err != nil {
		return err
	}
	var out struct {
		Password string `json:"password"`
	}
	if json.Unmarshal(res, &out) != nil || out.Password == "" {
		return errors.New("the primary answered in an unexpected way")
	}
	_, err = rep.Do(ctx, "pgrepl.replica", map[string]string{"primary": req.PrimaryAddr, "password": out.Password}, actor, reauth)
	return err
}
