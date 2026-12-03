package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// busyRedis answers redis-cli calls like a Redis that is blocked by a script:
// PING gives BUSY until killsNeeded SCRIPT KILLs have been sent.
type busyRedis struct {
	busy        bool
	killsNeeded int
	kills       int
	cmds        []string
}

func (b *busyRedis) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	i := 0
	for i < len(args) && args[i] != redisCLIBin {
		i++
	}
	rest := args[i+1:]
	for len(rest) > 0 && (rest[0] == "-h" || rest[0] == "-p" || rest[0] == "--user") {
		rest = rest[2:]
	}
	cmd := strings.Join(rest, " ")
	b.cmds = append(b.cmds, cmd)
	switch cmd {
	case "PING":
		if b.busy {
			return []byte("BUSY Redis is busy running a script. You can only call SCRIPT KILL or SHUTDOWN NOSAVE.\n"), errors.New("exit 1")
		}
		return []byte("PONG\n"), nil
	case "SCRIPT KILL":
		if !b.busy {
			return []byte("NOTBUSY No scripts in execution right now.\n"), nil
		}
		b.kills++
		if b.kills >= b.killsNeeded {
			b.busy = false
			return []byte("OK\n"), nil
		}
		return []byte("UNKILLABLE Sorry the script already executed write commands.\n"), nil
	}
	return nil, errors.New("unexpected command " + cmd)
}

func unstickEnv(b *busyRedis) *Env {
	e := env(&fakeRunner{})
	e.Run = b
	fs := newMemFS()
	fs.files[redisACLFile] = []byte("user default off\n")
	e.Files = fs
	return e
}

func fastUnstick(t *testing.T) {
	old := redisUnstickWait
	redisUnstickWait = time.Millisecond
	t.Cleanup(func() { redisUnstickWait = old })
}

func TestRedisUnstickDoesNothingWhenRedisAnswers(t *testing.T) {
	fastUnstick(t)
	b := &busyRedis{}
	res, err := RedisUnstick.Run(context.Background(), unstickEnv(b), json.RawMessage(`{}`))
	if err != nil || res.(map[string]any)["result"] != "ok" {
		t.Fatalf("%v %v", res, err)
	}
	if len(b.cmds) != 1 || b.cmds[0] != "PING" {
		t.Fatalf("only PING may run: %v", b.cmds)
	}
}

func TestRedisUnstickKillsAScriptAndRunsNothingElse(t *testing.T) {
	fastUnstick(t)
	b := &busyRedis{busy: true, killsNeeded: 2}
	res, err := RedisUnstick.Run(context.Background(), unstickEnv(b), json.RawMessage(`{}`))
	if err != nil || res.(map[string]any)["result"] != "unstuck" {
		t.Fatalf("%v %v", res, err)
	}
	for _, c := range b.cmds {
		if c != "PING" && c != "SCRIPT KILL" {
			t.Fatalf("unexpected command %q", c)
		}
	}
	if b.kills != 2 {
		t.Fatalf("kills: %d", b.kills)
	}
}

func TestRedisUnstickGivesUpAfterThreeTries(t *testing.T) {
	fastUnstick(t)
	b := &busyRedis{busy: true, killsNeeded: 99}
	_, err := RedisUnstick.Run(context.Background(), unstickEnv(b), json.RawMessage(`{}`))
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeFailed {
		t.Fatalf("want a failure: %v", err)
	}
	if b.kills != 3 {
		t.Fatalf("kills: %d", b.kills)
	}
	for _, c := range b.cmds {
		if c != "PING" && c != "SCRIPT KILL" {
			t.Fatalf("unexpected command %q", c)
		}
	}
}

func TestRedisUnstickRefusesParametersAndUnsecuredRedis(t *testing.T) {
	b := &busyRedis{busy: true}
	if _, err := RedisUnstick.Run(context.Background(), unstickEnv(b), json.RawMessage(`{"cmd":"FLUSHALL"}`)); err == nil {
		t.Fatal("parameters accepted")
	}
	e := unstickEnv(b)
	e.Files = newMemFS()
	if _, err := RedisUnstick.Run(context.Background(), e, json.RawMessage(`{}`)); err == nil || len(b.cmds) != 0 {
		t.Fatalf("ran against Redis that is not locked down: %v %v", err, b.cmds)
	}
	if RedisUnstick.MinRole != RoleOperator || RedisUnstick.Sensitive {
		t.Fatal("role or sensitivity")
	}
	if _, ok := permissionDocs["redis.unstick"]; !ok {
		t.Fatal("no permission doc")
	}
}

func TestRedisUnstickReportsAnUnreachableRedis(t *testing.T) {
	fastUnstick(t)
	e := unstickEnv(&busyRedis{})
	e.Run = &fakeRunner{out: "Could not connect to Redis at 127.0.0.1:6379: Connection refused", err: errors.New("exit 1")}
	res, err := RedisUnstick.Run(context.Background(), e, json.RawMessage(`{}`))
	if err != nil || res.(map[string]any)["result"] != "unreachable" {
		t.Fatalf("%v %v", res, err)
	}
}

func TestRedisDropInHasBusyThresholdAndEvictionUnlessAdminSetMemory(t *testing.T) {
	e := env(&fakeRunner{})
	fs := newMemFS()
	e.Files = fs
	get := func() string {
		tg, _ := tuneTargets(context.Background(), e)
		for _, x := range tg {
			if x.Component == "redis" {
				return x.Desired
			}
		}
		return ""
	}
	d := get()
	for _, want := range []string{"--busy-reply-threshold 2000", "--maxmemory 64mb", "--maxmemory-policy allkeys-lru"} {
		if !strings.Contains(d, want) {
			t.Errorf("lacks %q:\n%s", want, d)
		}
	}
	fs.files["/etc/redis/redis.conf"] = []byte("# maxmemory 1gb\nbind 127.0.0.1\nmaxmemory 256mb\n")
	d = get()
	if !strings.Contains(d, "--busy-reply-threshold 2000") || strings.Contains(d, "maxmemory") {
		t.Fatalf("admin's maxmemory must stay:\n%s", d)
	}
}
