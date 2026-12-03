package web

import (
	"context"
	"encoding/json"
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
