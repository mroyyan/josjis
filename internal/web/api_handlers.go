package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u, sess := userFrom(r), sessionFrom(r)
	// How long this session's last second-factor confirmation still counts,
	// so a page asks for a code only when one is needed.
	left := int64(0)
	if sess.ReauthAt != 0 {
		if l := int64(actions.ReauthWindow.Seconds()) - (s.cfg.DB.Now().Unix() - sess.ReauthAt); l > 0 {
			left = l
		}
	}
	out := map[string]any{
		"user":        map[string]string{"username": u.Username, "role": string(u.Role)},
		"csrf":        sess.CSRF,
		"reauth_left": left,
	}
	// Only a user limited to some sites gets the list (team access).
	if lim := sitesFrom(r); lim != nil {
		out["sites"] = lim.list()
	}
	writeJSON(w, http.StatusOK, out)
}

// extendWriteDeadline moves the write deadline of this one response d from
// now. The server's WriteTimeout (60 s) is meant for ordinary requests; a
// handler that waits for the agent longer than that (a site removal that
// deletes files, a planned database promote) has to say so, or its client
// sees the connection closed with no answer although the work went on.
func extendWriteDeadline(w http.ResponseWriter, d time.Duration) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
}

func actorOf(r *http.Request) wire.Actor {
	u := userFrom(r)
	return wire.Actor{User: u.Username, Role: string(u.Role), IP: clientIP(r)}
}

// callAgent maps agent failures to safe HTTP answers.
func (s *Server) callAgent(w http.ResponseWriter, r *http.Request, action string, params any) (json.RawMessage, bool) {
	return s.callAgentFor(w, r, action, params, 30*time.Second)
}

// callAgentFor is callAgent with another bound on how long the call may take.
func (s *Server) callAgentFor(w http.ResponseWriter, r *http.Request, action string, params any, limit time.Duration) (json.RawMessage, bool) {
	ag, ok := s.agentFor(w, r)
	if !ok {
		return nil, false
	}
	// Quick calls are bounded here; long package jobs use runJob instead.
	// The server's write timeout (60 s) would cut the connection before a
	// longer call could answer, so the answer's deadline follows the limit.
	if limit > 30*time.Second {
		extendWriteDeadline(w, limit+15*time.Second)
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	res, err := ag.Do(ctx, action, params, actorOf(r), sessionFrom(r).ReauthAt)
	if err == nil {
		return res, true
	}
	var re *agentclient.RemoteError
	switch {
	case errors.As(err, &re):
		status := http.StatusBadGateway
		switch re.Code {
		case actions.CodeInvalidParams, actions.CodeBadRequest:
			status = http.StatusBadRequest
		case actions.CodeForbidden:
			status = http.StatusForbidden
		case actions.CodeReauth:
			status = http.StatusForbidden
		case actions.CodeUnknown:
			status = http.StatusNotFound
		case actions.CodeTimeout:
			status = http.StatusGatewayTimeout
		}
		writeJSON(w, status, map[string]string{"error": re.Message, "code": re.Code})
	default:
		s.cfg.Log.Warn("agent unreachable", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the agent is not reachable")
	}
	return nil, false
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "system.info", nil)
	if !ok {
		return
	}
	// The agent reports its own server's facts, CPU and disk included. An older
	// agent leaves CPU, system and disk out; the panel fills them in from its
	// own machine only when that is the server shown (for another server they
	// would be this machine's numbers, seen on two real servers).
	var info map[string]any
	if err := json.Unmarshal(res, &info); err != nil {
		info = map[string]any{}
	}
	if s.selectedServer(r) == "" {
		if _, ok := info["cpu_cores"]; !ok {
			info["cpu_cores"] = runtime.NumCPU()
		}
		if _, ok := info["distro"]; !ok {
			if d := distroName(); d != "" {
				info["distro"] = d
			}
		}
		if _, ok := info["disk_total"]; !ok {
			var st syscall.Statfs_t
			if syscall.Statfs("/", &st) == nil && st.Blocks > 0 {
				bs := uint64(st.Bsize)
				info["disk_total"] = st.Blocks * bs
				info["disk_used"] = (st.Blocks - st.Bfree) * bs
			}
		}
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleServiceStatus(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "service.status", map[string]string{"service": r.PathValue("service")})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleServiceRestart(w http.ResponseWriter, r *http.Request) {
	res, ok := s.callAgent(w, r, "service.restart", map[string]string{"service": r.PathValue("service")})
	if !ok {
		return
	}
	if s.selectedServer(r) == "" {
		s.healResumeAfterStart(r.Context(), userFrom(r).Username, r.PathValue("service"))
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	// ?limit=N (1 to 500, default 100) and ?before=SEQ page back through the
	// log; "next" is the value to pass as before for the following page.
	limit, before := 100, int64(0)
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			writeError(w, http.StatusBadRequest, "limit must be a number from 1 to 500")
			return
		}
		limit = n
	}
	if v := r.URL.Query().Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "before must be a sequence number")
			return
		}
		before = n
	}
	list, err := s.cfg.DB.AuditBefore(r.Context(), before, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Seq    int64  `json:"seq"`
		TS     int64  `json:"ts"`
		Actor  string `json:"actor"`
		Action string `json:"action"`
		Target string `json:"target"`
		IP     string `json:"ip"`
		Result string `json:"result"`
	}
	out := make([]row, 0, len(list))
	for _, e := range list {
		out = append(out, row{e.Seq, e.TS, e.Actor, e.Action, e.Target, e.IP, e.Result})
	}
	res := map[string]any{"entries": out}
	if len(out) == limit {
		res["next"] = out[len(out)-1].Seq
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.serveHTML(w, r, "index.html")
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	s.serveHTML(w, r, "login.html")
}

func (s *Server) serveHTML(w http.ResponseWriter, r *http.Request, name string) {
	b, err := fsReadFile(s, name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.DB.ListUsers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	type row struct {
		Username string `json:"username"`
		Role     string `json:"role"`
		MFA      bool   `json:"mfa"`
		Disabled bool   `json:"disabled"`
		Created  int64  `json:"created"`
	}
	out := make([]row, 0, len(list))
	for _, u := range list {
		out = append(out, row{u.Username, string(u.Role), u.TOTPEnabled, u.Disabled, u.CreatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	port := ""
	if _, p, err := net.SplitHostPort(r.Host); err == nil {
		port = p
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mfa_required": true,
		"https":        s.cfg.CookieSecure,
		"port":         port,
		"version":      s.cfg.Version,
	})
}

// distroName is the PRETTY_NAME of /etc/os-release, such as "Debian GNU/Linux 13 (trixie)".
func distroName() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if len(v) > 60 {
				v = v[:60]
			}
			return v
		}
	}
	return ""
}
