package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/store"
	"josjis/internal/wire"
)

// Prometheus endpoint. GET /api/v1/metrics/prometheus answers in the text
// exposition format (version 0.0.4) to a scraper that sends a bearer token with
// the metrics:read scope. Nothing else opens it: a browser session is refused,
// and a metrics:read token reaches no other route. It is off until an
// administrator turns it on. It only reports what the panel and the agent
// already tell any signed-in user: no secrets, no file paths, no log lines.

const (
	scopeMetricsRead = "metrics:read"
	promEnabledKey   = "prometheus.enabled"
	promContentType  = "text/plain; version=0.0.4; charset=utf-8"
	// A scrape within this long of the last one gets the same answer, so a
	// short scrape interval does not become a stream of agent calls.
	promCacheFor = 15 * time.Second
)

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/metrics/prometheus", s.api(store.RoleViewer, scopeMetricsRead, s.tokenOnly(http.HandlerFunc(s.handleProm))))
		mux.Handle("GET /api/v1/metrics/prometheus/settings", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePromGet)))
		mux.Handle("PUT /api/v1/metrics/prometheus/settings", s.authed(store.RoleAdmin, http.HandlerFunc(s.handlePromSet)))
	})
}

// tokenOnly refuses a request that did not come with an API token. The api
// wrapper lets a browser session through when there is no Authorization
// header; this endpoint must not.
func (s *Server) tokenOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, _ := r.Context().Value(keyViaToken).(bool); !v {
			writeError(w, http.StatusUnauthorized, "this route takes only an API token with the metrics:read scope")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) promEnabled(ctx context.Context) bool {
	b, err := s.cfg.DB.GetSetting(ctx, promEnabledKey)
	return err == nil && string(b) == "1"
}

func (s *Server) handlePromGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"enabled": s.promEnabled(r.Context()), "path": "/api/v1/metrics/prometheus", "scope": scopeMetricsRead})
}

func (s *Server) handlePromSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if !decode(w, r, &req) {
		return
	}
	// Opening the metrics endpoint is an exposure: it needs a fresh second factor (turning it off does not).
	if req.Enabled && !s.needReauth(w, r) {
		return
	}
	var err error
	if req.Enabled {
		err = s.cfg.DB.SetSetting(r.Context(), promEnabledKey, []byte("1"))
	} else {
		err = s.cfg.DB.DeleteSetting(r.Context(), promEnabledKey)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	state := "off"
	if req.Enabled {
		state = "on"
	}
	s.audit(r.Context(), userFrom(r).Username, "prometheus.set", state, clientIP(r), "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{"enabled": req.Enabled})
}

func (s *Server) handleProm(w http.ResponseWriter, r *http.Request) {
	if !s.promEnabled(r.Context()) {
		writeError(w, http.StatusNotFound, "the Prometheus endpoint is not turned on")
		return
	}
	out := s.promBody(r.Context())
	w.Header().Set("Content-Type", promContentType)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out)
}

// ---- Alert snapshot -----------------------------------------------------------

// alertSnapshot is what the sampler last found to be firing.
type alertSnapshot struct {
	mu            sync.Mutex
	cpu, mem, dsk bool
	known         bool
}

func (a *alertSnapshot) set(st alertState) {
	a.mu.Lock()
	a.cpu, a.mem, a.dsk, a.known = st.cpuOn, st.memOn, st.diskOn, true
	a.mu.Unlock()
}

func (a *alertSnapshot) get() (cpu, mem, disk, known bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cpu, a.mem, a.dsk, a.known
}

// ---- Collection ---------------------------------------------------------------

type promCache struct {
	mu   sync.Mutex
	at   time.Time
	body []byte
}

var promActor = wire.Actor{User: "monitor", Role: "operator"}

func (s *Server) promBody(ctx context.Context) []byte {
	s.prom.mu.Lock()
	defer s.prom.mu.Unlock()
	now := time.Now()
	if s.prom.body != nil && now.Sub(s.prom.at) < promCacheFor {
		return s.prom.body
	}
	// The body is shared for a few seconds, so it is built on its own clock, not on the first caller's request.
	cctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	s.prom.body = s.collectProm(cctx)
	s.prom.at = now
	return s.prom.body
}

func (s *Server) promCall(ctx context.Context, action string, params any, out any) bool {
	if s.cfg.Agent == nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(cctx, action, params, promActor, 0)
	return err == nil && json.Unmarshal(res, out) == nil
}

