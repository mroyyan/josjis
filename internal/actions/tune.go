package actions

import (
	"context"
	"encoding/json"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"josjis/internal/tuning"
)

const tuneHeader = "# Managed by JosJis."

// redisDropIn is where Redis gets its memory cap: a systemd drop-in, because
// the distribution's redis.conf has no include directory to add to.
const redisDropIn = "/etc/systemd/system/redis-server.service.d/99-josjis.conf"

// tuneTarget is one component's tuning file.
type tuneTarget struct {
	Component string `json:"component"`
	Path      string `json:"path"`
	Profile   string `json:"profile"`
	Desired   string `json:"desired"`
	Current   string `json:"current"`
	Installed bool   `json:"installed"`
	Changed   bool   `json:"changed"`
}

func serverFacts(env *Env) tuning.Server {
	s := tuning.Server{RAMMB: 512, CPUs: runtime.NumCPU()}
	if b, err := env.Proc.ReadFile("/proc/meminfo"); err == nil {
		if kb := parseMeminfo(b)["MemTotal"]; kb > 0 {
			s.RAMMB = int(kb / 1024)
		}
	}
	return s
}

func tuneTargets(ctx context.Context, env *Env) ([]tuneTarget, tuning.Server) {
	srv := serverFacts(env)
	have := installedPackages(ctx, env)
	profile := string(tuning.Detect(srv))
	var out []tuneTarget

	_, mariaOK := have["mariadb-server"]
	mariaText, _ := tuning.MariaDB(srv)
	out = append(out, withCurrent(env, tuneTarget{Component: "mariadb", Path: "/etc/mysql/mariadb.conf.d/99-josjis.cnf", Profile: profile, Desired: mariaText, Installed: mariaOK}))

	pgText, _ := tuning.Postgres(srv)
	_, pgOK := have["postgresql"]
	vers, _ := env.Files.ReadDir("/etc/postgresql")
	sort.Strings(vers)
	path := ""
	for _, v := range vers {
		if validPGVersion(v) {
			path = "/etc/postgresql/" + v + "/main/conf.d/99-josjis.conf"
		}
	}
	out = append(out, withCurrent(env, tuneTarget{Component: "postgresql", Path: path, Profile: profile, Desired: pgText, Installed: pgOK && path != ""}))

	srv.RedisMemorySet = redisMemoryConfigured(env)
	redisText, _ := tuning.Redis(srv)
	if env.Files.Exists(redisACLFile) {
		// Redis is locked down: its command line must keep the ACL file, or
		// a restart would open it to every site again.
		redisText = withRedisACL(redisText)
	}
	_, redisOK := have["redis-server"]
	out = append(out, withCurrent(env, tuneTarget{Component: "redis", Path: redisDropIn, Profile: profile, Desired: redisText, Installed: redisOK}))

	// MongoDB's whole configuration file is Josjis's (mongodb.go); it is read
	// through the system reader because it lives outside the agent's folders.
	mongoText, _ := tuning.MongoDB(srv)
	_, mongoOK := have["mongodb-org-server"]
	mt := tuneTarget{Component: "mongodb", Path: mongodConf, Profile: profile, Desired: mongoText, Installed: mongoOK, Current: mongoCurrentConf(env)}
	mt.Changed = mt.Current != mt.Desired
	out = append(out, mt)
	return out, srv
}

func validPGVersion(v string) bool {
	if v == "" || len(v) > 3 {
		return false
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func withCurrent(env *Env, t tuneTarget) tuneTarget {
	if t.Path != "" {
		if b, err := env.Files.ReadFile(t.Path); err == nil {
			t.Current = string(b)
		}
	}
	t.Changed = t.Current != t.Desired
	return t
}

// TunePlan shows what tuning would be written for this server, and what is there now.
var TunePlan = &Def{
	Name: "tune.plan", MinRole: RoleViewer, Timeout: 15 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		t, srv := tuneTargets(ctx, env)
		est := map[string]int{}
		for _, c := range catalog {
			est[c.ID] = tuning.Estimate(c.ID, srv)
		}
		return map[string]any{"ram_mb": srv.RAMMB, "cpus": srv.CPUs, "profile": tuning.Detect(srv), "targets": t, "estimates": est}, nil
	},
}

// tunable are the components tune.apply writes settings for.
var tunable = map[string]bool{"mariadb": true, "postgresql": true, "redis": true, "mongodb": true}

type tuneParams struct {
	Component string `json:"component"`
}

func tuneTargetName(raw json.RawMessage) string {
	var p tuneParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if tunable[p.Component] {
		return p.Component
	}
	return "invalid"
}

// TuneApply writes the tuning for one component, restarts it, and puts the
// previous file back if the restart fails.
var TuneApply = &Def{
	Name: "tune.apply", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second, Target: tuneTargetName,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p tuneParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !tunable[p.Component] {
			return nil, invalid("unknown component")
		}
		targets, _ := tuneTargets(ctx, env)
		var t tuneTarget
		for _, x := range targets {
			if x.Component == p.Component {
				t = x
			}
		}
		if !t.Installed || t.Path == "" {
			return nil, invalid("install it first")
		}
		if t.Current != "" && !strings.HasPrefix(t.Current, tuneHeader) {
			// A file we did not write is never overwritten.
			return nil, invalid("a tuning file that JosJis did not write already exists")
		}
		if !t.Changed {
			return map[string]string{"component": p.Component, "result": "already tuned"}, nil
		}
		if err := writeTuning(ctx, env, p.Component, t); err != nil {
			return nil, err
		}
		return map[string]string{"component": p.Component, "result": "tuned"}, nil
	},
}

// writeTuning writes one component's tuning file and restarts it, putting the
// previous file back if the restart fails.
func writeTuning(ctx context.Context, env *Env, component string, t tuneTarget) error {
	if component == "mongodb" {
		return mongoApplyConf(ctx, env, t)
	}
	if component == "redis" {
		if err := env.Files.MkdirAll("/etc/systemd/system/redis-server.service.d", 0o755); err != nil {
			return &Error{Code: CodeFailed, Message: "the tuning folder could not be created"}
		}
	}
	if err := env.Files.WriteAtomic(t.Path, []byte(t.Desired), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the tuning file could not be written"}
	}
	if component == "redis" {
		_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	}
	if _, err := env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits[component]); err != nil {
		if t.Current == "" {
			_ = env.Files.Remove(t.Path)
		} else {
			_ = env.Files.WriteAtomic(t.Path, []byte(t.Current), 0o644)
		}
		if component == "redis" {
			_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
		}
		_, _ = env.Run.Run(ctx, systemctl, "restart", "--", serviceUnits[component])
		return &Error{Code: CodeFailed, Message: "it did not restart with the new settings; the previous ones were restored"}
	}
	return nil
}

var redisMaxMemoryRe = regexp.MustCompile(`(?m)^[ \t]*maxmemory[ \t]+[1-9][0-9]*`)

// redisMemoryConfigured tells whether the admin set a non-zero maxmemory in
// redis.conf, which the command line would otherwise override.
func redisMemoryConfigured(env *Env) bool {
	b, err := env.Files.ReadFile("/etc/redis/redis.conf")
	return err == nil && redisMaxMemoryRe.Match(b)
}
