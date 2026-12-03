package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/remote"
	"josjis/internal/validate"
	"josjis/internal/wire"
)

const transferChunk = 192 * 1024

// agentByName returns this server's agent for "local" (or empty) and a
// registered server's for any other name.
func (s *Server) agentByName(ctx context.Context, name string) (Agent, bool) {
	if name == "" || name == "local" {
		return s.cfg.Agent, s.cfg.Agent != nil
	}
	if s.cfg.Remote == nil || remote.ValidateName(name) != nil {
		return nil, false
	}
	c, err := s.cfg.Remote.Client(ctx, name)
	if err != nil {
		return nil, false
	}
	return c, true
}

type transferRequest struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Domain string `json:"domain"`
}

// handleTransfer copies a site from one server to another in the background.
// It needs a fresh second factor, and the agents ask for it again themselves.
func (s *Server) handleTransfer(w http.ResponseWriter, r *http.Request) {
	var req transferRequest
	if !decode(w, r, &req) {
		return
	}
	if req.From == "" {
		req.From = "local"
	}
	if req.To == "" {
		req.To = "local"
	}
	if validate.Domain(req.Domain) != nil || req.From == req.To {
		writeError(w, http.StatusBadRequest, "choose two different servers and a valid site")
		return
	}
	src, ok1 := s.agentByName(r.Context(), req.From)
	dst, ok2 := s.agentByName(r.Context(), req.To)
	if !ok1 || !ok2 {
		writeError(w, http.StatusBadRequest, "one of the servers is not registered")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	user, sess, ip := userFrom(r), sessionFrom(r), clientIP(r)
	actor, reauth := actorOf(r), sess.ReauthAt
	target := req.Domain + " " + req.From + "->" + req.To
	jb, ok := s.jobs.begin("site.transfer", target, s.cfg.DB.Now())
	if !ok {
		writeError(w, http.StatusConflict, "another task is already running")
		return
	}
	if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, "site.transfer", target, ip, "started", ""); err != nil {
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
		defer cancel()
		out, err := runTransfer(ctx, src, dst, actor, reauth, req.Domain)
		msg := ""
		if err != nil {
			var re *agentclient.RemoteError
			if errors.As(err, &re) {
				msg = re.Message
			} else {
				msg = err.Error()
			}
		}
		res := "ok"
		if msg != "" {
			res = "failed"
		}
		s.audit(context.Background(), user.Username, "site.transfer", target, ip, res, "")
		s.jobs.finish(jb.ID, s.cfg.DB.Now(), msg, out)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
}

// runTransfer moves one site: pack on the source, copy the parts piece by
// piece, import on the target, and always remove the packs again.
func runTransfer(ctx context.Context, src, dst Agent, actor wire.Actor, reauth int64, domain string) (json.RawMessage, error) {
	res, err := src.Do(ctx, "transfer.pack", map[string]string{"domain": domain}, actor, reauth)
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
	var meta struct {
		DB string `json:"db"`
	}
	_ = json.Unmarshal(pack.Meta, &meta)
	discard := func() {
		c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = src.Do(c, "transfer.discard", map[string]string{"id": pack.ID}, actor, reauth)
		_, _ = dst.Do(c, "transfer.discard", map[string]string{"id": pack.ID}, actor, reauth)
	}
	defer discard()

	parts := []string{"files"}
	if meta.DB != "" {
		parts = append(parts, "db")
	}
	if err := copyParts(ctx, src, dst, actor, reauth, "transfer", pack.ID, parts); err != nil {
		return nil, err
	}
	if _, err := dst.Do(ctx, "transfer.write", map[string]any{"id": pack.ID, "part": "meta", "offset": 0, "data": base64.StdEncoding.EncodeToString(pack.Meta)}, actor, reauth); err != nil {
		return nil, err
	}
	return dst.Do(ctx, "transfer.import", map[string]string{"id": pack.ID, "domain": domain}, actor, reauth)
}

// copyParts copies the named parts of a pack from one agent to the other, in
// pieces, strictly in order. prefix is the action family ("transfer" or
// "sitesync"); both have read and write actions with the same parameters.
func copyParts(ctx context.Context, src, dst Agent, actor wire.Actor, reauth int64, prefix, id string, parts []string) error {
	for _, part := range parts {
		var off int64
		for {
			rb, err := src.Do(ctx, prefix+".read", map[string]any{"id": id, "part": part, "offset": off, "length": transferChunk}, actor, reauth)
			if err != nil {
				return err
			}
			var chunk struct {
				Data string `json:"data"`
				EOF  bool   `json:"eof"`
			}
			if err := json.Unmarshal(rb, &chunk); err != nil {
				return errors.New("the source answered in an unexpected way")
			}
			raw, err := base64.StdEncoding.DecodeString(chunk.Data)
			if err != nil {
				return errors.New("the source sent a damaged piece")
			}
			if len(raw) > 0 || off == 0 {
				if _, err := dst.Do(ctx, prefix+".write", map[string]any{"id": id, "part": part, "offset": off, "data": chunk.Data}, actor, reauth); err != nil {
					return err
				}
			}
			off += int64(len(raw))
			if chunk.EOF || len(raw) == 0 {
				break
			}
		}
	}
	return nil
}
