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
		}
	}
}
