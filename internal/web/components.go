package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/store"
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
	// secret is shown to an administrator once (the password of a staging copy)
	// and is never part of the result, the event stream or the list.
	secret json.RawMessage
}

// setSecret keeps what an administrator may read once.
func (j *jobs) setSecret(id string, secret json.RawMessage) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if jb := j.byID[id]; jb != nil {
		jb.secret = secret
	}
}

// takeSecret hands the secret over and forgets it.
func (j *jobs) takeSecret(id string) json.RawMessage {
	j.mu.Lock()
	defer j.mu.Unlock()
	jb := j.byID[id]
	if jb == nil {
		return nil
	}
	s := jb.secret
	jb.secret = nil
	return s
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

// busy reports whether a package or other background job is running.
func (j *jobs) busy() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.running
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
		Repos map[string]bool `json:"repos"`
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
	writeJSON(w, http.StatusOK, map[string]any{"components": out, "repos": have.Repos})
}

// componentJob starts a package action in the background and returns at once.
func (s *Server) componentJob(action string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		repo := strings.HasPrefix(action, "repo.")
		ext := strings.HasPrefix(action, "php.ext.")
		if repo {
			// The repository's name comes from the fixed action, never the request.
			id = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(action, "repo."), ".enable"), ".disable")
		} else if ext {
			id = "php" + r.PathValue("version") + "-" + r.PathValue("ext")
			if len(id) > 40 {
				writeError(w, http.StatusBadRequest, "unknown extension")
				return
			}
		} else if _, ok := actions.FindComponent(id); !ok {
			writeError(w, http.StatusNotFound, "unknown component")
			return
		}
		// The body is optional; the only field is "force", which installs
		// even when the memory check says the server is too small.
		var body struct {
			Force bool `json:"force"`
		}
		if r.ContentLength != 0 {
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				writeError(w, http.StatusBadRequest, "the request body is not valid")
				return
			}
		}
		params := map[string]any{"id": id}
		if repo {
			params = map[string]any{}
		}
		if ext {
			params = map[string]any{"version": r.PathValue("version"), "ext": r.PathValue("ext")}
		}
		if body.Force && action == "component.install" {
			params["force"] = true
		}
		ag, ok := s.agentFor(w, r)
		if !ok {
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
			_, err := ag.Do(ctx, action, params, actor, reauth)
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
	// A task may leave a secret for the administrator who asked for it (the
	// password of a staging copy): shown on the first read of the finished task,
	// then gone. Nobody else reads it, and it is never in the event stream.
	if len(jb.secret) > 0 && jb.State == "ok" && userFrom(r).Role == store.RoleAdmin {
		if sec := s.jobs.takeSecret(jb.ID); len(sec) > 0 {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, struct {
				job
				Secret json.RawMessage `json:"secret"`
			}{jb, sec})
			return
		}
	}
	writeJSON(w, http.StatusOK, jb)
}

// handleJobEvents streams a task's state as server-sent events: the current
// state at once, then again when it changes, and the stream ends when the
// task does. Clients that cannot read a stream can keep polling /jobs/{id}.
func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.jobs.get(id); !ok {
		writeError(w, http.StatusNotFound, "no such task")
		return
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	var last string
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	send := func(s string) bool {
		// The server's write timeout is for ordinary requests; a stream
		// gets a fresh deadline with every message.
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := w.Write([]byte(s)); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	for {
		jb, ok := s.jobs.get(id)
		if !ok {
			return
		}
		b, _ := json.Marshal(jb)
		if cur := string(b); cur != last {
			last = cur
			if !send("event: state\ndata: " + cur + "\n\n") {
				return
			}
		}
		if jb.State != "running" {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			if !send(": keep-alive\n\n") {
				return
			}
		case <-tick.C:
		}
	}
}

// handlePHPExtensions lists a PHP version's extra extensions.
func (s *Server) handlePHPExtensions(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "php.ext.list", map[string]string{"version": r.PathValue("version")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
