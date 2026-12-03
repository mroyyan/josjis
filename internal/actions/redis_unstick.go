package actions

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// The watchdog for the shared Redis. A site with a Redis login may run EVAL
// (the object-cache plugin's selective flush needs it), so an endless Lua
// script can make Redis answer BUSY to every client. Redis is configured
// with busy-reply-threshold 2000 ms: from then on it answers BUSY and allows
// SCRIPT KILL. redis.unstick is what the panel calls once a minute: it checks
// PING as the admin user and, only if the answer is BUSY, runs SCRIPT KILL.
// It runs no other command. A script that has already written cannot be
// killed by SCRIPT KILL (Redis answers UNKILLABLE); the action then fails,
// and the admin has to restart Redis. SHUTDOWN NOSAVE is never sent.

const redisUnstickTries = 3

// redisUnstickWait is the pause between SCRIPT KILL attempts; tests shorten it.
var redisUnstickWait = time.Second

// redisBusy tells whether a redis-cli answer is Redis's BUSY error.
func redisBusy(reply string) bool {
	return strings.HasPrefix(reply, "BUSY") || strings.HasPrefix(reply, "(error) BUSY") || strings.Contains(reply, "\nBUSY")
}

// RedisUnstick kills a runaway Lua script that blocks the shared Redis.
var RedisUnstick = &Def{
	Name: "redis.unstick", MinRole: RoleOperator, Timeout: 30 * time.Second,
	Target: func(json.RawMessage) string { return "redis" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		if !env.Files.Exists(redisACLFile) {
			return nil, invalid("Redis is not locked down yet; run redis.secure first")
		}
		ping, _ := redisCLI(ctx, env, true, "PING")
		if ping == "PONG" {
			return map[string]any{"result": "ok", "killed": 0}, nil
		}
		if !redisBusy(ping) {
			return map[string]any{"result": "unreachable", "killed": 0}, nil
		}
		killed := 0
		for i := 0; i < redisUnstickTries; i++ {
			out, _ := redisCLI(ctx, env, true, "SCRIPT", "KILL")
			if out == "OK" {
				killed++
			}
			select {
			case <-ctx.Done():
				return nil, &Error{Code: CodeFailed, Message: "Redis is blocked by a script and could not be freed in time"}
			case <-time.After(redisUnstickWait):
			}
			if p, _ := redisCLI(ctx, env, true, "PING"); p == "PONG" {
				return map[string]any{"result": "unstuck", "killed": killed}, nil
			}
		}
		return nil, &Error{Code: CodeFailed, Message: "Redis is still blocked by a script after SCRIPT KILL; if the script has written data only restarting Redis frees it"}
	},
}

func init() {
	RegisterDefs(RedisUnstick)
	permissionDocs["redis.unstick"] = permissionInfo{EffectChange, "Checks whether the shared Redis is blocked by an endless Lua script (it answers BUSY to PING) and, only then, runs SCRIPT KILL as the admin user, up to three times. Runs no other Redis command."}
}
