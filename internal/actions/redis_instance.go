package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"josjis/internal/tuning"
	"josjis/internal/validate"
)

// Per-site Redis instances.
//
// The shared Redis (redis_acl.go) limits what a site can touch, but a site
// with a Redis login can still run EVAL, and an endless Lua script blocks
// Redis for every site. In this opt-in mode a WordPress site whose object
// cache is on gets a Redis server of its own, a systemd service
// josjis-redis-<site user>.service:
//
//   - it runs as the site's own system user and listens on a unix socket in
//     /run/josjis-redis-<site user>/ (mode 0700, so only that user, and root,
//     can reach it); port 0, no TCP at all, and the unit has no network
//     (PrivateNetwork, AF_UNIX only);
//   - its configuration (/etc/josjis-redis/instances/<user>.conf) has no
//     secrets; its ACL file (<user>.acl, root:<site group> 0640) holds only
//     SHA-256 hashes: the default user is off, josjis-admin is for the agent,
//     and the site's user has the same rules and key pattern as in the shared
//     Redis;
//   - maxmemory (16 MB on a 442 MB server) with allkeys-lru, no persistence
//     (save "", appendonly no), busy-reply-threshold 2000, and the unit caps
//     memory (MemoryMax), tasks and capabilities and is sandboxed;
//   - the agent's own password is in a root-only environment file that
//     systemd reads for the throwaway redis-cli units, which run as the site's
//     user so they can reach the socket.
//
// The site's wp-config.php then says WP_REDIS_SCHEME 'unix' and WP_REDIS_PATH.
// A runaway script blocks only that site's own cache, and the watchdog
// (redis.instance.unstick) can always restart the instance, because it holds
// nothing that is not a cache.

const (
	redisInstDir       = redisACLDir + "/instances"
	redisInstEnvDir    = "/var/lib/josjis-agent/redis-instances"
	redisInstStatePath = "/var/lib/josjis-agent/redis-instances.json"
	redisInstBusyMS    = tuning.RedisBusyReplyMS
)

// redisInstStartWait is the pause between checks that a new instance answers;
// tests shorten it.
var redisInstStartWait = 500 * time.Millisecond

// redisInstMu serializes changes to the instances' state and files. It is
// never held while waiting for the site list's lock (the site list's lock may
// be held when it is taken: site.remove).
var redisInstMu sync.Mutex

// All names derive from the validated domain through siteUser, a hash.
func redisInstName(domain string) string   { return "josjis-redis-" + siteUser(domain) }
func redisInstUnit(domain string) string   { return redisInstName(domain) + ".service" }
func redisInstRunDir(domain string) string { return "/run/" + redisInstName(domain) }
func redisInstSocket(domain string) string { return redisInstRunDir(domain) + "/redis.sock" }
func redisInstConf(domain string) string   { return redisInstDir + "/" + siteUser(domain) + ".conf" }
func redisInstACL(domain string) string    { return redisInstDir + "/" + siteUser(domain) + ".acl" }
func redisInstEnv(domain string) string    { return redisInstEnvDir + "/" + siteUser(domain) + ".env" }

// redisInst is the agent's record of one instance (root-only): hashes, never
// passwords.
type redisInst struct {
	MemoryMB  int    `json:"memory_mb"`
	SiteHash  string `json:"site_hash"`
	AdminHash string `json:"admin_hash"`
}

type redisInstState struct {
	Instances map[string]redisInst `json:"instances"` // domain -> instance
}

func loadRedisInstState(env *Env) (redisInstState, error) {
	st := redisInstState{Instances: map[string]redisInst{}}
	b, err := env.Files.ReadFile(redisInstStatePath)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	if st.Instances == nil {
		st.Instances = map[string]redisInst{}
	}
	return st, nil
}

