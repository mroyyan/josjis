package web

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

// Watchdog for the shared Redis. A site with a Redis login may run EVAL, and
// an endless script makes Redis answer BUSY to every site. Once a minute the
// panel calls the agent's redis.unstick as the "scheduler" user (operator
// role). The agent only checks PING and, if Redis is BUSY, runs SCRIPT KILL.
// Every agent call is written to the agent's audit log (started and its
// outcome), so the watchdog first looks, without the agent, whether there is
// anything to watch (redisWatchPresence): without the Redis server program,
// or without the agent's lock-down file (the agent would refuse with
// invalid_params), it does not call the agent at all, and the audit log stays
// free of a pair of entries every minute on a server without Redis. A kill is
// written to the
// audit log and sent as redis.stuck; so is a script that could not be
// killed (once per outage); redis.unstuck follows when Redis answers again
// after such an outage.

const redisWatchEvery = time.Minute

// What the watchdog looks at before it calls the agent. All of them are
// readable by the panel's unprivileged user: /usr/bin is public, and the
// agent creates /etc/josjis-redis and its instances folder with mode 0755
// (the ACL files in them are not readable, but their names are).
const (
	redisWatchServerBin = "/usr/bin/redis-server"
	redisWatchACLFile   = "/etc/josjis-redis/users.acl"
	redisWatchInstDir   = "/etc/josjis-redis/instances"
)

// redisPresence says what the watchdog has to check: the shared Redis
// (installed and locked down by the agent) and the sites' own instances
// (at least one instance ACL file).
type redisPresence struct {
	shared, instances bool
}

// redisPresenceOnDisk looks at the files above. Anything other than "does not
// exist" (a permission error, say) counts as present, so a surprise in the
// file system can cost audit entries but never switches the watchdog off.
func redisPresenceOnDisk() redisPresence {
	return redisPresenceAt(redisWatchServerBin, redisWatchACLFile, redisWatchInstDir)
}

func redisPresenceAt(bin, aclFile, instDir string) redisPresence {
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil || !errors.Is(err, fs.ErrNotExist)
	}
	if !exists(bin) {
		return redisPresence{}
	}
	p := redisPresence{shared: exists(aclFile)}
	ents, err := os.ReadDir(instDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		p.instances = true
	default:
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".acl") {
				p.instances = true
				break
			}
		}
	}
	return p
}

var (
	redisWatchActor = wire.Actor{User: "scheduler", Role: "operator"}
	// redisWatchNotify sends an alert; tests replace it.
	redisWatchNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }
	// redisWatchPresence tells what there is to watch; tests replace it.
	redisWatchPresence = redisPresenceOnDisk
)

// redisWatchState remembers whether an unresolved outage was already reported.
type redisWatchState struct {
	mu       sync.Mutex
	reported bool
	// inst remembers which sites' own Redis instances have an unresolved
	// outage that was already reported (redis_instance.go).
	inst map[string]bool
}

func (s *Server) redisWatchTick(ctx context.Context) {
	if s.cfg.Agent == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(cctx, "redis.unstick", map[string]any{}, redisWatchActor, 0)
	s.redisWatch.mu.Lock()
	defer s.redisWatch.mu.Unlock()
	var re *agentclient.RemoteError
	if err != nil {
		if !errors.As(err, &re) || re.Code != actions.CodeFailed {
			return // not installed or secured, or the agent is not reachable
		}
		s.audit(ctx, redisWatchActor.User, "redis.unstick", "redis", "", "failed", re.Message)
		if !s.redisWatch.reported {
			s.redisWatch.reported = true
			redisWatchNotify(s, "redis.stuck", "redis", "Redis is blocked by a Lua script that SCRIPT KILL could not stop, so every site's object cache is failing. "+re.Message+".")
		}
		return
	}
	var out struct {
		Result string `json:"result"`
	}
	if json.Unmarshal(res, &out) != nil {
		return
	}
	killed := out.Result == "unstuck"
	if killed {
		s.audit(ctx, redisWatchActor.User, "redis.unstick", "redis", "", "ok", "a script blocked Redis and was killed")
	}
	switch {
	case !killed && out.Result != "ok":
		return
	case s.redisWatch.reported:
		s.redisWatch.reported = false
		redisWatchNotify(s, "redis.unstuck", "redis", "Redis answers again.")
	case killed:
		redisWatchNotify(s, "redis.stuck", "redis", "A Lua script blocked Redis (every site's object cache) and the panel killed it with SCRIPT KILL; Redis answers again. If this repeats, look at the sites' Redis logins.")
	}
}

