package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"josjis/internal/validate"
)

// The object cache of a WordPress site in Redis, through the redis-cache
// plugin from wordpress.org. All sites share the one Redis of the server,
// which listens on localhost only (the distribution's default; Josjis never
// changes its bind address). Each site gets its own key prefix and a database
// number derived from its domain, so their keys do not mix. That is not a
// security boundary: Redis has no per-site password here, so any site's code
// could read another's cache. Do not turn it on for sites that must not trust
// each other.

const (
	redisPlugin     = "redis-cache"
	redisDropinSrc  = "wp-content/plugins/redis-cache/includes/object-cache.php"
	redisDropin     = "wp-content/object-cache.php"
	redisDropinMark = "Redis Object Cache"
)

// redisConstants are the wp-config.php constants the panel sets, and removes.
var redisConstants = []string{"WP_REDIS_HOST", "WP_REDIS_PORT", "WP_REDIS_DATABASE", "WP_REDIS_PREFIX", "WP_REDIS_TIMEOUT", "WP_REDIS_READ_TIMEOUT", "WP_CACHE_KEY_SALT"}

// redisPrefix and redisDB are derived from the domain only.
func redisPrefix(domain string) string {
	h := sha256.Sum256([]byte(domain))
	return "jj" + hex.EncodeToString(h[:6]) + ":"
}

func redisDB(domain string) int {
	h := sha256.Sum256([]byte("db:" + domain))
	return 1 + int(h[0])%15 // 1 to 15; 0 is left to whatever else uses Redis
}

// redisSetCommands are the WP-CLI calls that point WordPress at Redis. Every
// argument is a constant or derived from the validated domain.
func redisSetCommands(domain string) [][]string {
	return [][]string{
		{"config", "set", "WP_REDIS_HOST", "127.0.0.1", "--type=constant"},
		{"config", "set", "WP_REDIS_PORT", "6379", "--raw", "--type=constant"},
		{"config", "set", "WP_REDIS_DATABASE", strconv.Itoa(redisDB(domain)), "--raw", "--type=constant"},
		{"config", "set", "WP_REDIS_PREFIX", redisPrefix(domain), "--type=constant"},
		{"config", "set", "WP_REDIS_TIMEOUT", "1", "--raw", "--type=constant"},
		{"config", "set", "WP_REDIS_READ_TIMEOUT", "1", "--raw", "--type=constant"},
		{"config", "set", "WP_CACHE_KEY_SALT", redisPrefix(domain), "--type=constant"},
	}
}

// WPRedis turns the Redis object cache of a WordPress site on or off.
var WPRedis = &Def{
	Name: "wp.redis", MinRole: RoleAdmin, Sensitive: true, Timeout: 10 * time.Minute, Target: domainTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p struct {
			Domain  string `json:"domain"`
			Enabled bool   `json:"enabled"`
		}
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if _, err := wordPressSite(env, p.Domain); err != nil {
			return nil, err
		}
		if env.Files.Exists(webRoot + "/" + p.Domain + "/public/" + readOnlyMarker) {
			return nil, invalid("the code of this site is read-only; make it writable in Protection first")
		}
		if p.Enabled {
			if _, ok := installedPackages(ctx, env)["redis-server"]; !ok {
				return nil, invalid("install Redis from Components first")
			}
		}
		if _, err := wpCurrent(ctx, env, p.Domain); err != nil {
			return nil, err
		}
		if p.Enabled {
			if err := redisEnable(ctx, env, p.Domain); err != nil {
				redisDisable(ctx, env, p.Domain)
				return nil, err
			}
		} else {
			redisDisable(ctx, env, p.Domain)
		}
		if _, err := changeSite(ctx, env, p.Domain, false, func(s *Site) error { s.RedisCache = p.Enabled; return nil }, nil); err != nil {
			if p.Enabled {
				redisDisable(ctx, env, p.Domain)
			}
			return nil, err
		}
		return map[string]any{"domain": p.Domain, "redis_cache": p.Enabled, "result": "updated"}, nil
	},
}

func redisEnable(ctx context.Context, env *Env, domain string) error {
	root, err := env.siteFiles().OpenRoot(webRoot + "/" + domain + "/public")
	if err != nil {
		return &Error{Code: CodeFailed, Message: "the site folder could not be opened"}
	}
	defer root.Close()
	// Never replace another plugin's object cache.
	if cur, _, err := root.Read(redisDropin, 1<<20); err == nil && !strings.Contains(string(cur), redisDropinMark) {
		return invalid("another object cache (wp-content/object-cache.php) is in place; remove it first")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return invalid("wp-content/object-cache.php is not a regular file")
	}
	if out, err := runWPCLI(ctx, env, domain, "", true, "plugin", "install", redisPlugin, "--activate"); err != nil {
		return wpFail("the Redis plugin could not be installed", out)
	}
	for _, args := range redisSetCommands(domain) {
		if out, err := runWPCLI(ctx, env, domain, "", false, args...); err != nil {
			return wpFail("wp-config.php could not be changed", out)
		}
	}
	src, _, err := root.Read(redisDropinSrc, 1<<20)
	if err != nil || !strings.Contains(string(src), redisDropinMark) {
		return &Error{Code: CodeFailed, Message: "the Redis plugin's drop-in was not found"}
	}
	if err := root.Write(redisDropin, src, 0, 0, 0o644, true); err != nil {
		return &Error{Code: CodeFailed, Message: "the object cache drop-in could not be put in place"}
	}
	return nil
}

// redisDisable undoes redisEnable as far as it got. Each step may find nothing
// to do, so failures are ignored.
func redisDisable(ctx context.Context, env *Env, domain string) {
	if root, err := env.siteFiles().OpenRoot(webRoot + "/" + domain + "/public"); err == nil {
		if cur, _, err := root.Read(redisDropin, 1<<20); err == nil && strings.Contains(string(cur), redisDropinMark) {
			_ = root.Remove(redisDropin, false)
		}
		root.Close()
	}
	for _, c := range redisConstants {
		_, _ = runWPCLI(ctx, env, domain, "", false, "config", "delete", c, "--type=constant")
	}
	_, _ = runWPCLI(ctx, env, domain, "", false, "plugin", "deactivate", redisPlugin)
}

func init() {
	RegisterDefs(WPRedis)
	permissionDocs["wp.redis"] = permissionInfo{EffectChange, "Turns the Redis object cache of a WordPress site on or off: installs the redis-cache plugin from wordpress.org, sets its wp-config.php constants (local Redis, a prefix of its own) and its drop-in, or removes them."}
}
