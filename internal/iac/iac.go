// Package iac describes a server's sites and settings in one JSON file
// (josjis.json): `josjis export` writes it from a running panel and
// `josjis apply` plans, and with --dry-run=false carries out, the difference.
//
// Everything goes through the panel's HTTP API, one call at a time, with the
// power of whoever is signed in. Secrets never enter the file: password hashes,
// passwords, keys and tokens are not read, not written and refused on input.
package iac

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"sort"
	"strings"

	"josjis/internal/validate"
)

// FormatVersion is the value of "josjis_iac" in a file.
const FormatVersion = 1

// MaxFileSize is the largest file apply reads.
const MaxFileSize = 1 << 20

// Notice is written at the top of every exported file.
const Notice = "Exported by josjis. Secrets are NOT included: no passwords or password hashes, no keys, no tokens, no environment values, no backup storage keys. " +
	"Users of a password-protected site are listed by name only; their passwords are set in the panel. " +
	"The arguments of tasks and processes are copied as they were typed, so do not put a secret in one. " +
	"\"managed\" lists what this file owns: `josjis apply --prune` may delete only those things, and only when they are missing from \"sites\"."

// File is the whole document.
type File struct {
	Format  int      `json:"josjis_iac"`
	Notice  string   `json:"notice,omitempty"`
	Managed *Managed `json:"managed,omitempty"`
	Sites   []Site   `json:"sites"`
	Backups *Backups `json:"backups,omitempty"`
}

// Managed is the set of things an export wrote; only these can be pruned.
// Tasks and Processes are "domain/name".
type Managed struct {
	Sites     []string `json:"sites"`
	Tasks     []string `json:"tasks"`
	Processes []string `json:"processes"`
}

// Backups is the backup schedule (never the remote storage or its keys).
type Backups struct {
	Schedule *Schedule `json:"schedule,omitempty"`
}

// Schedule is the daily backup.
type Schedule struct {
	Enabled bool   `json:"enabled"`
	Time    string `json:"time"`
}

// Site is one website.
//
// Presence matters when a file is read: a key that is absent from a site means
// "do not touch it", an explicit empty value ("access": {}, "aliases": [])
// means "set it to none". Parse records which keys were written in Present;
// Export writes every key, so an exported file says what the server looks like.
type Site struct {
	Domain string `json:"domain"`
	Kind   string `json:"kind"`
	Port   int    `json:"port"`

	Runtime    string   `json:"runtime"`
	Entry      string   `json:"entry"`
	Upstreams  []string `json:"upstreams"`
	LB         string   `json:"lb"`
	HealthPath string   `json:"health_path"`
	Weights    []int    `json:"weights"`

	Isolation  string `json:"isolation"`
	AllowExec  bool   `json:"allow_exec"`
	Egress     string `json:"egress"`
	PHPVersion string `json:"php_version"`
	PHPMemory  int    `json:"php_memory"`
	PHPUpload  int    `json:"php_upload"`
	PHPTime    int    `json:"php_time"`

	Aliases   []string `json:"aliases"`
	Redirects []string `json:"redirects"`

	Preset    string `json:"preset"`
	PageCache bool   `json:"page_cache"`
	CacheTTL  int    `json:"cache_ttl"`

	Access    *Access   `json:"access"`
	Tasks     []Task    `json:"tasks"`
	Processes []Process `json:"processes"`

	// Present is the set of keys the file wrote for this site (nil for a site
	// that did not come from a file: then every key counts as written).
	Present map[string]bool `json:"-"`
}

// siteKeys are the keys that can be left out of a site. "domain" and "kind"
// are always required.
var siteKeys = []string{"port", "runtime", "entry", "upstreams", "lb", "health_path", "weights",
	"isolation", "allow_exec", "egress", "php_version", "php_memory", "php_upload", "php_time",
	"aliases", "redirects", "preset", "page_cache", "cache_ttl", "access", "tasks", "processes"}

// has says whether the file wrote the key.
func (s Site) has(k string) bool { return s.Present == nil || s.Present[k] }