// RedisWatchdog runs the check until ctx ends.
func (s *Server) RedisWatchdog(ctx context.Context) {
	t := time.NewTicker(redisWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.redisWatchOnce(ctx)
		}
	}
}

// redisWatchOnce runs one round of the watchdog: only the checks that have
// something to look at reach the agent.
func (s *Server) redisWatchOnce(ctx context.Context) {
	if s.cfg.Agent == nil {
		return
	}
	p := redisWatchPresence()
	if p.shared {
		s.redisWatchTick(ctx)
	}
	if p.instances {
		s.redisInstWatchTick(ctx)
	}
}

// redisInstWatchTick is the same watchdog for the sites' own Redis instances
// (per-site instances): the agent's redis.instance.unstick checks each with
// PING as its admin; a BUSY one gets SCRIPT KILL and, if that does not help
// (a script that already wrote cannot be killed), a restart of that one
// instance, which only loses a cache. Only the site's own cache was blocked,
// so the alert names the site. It is called only when an instance's ACL file
// exists; with an older agent the call answers nothing of interest and the
// watchdog stays silent.
func (s *Server) redisInstWatchTick(ctx context.Context) {
	if s.cfg.Agent == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	res, err := s.cfg.Agent.Do(cctx, "redis.instance.unstick", map[string]any{}, redisWatchActor, 0)
	if err != nil {
		return
	}
	var out struct {
		Instances []struct {
			Domain string `json:"domain"`
			Result string `json:"result"`
		} `json:"instances"`
	}
	if json.Unmarshal(res, &out) != nil {
		return
	}
	s.redisWatch.mu.Lock()
	defer s.redisWatch.mu.Unlock()
	if s.redisWatch.inst == nil {
		s.redisWatch.inst = map[string]bool{}
	}
	seen := map[string]bool{}
	for _, in := range out.Instances {
		d := in.Domain
		seen[d] = true
		switch in.Result {
		case "unstuck", "restarted":
			what := "killed it with SCRIPT KILL"
			if in.Result == "restarted" {
				what = "could not kill it and restarted the instance (its cache was emptied)"
			}
			s.audit(ctx, redisWatchActor.User, "redis.instance.unstick", d, "", "ok", "a script blocked the site's Redis instance; "+what)
			redisWatchNotify(s, "redis.stuck", d, "A Lua script blocked the Redis instance of "+d+" (only that site's object cache) and the panel "+what+". If this repeats, look at that site's plugins.")
			s.redisWatch.inst[d] = false
		case "failed":
			s.audit(ctx, redisWatchActor.User, "redis.instance.unstick", d, "", "failed", "the site's Redis instance is blocked and could not be freed")
			if !s.redisWatch.inst[d] {
				s.redisWatch.inst[d] = true
				redisWatchNotify(s, "redis.stuck", d, "The Redis instance of "+d+" is blocked by a Lua script that neither SCRIPT KILL nor a restart could stop, so that site's object cache is failing.")
			}
		case "ok":
			if s.redisWatch.inst[d] {
				s.redisWatch.inst[d] = false
				redisWatchNotify(s, "redis.unstuck", d, "The Redis instance of "+d+" answers again.")
			}
		}
	}
	for d := range s.redisWatch.inst {
		if !seen[d] {
			delete(s.redisWatch.inst, d) // the instance is gone
		}
	}
}
