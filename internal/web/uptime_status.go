package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"time"

	"josjis/internal/ratelimit"
	"josjis/internal/uptime"
)

// The public status page (GET /status, and the same data as GET /status.json).
//
// It needs no sign-in and is off until an administrator turns it on. It shows
// only what the administrator marked public, by the display name chosen on the
// Uptime page: never a host name, address, port, path, error text or check
// history. It is rendered by the server from a fixed template (all text is
// escaped), has no script, and its one style sheet is inline and allowed by
// hash, so the Content-Security-Policy is `default-src 'none'`. The answer is
// never cached by a browser or proxy. It is rendered at most once every few
// seconds, whatever the number of visitors.
//
// The panel itself stays private: to publish the page, put a reverse proxy in
// front that exposes only /status (see docs/uptime.md); that host name must be
// added to the panel with --allow-host, as for webhooks.
//
// The page has no theme switch: it follows the visitor's system setting
// (prefers-color-scheme), light by default. Its text colours meet WCAG AA on the
// cards in both schemes.

const statusCSS = `:root{color-scheme:light dark;--bg:#fff;--fg:#17181c;--mut:#5d6068;--card:#f5f6f8;--line:#dfe1e6;--ok:#17803f;--warn:#b7791f;--bad:#c53030;--none:#c4c7cf}
@media (prefers-color-scheme:dark){:root{--bg:#111215;--fg:#eceef2;--mut:#9ea2ac;--card:#1a1c21;--line:#2a2d34;--ok:#34c26f;--warn:#f0b13a;--bad:#ff6b6b;--none:#3a3d45}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.5 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{max-width:760px;margin:0 auto;padding:32px 16px 64px}h1{font-size:26px;margin:0 0 4px}h2{font-size:15px;margin:28px 0 8px;color:var(--mut);text-transform:uppercase;letter-spacing:.04em}
.intro{color:var(--mut);margin:0 0 20px;white-space:pre-line}
.banner{padding:16px 18px;border-radius:12px;font-weight:600;border:1px solid var(--line);background:var(--card);border-left:6px solid var(--none)}
.banner.operational{border-left-color:var(--ok)}.banner.partial{border-left-color:var(--warn)}.banner.major{border-left-color:var(--bad)}
.comp{padding:14px 16px;margin:8px 0;border:1px solid var(--line);border-radius:12px;background:var(--card)}
.row{display:flex;justify-content:space-between;gap:12px;align-items:baseline}.name{font-weight:600;overflow-wrap:anywhere}
.st{font-size:14px;font-weight:600}.st.up{color:var(--ok)}.st.down{color:var(--bad)}.st.unknown{color:var(--mut)}
.bars{display:flex;gap:2px;list-style:none;margin:10px 0 4px;padding:0;height:28px}.bars li{flex:1 1 0;min-width:0;border-radius:2px;background:var(--none)}
.bars li.ok{background:var(--ok)}.bars li.warn{background:var(--warn)}.bars li.bad{background:var(--bad)}
.ft{display:flex;justify-content:space-between;color:var(--mut);font-size:13px}
.inc{padding:14px 16px;margin:8px 0;border:1px solid var(--line);border-radius:12px}.inc.open{border-left:6px solid var(--warn)}
.inc .t{font-weight:600;overflow-wrap:anywhere}.inc .m{color:var(--mut);font-size:13px}.inc p{margin:8px 0 0;white-space:pre-line;overflow-wrap:anywhere}
footer{margin-top:32px;color:var(--mut);font-size:13px}`

var statusCSSHash = func() string {
	h := sha256.Sum256([]byte(statusCSS))
	return "'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
}()