// overlay returns s with every key the file left out taken from cur, so that
// comparing the result with cur finds nothing to do for those keys.
func (s Site) overlay(cur Site) Site {
	if s.Present == nil {
		return s
	}
	pick := func(k string, set func()) {
		if !s.Present[k] {
			set()
		}
	}
	pick("port", func() { s.Port = cur.Port })
	pick("runtime", func() { s.Runtime = cur.Runtime })
	pick("entry", func() { s.Entry = cur.Entry })
	pick("upstreams", func() { s.Upstreams = cur.Upstreams })
	pick("lb", func() { s.LB = cur.LB })
	pick("health_path", func() { s.HealthPath = cur.HealthPath })
	pick("weights", func() { s.Weights = cur.Weights })
	pick("isolation", func() { s.Isolation = cur.Isolation })
	pick("allow_exec", func() { s.AllowExec = cur.AllowExec })
	pick("egress", func() { s.Egress = cur.Egress })
	pick("php_version", func() { s.PHPVersion = cur.PHPVersion })
	pick("php_memory", func() { s.PHPMemory = cur.PHPMemory })
	pick("php_upload", func() { s.PHPUpload = cur.PHPUpload })
	pick("php_time", func() { s.PHPTime = cur.PHPTime })
	pick("aliases", func() { s.Aliases = cur.Aliases })
	pick("redirects", func() { s.Redirects = cur.Redirects })
	pick("preset", func() { s.Preset = cur.Preset })
	pick("page_cache", func() { s.PageCache = cur.PageCache })
	pick("cache_ttl", func() { s.CacheTTL = cur.CacheTTL })
	pick("access", func() { s.Access = cur.Access })
	pick("tasks", func() { s.Tasks = cur.Tasks })
	pick("processes", func() { s.Processes = cur.Processes })
	return s
}

// Access is the access policy. Users carry names only.
type Access struct {
	Auth           *Auth  `json:"auth,omitempty"`
	IP             *IP    `json:"ip,omitempty"`
	RateLimit      int    `json:"rate_limit,omitempty"`
	BlockBots      bool   `json:"block_bots,omitempty"`
	HSTS           string `json:"hsts,omitempty"`
	HSTSSubdomains bool   `json:"hsts_subdomains,omitempty"`
	FrameOptions   string `json:"frame_options,omitempty"`
	NoSniff        bool   `json:"nosniff,omitempty"`
	ReferrerPolicy string `json:"referrer_policy,omitempty"`
	CSP            string `json:"csp,omitempty"`
	Canonical      string `json:"canonical,omitempty"`
	Hotlink        bool   `json:"hotlink,omitempty"`
}

// Auth is HTTP basic authentication: user names only, never passwords or hashes.
type Auth struct {
	Path  string     `json:"path,omitempty"`
	Users []AuthUser `json:"users"`
}

// AuthUser is one name.
type AuthUser struct {
	Name string `json:"name"`
}

// IP is an allow or deny list.
type IP struct {
	Path string   `json:"path,omitempty"`
	Mode string   `json:"mode"`
	List []string `json:"list"`
}

// Task is a scheduled task of a site, identified by its name.
type Task struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Script   string   `json:"script,omitempty"`
	Args     []string `json:"args,omitempty"`
	Preset   string   `json:"preset,omitempty"`
	Schedule TaskTime `json:"schedule"`
	Timeout  int      `json:"timeout,omitempty"`
	Enabled  bool     `json:"enabled"`
}

// TaskTime is when a task runs.
type TaskTime struct {
	Every   string `json:"every"`
	Minutes int    `json:"minutes,omitempty"`
	Hour    int    `json:"hour,omitempty"`
	Minute  int    `json:"minute,omitempty"`
	Day     string `json:"day,omitempty"`
}

// Process is a long-running process of a site, identified by its name.
type Process struct {
	Name    string   `json:"name"`
	Script  string   `json:"script,omitempty"`
	Args    []string `json:"args,omitempty"`
	Memory  int      `json:"memory"`
	Enabled bool     `json:"enabled"`
}

// ---------------------------------------------------------------- parsing

