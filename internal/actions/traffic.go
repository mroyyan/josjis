package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"josjis/internal/validate"
)

// What the panel can tell about a site's traffic comes from the per-site access
// log of its web server. Only the end of the file is read, so the picture may
// cover fewer hours than asked for on a very busy site; the answer says from
// when it counts.

const (
	siteTailBytes    = 8 << 20
	summaryTailBytes = 2 << 20
	maxDistinct      = 20000
)

// LogReader reads the end of a log file. The real one only opens the per-site
// logs the panel itself configures.
type LogReader interface {
	Tail(path string, max int64) (data []byte, size int64, err error)
}

var logPathRe = regexp.MustCompile(`^/var/log/(nginx/josjis-|apache2/josjis-|caddy/)[a-z0-9][a-z0-9.-]{0,252}\.(access|error)\.log$`)

type osLogs struct{}

func (osLogs) Tail(path string, max int64) ([]byte, int64, error) {
	if !logPathRe.MatchString(path) || strings.Contains(path, "..") {
		return nil, 0, errors.New("not a site log")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // never block on a FIFO planted at the log path
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, 0, errors.New("not a regular file")
	}
	size := fi.Size()
	off := int64(0)
	if size > max {
		off = size - max
	}
	buf := make([]byte, size-off)
	if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return nil, size, err
	}
	if off > 0 { // the first line is cut in the middle
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
	}
	return buf, size, nil
}

func (e *Env) logReader() LogReader {
	if e.Logs != nil {
		return e.Logs
	}
	return osLogs{}
}

// hit is one request from an access log.
type hit struct {
	t      time.Time
	ip     string
	path   string
	status int
	bytes  int64
}

var combinedRe = regexp.MustCompile(`^(\S+) \S+ \S+ \[([^\]]+)\] "(?:(\S+) (\S+)[^"]*|[^"]*)" (\d{3}) (\d+|-)`)

func parseCombined(line string) (hit, bool) {
	m := combinedRe.FindStringSubmatch(line)
	if m == nil {
		return hit{}, false
	}
	t, err := time.Parse("02/Jan/2006:15:04:05 -0700", m[2])
	if err != nil {
		return hit{}, false
	}
	st, _ := strconv.Atoi(m[5])
	n, _ := strconv.ParseInt(m[6], 10, 64)
	return hit{t: t, ip: m[1], path: m[4], status: st, bytes: n}, true
}

func parseCaddy(line string) (hit, bool) {
	var r struct {
		Ts      float64 `json:"ts"`
		Status  int     `json:"status"`
		Size    int64   `json:"size"`
		Request struct {
			RemoteIP string `json:"remote_ip"`
			ClientIP string `json:"client_ip"`
			URI      string `json:"uri"`
		} `json:"request"`
	}
	if json.Unmarshal([]byte(line), &r) != nil || r.Ts == 0 || r.Status == 0 {
		return hit{}, false
	}
	ip := r.Request.ClientIP
	if ip == "" {
		ip = r.Request.RemoteIP
	}
	return hit{t: time.Unix(int64(r.Ts), 0), ip: ip, path: r.Request.URI, status: r.Status, bytes: r.Size}, true
}

func parseHits(data []byte, server string) []hit {
	parse := parseCombined
	if server == "caddy" {
		parse = parseCaddy
	}
	var out []hit
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		if h, ok := parse(line); ok {
			out = append(out, h)
		}
	}
	return out
}

func cleanPath(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if len(p) > 120 {
		p = p[:120]
	}
	// Keep the path printable; it is shown to people.
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, p)
}

type bucket struct {
	T int64 `json:"t"`
	N int   `json:"n"`
	E int   `json:"e"` // 5xx
}

type countRow struct {
	Key string `json:"key"`
	N   int    `json:"n"`
}

