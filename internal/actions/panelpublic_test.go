package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// helperRunner answers the throwaway-unit calls of the panel.public actions.
type helperRunner struct {
	calls   []string
	status  string
	setName string
	setErr  error
	timerE  error
}

func (r *helperRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	c := bin + " " + strings.Join(args, " ")
	r.calls = append(r.calls, c)
	switch {
	case strings.Contains(c, "josjis public status"):
		return []byte(r.status), nil
	case strings.Contains(c, "josjis public set-name"):
		return []byte(r.setName), r.setErr
	case strings.Contains(c, "--on-active"):
		return nil, r.timerE
	}
	return nil, nil
}

func (r *helperRunner) called(sub string) []string {
	var out []string
	for _, c := range r.calls {
		if strings.Contains(c, sub) {
			out = append(out, c)
		}
	}
	return out
}

func panelEnvWith(r *helperRunner) *Env {
	e := env(&fakeRunner{})
	e.Run = r
	return e
}

func callPanel(d *Def, e *Env, body string) (any, error) {
	return d.Run(context.Background(), e, json.RawMessage(body))
}

const publicOKAnswer = `{"ok":true,"changed":true,"mode":"domain","name":"panel.example.com","url":"https://panel.example.com:23456","certificate":"letsencrypt"}`

func TestPanelPublicStatusPassesTheJSONThrough(t *testing.T) {
	r := &helperRunner{status: `{"mode":"ip","url":"https://15.232.145.55:23456"}`}
	got, err := callPanel(PanelPublicStatus, panelEnvWith(r), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"mode":"ip"`) {
		t.Fatalf("%s", b)
	}
	if !strings.Contains(r.calls[0], "/usr/local/bin/josjis public status --json") || strings.Contains(r.calls[0], "--check-name") {
		t.Fatalf("argv %s", r.calls[0])
	}
	// A candidate name is passed as one argument.
	r = &helperRunner{status: `{}`}
	if _, err := callPanel(PanelPublicStatus, panelEnvWith(r), `{"name":"panel.example.com"}`); err != nil || !strings.Contains(r.calls[0], "--check-name panel.example.com") {
		t.Fatalf("%v %v", err, r.calls)
	}
	// Garbage from the helper is a failure, not a pass-through.
	r = &helperRunner{status: `not json`}
	if _, err := callPanel(PanelPublicStatus, panelEnvWith(r), `{}`); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestHostileNamesNeverReachTheRunner(t *testing.T) {
	for _, bad := range []string{"--ip", "a;b.example.com", "$(id).example.com", "Panel.Example.com", "x y.example.com", "localhost", "15.232.145.55", "a.example.com --name x", "../x.example.com", "-x.example.com"} {
		for _, d := range []*Def{PanelPublicStatus, PanelPublicSetName} {
			r := &helperRunner{status: `{"mode":"ip"}`, setName: publicOKAnswer}
			raw, _ := json.Marshal(map[string]string{"name": bad, "confirm": bad})
			if _, err := callPanel(d, panelEnvWith(r), string(raw)); err == nil {
				t.Errorf("%s accepted %q", d.Name, bad)
			}
			if len(r.calls) != 0 {
				t.Errorf("%s ran something for %q: %v", d.Name, bad, r.calls)
			}
		}
	}
}

func TestSetNameNeedsTheTypedConfirmation(t *testing.T) {
	for _, body := range []string{`{"name":"panel.example.com"}`, `{"name":"panel.example.com","confirm":"other.example.com"}`, `{"name":"","confirm":""}`, `{"name":"","confirm":"yes"}`, `{}`} {
		r := &helperRunner{status: `{"mode":"ip"}`, setName: publicOKAnswer}
		if _, err := callPanel(PanelPublicSetName, panelEnvWith(r), body); err == nil || len(r.calls) != 0 {
			t.Errorf("%s: %v %v", body, err, r.calls)
		}
	}
}

func TestSetNameRefusesToTurnAPrivatePanelPublic(t *testing.T) {
	r := &helperRunner{status: `{"mode":"private"}`, setName: publicOKAnswer}
	_, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"panel.example.com","confirm":"panel.example.com"}`)
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeInvalidParams || !strings.Contains(ae.Message, "private") {
		t.Fatalf("err %v", err)
	}
	if len(r.called("set-name")) != 0 || len(r.called("--on-active")) != 0 {
		t.Fatalf("it went on: %v", r.calls)
	}
	// An unreadable state is treated the same way.
	r = &helperRunner{status: `junk`}
	if _, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"panel.example.com","confirm":"panel.example.com"}`); err == nil || len(r.called("set-name")) != 0 {
		t.Fatalf("err %v %v", err, r.calls)
	}
}

func TestSetNameChangesTheNameAndRestartsOnlyAfterwards(t *testing.T) {
	r := &helperRunner{status: `{"mode":"ip"}`, setName: publicOKAnswer}
	got, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"panel.example.com","confirm":"panel.example.com"}`)
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if m["url"] != "https://panel.example.com:23456" || m["changed"] != true || m["restart_in_seconds"] != 4 {
		t.Fatalf("%v", m)
	}
	if len(r.calls) != 3 || !strings.Contains(r.calls[1], "josjis public set-name --name panel.example.com") {
		t.Fatalf("calls %v", r.calls)
	}
	restart := r.calls[2]
	for _, want := range []string{"--no-block", "--on-active=4s", "systemctl restart josjis-panel.service"} {
		if !strings.Contains(restart, want) {
			t.Errorf("restart call lacks %q: %s", want, restart)
		}
	}
	// The restart is a delayed timer, never a direct restart in this call.
	for _, c := range r.calls[:2] {
		if strings.Contains(c, "restart") {
			t.Errorf("restarted inside the call: %s", c)
		}
	}
	// Nothing changed, nothing restarted.
	r = &helperRunner{status: `{"mode":"domain"}`, setName: `{"ok":true,"changed":false,"mode":"domain","name":"panel.example.com","url":"https://panel.example.com:23456"}`}
	got, err = callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"panel.example.com","confirm":"panel.example.com"}`)
	if err != nil || got.(map[string]any)["restart_in_seconds"] != 0 || len(r.called("--on-active")) != 0 {
		t.Fatalf("%v %v", err, r.calls)
	}
	// Back to the IP address.
	r = &helperRunner{status: `{"mode":"domain"}`, setName: `{"ok":true,"changed":true,"mode":"ip","name":"15.232.145.55","url":"https://15.232.145.55:23456"}`}
	if _, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"","confirm":"ip"}`); err != nil || !strings.Contains(r.calls[1], "set-name --ip") {
		t.Fatalf("%v %v", err, r.calls)
	}
}

