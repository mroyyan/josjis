package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"josjis/internal/store"
	"josjis/internal/wire"
)

// Monitoring history: the panel takes one sample of the server's health a
// minute (CPU load against the number of cores, memory, disk of /, network
// speed and the load), keeps them for 14 days in its own database, and raises
// an alert when a threshold the administrator chose is crossed.

func init() {
	extraRoutes = append(extraRoutes, func(s *Server, mux *http.ServeMux) {
		mux.Handle("GET /api/v1/metrics", s.api(store.RoleViewer, "system:read", http.HandlerFunc(s.handleMetrics)))
		mux.Handle("GET /api/v1/metrics/alerts", s.api(store.RoleViewer, "system:read", http.HandlerFunc(s.handleMetricAlertsGet)))
		mux.Handle("POST /api/v1/metrics/alerts", s.authed(store.RoleAdmin, http.HandlerFunc(s.handleMetricAlertsSet)))
		mux.HandleFunc("GET /monitoring", func(w http.ResponseWriter, r *http.Request) { s.serveHTML(w, r, "monitoring.html") })
	})
}

const (
	sampleEvery     = time.Minute
	maxMetricPoints = 300
	maxMetricHours  = 336
	metricAlertsKey = "metrics_alerts"
	// Samples further apart than this are not used to compute a network speed.
	maxRateGap = 5 * time.Minute
)

// diskUsage reports the used and total bytes of /. Tests replace it.
var diskUsage = func() (used, total uint64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) != nil || st.Blocks == 0 {
		return 0, 0, false
	}
	bs := uint64(st.Bsize)
	return (st.Blocks - st.Bfree) * bs, st.Blocks * bs, true
}

// cpuCores is the number of cores the load is compared with. Tests replace it.
var cpuCores = runtime.NumCPU

// alertConfig is what the administrator chose. A percent of 0 turns that alert off.
type alertConfig struct {
	CPUPercent  int `json:"cpu_percent"`
	CPUMinutes  int `json:"cpu_minutes"`
	MemPercent  int `json:"mem_percent"`
	DiskPercent int `json:"disk_percent"`
}

var defaultAlerts = alertConfig{CPUPercent: 90, CPUMinutes: 10, MemPercent: 90, DiskPercent: 0}

func (c alertConfig) valid() error {
	if c.CPUPercent != 0 && (c.CPUPercent < 10 || c.CPUPercent > 1000) {
		return fmt.Errorf("the CPU threshold must be 10 to 1000 percent, or 0 for off")
	}
	if c.CPUMinutes < 1 || c.CPUMinutes > 60 {
		return fmt.Errorf("the CPU duration must be 1 to 60 minutes")
	}
	if c.MemPercent != 0 && (c.MemPercent < 10 || c.MemPercent > 99) {
		return fmt.Errorf("the memory threshold must be 10 to 99 percent, or 0 for off")
	}
	if c.DiskPercent != 0 && (c.DiskPercent < 10 || c.DiskPercent > 99) {
		return fmt.Errorf("the disk threshold must be 10 to 99 percent, or 0 for off")
	}
	return nil
}

func (s *Server) loadAlerts(ctx context.Context) alertConfig {
	b, err := s.cfg.DB.GetSetting(ctx, metricAlertsKey)
	if err != nil {
		return defaultAlerts
	}
	var c alertConfig
	if json.Unmarshal(b, &c) != nil || c.valid() != nil {
		return defaultAlerts
	}
	return c
}

// alertEvent is one message to send.
type alertEvent struct{ event, subject, text string }

// memSamples is how many samples in a row memory must stay high, so that a
// short spike (a package install, a backup) does not raise an alert.
const memSamples = 3

// alertState remembers what is raised now. An alert is raised once when its
// condition starts, and cleared, with a message, only when the value falls a
// margin below the threshold, so a value hovering at the line does not flap.
type alertState struct {
	cpuOver, memOver     int
	cpuOn, memOn, diskOn bool
}

// margin is how far below the threshold (in tenths of a percent) a value must
// fall before an alert is cleared: a tenth of the threshold, at least 5 points.
func margin(pct int) int64 {
	m := pct / 10
	if m < 5 {
		m = 5
	}
	return int64(m) * 10
}

func pct10(v int64) string {
	return strconv.FormatInt(v/10, 10) + "%"
}

