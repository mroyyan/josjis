package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"syscall"
	"time"

	"josjis/internal/notify"
)

const webhookKey = "webhook_url"
const webhookContext = "setting:webhook"

// loadWebhook returns the stored address, opened from its sealed form.
func (s *Server) loadWebhook(ctx context.Context) (string, error) {
	b, err := s.cfg.DB.GetSetting(ctx, webhookKey)
	if err != nil {
		return "", nil
	}
	plain, err := s.cfg.Box.Open(b, webhookContext)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// Notify sends an alert in the background; the scheduler uses it too.
func (s *Server) Notify(event, subject, text string) { s.notifier.Notify(event, subject, text) }

func (s *Server) handleNotifyGet(w http.ResponseWriter, r *http.Request) {
	raw, _ := s.loadWebhook(r.Context())
	host := ""
	if u, err := url.Parse(raw); err == nil && raw != "" {
		host = u.Hostname()
	}
	// The address itself can contain a secret token, so only the host is ever shown.
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": raw != "", "host": host,
		"events": []string{"job.failed", "backup.failed", "site.isolated", "account.locked", "disk.high", "cert.expiring", "scan.found", "scan.failed", "monitor.down", "monitor.up", "metric.cpu", "metric.memory", "metric.disk", "service.down", "service.healed", "service.heal_failed", "redis.stuck", "redis.unstuck", "sync.failed", "sync.recovered", "replication.primary_down", "replication.primary_back", "artifact.auto_activated", "artifact.auto_waiting", "artifact.auto_off"},
	})
}

type notifyRequest struct {
	URL string `json:"url"`
}

func (s *Server) handleNotifySet(w http.ResponseWriter, r *http.Request) {
	var req notifyRequest
	if !decode(w, r, &req) {
		return
	}
	if !s.needReauth(w, r) {
		return
	}
	user, ip := userFrom(r), clientIP(r)
	if req.URL == "" {
		if err := s.cfg.DB.DeleteSetting(r.Context(), webhookKey); err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		s.audit(r.Context(), user.Username, "notifications.clear", "", ip, "ok", "")
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	u, err := notify.ValidateURL(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sealed, err := s.cfg.Box.Seal([]byte(req.URL), webhookContext)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := s.cfg.DB.SetSetting(r.Context(), webhookKey, sealed); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// Only the host goes to the audit log; the path may be a secret.
	s.audit(r.Context(), user.Username, "notifications.set", u.Hostname(), ip, "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "host": u.Hostname()})
}

func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	if !s.apiLimit.AllowAddr("notify-test") {
		writeError(w, http.StatusTooManyRequests, "too many requests")
		return
	}
	if err := s.notifier.Test(r.Context()); err != nil {
		s.audit(r.Context(), userFrom(r).Username, "notifications.test", "", clientIP(r), "failed", "")
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "notifications.test", "", clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Monitor watches things nobody is looking at and raises an alert: for now a
// nearly full disk. It returns when ctx ends.
func (s *Server) Monitor(ctx context.Context) {
	go s.certMonitor(ctx)
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	check := func() {
		var st syscall.Statfs_t
		if err := syscall.Statfs("/", &st); err != nil || st.Blocks == 0 {
			return
		}
		used := 100 - int(100*st.Bavail/st.Blocks)
		if used >= 90 {
			h, _ := os.Hostname()
			s.notifier.Notify("disk.high", "/", "The disk on "+h+" is "+itoa(used)+"% full.")
		}
	}
	check()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}
