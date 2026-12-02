package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"josjis/internal/store"
	"josjis/internal/wire"
)

// Certificates: the overview with expiry dates, uploading a certificate of
// one's own, and the Cloudflare token for wildcard certificates. A private
// key or token passes through the panel to the agent once: it is not stored,
// logged, audited or sent back.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("GET /certificates", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "certificates.html") })
		mux.Handle("GET /api/v1/certificates", s.api(store.RoleOperator, "sites:read", http.HandlerFunc(s.handleCertList)))
		mux.Handle("POST /api/v1/sites/{domain}/certificate", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCertUpload)))
		mux.Handle("POST /api/v1/sites/{domain}/certificate/letsencrypt", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCertLetsEncrypt)))
		mux.Handle("PUT /api/v1/dns/cloudflare", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCloudflareSet)))
		mux.Handle("DELETE /api/v1/dns/cloudflare", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleCloudflareClear)))
	})
}

func writeRaw(w http.ResponseWriter, res json.RawMessage) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(res)
}

func (s *Server) handleCertList(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.callAgent(w, r, "cert.list", nil); ok {
		writeRaw(w, res)
	}
}

// certUploadBody is a chain (up to five certificates of 32 KB) and a key of 16 KB, as JSON.
const certUploadBody = 128 * 1024

func (s *Server) handleCertUpload(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	var req struct {
		Cert string `json:"cert"`
		Key  string `json:"key"`
	}
	if !decodeLimit(w, r, &req, certUploadBody) {
		return
	}
	if res, ok := s.callAgent(w, r, "cert.upload", map[string]string{"domain": d, "cert": req.Cert, "key": req.Key}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleCertLetsEncrypt(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deploySite(w, r)
	if !ok {
		return
	}
	if res, ok := s.callAgent(w, r, "cert.use_letsencrypt", map[string]string{"domain": d}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleCloudflareSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &req) {
		return
	}
	if res, ok := s.callAgent(w, r, "dns.cloudflare.set", map[string]string{"token": req.Token}); ok {
		writeRaw(w, res)
	}
}

func (s *Server) handleCloudflareClear(w http.ResponseWriter, r *http.Request) {
	if res, ok := s.callAgent(w, r, "dns.cloudflare.clear", nil); ok {
		writeRaw(w, res)
	}
}

// ---- Expiry alerts ------------------------------------------------------------

// certAlertDays: a certificate with fewer days left than this raises cert.expiring.
const certAlertDays = 14

// certThresholds are the steps at which a certificate is reported again: under
// 14 days, under 7, under 3, and once it has expired.
var certThresholds = []int{3, 7, certAlertDays}

type certRow struct {
	Domain   string `json:"domain"`
	Status   string `json:"status"`
	Source   string `json:"source"`
	NotAfter int64  `json:"not_after"`
	DaysLeft int    `json:"days_left"`
}

// certWatch remembers which certificate was reported at which step, so each
// step is sent once. A renewed certificate has another expiry and starts over.
type certWatch struct {
	mu   sync.Mutex
	sent map[string]bool
}

type certAlert struct{ subject, text string }

func certStep(c certRow) string {
	if c.Status == "expired" || c.DaysLeft < 0 {
		return "expired"
	}
	for _, t := range certThresholds {
		if c.DaysLeft < t {
			return fmt.Sprintf("<%d", t)
		}
	}
	return ""
}

func (w *certWatch) due(list []certRow, host string) []certAlert {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sent == nil {
		w.sent = map[string]bool{}
	}
	var out []certAlert
	current := map[string]int64{}
	for _, c := range list {
		if c.NotAfter != 0 {
			current[c.Domain] = c.NotAfter
		}
		if c.NotAfter == 0 || (c.Status != "ok" && c.Status != "expiring" && c.Status != "expired") {
			continue
		}
		step := certStep(c)
		if step == "" {
			continue
		}
		key := fmt.Sprintf("%s|%d|%s", c.Domain, c.NotAfter, step)
		if w.sent[key] {
			continue
		}
		w.sent[key] = true
		text := fmt.Sprintf("The certificate of %s on %s expires in %d days (%s).", c.Domain, host, c.DaysLeft, time.Unix(c.NotAfter, 0).UTC().Format("2006-01-02"))
		if step == "expired" {
			text = fmt.Sprintf("The certificate of %s on %s has expired (%s). Visitors see a warning.", c.Domain, host, time.Unix(c.NotAfter, 0).UTC().Format("2006-01-02"))
		}
		switch c.Source {
		case "letsencrypt", "caddy":
			text += " It should renew itself; check that the domain still points at this server."
		case "custom":
			text += " It was uploaded by hand: upload a new one on the Certificates page."
		}
		out = append(out, certAlert{subject: c.Domain + " " + step, text: text})
	}
	// Forget certificates that were renewed, so the map stays small. A site that
	// is missing from one answer (a file briefly unreadable) is not forgotten.
	for k := range w.sent {
		var d string
		var na int64
		if i := strings.IndexByte(k, '|'); i > 0 {
			d = k[:i]
			fmt.Sscanf(k[i+1:], "%d", &na)
		}
		if cur, ok := current[d]; ok && cur != na {
			delete(w.sent, k)
		}
	}
	if len(w.sent) > 1000 {
		w.sent = map[string]bool{}
	}
	return out
}

// checkCerts asks the agent for the certificates and sends what is due.
func (s *Server) checkCerts(ctx context.Context, w *certWatch, notify func(event, subject, text string)) {
	if s.cfg.Agent == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(ctx, "cert.list", nil, wire.Actor{User: "monitor", Role: "operator"}, 0)
	if err != nil {
		return
	}
	var out struct {
		Certificates []certRow `json:"certificates"`
	}
	if json.Unmarshal(res, &out) != nil {
		return
	}
	host, _ := os.Hostname()
	for _, a := range w.due(out.Certificates, host) {
		notify("cert.expiring", a.subject, a.text)
	}
}

// certMonitor checks the certificates a few minutes after start and then once a day.
func (s *Server) certMonitor(ctx context.Context) {
	w := &certWatch{}
	first := time.NewTimer(2 * time.Minute)
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-first.C:
	}
	s.checkCerts(ctx, w, s.notifier.Notify)
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.checkCerts(ctx, w, s.notifier.Notify)
		}
	}
}