// The same policy for the page and the JSON: nothing is loaded from anywhere.
func statusCSP() string {
	return "default-src 'none'; style-src " + statusCSSHash + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

var statusTmpl = template.Must(template.New("status").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="60"><meta name="referrer" content="no-referrer">
<title>{{.Title}}</title><style>` + statusCSS + `</style></head>
<body><main>
<h1>{{.Title}}</h1>
{{if .Intro}}<p class="intro">{{.Intro}}</p>{{end}}
<div class="banner {{.Overall}}" role="status">{{.OverallText}}</div>
{{if .Incidents}}<h2>Incidents</h2>
{{range .Incidents}}<div class="inc{{if .Open}} open{{end}}"><div class="t">{{.Title}}</div><div class="m">{{.StatusText}} &middot; {{.When}}</div>{{if .Body}}<p>{{.Body}}</p>{{end}}</div>
{{end}}{{end}}
{{range .Groups}}<h2>{{.Name}}</h2>
{{range .Components}}<div class="comp"><div class="row"><span class="name">{{.Name}}</span><span class="st {{.Class}}">{{.Text}}</span></div>
<ol class="bars" aria-label="Last 90 days">{{range .Days}}<li class="{{.Class}}" title="{{.Title}}"></li>{{end}}</ol>
<div class="ft"><span>90 days ago</span><span>{{.Uptime}}</span><span>Today</span></div></div>
{{end}}{{end}}
<footer>Updated {{.Updated}}. This page refreshes by itself every minute.</footer>
</main></body></html>
`))

type pubDay struct{ Class, Title string }
type pubComp struct {
	Name, Class, Text, Uptime string
	Days                      []pubDay
	group                     string
	pct                       float64
}
type pubGroup struct {
	Name       string
	Components []pubComp
}
type pubIncident struct {
	Title, Body, StatusText, When string
	Open                          bool
	raw                           string
	updated                       int64
}
type pubPage struct {
	Title, Intro, Overall, OverallText, Updated string
	Groups                                      []pubGroup
	Incidents                                   []pubIncident
}

var incidentText = map[string]string{"investigating": "Investigating", "identified": "Identified", "monitoring": "Monitoring", "resolved": "Resolved"}

const statusStamp = "2006-01-02 15:04 UTC"

// buildStatus makes the public view of the configuration and state. It copies
// display names and results only.
func buildStatus(cfg uptime.Config, st uptime.State, now time.Time) pubPage {
	p := pubPage{Title: cfg.Page.Title, Intro: cfg.Page.Intro, Updated: now.UTC().Format(statusStamp)}
	if p.Title == "" {
		p.Title = "Service status"
	}
	var shown []uptime.Monitor
	order := []string{}
	groups := map[string][]pubComp{}
	for _, m := range cfg.Monitors {
		if !m.Public || !m.Enabled {
			continue
		}
		shown = append(shown, m)
		g := m.Group
		if g == "" {
			g = "Services"
		}
		c := pubComp{Name: m.Name, Class: "unknown", Text: "Checking", Uptime: "No data yet", group: g, pct: -1}
		ms := st[m.ID]
		if ms != nil {
			switch ms.Status {
			case "up":
				c.Class, c.Text = "up", "Operational"
			case "down":
				c.Class, c.Text = "down", "Outage"
			}
			if u := ms.Uptime(now); u >= 0 {
				c.Uptime = fmt.Sprintf("%.2f%% uptime", u)
				c.pct = float64(int(u*100+0.5)) / 100
			}
		}
		var series []uptime.DayPoint
		if ms != nil {
			series = ms.Series(now)
		} else {
			series = (&uptime.MonState{}).Series(now)
		}
		for _, d := range series {
			day := pubDay{Class: "none", Title: d.Day + ": no data"}
			if d.Pct >= 0 {
				day.Title = fmt.Sprintf("%s: %.2f%%", d.Day, d.Pct)
				switch {
				case d.Pct >= 99.9:
					day.Class = "ok"
				case d.Pct >= 95:
					day.Class = "warn"
				default:
					day.Class = "bad"
				}
			}
			c.Days = append(c.Days, day)
		}
		if _, seen := groups[g]; !seen {
			order = append(order, g)
		}
		groups[g] = append(groups[g], c)
	}
	for _, g := range order {
		p.Groups = append(p.Groups, pubGroup{Name: g, Components: groups[g]})
	}
	switch uptime.Overall(shown, st) {
	case "operational":
		p.Overall, p.OverallText = "operational", "All systems operational"
	case "partial":
		p.Overall, p.OverallText = "partial", "Some systems are down"
	case "major":
		p.Overall, p.OverallText = "major", "Major outage"
	default:
		p.Overall, p.OverallText = "none", "No status yet"
	}
	// Open incidents first, then the ones resolved in the last 14 days.
	incs := append([]uptime.Incident(nil), cfg.Incidents...)
	sort.SliceStable(incs, func(i, j int) bool {
		if (incs[i].Resolved == 0) != (incs[j].Resolved == 0) {
			return incs[i].Resolved == 0
		}
		return incs[i].Updated > incs[j].Updated
	})
	for _, in := range incs {
		open := in.Resolved == 0 && in.Status != "resolved"
		if !open && now.Unix()-in.Resolved > 14*24*3600 {
			continue
		}
		p.Incidents = append(p.Incidents, pubIncident{Title: in.Title, Body: in.Body, StatusText: incidentText[in.Status], Open: open, When: time.Unix(in.Updated, 0).UTC().Format(statusStamp), raw: in.Status, updated: in.Updated})
		if len(p.Incidents) >= 20 {
			break
		}
	}
	if open := p.Incidents; len(open) > 0 && open[0].Open && p.Overall == "operational" {
		p.OverallText = "All systems operational (see the incident below)"
	}
	return p
}

type pubJSON struct {
	Status     string        `json:"status"`
	Title      string        `json:"title"`
	Components []pubJSONComp `json:"components"`
	Incidents  []pubJSONInc  `json:"incidents"`
	Updated    int64         `json:"updated"`
}
type pubJSONComp struct {
	Name   string  `json:"name"`
	Group  string  `json:"group"`
	Status string  `json:"status"`
	Uptime float64 `json:"uptime_90d"`
}
type pubJSONInc struct {
	Title   string `json:"title"`
	Body    string `json:"body,omitempty"`
	Status  string `json:"status"`
	Updated int64  `json:"updated"`
}

func buildStatusJSON(now time.Time, p pubPage) pubJSON {
	out := pubJSON{Status: p.Overall, Title: p.Title, Components: []pubJSONComp{}, Incidents: []pubJSONInc{}, Updated: now.Unix()}
	for _, g := range p.Groups {
		for _, c := range g.Components {
			st := c.Class
			out.Components = append(out.Components, pubJSONComp{Name: c.Name, Group: c.group, Status: st, Uptime: c.pct})
		}
	}
	for _, in := range p.Incidents {
		out.Incidents = append(out.Incidents, pubJSONInc{Title: in.Title, Body: in.Body, Status: in.raw, Updated: in.updated})
	}
	return out
}

func (u *uptimeRuntime) limiter() *ratelimit.Limiter {
	u.limOnce.Do(func() { u.lim = ratelimit.New(120, 60, 10000) })
	return u.lim
}

// statusSnapshot returns the rendered page and JSON, or false when the page is off.
func (s *Server) statusSnapshot(r *http.Request) (page, js []byte, ok bool) {
	s.uptime.mu.Lock()
	defer s.uptime.mu.Unlock()
	now := time.Now()
	if !s.uptime.cacheAt.IsZero() && now.Sub(s.uptime.cacheAt) < 5*time.Second {
		return s.uptime.cacheHTML, s.uptime.cacheJSON, s.uptime.cacheHTML != nil
	}
	cfg, st := s.loadUptime(r.Context())
	s.uptime.cacheAt = now
	s.uptime.cacheHTML, s.uptime.cacheJSON = nil, nil
	if !cfg.Page.Enabled {
		return nil, nil, false
	}
	p := buildStatus(cfg, st, now)
	var b bytes.Buffer
	if err := statusTmpl.Execute(&b, p); err != nil {
		return nil, nil, false
	}
	j, err := json.Marshal(buildStatusJSON(now, p))
	if err != nil {
		return nil, nil, false
	}
	s.uptime.cacheHTML, s.uptime.cacheJSON = b.Bytes(), j
	return s.uptime.cacheHTML, s.uptime.cacheJSON, true
}

func statusHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", statusCSP())
	h.Set("Cache-Control", "no-store, max-age=0")
	h.Set("Pragma", "no-cache")
	h.Set("X-Robots-Tag", "noarchive")
}

func (s *Server) statusGate(w http.ResponseWriter, r *http.Request) ([]byte, []byte, bool) {
	statusHeaders(w)
	if !s.uptime.limiter().Allow(s.hookClientIP(r)) {
		w.Header().Set("Retry-After", "10")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("too many requests\n"))
		return nil, nil, false
	}
	page, js, ok := s.statusSnapshot(r)
	if !ok {
		// Off, or not renderable: the same plain answer as any unknown address.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found\n"))
		return nil, nil, false
	}
	return page, js, true
}

func (s *Server) handleStatusPage(w http.ResponseWriter, r *http.Request) {
	page, _, ok := s.statusGate(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page)
}

func (s *Server) handleStatusJSON(w http.ResponseWriter, r *http.Request) {
	_, js, ok := s.statusGate(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(js)
}