// Parse reads and strictly validates a file. Unknown fields (including every
// field that could carry a secret, such as "password" or "hash") are refused.
func Parse(r io.Reader) (*File, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileSize {
		return nil, fmt.Errorf("the file is larger than %d KB", MaxFileSize>>10)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("the file is not valid: %v", cleanJSONError(err))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file is not valid: more data after the document")
	}
	if err := f.markPresent(b); err != nil {
		return nil, err
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

// markPresent records which keys each site wrote. Keys are matched the way the
// decoder matched them (without regard to case); a null is refused, because it
// is neither "absent" nor "empty".
func (f *File) markPresent(b []byte) error {
	var raw struct {
		Sites []map[string]json.RawMessage `json:"sites"`
	}
	if err := json.Unmarshal(b, &raw); err != nil || len(raw.Sites) != len(f.Sites) {
		return bad("the sites could not be read")
	}
	for i, m := range raw.Sites {
		s := &f.Sites[i]
		s.Present = map[string]bool{}
		for k, v := range m {
			k = strings.ToLower(k)
			if string(bytes.TrimSpace(v)) == "null" {
				return bad("site %d: %q must not be null; leave the key out to keep what the server has, or write an empty value ([] or {}) to clear it", i+1, clip(k))
			}
			s.Present[k] = true
		}
	}
	return nil
}

func cleanJSONError(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

var (
	taskNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)
	phpScriptRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}\.php$`)
	procScript  = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}\.(php|js|mjs|cjs|py)$`)
	argRe       = regexp.MustCompile(`^[A-Za-z0-9._:=,@/+-]{1,100}$`)
	versionRe   = regexp.MustCompile(`^(default|[0-9]\.[0-9]{1,2})?$`)
	wordRe      = regexp.MustCompile(`^[a-z0-9_-]{0,40}$`)
	pathRe      = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,100}$`)
	userRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	clockRe     = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	entryRe     = regexp.MustCompile(`^[A-Za-z0-9._/:-]{0,200}$`) // a colon is for a Python entry such as app:app
	upstreamRe  = regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]{1,100}$`)
	idRe        = regexp.MustCompile(`^[0-9a-f]{8}$`)

	kinds        = set("static", "php", "proxy", "app", "balance")
	weekdays     = set("Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun")
	everyKinds   = set("minutes", "hourly", "daily", "weekly")
	minuteSteps  = map[int]bool{1: true, 2: true, 5: true, 10: true, 15: true, 30: true}
	procMemories = map[int]bool{64: true, 128: true, 256: true, 512: true, 1024: true}
)

func set(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range v {
		m[s] = true
	}
	return m
}

const (
	maxSites  = 500
	maxTasks  = 50
	maxProcs  = 20
	maxHosts  = 10
	maxList   = 100
	maxManage = 5000
)

func bad(format string, a ...any) error {
	return fmt.Errorf("the file is not valid: "+format, a...)
}

// Validate checks every value; apply never sends anything that failed it.
func (f *File) Validate() error {
	if f.Format != FormatVersion {
		return bad("josjis_iac must be %d", FormatVersion)
	}
	if len(f.Notice) > 2000 {
		return bad("notice is too long")
	}
	if len(f.Sites) > maxSites {
		return bad("more than %d sites", maxSites)
	}
	seen := map[string]bool{}
	for i := range f.Sites {
		s := &f.Sites[i]
		if err := validate.Domain(s.Domain); err != nil {
			return bad("site %d: the domain is not valid", i+1)
		}
		if seen[s.Domain] {
			return bad("%s appears twice", s.Domain)
		}
		seen[s.Domain] = true
		if err := s.validate(); err != nil {
			return bad("%s: %v", s.Domain, err)
		}
	}
	if f.Backups != nil && f.Backups.Schedule != nil && !clockRe.MatchString(f.Backups.Schedule.Time) {
		return bad("backups.schedule.time must look like 03:00")
	}
	if m := f.Managed; m != nil {
		if len(m.Sites)+len(m.Tasks)+len(m.Processes) > maxManage {
			return bad("managed is too long")
		}
		for _, d := range m.Sites {
			if validate.Domain(d) != nil {
				return bad("managed.sites: a domain is not valid")
			}
		}
		for _, k := range append(append([]string{}, m.Tasks...), m.Processes...) {
			if _, _, ok := splitKey(k); !ok {
				return bad("managed: %q is not of the form domain/name", clip(k))
			}
		}
	}
	return nil
}

