package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

// Long-running processes of a site: queue workers, consumers, small daemons.
// A process is a script of the site (PHP for a PHP site; for an app, a file of
// the app's runtime, or the Go app itself) with a few plain-word arguments. It
// runs as a systemd service as the site's own user in the same sandbox as the
// site's cron and app services, restarts when it fails, has a memory limit and
// cannot listen on any network address. Nothing here takes a command line: the
// interpreter comes from the site, the script is a path inside the site and the
// arguments are plain words.

const (
	procsPath     = "/var/lib/josjis-agent/procs.json"
	maxProcsSite  = 10
	maxProcsAll   = 50
	procLogLines  = 100
	procLogMax    = 32 * 1024
	procRestartS  = 5
	procBurst     = 10
	procBurstSecs = 300
)

// Proc is one long-running process of a site.
type Proc struct {
	ID      string   `json:"id"`
	Domain  string   `json:"domain"`
	Name    string   `json:"name"`
	Script  string   `json:"script,omitempty"`
	Args    []string `json:"args,omitempty"`
	Memory  int      `json:"memory"` // MB
	Enabled bool     `json:"enabled"`
}

var (
	procsMu sync.Mutex
	// The script becomes a word of a unit file's command line: plain path
	// characters only, never a space, ;, +, %, $ or a quote.
	procScriptRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}\.(php|js|mjs|cjs|py)$`)
	procMemories = map[int]bool{64: true, 128: true, 256: true, 512: true, 1024: true}
)

func procUnit(id string) string { return "josjis-proc-" + id + ".service" }

// procRuntime is what runs a site's processes: php, go, node or python.
func procRuntime(s Site) string {
	if s.Kind == "php" {
		return "php"
	}
	return s.Runtime
}

func (p Proc) validate(s Site) error {
	if validate.Domain(p.Domain) != nil || p.Domain != s.Domain {
		return invalid("the domain is not valid")
	}
	if !jobNameRe.MatchString(p.Name) {
		return invalid("the name may use letters, digits, spaces, dot, dash and underscore (up to 40)")
	}
	if !procMemories[p.Memory] {
		return invalid("the memory limit must be 64, 128, 256, 512 or 1024 MB")
	}
	rt := procRuntime(s)
	if rt == "go" {
		if p.Script != "" {
			return invalid("a process of a Go app runs the app itself; leave the script empty")
		}
	} else if rt == "php" && s.Releases && releaseScripts[p.Script] {
		// A release-mode site runs Laravel's artisan or Symfony's bin/console by
		// exactly those names, from current/ (no wrapper .php file needed).
	} else {
		ext := map[string][]string{"php": {".php"}, "node": {".js", ".mjs", ".cjs"}, "python": {".py"}}[rt]
		okExt := false
		for _, e := range ext {
			okExt = okExt || strings.HasSuffix(p.Script, e)
		}
		if len(ext) == 0 || !okExt || validate.RelPath(p.Script) != nil || !procScriptRe.MatchString(p.Script) ||
			strings.HasPrefix(p.Script, ".") || strings.Contains(p.Script, "/.") || strings.Contains(p.Script, "//") {
			return invalid("the script must be a %s file inside the site, named with letters, digits and . _ - / only, for example workers/queue%s", strings.Join(ext, " or "), firstOr(ext, ".php"))
		}
		if rt == "php" {
			for _, d := range phpNoExecDirs {
				if p.Script == d || strings.HasPrefix(p.Script, d+"/") {
					return invalid("PHP does not run from %s", d)
				}
			}
		}
	}
	if len(p.Args) > 5 {
		return invalid("at most 5 arguments")
	}
	for _, a := range p.Args {
		if !jobArgRe.MatchString(a) {
			return invalid("an argument may use letters, digits and . _ : = , @ / + - only")
		}
	}
	return nil
}

func firstOr(l []string, d string) string {
	if len(l) > 0 {
		return l[0]
	}
	return d
}

func loadProcs(env *Env) []Proc {
	var l []Proc
	if b, err := env.Files.ReadFile(procsPath); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	return l
}

func saveProcs(env *Env, l []Proc) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(procsPath, b, 0o600)
}

// procExec is the command line of a process, from validated parts only.
func procExec(env *Env, s Site, p Proc) string {
	root := webRoot + "/" + s.Domain
	var argv []string
	switch procRuntime(s) {
	case "php":
		argv = []string{phpCLIFor(env, s), s.codeDir() + "/" + p.Script}
	case "node":
		argv = []string{nodeBin, root + "/current/" + p.Script}
	case "python":
		argv = []string{pythonBin, root + "/current/" + p.Script}
	default: // go
		argv = []string{root + "/current/app"}
	}
	return strings.Join(append(argv, p.Args...), " ")
}

// procService is the unit of one process. The sandbox is the one the site's
// scheduled tasks (PHP) or app service (Go, Node.js, Python) already have, plus
// SocketBindDeny=any: a worker connects out, it never listens.
func procService(env *Env, s Site, p Proc) string {
	u := siteUser(s.Domain)
	root := webRoot + "/" + s.Domain
	rt := procRuntime(s)
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=JosJis process: %s (%s)\nAfter=network.target\nStartLimitIntervalSec=%d\nStartLimitBurst=%d\n\n", p.Name, s.Domain, procBurstSecs, procBurst)
	fmt.Fprintf(&b, "[Service]\nType=simple\nUser=%s\nGroup=%s\nUMask=0027\n", u, u)
	if rt == "php" {
		fmt.Fprintf(&b, "Environment=\"HTTP_HOST=%s\" \"SERVER_NAME=%s\"\n", s.Domain, s.Domain)
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", s.codeDir())
	} else {
		fmt.Fprintf(&b, "Environment=HOST=127.0.0.1\nEnvironmentFile=-%s/shared/.env\nWorkingDirectory=%s/current\n", root, root)
	}
	fmt.Fprintf(&b, "ExecStart=%s\nRestart=on-failure\nRestartSec=%ds\nTimeoutStopSec=30s\n", procExec(env, s, p), procRestartS)
	b.WriteString("NoNewPrivileges=yes\nCapabilityBoundingSet=\nProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nPrivateDevices=yes\n")
	b.WriteString("ProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectControlGroups=yes\nProtectClock=yes\nProtectHostname=yes\nProtectProc=invisible\nProcSubset=pid\n")
	b.WriteString("RestrictNamespaces=yes\nRestrictRealtime=yes\nRestrictSUIDSGID=yes\nLockPersonality=yes\nSystemCallArchitectures=native\nSystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n")
	if rt != "php" {
		b.WriteString(syscallDenied) // as the app service: Node.js and Python die on SIGSYS otherwise
	}
	b.WriteString("RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6\nSocketBindDeny=any\n")
	if rt == "php" {
		fmt.Fprintf(&b, "TemporaryFileSystem=/var/www:ro\nBindPaths=%s\nReadWritePaths=%s\n", root, root)
	} else {
		mdwe := "yes"
		if rt == "node" {
			mdwe = "no" // V8 compiles code at run time
		}
		fmt.Fprintf(&b, "MemoryDenyWriteExecute=%s\nTemporaryFileSystem=/var/www:ro\nBindReadOnlyPaths=%s\nReadWritePaths=%s/data\n", mdwe, root, root)
	}
	b.WriteString("InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh\n")
	fmt.Fprintf(&b, "MemoryMax=%dM\nTasksMax=32\n\n[Install]\nWantedBy=multi-user.target\n", p.Memory)
	return b.String()
}

func procSite(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain != domain {
			continue
		}
		switch {
		case s.Kind == "php":
		case s.Kind == "app" && (s.Runtime == "go" || s.Runtime == "node" || s.Runtime == "python"):
		default:
			return Site{}, invalid("processes are for PHP sites and apps")
		}
		return s, nil
	}
	return Site{}, invalid("no such site")
}

// writeProc puts a process's unit in place and starts, restarts or stops it.
func writeProc(ctx context.Context, env *Env, s Site, p Proc, restart bool) error {
	unit := procUnit(p.ID)
	if err := env.Files.WriteAtomic(unitsDir+"/"+unit, []byte(procService(env, s, p)), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the process could not be written"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
		return &Error{Code: CodeFailed, Message: "systemd did not accept the process"}
	}
	if !p.Enabled {
		if _, err := env.Run.Run(ctx, systemctl, "disable", "--now", "--", unit); err != nil {
			return &Error{Code: CodeFailed, Message: "the process could not be stopped"}
		}
		return nil
	}
	if _, err := env.Run.Run(ctx, systemctl, "enable", "--", unit); err != nil {
		return &Error{Code: CodeFailed, Message: "the process could not be enabled"}
	}
	verb := "start"
	if restart {
		verb = "restart"
	}
	if _, err := env.Run.Run(ctx, systemctl, verb, "--", unit); err != nil {
		return &Error{Code: CodeFailed, Message: "the process did not start; check its log"}
	}
	return nil
}

func dropProc(ctx context.Context, env *Env, id string) {
	unit := procUnit(id)
	_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", unit)
	_ = env.Files.Remove(unitsDir + "/" + unit)
}

// removeProcs forgets every process of a site that is going away.
func removeProcs(ctx context.Context, env *Env, domain string) {
	procsMu.Lock()
	defer procsMu.Unlock()
	all := loadProcs(env)
	keep := all[:0]
	changed := false
	for _, p := range all {
		if p.Domain == domain {
			dropProc(ctx, env, p.ID)
			changed = true
			continue
		}
		keep = append(keep, p)
	}
	if changed {
		_ = saveProcs(env, keep)
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	}
}

// stopProcs stops every process of a site that is taken offline (isolated, or
// its PHP removed). The definitions are kept, switched off, so nothing starts
// again by itself; they can be started from the panel once the site is back.
func stopProcs(ctx context.Context, env *Env, domain string) {
	procsMu.Lock()
	defer procsMu.Unlock()
	all := loadProcs(env)
	changed := false
	for i, p := range all {
		if p.Domain != domain {
			continue
		}
		_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", procUnit(p.ID))
		if p.Enabled {
			all[i].Enabled = false
			changed = true
		}
	}
	if changed {
		_ = saveProcs(env, all)
	}
}

// refreshProcs rewrites a site's process units, for when its PHP version
// changed, and restarts the ones that run.
func refreshProcs(ctx context.Context, env *Env, s Site) {
	procsMu.Lock()
	defer procsMu.Unlock()
	for _, p := range loadProcs(env) {
		if p.Domain == s.Domain {
			_ = writeProc(ctx, env, s, p, true)
		}
	}
}

type procParams struct {
	ID      string   `json:"id"`
	Domain  string   `json:"domain"`
	Name    string   `json:"name"`
	Script  string   `json:"script"`
	Args    []string `json:"args"`
	Memory  int      `json:"memory"`
	Enabled bool     `json:"enabled"`
}

func procTarget(raw json.RawMessage) string {
	var p struct {
		ID     string `json:"id"`
		Domain string `json:"domain"`
	}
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

// findProc returns a process by id, checking that it belongs to the domain.
func findProc(env *Env, id, domain string) (Proc, bool) {
	for _, p := range loadProcs(env) {
		if p.ID == id && (domain == "" || p.Domain == domain) {
			return p, true
		}
	}
	return Proc{}, false
}

// ProcSave creates a process or, when it has an id, replaces it.
var ProcSave = &Def{
	Name: "proc.save", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: procTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var in procParams
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if in.ID != "" && !jobIDRe.MatchString(in.ID) {
			return nil, invalid("that is not a process")
		}
		if validate.Domain(in.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		p := Proc{ID: in.ID, Domain: in.Domain, Name: in.Name, Script: in.Script, Args: in.Args, Memory: in.Memory, Enabled: in.Enabled}
		if p.Memory == 0 {
			p.Memory = 256
		}
		s, err := procSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if err := p.validate(s); err != nil {
			return nil, err
		}
		if s.Isolated && p.Enabled {
			return nil, invalid("the site is isolated; bring it back before starting its processes")
		}
		switch procRuntime(s) {
		case "php":
			if _, err := phpVersionFor(env, s); err != nil {
				return nil, err
			}
		case "python":
			if _, ok := installedPackages(ctx, env)["python3"]; !ok {
				return nil, invalid("install Python from Components first")
			}
		case "node":
			if _, ok := installedPackages(ctx, env)["nodejs"]; !ok {
				return nil, invalid("install Node.js from Components first")
			}
		}
		procsMu.Lock()
		defer procsMu.Unlock()
		all := loadProcs(env)
		idx, perSite := -1, 0
		for i, x := range all {
			if p.ID != "" && x.ID == p.ID {
				idx = i
				if x.Domain != p.Domain {
					return nil, invalid("a process cannot move to another site")
				}
			}
			if x.Domain == p.Domain {
				perSite++
			}
		}
		if p.ID != "" && idx < 0 {
			return nil, invalid("no such process")
		}
		var old []byte
		if idx < 0 {
			if perSite >= maxProcsSite || len(all) >= maxProcsAll {
				return nil, invalid("too many processes (at most %d per site)", maxProcsSite)
			}
			var b [4]byte
			if _, err := rand.Read(b[:]); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "could not create a process"}
			}
			p.ID = hex.EncodeToString(b[:])
			all = append(all, p)
		} else {
			old, _ = env.Files.ReadFile(unitsDir + "/" + procUnit(p.ID))
			all[idx] = p
		}
		if err := writeProc(ctx, env, s, p, idx >= 0); err != nil {
			// Roll back: a new process leaves nothing behind, a changed one gets
			// its old unit back.
			if idx < 0 {
				dropProc(ctx, env, p.ID)
			} else if old != nil {
				_ = env.Files.WriteAtomic(unitsDir+"/"+procUnit(p.ID), old, 0o644)
			}
			_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
			return nil, err
		}
		if err := saveProcs(env, all); err != nil {
			if idx < 0 {
				dropProc(ctx, env, p.ID)
				_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
			}
			return nil, &Error{Code: CodeFailed, Message: "the process list could not be saved"}
		}
		return map[string]any{"id": p.ID}, nil
	},
}

type procRef struct {
	ID     string `json:"id"`
	Domain string `json:"domain"`
}

func decodeProcRef(raw json.RawMessage) (procRef, error) {
	var p procRef
	if err := Decode(raw, &p); err != nil {
		return p, err
	}
	if !jobIDRe.MatchString(p.ID) || validate.Domain(p.Domain) != nil {
		return p, invalid("that is not a process")
	}
	return p, nil
}

// ProcDelete stops and removes a process.
var ProcDelete = &Def{
	Name: "proc.delete", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: procTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		ref, err := decodeProcRef(raw)
		if err != nil {
			return nil, err
		}
		procsMu.Lock()
		defer procsMu.Unlock()
		all := loadProcs(env)
		keep := all[:0]
		found := false
		for _, p := range all {
			if p.ID == ref.ID && p.Domain == ref.Domain {
				found = true
				continue
			}
			keep = append(keep, p)
		}
		if !found {
			return nil, invalid("no such process")
		}
		dropProc(ctx, env, ref.ID)
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
		if err := saveProcs(env, keep); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the process list could not be saved"}
		}
		return map[string]string{"id": ref.ID, "result": "deleted"}, nil
	},
}

// ProcControl starts, stops or restarts a process now. Whether it starts at
// boot is part of the process itself (proc.save).
var ProcControl = &Def{
	Name: "proc.control", MinRole: RoleAdmin, Timeout: 60 * time.Second, Target: procTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var in struct {
			ID     string `json:"id"`
			Domain string `json:"domain"`
			Op     string `json:"op"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if !jobIDRe.MatchString(in.ID) || validate.Domain(in.Domain) != nil {
			return nil, invalid("that is not a process")
		}
		if in.Op != "start" && in.Op != "stop" && in.Op != "restart" {
			return nil, invalid("the operation must be start, stop or restart")
		}
		s, err := procSite(env, in.Domain)
		if err != nil {
			return nil, err
		}
		if s.Isolated && in.Op != "stop" {
			return nil, invalid("the site is isolated; bring it back before starting its processes")
		}
		procsMu.Lock()
		defer procsMu.Unlock()
		if _, ok := findProc(env, in.ID, in.Domain); !ok {
			return nil, invalid("no such process")
		}
		if _, err := env.Run.Run(ctx, systemctl, in.Op, "--", procUnit(in.ID)); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "systemd could not " + in.Op + " the process; check its log"}
		}
		return map[string]string{"id": in.ID, "result": in.Op}, nil
	},
}