func saveRedisInstState(env *Env, st redisInstState) error {
	if len(st.Instances) == 0 {
		err := env.Files.Remove(redisInstStatePath)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(redisInstStatePath, b, 0o600)
}

func (st redisInstState) domains() []string {
	out := make([]string, 0, len(st.Instances))
	for d := range st.Instances {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// check refuses anything that is not what the agent itself would have stored,
// so a hand-edited state file cannot put a rule or a path into a file.
func (in redisInst) check(domain string) error {
	if validate.Domain(domain) != nil {
		return errors.New("redis instance: bad domain")
	}
	if !redisHashRe.MatchString(in.SiteHash) || !redisHashRe.MatchString(in.AdminHash) {
		return errors.New("redis instance: bad hash")
	}
	if in.MemoryMB < tuning.RedisInstanceMinMB || in.MemoryMB > tuning.RedisInstanceMaxMB {
		return errors.New("redis instance: bad memory")
	}
	return nil
}

// renderRedisInstACL is the instance's ACL file: the same three kinds of user
// as the shared Redis, with the same rules for the site.
func renderRedisInstACL(domain string, in redisInst) (string, error) {
	if err := in.check(domain); err != nil {
		return "", err
	}
	u := redisUser(domain)
	if !redisUserRe.MatchString(u) {
		return "", errors.New("redis instance: bad user")
	}
	return "user default " + redisDefaultRules + "\n" +
		"user " + redisAdminUser + " on #" + in.AdminHash + " ~* &* +@all\n" +
		"user " + u + " on #" + in.SiteHash + " ~" + u + ":* " + redisSiteRules + "\n", nil
}

// renderRedisInstConf is the instance's redis.conf. Nothing in it comes from a
// site but the numbers and names derived from the domain.
func renderRedisInstConf(domain string, in redisInst) (string, error) {
	if err := in.check(domain); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(unitMarker)
	b.WriteString("port 0\n")
	fmt.Fprintf(&b, "unixsocket %s\nunixsocketperm 600\n", redisInstSocket(domain))
	fmt.Fprintf(&b, "dir %s\n", redisInstRunDir(domain))
	b.WriteString("daemonize no\nsupervised no\nlogfile \"\"\n")
	fmt.Fprintf(&b, "aclfile %s\n", redisInstACL(domain))
	b.WriteString("save \"\"\nappendonly no\n")
	fmt.Fprintf(&b, "maxmemory %dmb\nmaxmemory-policy allkeys-lru\n", in.MemoryMB)
	fmt.Fprintf(&b, "busy-reply-threshold %d\n", redisInstBusyMS)
	b.WriteString("maxclients 128\ndatabases 16\nprotected-mode yes\n")
	b.WriteString("enable-debug-command no\nenable-protected-configs no\nenable-module-command no\n")
	return b.String(), nil
}

// renderRedisInstUnit is the instance's systemd unit.
func renderRedisInstUnit(domain string, in redisInst) (string, error) {
	if err := in.check(domain); err != nil {
		return "", err
	}
	u := siteUser(domain)
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=JosJis Redis for %s\n\n[Service]\nType=simple\n", domain)
	fmt.Fprintf(&b, "User=%s\nGroup=%s\nUMask=0077\nRuntimeDirectory=%s\nRuntimeDirectoryMode=0700\n", u, u, redisInstName(domain))
	fmt.Fprintf(&b, "ExecStart=/usr/bin/redis-server %s\nRestart=on-failure\nRestartSec=2s\n\n", redisInstConf(domain))
	b.WriteString("NoNewPrivileges=yes\nCapabilityBoundingSet=\nProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nPrivateDevices=yes\n")
	b.WriteString("ProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectControlGroups=yes\nProtectClock=yes\nProtectHostname=yes\nProtectProc=invisible\nProcSubset=pid\n")
	b.WriteString("RestrictNamespaces=yes\nRestrictRealtime=yes\nRestrictSUIDSGID=yes\nLockPersonality=yes\nMemoryDenyWriteExecute=yes\nSystemCallArchitectures=native\nSystemCallFilter=@system-service\nSystemCallFilter=~@privileged\n")
	// No network at all: a unix socket in the file system is all it has.
	b.WriteString("PrivateNetwork=yes\nRestrictAddressFamilies=AF_UNIX\n")
	// Nothing of any site, or of the panel, is in its view.
	b.WriteString("InaccessiblePaths=-/var/www -/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh\n")
	fmt.Fprintf(&b, "MemoryMax=%dM\nMemorySwapMax=0\nTasksMax=32\n\n[Install]\nWantedBy=multi-user.target\n", tuning.RedisInstanceMemoryMaxMB(in.MemoryMB))
	return b.String(), nil
}

// redisInstCLIArgv runs redis-cli as the site's user (which owns the socket's
// folder) in a throwaway unit without network or privileges. As admin, the
// password reaches it as REDISCLI_AUTH from the root-only environment file
// that systemd reads before it drops to the site's user; it is never on a
// command line. Without admin it logs in as nobody.
func redisInstCLIArgv(domain string, admin bool, args ...string) []string {
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=" + siteUser(domain),
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=LockPersonality=yes",
		"--property=RestrictAddressFamilies=AF_UNIX", "--property=PrivateNetwork=yes",
		"--property=MemoryMax=64M", "--property=TasksMax=8", "--property=TimeoutStartSec=60",
	}
	if admin {
		a = append(a, "--property=EnvironmentFile="+redisInstEnv(domain))
	}
	a = append(a, redisCLIBin, "-s", redisInstSocket(domain))
	if admin {
		a = append(a, "--user", redisAdminUser)
	}
	return append(a, args...)
}

func redisInstCLI(ctx context.Context, env *Env, domain string, admin bool, args ...string) (string, error) {
	return redisCLIExec(ctx, env, redisInstCLIArgv(domain, admin, args...))
}

// redisInstReady tells whether the instance answers the agent and refuses
// anonymous connections.
func redisInstReady(ctx context.Context, env *Env, domain string) bool {
	out, err := redisInstCLI(ctx, env, domain, true, "PING")
	if err != nil || out != "PONG" {
		return false
	}
	anon, _ := redisInstCLI(ctx, env, domain, false, "PING")
	return strings.Contains(anon, "NOAUTH")
}

// ------------------------------------------------------------------ memory

// redisInstPlan is what the memory budget says about one more instance.
type redisInstPlan struct {
	MemoryMB    int
	FootprintMB int
	RAMMB       int
	UsedMB      int // the installed components' estimate
	InstancesMB int // the footprint of the other instances
	LeftMB      int
	Fits        bool
	Warning     string
}

// planRedisInstance checks a maxmemory against the server's size: the
// components' estimates (the same ones the installer uses), the other
// instances, and the system's reserve. The numbers are estimates, so a person
// who knows better can force it; the panel runs on 442 MB servers.
func planRedisInstance(ctx context.Context, env *Env, st redisInstState, domain string, mb int) redisInstPlan {
	srv := serverFacts(env)
	others := 0
	for d, in := range st.Instances {
		if d != domain {
			others += tuning.RedisInstanceFootprintMB(in.MemoryMB)
		}
	}
	used := componentsUsedMB(ctx, env, srv, "")
	fits, left := tuning.RedisInstanceFits(srv, systemReserveMB, used, others, mb)
	return redisInstPlan{
		MemoryMB: mb, FootprintMB: tuning.RedisInstanceFootprintMB(mb), RAMMB: srv.RAMMB,
		UsedMB: used, InstancesMB: others, LeftMB: left, Fits: fits,
		Warning: tuning.RedisInstanceWarning(srv, others+tuning.RedisInstanceFootprintMB(mb)),
	}
}

func (p redisInstPlan) shortfall() string {
	return fmt.Sprintf("not enough memory: a Redis instance of %d MB can take about %d MB, the installed components use about %d MB and the other instances up to %d MB, but this server (%d MB, less %d MB for the system) has about %d MB left. Use a smaller size, add memory, or create it anyway with force", p.MemoryMB, p.FootprintMB, p.UsedMB, p.InstancesMB, p.RAMMB, systemReserveMB, p.LeftMB)
}

// ------------------------------------------------------------------ files

// redisInstAdminEnv returns the instance's admin password from its
// environment file, creating one when there is none.
func redisInstAdminEnv(env *Env, domain string) (string, error) {
	p := redisInstEnv(domain)
	if b, err := env.Files.ReadFile(p); err == nil {
		if m := redisEnvRe.FindSubmatch(b); m != nil {
			return string(m[1]), nil
		}
	}
	s, err := redisSecret()
	if err != nil {
		return "", err
	}
	if err := env.Files.MkdirAll(redisInstEnvDir, 0o700); err != nil {
		return "", err
	}
	if err := env.Files.WriteAtomic(p, []byte("REDISCLI_AUTH="+s+"\n"), 0o600); err != nil {
		return "", err
	}
	return s, nil
}

// redisInstWriteFiles writes the configuration, ACL file and unit of an
// instance, and has systemd read the unit.
func redisInstWriteFiles(ctx context.Context, env *Env, domain string, in redisInst) error {
	acl, err := renderRedisInstACL(domain, in)
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance's state is not valid"}
	}
	conf, _ := renderRedisInstConf(domain, in)
	unit, _ := renderRedisInstUnit(domain, in)
	_, gid, err := lookupUser(env, siteUser(domain))
	if err != nil {
		return invalid("the site has no user yet")
	}
	if err := env.Files.MkdirAll(redisInstDir, 0o755); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instances folder could not be created"}
	}
	// Readable by the site's group (the instance runs as the site's user) and
	// writable by nobody but root: the site cannot change its own ACL.
	if err := env.Files.WriteAtomic(redisInstACL(domain), []byte(acl), 0o640); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance's ACL file could not be written"}
	}
	if err := env.Files.Chown(redisInstACL(domain), 0, gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance's ACL file could not be given to the site"}
	}
	if err := env.Files.WriteAtomic(redisInstConf(domain), []byte(conf), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance's configuration could not be written"}
	}
	if err := env.Files.WriteAtomic(unitsDir+"/"+redisInstUnit(domain), []byte(unit), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance's service could not be written"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
		return &Error{Code: CodeFailed, Message: "systemd did not accept the Redis instance's service"}
	}
	return nil
}