func top(m map[string]int, n int) []countRow {
	rows := make([]countRow, 0, len(m))
	for k, v := range m {
		rows = append(rows, countRow{k, v})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].N != rows[j].N {
			return rows[i].N > rows[j].N
		}
		return rows[i].Key < rows[j].Key
	})
	if len(rows) > n {
		rows = rows[:n]
	}
	return rows
}

// summarize turns hits into hourly buckets for the last hours hours (ending at
// now) and the usual top lists. covered is the time of the first hit read when
// the log did not reach back far enough.
func summarize(hits []hit, now time.Time, hours int, truncated bool) map[string]any {
	end := now.Truncate(time.Hour).Add(time.Hour)
	start := end.Add(-time.Duration(hours) * time.Hour)
	buckets := make([]bucket, hours)
	for i := range buckets {
		buckets[i].T = start.Add(time.Duration(i) * time.Hour).Unix()
	}
	var total, e5, c2, c3, c4 int
	var bytesSent int64
	paths, ips := map[string]int{}, map[string]int{}
	first := time.Time{}
	for _, h := range hits {
		if h.t.Before(start) || !h.t.Before(end) {
			continue
		}
		if first.IsZero() || h.t.Before(first) {
			first = h.t
		}
		i := int(h.t.Sub(start) / time.Hour)
		if i < 0 || i >= hours {
			continue
		}
		buckets[i].N++
		total++
		bytesSent += h.bytes
		switch {
		case h.status >= 500:
			buckets[i].E++
			e5++
		case h.status >= 400:
			c4++
		case h.status >= 300:
			c3++
		default:
			c2++
		}
		if p := cleanPath(h.path); len(paths) < maxDistinct || paths[p] > 0 {
			paths[p]++
		}
		if len(ips) < maxDistinct || ips[h.ip] > 0 {
			ips[h.ip]++
		}
	}
	covered := start.Unix()
	if truncated && !first.IsZero() {
		// The log starts inside the window: count from the first full hour that was read.
		covered = first.Truncate(time.Hour).Add(time.Hour).Unix()
		if covered > end.Unix() {
			covered = end.Unix()
		}
	}
	return map[string]any{"hours": hours, "from": covered, "total": total, "bytes": bytesSent,
		"status":  map[string]int{"2xx": c2, "3xx": c3, "4xx": c4, "5xx": e5},
		"buckets": buckets, "top_paths": top(paths, 10), "top_ips": top(ips, 10)}
}

// logsReady makes sure the site's web server config writes the per-site logs.
// Sites made before this existed get it the first time their traffic is asked for.
func logsReady(ctx context.Context, env *Env, ws webServer, domain string) {
	var conf string
	switch ws.ID() {
	case "nginx":
		conf = nginxDir + "/" + siteFilePfx + domain + ".conf"
	case "apache":
		conf = apacheDir + "/" + siteFilePfx + domain + ".conf"
	default:
		conf = caddyfilePath
	}
	b, err := env.Files.ReadFile(conf)
	if err != nil || strings.Contains(string(b), accessLogPath(ws.ID(), domain)) {
		return
	}
	logsAppliedMu.Lock()
	defer logsAppliedMu.Unlock()
	if logsApplied[ws.ID()] { // one attempt per web server and process is enough
		return
	}
	logsApplied[ws.ID()] = true
	sitesMu.Lock()
	defer sitesMu.Unlock()
	if list, err := loadSites(env); err == nil {
		_ = ws.Apply(ctx, env, list)
	}
}

var (
	logsAppliedMu sync.Mutex
	logsApplied   = map[string]bool{}
)

type statsParams struct {
	Domain string `json:"domain"`
	Hours  int    `json:"hours"`
}

