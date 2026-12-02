package web

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"josjis/internal/actions"
	"josjis/internal/store"
)

// The Server page: operating system updates, automatic updates, swap, time
// zone and host name. Every change goes to the agent, which checks the role
// and the second factor again.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/os/updates", s.api(store.RoleOperator, "update:read", http.HandlerFunc(s.handleOSUpdates)))
		mux.Handle("POST /api/v1/os/updates/check", s.authed(store.RoleOperator, http.HandlerFunc(s.handleOSUpdatesCheck)))
		mux.Handle("POST /api/v1/os/updates/apply", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleOSUpdatesApply)))
		mux.Handle("GET /api/v1/os/unattended", s.api(store.RoleOperator, "update:read", http.HandlerFunc(s.handleUnattendedGet)))
		mux.Handle("POST /api/v1/os/unattended", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleUnattendedSet)))
		mux.Handle("GET /api/v1/server/system", s.api(store.RoleOperator, "system:read", http.HandlerFunc(s.handleSysStatus)))
		mux.Handle("POST /api/v1/server/swap", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSwapSet)))
		mux.Handle("POST /api/v1/server/timezone", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleTimezoneSet)))
		mux.Handle("POST /api/v1/server/hostname", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleHostnameSet)))
		mux.Handle("GET /api/v1/server/ssh-keys", s.api(store.RoleOperator, "security:read", http.HandlerFunc(s.handleSSHKeys)))
		mux.Handle("POST /api/v1/server/ssh-keys", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSSHKeyAdd)))
		mux.Handle("POST /api/v1/server/ssh-keys/remove", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleSSHKeyRemove)))
		mux.HandleFunc("GET /server", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "server.html") })
	})
}

func (s *Server) relay(w http.ResponseWriter, r *http.Request, action string, params any) {
	res, ok := s.callAgent(w, r, action, params)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(res)
}

func (s *Server) handleOSUpdates(w http.ResponseWriter, r *http.Request) {
	s.relay(w, r, "os.updates.list", nil)
}

// handleOSUpdatesCheck refreshes the package lists first, which takes a while, so it is a task.
func (s *Server) handleOSUpdatesCheck(w http.ResponseWriter, r *http.Request) {
	s.startAgentJob(w, r, "os.updates.list", "refresh", map[string]bool{"refresh": true}, "", false, 11*time.Minute)
}

func (s *Server) handleOSUpdatesApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SecurityOnly bool `json:"security_only"`
	}
	if !decode(w, r, &req) {
		return
	}
	target := "all"
	if req.SecurityOnly {
		target = "security"
	}
	s.startAgentJob(w, r, "os.updates.apply", target, map[string]bool{"security_only": req.SecurityOnly}, "", true, 46*time.Minute)
}

func (s *Server) handleUnattendedGet(w http.ResponseWriter, r *http.Request) {
	s.relay(w, r, "os.unattended.get", nil)
}

func (s *Server) handleUnattendedSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled must be true or false")
		return
	}
	target := "off"
	if *req.Enabled {
		target = "on"
	}
	s.startAgentJob(w, r, "os.unattended.set", target, map[string]bool{"enabled": *req.Enabled}, "", true, 16*time.Minute)
}

func (s *Server) handleSysStatus(w http.ResponseWriter, r *http.Request) {
	s.relay(w, r, "sys.status", nil)
}

func (s *Server) handleSwapSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SizeMB *int `json:"size_mb"`
	}
	if !decode(w, r, &req) {
		return
	}
	ok := req.SizeMB != nil && *req.SizeMB == 0
	for _, n := range []int{256, 512, 1024, 2048, 4096, 8192} {
		ok = ok || (req.SizeMB != nil && *req.SizeMB == n)
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "the size must be one of 256, 512, 1024, 2048, 4096 or 8192 MB, or 0 to remove the swap file")
		return
	}
	s.startAgentJob(w, r, "sys.swap.set", itoa(*req.SizeMB)+" MB", map[string]int{"size_mb": *req.SizeMB}, "", true, 21*time.Minute)
}

func (s *Server) handleTimezoneSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Timezone string `json:"timezone"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !actions.ValidTimezone(req.Timezone) {
		writeError(w, http.StatusBadRequest, "unknown time zone")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "sys.timezone.set", map[string]string{"timezone": req.Timezone})
	if !ok {
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "sys.timezone.set", req.Timezone, clientIP(r), "ok", "")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleHostnameSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hostname string `json:"hostname"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !actions.ValidHostname(req.Hostname) {
		writeError(w, http.StatusBadRequest, "a host name is lower-case letters, digits and hyphens, in labels separated by dots, at most 63 characters")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "sys.hostname.set", map[string]string{"hostname": req.Hostname})
	if !ok {
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "sys.hostname.set", req.Hostname, clientIP(r), "ok", "")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

// ---- SSH keys of the login account ----------------------------------------------

var fingerprintRe = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

func (s *Server) handleSSHKeys(w http.ResponseWriter, r *http.Request) {
	s.relay(w, r, "ssh.keys.list", nil)
}

func (s *Server) handleSSHKeyAdd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key string `json:"key"`
	}
	if !decodeLimit(w, r, &req, 12*1024) {
		return
	}
	k := strings.TrimSpace(req.Key)
	if k == "" || len(k) > 8*1024 || strings.ContainsAny(k, "\r\n\x00") {
		writeError(w, http.StatusBadRequest, "paste one public key on one line")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "ssh.keys.add", map[string]string{"key": k})
	if !ok {
		return
	}
	var out struct {
		Added struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"added"`
	}
	_ = json.Unmarshal(res, &out)
	fp := out.Added.Fingerprint
	if !fingerprintRe.MatchString(fp) {
		fp = ""
	}
	s.audit(r.Context(), userFrom(r).Username, "ssh.keys.add", fp, clientIP(r), "ok", "")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleSSHKeyRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Fingerprint string `json:"fingerprint"`
		ConfirmLast bool   `json:"confirm_last"`
	}
	if !decode(w, r, &req) {
		return
	}
	if !fingerprintRe.MatchString(req.Fingerprint) {
		writeError(w, http.StatusBadRequest, "unknown key")
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	res, ok := s.callAgent(w, r, "ssh.keys.remove", map[string]any{"fingerprint": req.Fingerprint, "confirm_last": req.ConfirmLast})
	if !ok {
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "ssh.keys.remove", req.Fingerprint, clientIP(r), "ok", "")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}