// redisInstStart enables and (re)starts the service and waits until it
// answers the agent and refuses anonymous connections.
func redisInstStart(ctx context.Context, env *Env, domain string) error {
	unit := redisInstUnit(domain)
	if _, err := env.Run.Run(ctx, systemctl, "enable", "--", unit); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance's service could not be enabled"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "restart", "--", unit); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instance did not start"}
	}
	for i := 0; i < 10; i++ {
		if redisInstReady(ctx, env, domain) {
			return nil
		}
		select {
		case <-ctx.Done():
			return &Error{Code: CodeFailed, Message: "the Redis instance did not answer in time"}
		case <-time.After(redisInstStartWait):
		}
	}
	return &Error{Code: CodeFailed, Message: "the Redis instance started but does not answer as expected"}
}

// redisInstTeardownLocked stops the service and removes everything of an
// instance: unit, configuration, ACL file, password file, state. Each step may
// find nothing to do, so only the state failing to save is an error. Callers
// hold redisInstMu.
func redisInstTeardownLocked(ctx context.Context, env *Env, st *redisInstState, domain string) error {
	unit := redisInstUnit(domain)
	_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", unit)
	_ = env.Files.Remove(unitsDir + "/" + unit)
	_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	_ = env.Files.Remove(redisInstConf(domain))
	_ = env.Files.Remove(redisInstACL(domain))
	_ = env.Files.Remove(redisInstEnv(domain))
	delete(st.Instances, domain)
	if err := saveRedisInstState(env, *st); err != nil {
		return &Error{Code: CodeFailed, Message: "the Redis instances' state could not be saved"}
	}
	return nil
}

