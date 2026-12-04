package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type accessRunner struct {
	calls []string
	reply string
}

func (r *accessRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
	return []byte(r.reply), nil
}

func TestPanelAccessStatusPassesTheJSONThroughAndTakesNoParameters(t *testing.T) {
	e := env(&fakeRunner{})
	r := &accessRunner{reply: `{"mode":"ssh","listen":"127.0.0.1:23456"}`}
	e.Run = r
	got, err := PanelAccessStatus.Run(context.Background(), e, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"mode":"ssh"`) {
		t.Fatalf("%s", b)
	}
	if len(r.calls) != 1 || !strings.Contains(r.calls[0], "/usr/local/bin/josjis access status --json") {
		t.Fatalf("argv %v", r.calls)
	}
	if _, err := PanelAccessStatus.Run(context.Background(), e, json.RawMessage(`{"mode":"public"}`)); err == nil {
		t.Error("a parameter was accepted: this action cannot change anything")
	}
	r.reply = "garbage"
	if _, err := PanelAccessStatus.Run(context.Background(), e, json.RawMessage(`{}`)); err == nil {
		t.Error("garbage passed through")
	}
	if PanelAccessStatus.MinRole != RoleOperator {
		t.Error("role")
	}
}
