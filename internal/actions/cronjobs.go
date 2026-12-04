package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

// Scheduled tasks of a PHP site. A task is one of two fixed kinds: a PHP script
// of the site, or one of a few WordPress tasks (WP-CLI). It runs as the site's
// own user in the same sandbox as WordPress cron, started by a systemd timer.
// Nothing here takes a command line: the script is a path inside the site,
// its arguments are plain words, and the schedule is made from numbers.

const (
	cronJobsPath = "/var/lib/josjis-agent/cronjobs.json"
	maxJobsSite  = 10
	maxJobsAll   = 50
)

// wpPresets are the WordPress tasks that can be scheduled.
var wpPresets = map[string]struct {
	Label string
	Args  []string
}{
	"cron-run":        {"Run due WordPress tasks", []string{"cron", "event", "run", "--due-now"}},
	"transients":      {"Delete expired transients", []string{"transient", "delete", "--expired"}},
	"db-optimize":     {"Optimize the database tables", []string{"db", "optimize"}},
	"update-check":    {"Check for updates", []string{"core", "check-update"}},
	"cache-flush":     {"Flush the object cache", []string{"cache", "flush"}},
	"revisions-clean": {"Delete old post revisions", []string{"post", "delete", "--force", "--post_type=revision"}},
}

// Schedule is when a task runs; the unit names only the fields it needs.
type Schedule struct {
	Every   string `json:"every"`             // minutes, hourly, daily, weekly
	Minutes int    `json:"minutes,omitempty"` // minutes: every 5, 10, 15, 30
	Hour    int    `json:"hour,omitempty"`
	Minute  int    `json:"minute,omitempty"`
	Day     string `json:"day,omitempty"` // weekly: Mon..Sun
}

// CronJob is one scheduled task.
type CronJob struct {
	ID       string   `json:"id"`
	Domain   string   `json:"domain"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"` // php or wp
	Script   string   `json:"script,omitempty"`
	Args     []string `json:"args,omitempty"`
	Preset   string   `json:"preset,omitempty"`
	Schedule Schedule `json:"schedule"`
	Timeout  int      `json:"timeout"` // seconds a run may take
	Enabled  bool     `json:"enabled"`
}