// redisInstanceForget removes a site's instance when the site, or its object
// cache, goes. It never fails the caller: an instance left behind has a
// password nobody knows and a socket nobody can reach.
func redisInstanceForget(ctx context.Context, env *Env, domain string) {
	if validate.Domain(domain) != nil {
		return
	}
	if !env.Files.Exists(redisInstStatePath) && !env.Files.Exists(unitsDir+"/"+redisInstUnit(domain)) {
		return
	}
	redisInstMu.Lock()
	defer redisInstMu.Unlock()
	st, err := loadRedisInstState(env)
	if err != nil {
		return
	}
	if _, ok := st.Instances[domain]; !ok && !env.Files.Exists(unitsDir+"/"+redisInstUnit(domain)) {
		return
	}
	_ = redisInstTeardownLocked(ctx, env, &st, domain)
}

// ------------------------------------------------------------------ actions

type redisInstParams struct {
	Domain   string `json:"domain"`
	MemoryMB int    `json:"memory_mb"`
	Force    bool   `json:"force"`
}

// RedisInstanceCreate gives a site's object cache a Redis server of its own.
var RedisInstanceCreate = &Def{
	Name: "redis.instance.create", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p redisInstParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		s, err := wordPressSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if env.Files.Exists(webRoot + "/" + p.Domain + "/public/" + readOnlyMarker) {
			return nil, invalid("the code of this site is read-only; make it writable in Protection first")
		}
		if _, ok := installedPackages(ctx, env)["redis-server"]; !ok {
			return nil, invalid("install Redis from Components first")
		}
		if !s.RedisCache {
			return nil, invalid("turn the object cache on for this site first")
		}
		if s.RedisInstance {
			return nil, invalid("this site already has a Redis instance of its own")
		}
		srv := serverFacts(env)
		mb := p.MemoryMB
		if mb == 0 {
			mb = tuning.RedisInstanceDefaultMB(srv)
		}
		if !tuning.RedisInstanceMemoryOK(srv, mb) {
			return nil, invalid("the instance's memory must be between %d and %d MB, and at most a quarter of this server's memory (%d MB)", tuning.RedisInstanceMinMB, tuning.RedisInstanceMaxMB, srv.RAMMB/4)
		}
		if _, _, err := lookupUser(env, siteUser(p.Domain)); err != nil {
			return nil, invalid("the site has no user yet")
		}
		sitePass, err := redisSecret()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "could not create a password"}
		}

		redisInstMu.Lock()
		st, err := loadRedisInstState(env)
		if err != nil {
			redisInstMu.Unlock()
			return nil, &Error{Code: CodeFailed, Message: "the Redis instances' state could not be read"}
		}
		if _, ok := st.Instances[p.Domain]; ok {
			redisInstMu.Unlock()
			return nil, invalid("this site already has a Redis instance of its own")
		}
		plan := planRedisInstance(ctx, env, st, p.Domain, mb)
		if !plan.Fits && !p.Force {
			redisInstMu.Unlock()
			return nil, invalid("%s", plan.shortfall())
		}
		adminPass, err := redisInstAdminEnv(env, p.Domain)
		if err != nil {
			redisInstMu.Unlock()
			return nil, &Error{Code: CodeFailed, Message: "the Redis instance's password could not be created"}
		}
		in := redisInst{MemoryMB: mb, SiteHash: redisHash(sitePass), AdminHash: redisHash(adminPass)}
		st.Instances[p.Domain] = in
		fail := func(e error) (any, error) {
			_ = redisInstTeardownLocked(ctx, env, &st, p.Domain)
			redisInstMu.Unlock()
			return nil, e
		}
		if err := saveRedisInstState(env, st); err != nil {
			delete(st.Instances, p.Domain)
			_ = env.Files.Remove(redisInstEnv(p.Domain))
			redisInstMu.Unlock()
			return nil, &Error{Code: CodeFailed, Message: "the Redis instances' state could not be saved"}
		}
		if err := redisInstWriteFiles(ctx, env, p.Domain, in); err != nil {
			return fail(err)
		}
		if err := redisInstStart(ctx, env, p.Domain); err != nil {
			return fail(err)
		}
		redisInstMu.Unlock()

		// Point the site at it. The site's own cache stays on the shared Redis
		// until this succeeds, and goes back to it when anything fails.
		undo := func() {
			redisInstMu.Lock()
			if st2, err := loadRedisInstState(env); err == nil {
				_ = redisInstTeardownLocked(ctx, env, &st2, p.Domain)
			}
			redisInstMu.Unlock()
		}
		old, err := editWPConfig(ctx, env, s, func(cur string) (string, error) {
			return setRedisAuthAt(cur, redisUser(p.Domain), sitePass, redisInstSocket(p.Domain))
		})
		if err != nil {
			undo()
			return nil, err
		}
		if _, err := changeSite(ctx, env, p.Domain, false, func(x *Site) error { x.RedisInstance = true; return nil }, nil); err != nil {
			_, _ = editWPConfig(ctx, env, s, func(string) (string, error) { return old, nil })
			undo()
			return nil, err
		}
		// The shared Redis no longer needs this site's user or keys. A failure
		// here costs nothing but a user and some cache left in the shared Redis;
		// redis.secure removes the user the next time it runs.
		cleaned := true
		if env.Files.Exists(redisStatePath) {
			redisMu.Lock()
			if sst, err := loadRedisState(env); err == nil {
				cleaned = redisRevokeLocked(ctx, env, &sst, p.Domain, 5) == nil
			}
			redisMu.Unlock()
		}
		res := map[string]any{
			"domain": p.Domain, "result": "created", "memory_mb": mb, "socket": redisInstSocket(p.Domain),
			"unit": redisInstUnit(p.Domain), "shared_cleaned": cleaned,
		}
		if plan.Warning != "" {
			res["warning"] = plan.Warning
		}
		if !plan.Fits {
			res["warning"] = plan.shortfall()
		}
		return res, nil
	},
}