func TestSetNameFailureChangesNothingAndSaysWhy(t *testing.T) {
	r := &helperRunner{status: `{"mode":"ip"}`, setName: `{"ok":false,"error":"other.example.com points to 18.140.1.2, which is not an address of this server"}`}
	_, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"other.example.com","confirm":"other.example.com"}`)
	var ae *Error
	if !errors.As(err, &ae) || ae.Code != CodeInvalidParams || !strings.Contains(ae.Message, "18.140.1.2") {
		t.Fatalf("err %v", err)
	}
	if len(r.called("--on-active")) != 0 {
		t.Fatal("the panel was scheduled to restart after a failure")
	}
	// The helper crashing is not hidden either.
	r = &helperRunner{status: `{"mode":"ip"}`, setErr: errors.New("exit 1")}
	if _, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"other.example.com","confirm":"other.example.com"}`); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err %v", err)
	}
	// A restart that cannot be scheduled is reported, with the way out.
	r = &helperRunner{status: `{"mode":"ip"}`, setName: publicOKAnswer, timerE: errors.New("no timer")}
	if _, err := callPanel(PanelPublicSetName, panelEnvWith(r), `{"name":"panel.example.com","confirm":"panel.example.com"}`); err == nil || !strings.Contains(err.Error(), "restart josjis-panel yourself") {
		t.Fatalf("err %v", err)
	}
}

func TestPanelPublicActionsAreRegisteredWithTheRightRoles(t *testing.T) {
	r := Default()
	st, ok1 := r.Get("panel.public.status")
	set, ok2 := r.Get("panel.public.set_name")
	if !ok1 || !ok2 {
		t.Fatal("not registered")
	}
	if st.MinRole != RoleOperator || st.Sensitive {
		t.Errorf("status: %v %v", st.MinRole, st.Sensitive)
	}
	if set.MinRole != RoleAdmin || !set.Sensitive || set.Target == nil {
		t.Errorf("set_name: %v %v", set.MinRole, set.Sensitive)
	}
	if got := set.Target(json.RawMessage(`{"name":"panel.example.com","confirm":"x"}`)); got != "panel.example.com" {
		t.Errorf("target %q", got)
	}
	if got := set.Target(json.RawMessage(`{"name":"","confirm":"ip"}`)); got != "ip" {
		t.Errorf("target %q", got)
	}
	if permissionDocs["panel.public.set_name"].Effect != EffectChange || permissionDocs["panel.public.status"].Effect != EffectRead {
		t.Error("permission docs")
	}
}