func statsTarget(raw json.RawMessage) string {
	var p statsParams
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

func siteKnown(env *Env, domain string) bool {
	list, err := loadSites(env)
	if err != nil {
		return false
	}
	for _, s := range list {
		if s.Domain == domain && s.Kind != "balance" {
			return true
		}
	}
	return false
}

// SiteStats summarizes a site's traffic from its access log.
var SiteStats = &Def{
	Name: "site.stats", MinRole: RoleOperator, Timeout: 30 * time.Second, Target: statsTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p statsParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if p.Hours == 0 {
			p.Hours = 24
		}
		if p.Hours < 1 || p.Hours > 168 {
			return nil, invalid("the period must be 1 to 168 hours")
		}
		if !siteKnown(env, p.Domain) {
			return nil, invalid("no such site")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		logsReady(ctx, env, ws, p.Domain)
		data, size, err := env.logReader().Tail(accessLogPath(ws.ID(), p.Domain), siteTailBytes)
		if err != nil {
			return map[string]any{"domain": p.Domain, "server": ws.ID(), "recorded": false}, nil
		}
		now := time.Now()
		if env.Now != nil {
			now = env.Now()
		}
		out := summarize(parseHits(data, ws.ID()), now, p.Hours, size > siteTailBytes)
		out["domain"], out["server"], out["recorded"] = p.Domain, ws.ID(), true
		return out, nil
	},
}

type logsParams struct {
	Domain string `json:"domain"`
	Kind   string `json:"kind"`
	Lines  int    `json:"lines"`
}

// SiteLogs shows the last lines of a site's access or error log.
var SiteLogs = &Def{
	Name: "site.logs", MinRole: RoleOperator, Timeout: 30 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p logsParams
		if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
			return "invalid"
		}
		return p.Domain
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p logsParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil || (p.Kind != "access" && p.Kind != "error") {
			return nil, invalid("give the domain and access or error")
		}
		if p.Lines == 0 {
			p.Lines = 100
		}
		if p.Lines < 1 || p.Lines > 500 {
			return nil, invalid("1 to 500 lines")
		}
		if !siteKnown(env, p.Domain) {
			return nil, invalid("no such site")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, err
		}
		logsReady(ctx, env, ws, p.Domain)
		path := accessLogPath(ws.ID(), p.Domain)
		if p.Kind == "error" {
			path = errorLogPath(ws.ID(), p.Domain)
			if path == "" {
				return map[string]any{"lines": []string{}, "available": false}, nil
			}
		}
		data, _, err := env.logReader().Tail(path, 256<<10)
		if err != nil {
			return map[string]any{"lines": []string{}, "available": true}, nil
		}
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > p.Lines {
			lines = lines[len(lines)-p.Lines:]
		}
		for i, l := range lines {
			if len(l) > 600 {
				lines[i] = l[:600] + "…"
			}
		}
		return map[string]any{"lines": lines, "available": true}, nil
	},
}

var (
	trafficMu    sync.Mutex
	trafficCache map[string]any
	trafficAt    time.Time
)

// TrafficSummary adds up the last 24 hours of every site, for the dashboard.
// The answer is kept for a minute: it reads a log per site.
var TrafficSummary = &Def{
	Name: "traffic.summary", MinRole: RoleViewer, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		now := time.Now()
		if env.Now != nil {
			now = env.Now()
		}
		trafficMu.Lock()
		defer trafficMu.Unlock()
		if trafficCache != nil && now.Sub(trafficAt) < time.Minute && env.Now == nil {
			return trafficCache, nil
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return map[string]any{"recorded": false}, nil
		}
		list, err := loadSites(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		var all []hit
		truncated := false
		sites := 0
		for _, s := range list {
			if s.Kind == "balance" {
				continue
			}
			data, size, err := env.logReader().Tail(accessLogPath(ws.ID(), s.Domain), summaryTailBytes)
			if err != nil {
				continue
			}
			sites++
			if size > summaryTailBytes {
				truncated = true
			}
			all = append(all, parseHits(data, ws.ID())...)
		}
		out := summarize(all, now, 24, truncated)
		delete(out, "top_ips")
		out["recorded"], out["sites"] = sites > 0, sites
		trafficCache, trafficAt = out, now
		return out, nil
	},
}