func (s *Server) collectProm(ctx context.Context) []byte {
	var p promWriter
	agentOK := false

	var info struct {
		MemTotal int64    `json:"mem_total_kb"`
		MemAvail int64    `json:"mem_available_kb"`
		Load     []string `json:"load"`
		Uptime   *int64   `json:"uptime_seconds"`
		RX       *uint64  `json:"net_rx"`
		TX       *uint64  `json:"net_tx"`
	}
	if s.promCall(ctx, "system.info", nil, &info) {
		agentOK = true
		cores := cpuCores()
		if cores < 1 {
			cores = 1
		}
		p.gauge("josjis_cpu_cores", "Number of CPU cores.", nil, float64(cores))
		names := []string{"josjis_load1", "josjis_load5", "josjis_load15"}
		mins := []string{"1", "5", "15"}
		for i, n := range names {
			if i >= len(info.Load) {
				break
			}
			if v, err := strconv.ParseFloat(info.Load[i], 64); err == nil && v >= 0 && v < 1e6 {
				p.gauge(n, "Load average over "+mins[i]+" minutes.", nil, v)
				if i == 0 {
					p.gauge("josjis_cpu_load_ratio", "One-minute load average divided by the number of cores.", nil, v/float64(cores))
				}
			}
		}
		if info.MemTotal > 0 && info.MemAvail >= 0 && info.MemAvail <= info.MemTotal {
			p.gauge("josjis_memory_total_bytes", "Total memory.", nil, float64(info.MemTotal)*1024)
			p.gauge("josjis_memory_available_bytes", "Memory available to programs.", nil, float64(info.MemAvail)*1024)
			p.gauge("josjis_memory_used_ratio", "Share of memory in use, 0 to 1.", nil, float64(info.MemTotal-info.MemAvail)/float64(info.MemTotal))
		}
		if info.Uptime != nil {
			p.gauge("josjis_uptime_seconds", "Seconds since the server started.", nil, float64(*info.Uptime))
		}
		if info.RX != nil && info.TX != nil {
			p.family("josjis_network_receive_bytes_total", "counter", "Bytes received on all network interfaces except loopback.", nil, float64(*info.RX))
			p.family("josjis_network_transmit_bytes_total", "counter", "Bytes sent on all network interfaces except loopback.", nil, float64(*info.TX))
		}
	}
	if used, total, ok := diskUsage(); ok && total > 0 {
		p.gauge("josjis_disk_total_bytes", "Size of the disk holding /.", nil, float64(total))
		p.gauge("josjis_disk_used_bytes", "Used space on the disk holding /.", nil, float64(used))
		p.gauge("josjis_disk_used_ratio", "Share of the disk in use, 0 to 1.", nil, float64(used)/float64(total))
	}
	p.gauge("josjis_agent_up", "1 if the panel's agent answered during this scrape.", nil, b2f(agentOK))

	var sites struct {
		Sites []struct{} `json:"sites"`
	}
	if s.promCall(ctx, "site.list", nil, &sites) {
		p.gauge("josjis_sites", "Number of websites on this server.", nil, float64(len(sites.Sites)))
	}

	var certs struct {
		Certificates []certRow `json:"certificates"`
	}
	if s.promCall(ctx, "cert.list", nil, &certs) {
		rows := certs.Certificates
		sort.Slice(rows, func(i, j int) bool { return rows[i].Domain < rows[j].Domain })
		first := true
		for _, c := range rows {
			if c.NotAfter == 0 {
				continue
			}
			if first {
				p.header("josjis_certificate_days_left", "gauge", "Days until the certificate of a site expires; negative once it has expired.")
				first = false
			}
			p.sample("josjis_certificate_days_left", [][2]string{{"site", c.Domain}}, float64(c.DaysLeft))
		}
	}

	cpu, mem, dsk, known := s.alertSnap.get()
	if known {
		p.header("josjis_alert_firing", "gauge", "1 while a resource alert chosen on the Monitoring page is raised.")
		p.sample("josjis_alert_firing", [][2]string{{"alert", "cpu"}}, b2f(cpu))
		p.sample("josjis_alert_firing", [][2]string{{"alert", "disk"}}, b2f(dsk))
		p.sample("josjis_alert_firing", [][2]string{{"alert", "memory"}}, b2f(mem))
	}

	// Services: every installed component that runs as a managed service.
	var comps struct {
		Components []struct {
			ID        string `json:"id"`
			Installed bool   `json:"installed"`
		} `json:"components"`
	}
	if s.promCall(ctx, "component.list", nil, &comps) {
		installed := map[string]bool{}
		for _, c := range comps.Components {
			if c.Installed {
				installed[c.ID] = true
			}
		}
		var names []string
		for _, c := range actions.Catalog() {
			if c.Service != "" && installed[c.ID] {
				names = append(names, c.Service)
			}
		}
		sort.Strings(names)
		first := true
		for _, n := range names {
			var st struct {
				State string `json:"state"`
			}
			if !s.promCall(ctx, "service.status", map[string]string{"service": n}, &st) || st.State == "unknown" {
				continue
			}
			if first {
				p.header("josjis_service_up", "gauge", "1 if a managed service is active, 0 if it is stopped or failed.")
				first = false
			}
			p.sample("josjis_service_up", [][2]string{{"service", n}}, b2f(st.State == "active" || st.State == "activating"))
		}
	}
	return p.bytes()
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// ---- Text format --------------------------------------------------------------

// promWriter builds the Prometheus text exposition format, version 0.0.4.
type promWriter struct{ buf bytes.Buffer }

func (p *promWriter) bytes() []byte { return p.buf.Bytes() }

func (p *promWriter) header(name, typ, help string) {
	fmt.Fprintf(&p.buf, "# HELP %s %s\n# TYPE %s %s\n", name, escapeHelp(help), name, typ)
}

func (p *promWriter) sample(name string, labels [][2]string, v float64) {
	p.buf.WriteString(name)
	if len(labels) > 0 {
		p.buf.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				p.buf.WriteByte(',')
			}
			p.buf.WriteString(l[0] + `="` + escapeLabel(l[1]) + `"`)
		}
		p.buf.WriteByte('}')
	}
	p.buf.WriteByte(' ')
	p.buf.WriteString(formatFloat(v))
	p.buf.WriteByte('\n')
}

func (p *promWriter) family(name, typ, help string, labels [][2]string, v float64) {
	p.header(name, typ, help)
	p.sample(name, labels, v)
}

func (p *promWriter) gauge(name, help string, labels [][2]string, v float64) {
	p.family(name, "gauge", help, labels, v)
}

func formatFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func escapeHelp(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(s)
}

func escapeLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}
