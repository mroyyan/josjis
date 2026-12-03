package web

import (
	"context"
	"encoding/json"
	"errors"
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
// While Redis is not installed or not locked down the agent refuses with
// invalid_params and the watchdog stays silent. A kill is written to the
// audit log and sent as redis.stuck; so is a script that could not be
// killed (once per outage); redis.unstuck follows when Redis answers again
// after such an outage.

const redisWatchEvery = time.Minute

var (
	redisWatchActor = wire.Actor{User: "scheduler", Role: "operator"}
	// redisWatchNotify sends an alert; tests replace it.
	redisWatchNotify = func(s *Server, event, subject, text string) { s.notifier.Notify(event, subject, text) }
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
			s.redisWatchTick(ctx)
			s.redisInstWatchTick(ctx)
		}
	}
}

// redisInstWatchTick is the same watchdog for the sites' own Redis instances
// (per-site instances): the agent's redis.instance.unstick checks each with
// PING as its admin; a BUSY one gets SCRIPT KILL and, if that does not help
// (a script that already wrote cannot be killed), a restart of that one
// instance, which only loses a cache. Only the site's own cache was blocked,
// so the alert names the site. Without any instance, or with an older agent,
// the call answers nothing of interest and the watchdog stays silent.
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