func (a *alertState) step(m store.Metric, c alertConfig, cores int) []alertEvent {
	var out []alertEvent
	// CPU: above the threshold for N samples (minutes) in a row.
	if c.CPUPercent == 0 {
		a.cpuOver, a.cpuOn = 0, false
	} else {
		th := int64(c.CPUPercent) * 10
		if m.CPU >= th {
			a.cpuOver++
		} else {
			a.cpuOver = 0
		}
		if !a.cpuOn && a.cpuOver >= c.CPUMinutes {
			a.cpuOn = true
			out = append(out, alertEvent{"metric.cpu", "high", fmt.Sprintf("CPU load has been at or above %d%% of %d cores for %d minutes (now %s).", c.CPUPercent, cores, c.CPUMinutes, pct10(m.CPU))})
		} else if a.cpuOn && m.CPU < th-margin(c.CPUPercent) {
			a.cpuOn = false
			out = append(out, alertEvent{"metric.cpu", "normal", fmt.Sprintf("CPU load is back to normal (now %s).", pct10(m.CPU))})
		}
	}
	if c.MemPercent == 0 {
		a.memOver, a.memOn = 0, false
	} else {
		th := int64(c.MemPercent) * 10
		if m.Mem >= th {
			a.memOver++
		} else {
			a.memOver = 0
		}
		if !a.memOn && a.memOver >= memSamples {
			a.memOn = true
			out = append(out, alertEvent{"metric.memory", "high", fmt.Sprintf("Memory use is at %s (alert at %d%%).", pct10(m.Mem), c.MemPercent)})
		} else if a.memOn && m.Mem < th-margin(c.MemPercent) {
			a.memOn = false
			out = append(out, alertEvent{"metric.memory", "normal", fmt.Sprintf("Memory use is back to normal (now %s).", pct10(m.Mem))})
		}
	}
	if c.DiskPercent == 0 {
		a.diskOn = false
	} else {
		th := int64(c.DiskPercent) * 10
		if !a.diskOn && m.Disk >= th {
			a.diskOn = true
			out = append(out, alertEvent{"metric.disk", "high", fmt.Sprintf("The disk is %s full (alert at %d%%).", pct10(m.Disk), c.DiskPercent)})
		} else if a.diskOn && m.Disk < th-margin(c.DiskPercent) {
			a.diskOn = false
			out = append(out, alertEvent{"metric.disk", "normal", fmt.Sprintf("Disk use is back to normal (now %s).", pct10(m.Disk))})
		}
	}
	return out
}

// sampler carries what one sample needs from the one before.
type sampler struct {
	prevRX, prevTX uint64
	prevAt         int64
	havePrev       bool
	lastPrune      int64
	alerts         alertState
}

var monitorActor = wire.Actor{User: "monitor", Role: "viewer"}

// sampleOnce takes one sample, stores it and raises alerts. It reports false
// when the agent could not be asked (nothing is stored then).
func (s *Server) sampleOnce(ctx context.Context, sm *sampler) bool {
	now := s.cfg.DB.Now().Unix()
	if now-sm.lastPrune >= 3600 {
		if _, err := s.cfg.DB.PruneMetrics(ctx); err == nil {
			sm.lastPrune = now
		}
	}
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	res, err := s.cfg.Agent.Do(actx, "system.info", nil, monitorActor, 0)
	cancel()
	if err != nil {
		return false
	}
	var info struct {
		MemTotal int64    `json:"mem_total_kb"`
		MemAvail int64    `json:"mem_available_kb"`
		Load     []string `json:"load"`
		RX       *uint64  `json:"net_rx"`
		TX       *uint64  `json:"net_tx"`
	}
	if json.Unmarshal(res, &info) != nil {
		return false
	}
	m := store.Metric{TS: now, RX: -1, TX: -1}
	cores := cpuCores()
	if cores < 1 {
		cores = 1
	}
	if len(info.Load) > 0 {
		if l, err := strconv.ParseFloat(info.Load[0], 64); err == nil && l >= 0 && l < 1e6 {
			m.Load = int64(l*100 + 0.5)
			m.CPU = int64(l*1000/float64(cores) + 0.5)
		}
	}
	if info.MemTotal > 0 && info.MemAvail >= 0 && info.MemAvail <= info.MemTotal {
		m.Mem = (info.MemTotal - info.MemAvail) * 1000 / info.MemTotal
	}
	if used, total, ok := diskUsage(); ok && total > 0 {
		m.Disk = int64(used * 1000 / total)
	}
	if info.RX != nil && info.TX != nil {
		dt := now - sm.prevAt
		// A counter that went down means a reboot or a removed interface: no speed this time.
		if sm.havePrev && dt > 0 && dt <= int64(maxRateGap/time.Second) && *info.RX >= sm.prevRX && *info.TX >= sm.prevTX {
			m.RX = int64((*info.RX - sm.prevRX) / uint64(dt))
			m.TX = int64((*info.TX - sm.prevTX) / uint64(dt))
		}
		sm.prevRX, sm.prevTX, sm.prevAt, sm.havePrev = *info.RX, *info.TX, now, true
	}
	if err := s.cfg.DB.AddMetric(ctx, m); err != nil {
		s.cfg.Log.Warn("metrics: sample not stored", "err", err)
	}
	for _, e := range sm.alerts.step(m, s.loadAlerts(ctx), cores) {
		s.notifier.Notify(e.event, e.subject, e.text)
	}
	s.alertSnap.set(sm.alerts)
	return true
}

