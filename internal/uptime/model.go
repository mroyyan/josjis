package uptime

import (
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"josjis/internal/validate"
)

// Limits. They keep the stored state small (about 10 KB a monitor).
const (
	MaxMonitors   = 30
	MaxIncidents  = 50
	MaxChecks     = 100
	KeepDays      = 90
	FailsForDown  = 2 // consecutive failed checks before a monitor is down
	MinInterval   = 1
	MaxInterval   = 60
	maxName       = 60
	maxGroup      = 40
	maxKeyword    = 100
	maxPath       = 200
	maxIncTitle   = 100
	maxIncBody    = 1000
	maxStatusText = 300
)

// Monitor is the configuration of one check.
type Monitor struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`   // http, tcp or ping
	Source       string `json:"source"` // site (one of this server's sites) or host (a public host name)
	Host         string `json:"host"`
	Scheme       string `json:"scheme,omitempty"`
	Port         int    `json:"port,omitempty"`
	Path         string `json:"path,omitempty"`
	ExpectStatus int    `json:"expect_status,omitempty"`
	Keyword      string `json:"keyword,omitempty"`
	Interval     int    `json:"interval"` // minutes
	Enabled      bool   `json:"enabled"`
	Public       bool   `json:"public"`
	Direct       bool   `json:"direct,omitempty"` // a site monitor connects to this server itself, not to what its DNS says
	Group        string `json:"group,omitempty"`
}

// Target is what the checker connects to.
func (m Monitor) Target() Target {
	return Target{Type: m.Type, Host: m.Host, Scheme: m.Scheme, Port: m.Port, Path: m.Path, ExpectStatus: m.ExpectStatus, Keyword: m.Keyword, Local: m.Direct && m.Source == "site" && m.Type == "http"}
}

var (
	pathRe = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/?-]{0,199}$`)
	idRe   = regexp.MustCompile(`^m[0-9a-f]{8}$`)
	incRe  = regexp.MustCompile(`^i[0-9a-f]{8}$`)
)

// ValidID reports whether s looks like a monitor id.
func ValidID(s string) bool { return idRe.MatchString(s) }

// ValidIncidentID reports whether s looks like an incident id.
func ValidIncidentID(s string) bool { return incRe.MatchString(s) }

// plainText accepts text with no control characters, no angle brackets (they
// have no use here and make pasted markup visible as an error), at most max runes.
func plainText(s string, min, max int, multiline bool) error {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < min || n > max {
		return errors.New("the text has the wrong length")
	}
	for _, r := range s {
		if r == '<' || r == '>' || r == 0x7f || (r < 0x20 && !(multiline && (r == '\n'))) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return errors.New("the text has a character that is not allowed")
		}
	}
	return nil
}

// badSuffix are names that never are public.
var badSuffix = []string{".local", ".localhost", ".internal", ".lan", ".home", ".corp", ".intranet", ".arpa", ".onion"}

// ValidHost checks a host name that is checked from the panel: a DNS name in
// lower case with at least two labels, never an address.
func ValidHost(h string) error {
	if err := validate.Domain(h); err != nil {
		return errors.New("enter a host name such as www.example.com (no address, no port, lower case)")
	}
	for _, s := range badSuffix {
		if strings.HasSuffix(h, s) {
			return errors.New("that name cannot be a public host")
		}
	}
	return nil
}

