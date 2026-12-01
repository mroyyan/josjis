package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
)

// jobs tracks package installs and removals, which take longer than a
// request. State lives in memory only: it describes work in flight, and the
// audit log is the durable record.
type jobs struct {
	onFail  func(action, target, msg string)
	mu      sync.Mutex
	byID    map[string]*job
	running bool
}

type job struct {
	ID       string `json:"id"`
	Action   string `json:"action"`
	Target   string `json:"target"`
	State    string `json:"state"` // running, ok, failed
	Error    string `json:"error,omitempty"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished,omitempty"`
	// Result is what the action returned, for tasks whose answer is a report.
	Result json.RawMessage `json:"result,omitempty"`
}

const maxJobs = 50

func newJobs() *jobs { return &jobs{byID: map[string]*job{}} }

// begin registers a job unless one is already running.
func (j *jobs) begin(action, target string, now time.Time) (*job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running {
		return nil, false
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	jb := &job{ID: hex.EncodeToString(b[:]), Action: action, Target: target, State: "running", Started: now.Unix()}
	j.byID[jb.ID] = jb
	j.running = true
	if len(j.byID) > maxJobs {
		var done []*job
		for _, x := range j.byID {
			if x.State != "running" {
				done = append(done, x)
			}
		}
		sort.Slice(done, func(a, b int) bool { return done[a].Started < done[b].Started })
		for _, x := range done[:len(done)/2] {
			delete(j.byID, x.ID)
		}
	}
	return jb, true
}

func (j *jobs) finish(id string, now time.Time, err string, result ...json.RawMessage) {
	j.mu.Lock()
	defer j.mu.Unlock()
	jb := j.byID[id]
	if jb == nil {
		return
	}
	if err != "" && j.onFail != nil {
		defer j.onFail(jb.Action, jb.Target, err)
	}
	jb.Finished = now.Unix()
	if len(result) > 0 && len(result[0]) <= 256*1024 {
		jb.Result = result[0]
	}
	if err == "" {
		jb.State = "ok"
	} else {
		jb.State, jb.Error = "failed", err
	}
	j.running = false
}

func (j *jobs) get(id string) (job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	jb, ok := j.byID[id]
	if !ok {
		return job{}, false
	}
	return *jb, true
}

func (s *Server) handleComponents(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "component.list", nil)
	if !ok {
		return
	}
	var have struct {
		Components []struct {
			ID        string `json:"id"`
			Installed bool   `json:"installed"`
			Version   string `json:"version"`
		} `json:"components"`
	}
	if err := json.Unmarshal(res, &have); err != nil {
		writeError(w, http.StatusBadGateway, "unexpected answer from the agent")
		return
	}
	state := map[string]struct {
		in  bool
		ver string
	}{}
	for _, c := range have.Components {
		state[c.ID] = struct {
			in  bool
			ver string
		}{c.Installed, c.Version}
	}
	type row struct {
		actions.Component
		Installed bool   `json:"installed"`
		Version   string `json:"version,omitempty"`
	}
	out := []row{}
	for _, c := range actions.Catalog() {
		st := state[c.ID]
		out = append(out, row{c, st.in, st.ver})
	}
	writeJSON(w, http.StatusOK, map[string]any{"components": out})
}

// componentJob starts a package action in the background and returns at once.
func (s *Server) componentJob(action string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, ok := actions.FindComponent(id); !ok {
			writeError(w, http.StatusNotFound, "unknown component")
			return
		}
		if s.cfg.Agent == nil {
			writeError(w, http.StatusServiceUnavailable, "the agent is not configured")
			return
		}
		sess, user := sessionFrom(r), userFrom(r)
		now := s.cfg.DB.Now()
		// Fail fast; the agent enforces the same rule again.
		if sess.ReauthAt == 0 || now.Unix()-sess.ReauthAt > int64(actions.ReauthWindow.Seconds()) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "confirm with your second factor first", "code": actions.CodeReauth})
			return
		}
		jb, ok := s.jobs.begin(action, id, now)
		if !ok {
			writeError(w, http.StatusConflict, "another package task is already running")
			return
		}
		actor, reauth, ip := actorOf(r), sess.ReauthAt, clientIP(r)
		// Fail closed: no record, no action.
		if _, err := s.cfg.DB.AuditAppend(r.Context(), user.Username, action, id, ip, "started", ""); err != nil {
			s.jobs.finish(jb.ID, s.cfg.DB.Now(), "audit write failed")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 16*time.Minute)
			defer cancel()
			_, err := s.cfg.Agent.Do(ctx, action, map[string]string{"id": id}, actor, reauth)
			msg := ""
			if err != nil {
				var re *agentclient.RemoteError
				if errors.As(err, &re) {
					msg = re.Message
				} else {
					msg = "the agent is not reachable"
				}
			}
			res := "ok"
			if msg != "" {
				res = "failed"
			}
			s.audit(context.Background(), user.Username, action, id, ip, res, "")
			s.jobs.finish(jb.ID, s.cfg.DB.Now(), msg)
		}()
		writeJSON(w, http.StatusAccepted, map[string]string{"job": jb.ID})
	})
}

func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	jb, ok := s.jobs.get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "no such task")
		return
	}
	writeJSON(w, http.StatusOK, jb)
}