// Sample takes a sample a minute until ctx ends.
func (s *Server) Sample(ctx context.Context) {
	sm := &sampler{}
	t := time.NewTicker(sampleEvery)
	defer t.Stop()
	s.sampleOnce(ctx, sm)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sampleOnce(ctx, sm)
		}
	}
}

// downsample averages samples into at most max buckets of whole minutes
// covering [from, to). A bucket without samples is left out, so a gap stays a gap.
func downsample(ms []store.Metric, from, to int64, max int) (int64, []store.Metric) {
	span := to - from
	if span < 60 {
		span = 60
	}
	step := (span + int64(max) - 1) / int64(max)
	step = ((step + 59) / 60) * 60
	type acc struct {
		n, cpu, mem, disk, load int64
		nn, rx, tx              int64
	}
	n := int((span + step - 1) / step)
	b := make([]acc, n)
	for _, m := range ms {
		if m.TS < from || m.TS >= from+int64(n)*step {
			continue
		}
		i := (m.TS - from) / step
		a := &b[i]
		a.n++
		a.cpu += m.CPU
		a.mem += m.Mem
		a.disk += m.Disk
		a.load += m.Load
		if m.RX >= 0 && m.TX >= 0 {
			a.nn++
			a.rx += m.RX
			a.tx += m.TX
		}
	}
	out := make([]store.Metric, 0, n)
	for i, a := range b {
		if a.n == 0 {
			continue
		}
		p := store.Metric{TS: from + int64(i)*step, CPU: a.cpu / a.n, Mem: a.mem / a.n, Disk: a.disk / a.n, Load: a.load / a.n, RX: -1, TX: -1}
		if a.nn > 0 {
			p.RX, p.TX = a.rx/a.nn, a.tx/a.nn
		}
		out = append(out, p)
	}
	return step, out
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	hours := 1
	if v := r.URL.Query().Get("hours"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxMetricHours || len(v) > 3 {
			writeError(w, http.StatusBadRequest, "hours must be a number from 1 to 336")
			return
		}
		hours = n
	}
	to := s.cfg.DB.Now().Unix() + 1
	from := to - int64(hours)*3600
	ms, err := s.cfg.DB.MetricsSince(r.Context(), from)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	step, pts := downsample(ms, from, to, maxMetricPoints)
	writeJSON(w, http.StatusOK, map[string]any{
		"hours": hours, "from": from, "to": to, "step": step, "cores": cpuCores(), "points": pts,
		"units": map[string]string{"cpu": "tenths of a percent of all cores", "mem": "tenths of a percent", "disk": "tenths of a percent", "load": "hundredths", "rx": "bytes per second, -1 unknown", "tx": "bytes per second, -1 unknown"},
	})
}

func (s *Server) handleMetricAlertsGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.loadAlerts(r.Context()))
}

func (s *Server) handleMetricAlertsSet(w http.ResponseWriter, r *http.Request) {
	var c alertConfig
	if !decode(w, r, &c) {
		return
	}
	if err := c.valid(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	b, _ := json.Marshal(c)
	if err := s.cfg.DB.SetSetting(r.Context(), metricAlertsKey, b); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r.Context(), userFrom(r).Username, "metrics.alerts", "", clientIP(r), "ok", string(b))
	writeJSON(w, http.StatusOK, c)
}