var (
	cronMu    sync.Mutex
	jobIDRe   = regexp.MustCompile(`^[0-9a-f]{8}$`)
	jobNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)
	// The script goes into a unit file as a word of the command. Only plain path
	// characters are allowed: a space, ;, + or % there would start another command.
	jobScriptRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}\.php$`)
	jobArgRe    = regexp.MustCompile(`^[A-Za-z0-9._:=,@/+-]{1,100}$`)
	weekdays    = map[string]bool{"Mon": true, "Tue": true, "Wed": true, "Thu": true, "Fri": true, "Sat": true, "Sun": true}
	minuteSteps = map[int]bool{1: true, 2: true, 5: true, 10: true, 15: true, 30: true}
)

func jobUnit(id string) string { return "josjis-job-" + id }

func (sc Schedule) validate() error {
	switch sc.Every {
	case "minutes":
		if !minuteSteps[sc.Minutes] || sc.Hour != 0 || sc.Minute != 0 || sc.Day != "" {
			return invalid("choose every 1, 2, 5, 10, 15 or 30 minutes")
		}
	case "hourly":
		if sc.Minute < 0 || sc.Minute > 59 || sc.Minutes != 0 || sc.Hour != 0 || sc.Day != "" {
			return invalid("the minute must be 0 to 59")
		}
	case "daily":
		if sc.Hour < 0 || sc.Hour > 23 || sc.Minute < 0 || sc.Minute > 59 || sc.Minutes != 0 || sc.Day != "" {
			return invalid("the time must be 00:00 to 23:59")
		}
	case "weekly":
		if !weekdays[sc.Day] || sc.Hour < 0 || sc.Hour > 23 || sc.Minute < 0 || sc.Minute > 59 || sc.Minutes != 0 {
			return invalid("choose a day and a time")
		}
	default:
		return invalid("the schedule must be minutes, hourly, daily or weekly")
	}
	return nil
}

// calendar is the systemd OnCalendar expression, built only from validated numbers.
func (sc Schedule) calendar() string {
	switch sc.Every {
	case "minutes":
		return fmt.Sprintf("*:0/%d", sc.Minutes)
	case "hourly":
		return fmt.Sprintf("*:%02d", sc.Minute)
	case "daily":
		return fmt.Sprintf("*-*-* %02d:%02d:00", sc.Hour, sc.Minute)
	}
	return fmt.Sprintf("%s *-*-* %02d:%02d:00", sc.Day, sc.Hour, sc.Minute)
}

func (j CronJob) validate() error {
	if validate.Domain(j.Domain) != nil {
		return invalid("the domain is not valid")
	}
	if !jobNameRe.MatchString(j.Name) {
		return invalid("the name may use letters, digits, spaces, dot, dash and underscore (up to 40)")
	}
	if j.Timeout < 5 || j.Timeout > 3600 {
		return invalid("the time limit must be 5 to 3600 seconds")
	}
	if err := j.Schedule.validate(); err != nil {
		return err
	}
	switch j.Kind {
	case "php":
		if j.Preset != "" {
			return invalid("a PHP task has a script, not a preset")
		}
		if validate.RelPath(j.Script) != nil || !jobScriptRe.MatchString(j.Script) || strings.HasPrefix(j.Script, ".") || strings.Contains(j.Script, "/.") || strings.Contains(j.Script, "//") {
			return invalid("the script must be a .php file inside the site, named with letters, digits and . _ - / only, for example cron/daily.php")
		}
		for _, d := range phpNoExecDirs {
			if j.Script == d || strings.HasPrefix(j.Script, d+"/") {
				return invalid("PHP does not run from %s", d)
			}
		}
		if len(j.Args) > 5 {
			return invalid("at most 5 arguments")
		}
		for _, a := range j.Args {
			if !jobArgRe.MatchString(a) {
				return invalid("an argument may use letters, digits and . _ : = , @ / + - only")
			}
		}
	case "wp":
		if _, ok := wpPresets[j.Preset]; !ok || j.Script != "" || len(j.Args) != 0 {
			return invalid("choose one of the listed WordPress tasks")
		}
	default:
		return invalid("the kind must be php or wp")
	}
	return nil
}

func loadJobs(env *Env) []CronJob {
	var l []CronJob
	if b, err := env.Files.ReadFile(cronJobsPath); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	return l
}

func saveJobs(env *Env, l []CronJob) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(cronJobsPath, b, 0o600)
}

// jobExec is the command line of a task's service.
func jobExec(env *Env, s Site, j CronJob) string {
	php := phpCLIFor(env, s)
	root := webRoot + "/" + s.Domain
	if j.Kind == "wp" {
		return strings.Join(append([]string{php, "-d", "memory_limit=256M", "-d", "display_errors=0", wpcliPath, "--path=" + root + "/public", "--no-color", "--skip-plugins", "--skip-themes"}, wpPresets[j.Preset].Args...), " ")
	}
	return strings.Join(append([]string{php, s.codeDir() + "/" + j.Script}, j.Args...), " ")
}

func jobTimer(j CronJob) string {
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=JosJis task timer: %s (%s)\n\n[Timer]\nOnCalendar=%s\nPersistent=true\nAccuracySec=10s\nRandomizedDelaySec=5s\nUnit=%s.service\n\n[Install]\nWantedBy=timers.target\n", j.Name, j.Domain, j.Schedule.calendar(), jobUnit(j.ID))
	return b.String()
}

// writeJob puts a task's service and timer in place and starts or stops the timer.
func writeJob(ctx context.Context, env *Env, s Site, j CronJob) error {
	unit := jobUnit(j.ID)
	svc := sandboxedSiteServiceIn(s.Domain, "JosJis task: "+j.Name+" ("+s.Domain+")", jobExec(env, s, j), j.Timeout, s.codeDir())
	if err := env.Files.WriteAtomic(unitsDir+"/"+unit+".service", []byte(svc), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the task could not be written"}
	}
	if err := env.Files.WriteAtomic(unitsDir+"/"+unit+".timer", []byte(jobTimer(j)), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the task could not be written"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
		return &Error{Code: CodeFailed, Message: "systemd did not accept the task"}
	}
	verb := "disable"
	if j.Enabled {
		verb = "enable"
	}
	if _, err := env.Run.Run(ctx, systemctl, verb, "--now", "--", unit+".timer"); err != nil {
		return &Error{Code: CodeFailed, Message: "the timer could not be changed"}
	}
	return nil
}

func dropJob(ctx context.Context, env *Env, id string) {
	unit := jobUnit(id)
	_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", unit+".timer")
	_ = env.Files.Remove(unitsDir + "/" + unit + ".timer")
	_ = env.Files.Remove(unitsDir + "/" + unit + ".service")
}

// removeCronJobs forgets every task of a site that is going away.
func removeCronJobs(ctx context.Context, env *Env, domain string) {
	cronMu.Lock()
	defer cronMu.Unlock()
	all := loadJobs(env)
	keep := all[:0]
	changed := false
	for _, j := range all {
		if j.Domain == domain {
			dropJob(ctx, env, j.ID)
			changed = true
			continue
		}
		keep = append(keep, j)
	}
	if changed {
		_ = saveJobs(env, keep)
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	}
}

// refreshCronJobs rewrites a site's task units, for when its PHP version changed.
func refreshCronJobs(ctx context.Context, env *Env, s Site) {
	cronMu.Lock()
	defer cronMu.Unlock()
	for _, j := range loadJobs(env) {
		if j.Domain == s.Domain {
			_ = writeJob(ctx, env, s, j)
		}
	}
}

type cronParams struct {
	ID       string   `json:"id"`
	Domain   string   `json:"domain"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Script   string   `json:"script"`
	Args     []string `json:"args"`
	Preset   string   `json:"preset"`
	Schedule Schedule `json:"schedule"`
	Timeout  int      `json:"timeout"`
	Enabled  bool     `json:"enabled"`
}