// ProcStatus is what systemd knows about a running process.
type ProcStatus struct {
	State    string `json:"state"` // active, inactive, failed, activating, deactivating, unknown
	Sub      string `json:"sub,omitempty"`
	Uptime   int64  `json:"uptime,omitempty"` // seconds in the current state, when active
	Restarts int    `json:"restarts"`
	AtBoot   bool   `json:"at_boot"`
}

var unitWordRe = regexp.MustCompile(`^[a-z-]{1,20}$`)

func procStatuses(ctx context.Context, env *Env, procs []Proc) map[string]ProcStatus {
	st := map[string]ProcStatus{}
	if len(procs) == 0 {
		return st
	}
	args := []string{"show", "--property=Id,ActiveState,SubState,ActiveEnterTimestampMonotonic,NRestarts,UnitFileState", "--"}
	for _, p := range procs {
		args = append(args, procUnit(p.ID))
	}
	out, _ := env.Run.Run(ctx, systemctl, args...)
	by := parseShow(out)
	var up float64
	if b, err := env.Proc.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			up, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	for _, p := range procs {
		kv := by[procUnit(p.ID)]
		s := ProcStatus{State: kv["ActiveState"], Sub: kv["SubState"], AtBoot: kv["UnitFileState"] == "enabled"}
		switch s.State {
		case "active", "inactive", "failed", "activating", "deactivating":
		default:
			s.State = "unknown"
		}
		if !unitWordRe.MatchString(s.Sub) {
			s.Sub = ""
		}
		s.Restarts, _ = strconv.Atoi(kv["NRestarts"])
		if mono, err := strconv.ParseInt(kv["ActiveEnterTimestampMonotonic"], 10, 64); err == nil && mono > 0 && s.State == "active" && up > 0 {
			if d := int64(up) - mono/1_000_000; d >= 0 {
				s.Uptime = d
			}
		}
		st[p.ID] = s
	}
	return st
}