// RedisInstanceRemove takes a site back to the shared Redis (when it was using
// its instance) and removes the instance.
var RedisInstanceRemove = &Def{
	Name: "redis.instance.remove", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain string `json:"domain"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		var site Site
		have := false
		sitesMu.Lock()
		list, lerr := loadSites(env)
		sitesMu.Unlock()
		if lerr != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		for _, s := range list {
			if s.Domain == p.Domain {
				site, have = s, true
			}
		}
		redisInstMu.Lock()
		st, err := loadRedisInstState(env)
		_, known := st.Instances[p.Domain]
		redisInstMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the Redis instances' state could not be read"}
		}
		if !known && !env.Files.Exists(unitsDir+"/"+redisInstUnit(p.Domain)) && !(have && site.RedisInstance) {
			return nil, invalid("this site has no Redis instance")
		}
		switched := false
		if have && site.RedisInstance && site.Kind == "php" {
			if err := redisInstSwitchToShared(ctx, env, site); err != nil {
				return nil, err
			}
			switched = true
		}
		redisInstMu.Lock()
		st, err = loadRedisInstState(env)
		if err == nil {
			err = redisInstTeardownLocked(ctx, env, &st, p.Domain)
		}
		redisInstMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the Redis instance's files could not be removed"}
		}
		return map[string]any{"domain": p.Domain, "result": "removed", "shared": switched}, nil
	},
}

// redisInstSwitchToShared puts a site that uses its instance back on the
// shared Redis: Redis is locked down (if it is not yet), the site gets its
// user there, and its wp-config.php gets the shared login. The instance is
// left running; the caller removes it. A failure puts everything back.
func redisInstSwitchToShared(ctx context.Context, env *Env, site Site) error {
	if _, ok := installedPackages(ctx, env)["redis-server"]; !ok {
		return invalid("install Redis from Components first, or turn the object cache off (which also removes the instance)")
	}
	if env.Files.Exists(webRoot + "/" + site.Domain + "/public/" + readOnlyMarker) {
		return invalid("the code of this site is read-only; make it writable in Protection first")
	}
	if _, _, err := redisSecureAll(ctx, env); err != nil {
		return err
	}
	redisMu.Lock()
	sst, err := loadRedisState(env)
	var pass string
	if err == nil {
		pass, err = redisGrantLocked(ctx, env, &sst, site.Domain)
	}
	redisMu.Unlock()
	if err != nil {
		return err
	}
	revoke := func() {
		redisMu.Lock()
		if sst2, err := loadRedisState(env); err == nil {
			_ = redisRevokeLocked(ctx, env, &sst2, site.Domain, 0)
		}
		redisMu.Unlock()
	}
	old, err := editWPConfig(ctx, env, site, func(cur string) (string, error) {
		return setRedisAuthAt(cur, redisUser(site.Domain), pass, "")
	})
	if err != nil {
		revoke()
		return err
	}
	if _, err := changeSite(ctx, env, site.Domain, false, func(x *Site) error { x.RedisInstance = false; return nil }, nil); err != nil {
		_, _ = editWPConfig(ctx, env, site, func(string) (string, error) { return old, nil })
		revoke()
		return err
	}
	return nil
}

var redisUsedMemoryRe = regexp.MustCompile(`(?m)^used_memory:([0-9]{1,15})\s*$`)

// RedisInstanceStatus says which sites have a Redis instance, whether each
// runs and answers, how much memory it uses, and what the memory budget says
// about one more (for the site asked about).
var RedisInstanceStatus = &Def{
	Name: "redis.instance.status", MinRole: RoleAdmin, Timeout: 90 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p struct {
			Domain string `json:"domain"`
		}
		if json.Unmarshal(raw, &p) != nil || p.Domain == "" || validate.Domain(p.Domain) != nil {
			return "redis"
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
		redisInstMu.Lock()
		st, err := loadRedisInstState(env)
		redisInstMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the Redis instances' state could not be read"}
		}
		list, _ := loadSites(env)
		uses := map[string]bool{}
		for _, s := range list {
			uses[s.Domain] = s.RedisInstance
		}
		srv := serverFacts(env)
		items := []map[string]any{}
		for _, d := range st.domains() {
			if p.Domain != "" && d != p.Domain {
				continue
			}
			in := st.Instances[d]
			item := map[string]any{
				"domain": d, "unit": redisInstUnit(d), "socket": redisInstSocket(d), "memory_mb": in.MemoryMB,
				"memory_max_mb": tuning.RedisInstanceMemoryMaxMB(in.MemoryMB), "site_uses": uses[d],
			}
			act, _ := env.Run.Run(ctx, systemctl, "is-active", "--", redisInstUnit(d))
			item["active"] = oneLine(act)
			ping, _ := redisInstCLI(ctx, env, d, true, "PING")
			item["responding"] = ping == "PONG"
			item["busy"] = redisBusy(ping)
			if ping == "PONG" {
				if info, err := redisInstCLI(ctx, env, d, true, "INFO", "memory"); err == nil {
					if m := redisUsedMemoryRe.FindStringSubmatch(info); m != nil {
						n, _ := strconv.ParseInt(m[1], 10, 64)
						item["used_memory_mb"] = n >> 20
					}
				}
			}
			items = append(items, item)
		}
		res := map[string]any{"instances": items, "ram_mb": srv.RAMMB, "default_memory_mb": tuning.RedisInstanceDefaultMB(srv), "total": len(st.Instances)}
		if p.Domain != "" {
			mb := tuning.RedisInstanceDefaultMB(srv)
			if in, ok := st.Instances[p.Domain]; ok {
				mb = in.MemoryMB
			}
			plan := planRedisInstance(ctx, env, st, p.Domain, mb)
			res["plan"] = map[string]any{
				"memory_mb": mb, "footprint_mb": plan.FootprintMB, "left_mb": plan.LeftMB, "fits": plan.Fits,
				"warning": plan.Warning, "min_mb": tuning.RedisInstanceMinMB, "max_mb": min(tuning.RedisInstanceMaxMB, srv.RAMMB/4),
			}
		}
		return res, nil
	},
}

// RedisInstanceUnstick is the watchdog of the instances. A runaway script
// blocks only its own site, but that site's cache is then useless until the
// script ends. For each instance it logs in as admin and sends PING; only if
// the answer is BUSY does it send SCRIPT KILL (twice at most), and if the
// instance is still blocked (a script that already wrote cannot be killed) it
// restarts the instance's service: nothing in it but a cache is lost. It runs
// no other Redis command and touches no other service.
var RedisInstanceUnstick = &Def{
	Name: "redis.instance.unstick", MinRole: RoleOperator, Timeout: 2 * time.Minute,
	Target: func(json.RawMessage) string { return "redis" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		if !env.Files.Exists(redisInstStatePath) {
			return map[string]any{"instances": []map[string]string{}}, nil
		}
		redisInstMu.Lock()
		st, err := loadRedisInstState(env)
		redisInstMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the Redis instances' state could not be read"}
		}
		out := []map[string]string{}
		for _, d := range st.domains() {
			if ctx.Err() != nil {
				break
			}
			out = append(out, map[string]string{"domain": d, "result": redisInstUnstickOne(ctx, env, d)})
		}
		return map[string]any{"instances": out}, nil
	},
}

// redisInstUnstickOne returns "ok", "unstuck" (a script was killed),
// "restarted" (the instance was restarted), "failed" (still blocked or does
// not come back), or "down" (not running or not answering, and not BUSY: its
// service's own Restart= deals with that).
func redisInstUnstickOne(ctx context.Context, env *Env, domain string) string {
	ping, _ := redisInstCLI(ctx, env, domain, true, "PING")
	if ping == "PONG" {
		return "ok"
	}
	if !redisBusy(ping) {
		return "down"
	}
	for i := 0; i < 2; i++ {
		_, _ = redisInstCLI(ctx, env, domain, true, "SCRIPT", "KILL")
		if !sleepCtx(ctx, redisUnstickWait) {
			return "failed"
		}
		if p, _ := redisInstCLI(ctx, env, domain, true, "PING"); p == "PONG" {
			return "unstuck"
		}
	}
	// Still blocked: restart the instance. Its cache is lost, which only
	// costs the site some database queries.
	if _, err := env.Run.Run(ctx, systemctl, "restart", "--", redisInstUnit(domain)); err != nil {
		return "failed"
	}
	for i := 0; i < 5; i++ {
		if !sleepCtx(ctx, redisUnstickWait) {
			return "failed"
		}
		if p, _ := redisInstCLI(ctx, env, domain, true, "PING"); p == "PONG" {
			return "restarted"
		}
	}
	return "failed"
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func init() {
	RegisterDefs(RedisInstanceCreate, RedisInstanceRemove, RedisInstanceStatus, RedisInstanceUnstick)
	permissionDocs["redis.instance.create"] = permissionInfo{EffectChange, "Gives a WordPress site whose object cache is on a Redis server of its own: a sandboxed systemd service running as the site's user, on a unix socket only that user can reach (no network), with its own password, a memory cap and no persistence; points the site's wp-config.php at it and removes the site's user and keys from the shared Redis. Refused when the server's memory is too small, unless forced."}
	permissionDocs["redis.instance.remove"] = permissionInfo{EffectChange, "Puts a site's object cache back on the shared Redis (a user and password there, in its wp-config.php) and removes its own Redis instance: the service, its configuration, ACL file and password. The instance's cache is lost."}
	permissionDocs["redis.instance.status"] = permissionInfo{EffectRead, "Lists the sites' own Redis instances: whether each runs and answers, its memory, and what the server's memory budget says about one more. Logs in to an instance as the agent's admin to send PING and read its memory use."}
	permissionDocs["redis.instance.unstick"] = permissionInfo{EffectChange, "For each site's own Redis instance, checks whether it is blocked by an endless Lua script (it answers BUSY to PING) and, only then, runs SCRIPT KILL as the admin user, up to twice; if the instance is still blocked it restarts that instance's service. Runs no other Redis command."}
}