func clip(s string) string {
	if len(s) > 60 {
		s = s[:60]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// Key joins a site and an item name.
func Key(domain, name string) string { return domain + "/" + name }

func splitKey(k string) (domain, name string, ok bool) {
	domain, name, ok = strings.Cut(k, "/")
	if !ok || validate.Domain(domain) != nil || !taskNameRe.MatchString(name) {
		return "", "", false
	}
	return domain, name, true
}

func (s *Site) validate() error {
	if !kinds[s.Kind] {
		return errors.New("kind must be static, php, proxy, app or balance")
	}
	if s.Port < 0 || s.Port > 65535 {
		return errors.New("port is out of range")
	}
	if len(s.Runtime) > 20 || !wordRe.MatchString(s.Runtime) {
		return errors.New("runtime is not valid")
	}
	if !entryRe.MatchString(s.Entry) || strings.Contains(s.Entry, "..") {
		return errors.New("entry is not valid")
	}
	if len(s.Upstreams) > maxHosts || len(s.Weights) > maxHosts {
		return errors.New("too many upstreams")
	}
	for _, u := range s.Upstreams {
		if !upstreamRe.MatchString(u) {
			return errors.New("an upstream is not valid")
		}
	}
	for _, w := range s.Weights {
		if w < 1 || w > 100 {
			return errors.New("a weight is not between 1 and 100")
		}
	}
	if !wordRe.MatchString(s.LB) || !pathRe.MatchString(orSlash(s.HealthPath)) {
		return errors.New("lb or health_path is not valid")
	}
	if !wordRe.MatchString(s.Isolation) || !wordRe.MatchString(s.Egress) {
		return errors.New("isolation or egress is not valid")
	}
	if !versionRe.MatchString(s.PHPVersion) {
		return errors.New("php_version must be empty, default or like 8.3")
	}
	if !inRange(s.PHPMemory, 32, 2048) || !inRange(s.PHPUpload, 1, 1024) || !inRange(s.PHPTime, 5, 600) {
		return errors.New("php_memory (32-2048), php_upload (1-1024) or php_time (5-600) is out of range; 0 means the default")
	}
	if len(s.Aliases)+len(s.Redirects) > maxHosts {
		return fmt.Errorf("more than %d aliases and redirects", maxHosts)
	}
	for _, h := range append(append([]string{}, s.Aliases...), s.Redirects...) {
		if validate.Domain(h) != nil {
			return errors.New("an alias or redirect is not a valid domain")
		}
	}
	if !wordRe.MatchString(s.Preset) {
		return errors.New("preset is not valid")
	}
	if s.CacheTTL < 0 || s.CacheTTL > 86400*7 {
		return errors.New("cache_ttl is out of range")
	}
	if s.Access != nil {
		if err := s.Access.validate(); err != nil {
			return fmt.Errorf("access: %v", err)
		}
	}
	if len(s.Tasks) > maxTasks || len(s.Processes) > maxProcs {
		return errors.New("too many tasks or processes")
	}
	names := map[string]bool{}
	for _, t := range s.Tasks {
		if err := t.validate(); err != nil {
			return fmt.Errorf("task %q: %v", clip(t.Name), err)
		}
		if names[t.Name] {
			return fmt.Errorf("task %q appears twice", t.Name)
		}
		names[t.Name] = true
	}
	names = map[string]bool{}
	for _, p := range s.Processes {
		if err := p.validate(); err != nil {
			return fmt.Errorf("process %q: %v", clip(p.Name), err)
		}
		if names[p.Name] {
			return fmt.Errorf("process %q appears twice", p.Name)
		}
		names[p.Name] = true
	}
	return nil
}

func orSlash(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

func inRange(v, lo, hi int) bool { return v == 0 || (v >= lo && v <= hi) }

func (a *Access) validate() error {
	if a.Auth != nil {
		if a.Auth.Path != "" && !pathRe.MatchString(a.Auth.Path) {
			return errors.New("auth.path is not valid")
		}
		if len(a.Auth.Users) > maxList {
			return errors.New("too many users")
		}
		for _, u := range a.Auth.Users {
			if !userRe.MatchString(u.Name) {
				return errors.New("a user name is not valid")
			}
		}
	}
	if a.IP != nil {
		if a.IP.Path != "" && !pathRe.MatchString(a.IP.Path) {
			return errors.New("ip.path is not valid")
		}
		if a.IP.Mode != "allow" && a.IP.Mode != "deny" {
			return errors.New("ip.mode must be allow or deny")
		}
		if len(a.IP.List) > maxList {
			return errors.New("too many addresses")
		}
		for _, e := range a.IP.List {
			if _, err := netip.ParsePrefix(e); err != nil {
				if _, err2 := netip.ParseAddr(e); err2 != nil {
					return errors.New("an address in ip.list is not valid")
				}
			}
		}
	}
	if a.RateLimit < 0 || a.RateLimit > 100 {
		return errors.New("rate_limit is out of range")
	}
	switch a.HSTS {
	case "", "6m", "1y":
	default:
		return errors.New("hsts must be empty, 6m or 1y")
	}
	switch a.FrameOptions {
	case "", "SAMEORIGIN", "DENY":
	default:
		return errors.New("frame_options is not valid")
	}
	switch a.Canonical {
	case "", "www", "bare":
	default:
		return errors.New("canonical is not valid")
	}
	if !wordRe.MatchString(a.ReferrerPolicy) || !wordRe.MatchString(a.CSP) {
		return errors.New("referrer_policy or csp is not valid")
	}
	return nil
}

func (t Task) validate() error {
	if !taskNameRe.MatchString(t.Name) {
		return errors.New("the name is not valid")
	}
	switch t.Kind {
	case "php":
		if !phpScriptRe.MatchString(t.Script) || strings.Contains(t.Script, "..") {
			return errors.New("script must be a .php file of the site")
		}
		if t.Preset != "" {
			return errors.New("a php task has no preset")
		}
	case "wp":
		if !wordRe.MatchString(t.Preset) || t.Preset == "" {
			return errors.New("a wp task needs a preset")
		}
		if t.Script != "" {
			return errors.New("a wp task has no script")
		}
	default:
		return errors.New("kind must be php or wp")
	}
	if err := checkArgs(t.Args); err != nil {
		return err
	}
	s := t.Schedule
	if !everyKinds[s.Every] {
		return errors.New("schedule.every must be minutes, hourly, daily or weekly")
	}
	if s.Every == "minutes" && !minuteSteps[s.Minutes] {
		return errors.New("schedule.minutes is not one of 1, 2, 5, 10, 15, 30")
	}
	if s.Hour < 0 || s.Hour > 23 || s.Minute < 0 || s.Minute > 59 {
		return errors.New("schedule hour or minute is out of range")
	}
	if s.Every == "weekly" && !weekdays[s.Day] {
		return errors.New("schedule.day must be Mon to Sun")
	}
	if s.Every != "weekly" && s.Day != "" {
		return errors.New("schedule.day is only for weekly tasks")
	}
	if t.Timeout < 0 || t.Timeout > 86400 {
		return errors.New("timeout is out of range")
	}
	return nil
}

func checkArgs(a []string) error {
	if len(a) > 20 {
		return errors.New("too many args")
	}
	for _, x := range a {
		if !argRe.MatchString(x) {
			return errors.New("an arg has characters that are not allowed")
		}
	}
	return nil
}

func (p Process) validate() error {
	if !taskNameRe.MatchString(p.Name) {
		return errors.New("the name is not valid")
	}
	if !procScript.MatchString(p.Script) || strings.Contains(p.Script, "..") {
		return errors.New("script must be a .php, .js, .mjs, .cjs or .py file of the site")
	}
	if !procMemories[p.Memory] {
		return errors.New("memory must be 64, 128, 256, 512 or 1024")
	}
	return checkArgs(p.Args)
}

// ---------------------------------------------------------------- normal form

// normalize puts a site in a form that compares equal when nothing changed:
// default spellings folded, lists sorted, empty lists dropped.
func (s Site) normalize() Site {
	if s.Isolation == "pool" {
		s.Isolation = ""
	}
	if s.Egress == "smtp" {
		s.Egress = ""
	}
	if s.PHPVersion == "default" {
		s.PHPVersion = ""
	}
	if len(s.Upstreams) == 0 {
		s.Upstreams = nil
	}
	if len(s.Weights) == 0 {
		s.Weights = nil
	}
	s.Aliases = sortedCopy(s.Aliases)
	s.Redirects = sortedCopy(s.Redirects)
	if !s.PageCache {
		s.CacheTTL = 0
	}
	if s.Access != nil {
		a := *s.Access
		if a.Auth != nil {
			au := Auth{Path: a.Auth.Path}
			for _, u := range a.Auth.Users {
				au.Users = append(au.Users, AuthUser{Name: u.Name})
			}
			sort.Slice(au.Users, func(i, k int) bool { return au.Users[i].Name < au.Users[k].Name })
			if len(au.Users) == 0 {
				a.Auth = nil
			} else {
				a.Auth = &au
			}
		}
		if a.IP != nil {
			ip := *a.IP
			ip.List = sortedCopy(ip.List)
			if len(ip.List) == 0 {
				a.IP = nil
			} else {
				a.IP = &ip
			}
		}
		if (Access{}) == a {
			s.Access = nil
		} else {
			s.Access = &a
		}
	}
	s.Tasks = append([]Task(nil), s.Tasks...)
	s.Processes = append([]Process(nil), s.Processes...)
	for i := range s.Tasks {
		if len(s.Tasks[i].Args) == 0 {
			s.Tasks[i].Args = nil
		}
	}
	for i := range s.Processes {
		if len(s.Processes[i].Args) == 0 {
			s.Processes[i].Args = nil
		}
	}
	sort.Slice(s.Tasks, func(i, k int) bool { return s.Tasks[i].Name < s.Tasks[k].Name })
	sort.Slice(s.Processes, func(i, k int) bool { return s.Processes[i].Name < s.Processes[k].Name })
	return s
}

func sortedCopy(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	c := append([]string(nil), l...)
	sort.Strings(c)
	return c
}