// ProcList lists a site's processes with their state.
var ProcList = &Def{
	Name: "proc.list", MinRole: RoleOperator, Timeout: 20 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p struct {
			Domain string `json:"domain"`
		}
		if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
			return "invalid"
		}
		return p.Domain
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var in struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if validate.Domain(in.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		s, err := procSite(env, in.Domain)
		if err != nil {
			return nil, err
		}
		procsMu.Lock()
		all := loadProcs(env)
		procsMu.Unlock()
		var procs []Proc
		for _, p := range all {
			if p.Domain == in.Domain {
				procs = append(procs, p)
			}
		}
		sort.Slice(procs, func(i, k int) bool { return procs[i].Name < procs[k].Name })
		st := procStatuses(ctx, env, procs)
		type row struct {
			Proc
			ProcStatus
		}
		rows := []row{}
		for _, p := range procs {
			rows = append(rows, row{p, st[p.ID]})
		}
		return map[string]any{"processes": rows, "runtime": procRuntime(s), "max": maxProcsSite}, nil
	},
}

// ProcLog shows the end of a process's journal. Logs can hold secrets, so
// this is for administrators, like the app logs.
var ProcLog = &Def{
	Name: "proc.log", MinRole: RoleAdmin, Timeout: 20 * time.Second, Target: procTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var in struct {
			ID     string `json:"id"`
			Domain string `json:"domain"`
			Lines  int    `json:"lines"`
		}
		if err := Decode(raw, &in); err != nil {
			return nil, err
		}
		if !jobIDRe.MatchString(in.ID) || validate.Domain(in.Domain) != nil {
			return nil, invalid("that is not a process")
		}
		if in.Lines == 0 {
			in.Lines = procLogLines
		}
		if in.Lines < 1 || in.Lines > 500 {
			return nil, invalid("lines must be 1 to 500")
		}
		procsMu.Lock()
		_, ok := findProc(env, in.ID, in.Domain)
		procsMu.Unlock()
		if !ok {
			return nil, invalid("no such process")
		}
		out, _ := env.Run.Run(ctx, journalctl, "--no-pager", "--quiet", "-n", strconv.Itoa(in.Lines), "-o", "short-iso", "-u", procUnit(in.ID))
		if len(out) > procLogMax {
			out = out[len(out)-procLogMax:]
		}
		return map[string]string{"id": in.ID, "log": string(out)}, nil
	},
}

func init() {
	RegisterDefs(ProcSave, ProcDelete, ProcControl, ProcList, ProcLog)
	permissionDocs["proc.save"] = permissionInfo{EffectChange, "Creates or changes a long-running process of a PHP site or app (a script of the site with plain-word arguments), run by systemd as the site's own user in its sandbox, restarted on failure, with a memory limit and no right to listen on the network."}
	permissionDocs["proc.delete"] = permissionInfo{EffectChange, "Stops a process of a site and removes its service."}
	permissionDocs["proc.control"] = permissionInfo{EffectChange, "Starts, stops or restarts one process of a site."}
	permissionDocs["proc.list"] = permissionInfo{EffectRead, "Lists the processes of a site with their state, uptime and restarts."}
	permissionDocs["proc.log"] = permissionInfo{EffectRead, "Shows the last lines one process of a site wrote to the system journal."}
}