func cronTarget(raw json.RawMessage) string {
	var p cronParams
	if json.Unmarshal(raw, &p) != nil {
		return "invalid"
	}
	if p.ID != "" {
		if !jobIDRe.MatchString(p.ID) {
			return "invalid"
		}
		return p.ID
	}
	if validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// optionalDomainOK accepts no domain or a valid one. cron.run, cron.log and
// cron.delete take the domain the caller means as an optional parameter: a
// caller that names it (the panel does, from the site's page) cannot act on a
// task of another site by passing that task's id.
func optionalDomainOK(domain string) bool {
	return domain == "" || validate.Domain(domain) == nil
}

// jobOfDomain is true when no domain was named, or the task belongs to it.
func jobOfDomain(j CronJob, domain string) bool {
	return domain == "" || j.Domain == domain
}

func siteForJob(env *Env, domain string) (Site, error) {
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain && s.Kind == "php" {
			return s, nil
		}
	}
	return Site{}, invalid("scheduled tasks are for PHP sites the panel manages")
}

// CronSave creates a task or, when it has an id, replaces it.
var CronSave = &Def{
	Name: "cron.save", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: cronTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p cronParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.ID != "" && !jobIDRe.MatchString(p.ID) {
			return nil, invalid("that is not a task")
		}
		j := CronJob{ID: p.ID, Domain: p.Domain, Name: p.Name, Kind: p.Kind, Script: p.Script, Args: p.Args, Preset: p.Preset, Schedule: p.Schedule, Timeout: p.Timeout, Enabled: p.Enabled}
		if j.Timeout == 0 {
			j.Timeout = 300
		}
		// artisan and bin/console are scripts by those exact names on a site in
		// release mode; everything else about the task is checked as usual.
		relScript := j.Kind == "php" && releaseScripts[j.Script]
		chk := j
		if relScript {
			chk.Script = "release-script.php"
		}
		if err := chk.validate(); err != nil {
			return nil, err
		}
		sitesMu.Lock()
		s, err := siteForJob(env, j.Domain)
		sitesMu.Unlock()
		if err != nil {
			return nil, err
		}
		if relScript && !s.Releases {
			return nil, invalid("the script must be a .php file inside the site, named with letters, digits and . _ - / only, for example cron/daily.php")
		}
		if j.Kind == "wp" {
			if err := releaseModeRefusal(s, "WordPress tasks"); err != nil {
				return nil, err
			}
		}
		if _, err := phpVersionFor(env, s); err != nil {
			return nil, err
		}
		if j.Kind == "wp" {
			if !env.Files.Exists(webRoot + "/" + j.Domain + "/public/wp-config.php") {
				return nil, invalid("install WordPress on this site first")
			}
			if err := ensureWPCLI(ctx, env); err != nil {
				return nil, err
			}
		}
		cronMu.Lock()
		defer cronMu.Unlock()
		all := loadJobs(env)
		idx, perSite := -1, 0
		for i, x := range all {
			if x.ID == j.ID && j.ID != "" {
				idx = i
				if x.Domain != j.Domain {
					return nil, invalid("a task cannot move to another site")
				}
			}
			if x.Domain == j.Domain {
				perSite++
			}
		}
		if j.ID != "" && idx < 0 {
			return nil, invalid("no such task")
		}
		if idx < 0 {
			if perSite >= maxJobsSite || len(all) >= maxJobsAll {
				return nil, invalid("too many scheduled tasks")
			}
			var b [4]byte
			if _, err := rand.Read(b[:]); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "could not create a task"}
			}
			j.ID = hex.EncodeToString(b[:])
			all = append(all, j)
		} else {
			all[idx] = j
		}
		if err := writeJob(ctx, env, s, j); err != nil {
			return nil, err
		}
		if err := saveJobs(env, all); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the task list could not be saved"}
		}
		return map[string]any{"id": j.ID}, nil
	},
}

