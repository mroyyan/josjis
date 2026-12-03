package web

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"josjis/internal/actions"
	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

type unstickAgent struct {
	mu      sync.Mutex
	answers []any // json string, or *agentclient.RemoteError
	calls   []string
	actors  []wire.Actor
}

func (a *unstickAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(params)
	a.calls = append(a.calls, action+" "+string(b))
	a.actors = append(a.actors, actor)
	ans := a.answers[0]
	if len(a.answers) > 1 {
		a.answers = a.answers[1:]
	}
	if e, ok := ans.(*agentclient.RemoteError); ok {
		return nil, e
	}
	return json.RawMessage(ans.(string)), nil
}

func TestRedisWatchdog(t *testing.T) {
	f := setup(t, false)
	ag := &unstickAgent{answers: []any{
		&agentclient.RemoteError{Code: actions.CodeInvalidParams, Message: "Redis is not locked down yet"},
		`{"result":"ok","killed":0}`,
		`{"result":"unstuck","killed":1}`,
		&agentclient.RemoteError{Code: actions.CodeFailed, Message: "still blocked"},
		&agentclient.RemoteError{Code: actions.CodeFailed, Message: "still blocked"},
		`{"result":"ok","killed":0}`,
		`{"result":"ok","killed":0}`,
	}}
	f.s.cfg.Agent = ag
	var evs []string
	old := redisWatchNotify
	redisWatchNotify = func(_ *Server, event, subject, text string) { evs = append(evs, event) }
	t.Cleanup(func() { redisWatchNotify = old })
	ctx := context.Background()
	step := func(want string) {
		t.Helper()
		before := len(evs)
		f.s.redisWatchTick(ctx)
		got := ""
		if len(evs) > before {
			got = strings.Join(evs[before:], ",")
		}
		if got != want {
			t.Fatalf("events %q, want %q", got, want)
		}
	}
	step("")              // not secured: silent
	step("")              // Redis fine
	step("redis.stuck")   // a script was killed
	step("redis.stuck")   // could not kill: first report
	step("")              // still stuck: no repeat
	step("redis.unstuck") // answers again
	step("")              // quiet again
	for i, c := range ag.calls {
		if c != "redis.unstick {}" || ag.actors[i].User != "scheduler" || ag.actors[i].Role != "operator" {
			t.Fatalf("call %d: %q %v", i, c, ag.actors[i])
		}
	}
	entries, _ := f.db.AuditList(ctx, 50)
	n := 0
	for _, e := range entries {
		if e.Action == "redis.unstick" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("audit entries: %d", n)
	}
}

// A server without Redis: the watchdog must not call the agent at all (every
// agent call is two entries in the agent's audit log) and must write nothing.
func TestRedisWatchdogWithoutRedisCallsNothing(t *testing.T) {
	f := setup(t, false)
	ag := &unstickAgent{answers: []any{`{"result":"ok","killed":0}`}}
	f.s.cfg.Agent = ag
	old := redisWatchPresence
	t.Cleanup(func() { redisWatchPresence = old })
	ctx := context.Background()
	before, _ := f.db.AuditList(ctx, 500)

	redisWatchPresence = func() redisPresence { return redisPresence{} }
	for i := 0; i < 5; i++ {
		f.s.redisWatchOnce(ctx)
	}
	if len(ag.calls) != 0 {
		t.Fatalf("agent called without Redis: %v", ag.calls)
	}
	after, _ := f.db.AuditList(ctx, 500)
	if len(after) != len(before) {
		t.Fatalf("audit entries written without Redis: %d -> %d", len(before), len(after))
	}

	// Redis locked down, no instances: only the shared check runs.
	redisWatchPresence = func() redisPresence { return redisPresence{shared: true} }
	f.s.redisWatchOnce(ctx)
	if strings.Join(ag.calls, ",") != "redis.unstick {}" {
		t.Fatalf("calls %v", ag.calls)
	}
	// Instances only (the shared Redis not locked down).
	ag.calls = nil
	ag.answers = []any{`{"instances":[]}`}
	redisWatchPresence = func() redisPresence { return redisPresence{instances: true} }
	f.s.redisWatchOnce(ctx)
	if strings.Join(ag.calls, ",") != "redis.instance.unstick {}" {
		t.Fatalf("calls %v", ag.calls)
	}
}

func TestRedisPresenceAt(t *testing.T) {
	d := t.TempDir()
	bin, acl, inst := d+"/redis-server", d+"/etc/users.acl", d+"/etc/instances"
	check := func(want redisPresence) {
		t.Helper()
		if got := redisPresenceAt(bin, acl, inst); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	write := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p[:strings.LastIndex(p, "/")], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check(redisPresence{}) // nothing installed
	write(acl)
	write(inst + "/jjabc.acl")
	check(redisPresence{}) // files left behind, Redis removed: nothing to watch
	write(bin)
	check(redisPresence{shared: true, instances: true})
	if err := os.Remove(inst + "/jjabc.acl"); err != nil {
		t.Fatal(err)
	}
	write(inst + "/jjabc.conf")
	check(redisPresence{shared: true})
	if err := os.Remove(acl); err != nil {
		t.Fatal(err)
	}
	check(redisPresence{}) // installed, never locked down, no instance
}