// Validate checks a monitor. ID is not checked here. For source "site" the
// caller must also check that the host is one of the server's sites.
func (m *Monitor) Validate() error {
	m.Name = strings.TrimSpace(m.Name)
	if err := plainText(m.Name, 1, maxName, false); err != nil {
		return errors.New("the name must be 1 to 60 characters without control characters or < >")
	}
	m.Group = strings.TrimSpace(m.Group)
	if m.Group != "" {
		if err := plainText(m.Group, 1, maxGroup, false); err != nil {
			return errors.New("the group must be up to 40 characters without control characters or < >")
		}
	}
	if m.Source != "site" && m.Source != "host" {
		return errors.New("the source is a site of this server or a public host")
	}
	if m.Direct && (m.Source != "site" || m.Type != "http") {
		return errors.New("checking this server directly is only for a web address of one of this server's websites")
	}
	if err := ValidHost(m.Host); err != nil {
		return err
	}
	if m.Interval < MinInterval || m.Interval > MaxInterval {
		return errors.New("the interval is 1 to 60 minutes")
	}
	switch m.Type {
	case "http":
		if m.Scheme != "http" && m.Scheme != "https" {
			return errors.New("the scheme is http or https")
		}
		if m.Port != 0 && (m.Port < 1 || m.Port > 65535) {
			return errors.New("the port is 1 to 65535")
		}
		if m.Path == "" {
			m.Path = "/"
		}
		if len(m.Path) > maxPath || !pathRe.MatchString(m.Path) {
			return errors.New("the path starts with / and uses letters, digits and - . _ ~ / ? = & % only (up to 200 characters)")
		}
		if strings.Contains(m.Path, "//") && strings.HasPrefix(m.Path, "//") {
			return errors.New("the path must not start with //")
		}
		if m.ExpectStatus != 0 && (m.ExpectStatus < 100 || m.ExpectStatus > 599) {
			return errors.New("the expected status is 100 to 599, or empty for any 2xx or 3xx")
		}
		if m.Keyword != "" {
			if err := plainText(m.Keyword, 1, maxKeyword, false); err != nil {
				return errors.New("the keyword is up to 100 characters without control characters or < >")
			}
		}
	case "tcp":
		if m.Port < 1 || m.Port > 65535 {
			return errors.New("a TCP check needs a port from 1 to 65535")
		}
		if m.Scheme != "" || m.Path != "" || m.ExpectStatus != 0 || m.Keyword != "" {
			return errors.New("a TCP check has no scheme, path, status or keyword")
		}
	case "ping":
		// Only the host: the count, the wait and the size of the echo requests are fixed.
		if m.Port != 0 || m.Scheme != "" || m.Path != "" || m.ExpectStatus != 0 || m.Keyword != "" {
			return errors.New("a ping check has no port, scheme, path, status or keyword")
		}
	default:
		return errors.New("the type is http, tcp or ping")
	}
	return nil
}

// StatusPage is the public page's settings. It is off by default.
type StatusPage struct {
	Enabled bool   `json:"enabled"`
	Title   string `json:"title"`
	Intro   string `json:"intro,omitempty"`
}

// Validate checks the settings and fills in the default title.
func (p *StatusPage) Validate() error {
	p.Title = strings.TrimSpace(p.Title)
	if p.Title == "" {
		p.Title = "Service status"
	}
	if err := plainText(p.Title, 1, maxName, false); err != nil {
		return errors.New("the title must be 1 to 60 characters without control characters or < >")
	}
	p.Intro = strings.TrimSpace(p.Intro)
	if p.Intro != "" {
		if err := plainText(p.Intro, 1, maxStatusText, true); err != nil {
			return errors.New("the introduction is up to 300 characters without control characters or < >")
		}
	}
	return nil
}

// Incident is a manual note on the status page.
type Incident struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
	Status   string `json:"status"` // investigating, identified, monitoring, resolved
	Created  int64  `json:"created"`
	Updated  int64  `json:"updated"`
	Resolved int64  `json:"resolved,omitempty"`
}

var incidentStatus = map[string]bool{"investigating": true, "identified": true, "monitoring": true, "resolved": true}

// Validate checks the editable fields of an incident.
func (i *Incident) Validate() error {
	i.Title = strings.TrimSpace(i.Title)
	if err := plainText(i.Title, 1, maxIncTitle, false); err != nil {
		return errors.New("the title must be 1 to 100 characters without control characters or < >")
	}
	i.Body = strings.TrimSpace(i.Body)
	if i.Body != "" {
		if err := plainText(i.Body, 1, maxIncBody, true); err != nil {
			return errors.New("the text is up to 1000 characters without control characters or < >")
		}
	}
	if !incidentStatus[i.Status] {
		return errors.New("the status is investigating, identified, monitoring or resolved")
	}
	return nil
}

// Config is everything the administrator sets.
type Config struct {
	Monitors  []Monitor  `json:"monitors"`
	Page      StatusPage `json:"page"`
	Incidents []Incident `json:"incidents"`
}

// Day is the result of one UTC day: checks that passed, and all checks.
type Day struct {
	Up int `json:"u"`
	N  int `json:"n"`
}

// Check is one stored check.
type Check struct {
	T    int64  `json:"t"`
	OK   bool   `json:"ok"`
	Ms   int64  `json:"ms"`
	Code int    `json:"code,omitempty"`
	Err  string `json:"err,omitempty"`
	Lost int    `json:"lost,omitempty"` // ping: echo requests lost, of PingCount
}