// CronDelete removes a task.
var CronDelete = &Def{
	Name: "cron.delete", MinRole: RoleAdmin, Sensitive: true, Timeout: 30 * time.Second, Target: cronTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p cronParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !jobIDRe.MatchString(p.ID) || p.Name != "" || p.Kind != "" || !optionalDomainOK(p.Domain) {
			return nil, invalid("that is not a task")
		}
		cronMu.Lock()
		defer cronMu.Unlock()
		all := loadJobs(env)
		keep := all[:0]
		found := false
		for _, j := range all {
			if j.ID == p.ID && jobOfDomain(j, p.Domain) {
				found = true
				continue
			}
			keep = append(keep, j)
		}
		if !found {
			return nil, invalid("no such task")
		}
		dropJob(ctx, env, p.ID)
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
		if err := saveJobs(env, keep); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the task list could not be saved"}
		}
		return map[string]string{"id": p.ID, "result": "deleted"}, nil
	},
}

// CronRun starts a task now, apart from its schedule.
var CronRun = &Def{
	Name: "cron.run", MinRole: RoleAdmin, Timeout: 30 * time.Second, Target: cronTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p cronParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !jobIDRe.MatchString(p.ID) || !optionalDomainOK(p.Domain) {
			return nil, invalid("that is not a task")
		}
		cronMu.Lock()
		defer cronMu.Unlock()
		for _, j := range loadJobs(env) {
			if j.ID == p.ID && jobOfDomain(j, p.Domain) {
				if _, err := env.Run.Run(ctx, systemctl, "start", "--no-block", "--", jobUnit(p.ID)+".service"); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the task could not be started"}
				}
				return map[string]string{"id": p.ID, "result": "started"}, nil
			}
		}
		return nil, invalid("no such task")
	},
}

// JobStatus is what systemd knows about a task's last run and next run.
type JobStatus struct {
	LastRun string `json:"last_run,omitempty"`
	Result  string `json:"result,omitempty"` // success, failed, running, never
	Next    string `json:"next,omitempty"`
}

