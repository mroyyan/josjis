package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"josjis/internal/wire"
)

type replAgent struct {
	calls  []string
	answer string
	fail   bool
}

func (a *replAgent) Do(ctx context.Context, action string, params any, actor wire.Actor, reauth int64) (json.RawMessage, error) {
	b, _ := json.Marshal(params)
	a.calls = append(a.calls, action+" "+string(b))
	if a.fail {
		return nil, errors.New("boom")
	}
	return json.RawMessage(a.answer), nil
}

func TestReplicationHandsThePrimarysPasswordToTheReplicaOnly(t *testing.T) {
	pri := &replAgent{answer: `{"password":"abcdefghijklmnopqrstuvwx","user":"josjis_repl"}`}
	rep := &replAgent{answer: `{"result":"replica"}`}
	req := replicationRequest{Primary: "local", Replica: "db2", PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"}
	if err := runReplication(context.Background(), pri, rep, wire.Actor{}, 0, req); err != nil {
		t.Fatal(err)
	}
	if len(pri.calls) != 1 || !strings.Contains(pri.calls[0], `pgrepl.primary {"listen":"10.0.0.2","replica":"10.0.0.3"}`) {
		t.Fatalf("primary calls: %v", pri.calls)
	}
	if len(rep.calls) != 1 || !strings.Contains(rep.calls[0], `"password":"abcdefghijklmnopqrstuvwx"`) || !strings.Contains(rep.calls[0], `"primary":"10.0.0.2"`) {
		t.Fatalf("replica calls: %v", rep.calls)
	}
	if strings.Contains(strings.Join(pri.calls, ""), "abcdefghijklmnopqrstuvwx") {
		t.Fatal("the password went back to the primary")
	}
}

func TestReplicationStopsBeforeTheReplicaWhenThePrimaryFails(t *testing.T) {
	for _, pri := range []*replAgent{{fail: true}, {answer: `{}`}, {answer: `not json`}} {
		rep := &replAgent{answer: `{}`}
		err := runReplication(context.Background(), pri, rep, wire.Actor{}, 0, replicationRequest{PrimaryAddr: "10.0.0.2", ReplicaAddr: "10.0.0.3"})
		if err == nil || len(rep.calls) != 0 {
			t.Fatalf("err=%v replica calls=%v", err, rep.calls)
		}
	}
}

func TestReplicationRoutesNeedTheRightRoles(t *testing.T) {
	f := setup(t, false)
	op, admin := f.browser(), f.browser()
	op.signIn("ops")
	admin.signIn("owner")
	if w := op.do("GET", "/api/v1/replication", nil); w.Code != 200 {
		t.Fatalf("status for an operator: %d", w.Code)
	}
	for _, p := range []string{"/api/v1/replication", "/api/v1/replication/promote", "/api/v1/replication/disable"} {
		if w := op.do("POST", p, map[string]string{}); w.Code != 403 {
			t.Errorf("operator POST %s: %d", p, w.Code)
		}
		if w := admin.do("POST", p, map[string]string{"primary": "local", "replica": "x"}); w.Code != 403 && w.Code != 400 {
			t.Errorf("admin POST %s without a second factor: %d", p, w.Code)
		}
	}
}