// MonState is the history of one monitor.
type MonState struct {
	Status  string         `json:"status,omitempty"` // up, down or empty before the first check
	Since   int64          `json:"since,omitempty"`
	Fails   int            `json:"fails,omitempty"`
	LastRun int64          `json:"last_run,omitempty"`
	Note    string         `json:"note,omitempty"`
	Checks  []Check        `json:"checks,omitempty"`
	Days    map[string]Day `json:"days,omitempty"`
}

// State holds the history of every monitor, by id.
type State map[string]*MonState

// DayKey is the UTC day of t.
func DayKey(t time.Time) string { return t.UTC().Format("2006-01-02") }

// Record adds a result and reports "down" or "up" when the status changed
// (the first successful check, from nothing, is not a change).
func (s *MonState) Record(now time.Time, r Result) string {
	s.Note = ""
	s.LastRun = now.Unix()
	c := Check{T: now.Unix(), OK: r.OK, Ms: r.Millis, Code: r.Code, Err: r.Err, Lost: r.Lost}
	s.Checks = append(s.Checks, c)
	if len(s.Checks) > MaxChecks {
		s.Checks = append([]Check(nil), s.Checks[len(s.Checks)-MaxChecks:]...)
	}
	if s.Days == nil {
		s.Days = map[string]Day{}
	}
	k := DayKey(now)
	d := s.Days[k]
	d.N++
	if r.OK {
		d.Up++
	}
	s.Days[k] = d
	s.prune(now)
	prev := s.Status
	if r.OK {
		s.Fails = 0
		if prev != "up" {
			s.Status, s.Since = "up", now.Unix()
			if prev == "down" {
				return "up"
			}
		}
		return ""
	}
	s.Fails++
	if s.Fails >= FailsForDown && prev != "down" {
		s.Status, s.Since = "down", now.Unix()
		return "down"
	}
	return ""
}

func (s *MonState) prune(now time.Time) {
	cut := DayKey(now.AddDate(0, 0, -(KeepDays - 1)))
	for k := range s.Days {
		if k < cut {
			delete(s.Days, k)
		}
	}
}

// DayPoint is one bar of the 90 day chart.
type DayPoint struct {
	Day string  `json:"day"`
	Pct float64 `json:"pct"` // -1 when nothing was checked
}

// Series returns the last KeepDays days, oldest first.
func (s *MonState) Series(now time.Time) []DayPoint {
	out := make([]DayPoint, 0, KeepDays)
	for i := KeepDays - 1; i >= 0; i-- {
		k := DayKey(now.AddDate(0, 0, -i))
		p := DayPoint{Day: k, Pct: -1}
		if d, ok := s.Days[k]; ok && d.N > 0 {
			p.Pct = float64(d.Up) * 100 / float64(d.N)
		}
		out = append(out, p)
	}
	return out
}

// Uptime is the share of passed checks over the kept days, or -1 without data.
func (s *MonState) Uptime(now time.Time) float64 {
	cut := DayKey(now.AddDate(0, 0, -(KeepDays - 1)))
	up, n := 0, 0
	for k, d := range s.Days {
		if k >= cut {
			up, n = up+d.Up, n+d.N
		}
	}
	if n == 0 {
		return -1
	}
	return float64(up) * 100 / float64(n)
}

// Due lists monitors whose next check is due, oldest first.
func Due(cfg Config, st State, now time.Time) []Monitor {
	var out []Monitor
	for _, m := range cfg.Monitors {
		if !m.Enabled {
			continue
		}
		last := int64(0)
		if s := st[m.ID]; s != nil {
			last = s.LastRun
		}
		if now.Unix()-last >= int64(m.Interval)*60 {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := int64(0), int64(0)
		if s := st[out[i].ID]; s != nil {
			a = s.LastRun
		}
		if s := st[out[j].ID]; s != nil {
			b = s.LastRun
		}
		return a < b
	})
	return out
}

// Overall is the state of the whole page: operational, partial, major or none.
func Overall(mons []Monitor, st State) string {
	total, down, known := 0, 0, 0
	for _, m := range mons {
		if !m.Enabled {
			continue
		}
		total++
		if s := st[m.ID]; s != nil && s.Status != "" {
			known++
			if s.Status == "down" {
				down++
			}
		}
	}
	switch {
	case total == 0 || known == 0:
		return "none"
	case down == 0:
		return "operational"
	case down == known:
		return "major"
	default:
		return "partial"
	}
}