func parseShow(out []byte) map[string]map[string]string {
	res := map[string]map[string]string{}
	for _, block := range strings.Split(strings.TrimSpace(string(out)), "\n\n") {
		kv := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				kv[k] = strings.TrimSpace(v)
			}
		}
		if id := kv["Id"]; id != "" {
			res[id] = kv
		}
	}
	return res
}

func jobStatuses(ctx context.Context, env *Env, jobs []CronJob) map[string]JobStatus {
	st := map[string]JobStatus{}
	if len(jobs) == 0 {
		return st
	}
	args := []string{"show", "--property=Id,ActiveState,Result,ExecMainStatus,ExecMainExitTimestamp,NextElapseUSecRealtime", "--"}
	for _, j := range jobs {
		args = append(args, jobUnit(j.ID)+".service", jobUnit(j.ID)+".timer")
	}
	out, _ := env.Run.Run(ctx, systemctl, args...)
	by := parseShow(out)
	for _, j := range jobs {
		svc, tm := by[jobUnit(j.ID)+".service"], by[jobUnit(j.ID)+".timer"]
		s := JobStatus{Result: "never", Next: tm["NextElapseUSecRealtime"]}
		if svc["ActiveState"] == "active" || svc["ActiveState"] == "activating" {
			s.Result = "running"
		} else if svc["ExecMainExitTimestamp"] != "" {
			s.LastRun = svc["ExecMainExitTimestamp"]
			if svc["Result"] == "success" || (svc["Result"] == "" && svc["ExecMainStatus"] == "0") {
				s.Result = "success"
			} else {
				s.Result = "failed"
			}
		}
		if !j.Enabled {
			s.Next = ""
		}
		st[j.ID] = s
	}
	return st
}

// CronList lists the tasks of one site, or of all sites, with their last and next run.
var CronList = &Def{
	Name: "cron.list", MinRole: RoleOperator, Timeout: 20 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p cronParams
		if json.Unmarshal(raw, &p) != nil || p.Domain == "" || validate.Domain(p.Domain) != nil {
			return ""
		}
		return p.Domain
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Domain != "" && validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		cronMu.Lock()
		all := loadJobs(env)
		cronMu.Unlock()
		var jobs []CronJob
		for _, j := range all {
			if p.Domain == "" || j.Domain == p.Domain {
				jobs = append(jobs, j)
			}
		}
		sort.Slice(jobs, func(i, k int) bool { return jobs[i].Domain+jobs[i].Name < jobs[k].Domain+jobs[k].Name })
		st := jobStatuses(ctx, env, jobs)
		type row struct {
			CronJob
			JobStatus
			Description string `json:"description"`
		}
		rows := []row{}
		for _, j := range jobs {
			d := ""
			if j.Kind == "wp" {
				d = wpPresets[j.Preset].Label
			}
			rows = append(rows, row{j, st[j.ID], d})
		}
		presets := []map[string]string{}
		for id, v := range wpPresets {
			presets = append(presets, map[string]string{"id": id, "label": v.Label})
		}
		sort.Slice(presets, func(i, k int) bool { return presets[i]["label"] < presets[k]["label"] })
		return map[string]any{"tasks": rows, "presets": presets}, nil
	},
}

// CronLog shows the last output of a task, from the system journal.
var CronLog = &Def{
	Name: "cron.log", MinRole: RoleOperator, Timeout: 20 * time.Second, Target: cronTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p cronParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !jobIDRe.MatchString(p.ID) || !optionalDomainOK(p.Domain) {
			return nil, invalid("that is not a task")
		}
		known := false
		for _, j := range loadJobs(env) {
			known = known || (j.ID == p.ID && jobOfDomain(j, p.Domain))
		}
		if !known {
			return nil, invalid("no such task")
		}
		out, _ := env.Run.Run(ctx, "/usr/bin/journalctl", "--no-pager", "--output=cat", "--lines=60", "--unit="+jobUnit(p.ID)+".service")
		text := string(out)
		if len(text) > 8000 {
			text = text[len(text)-8000:]
		}
		return map[string]string{"log": text}, nil
	},
}
