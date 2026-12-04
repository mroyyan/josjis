package actions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func seedFw(t *testing.T, fs *memFS, c fwConfig) {
	t.Helper()
	b, _ := json.Marshal(c)
	if err := fs.WriteAtomic(fwConfirmed, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPanelPortIsNotTouchedWhenTheFirewallIsOff(t *testing.T) {
	e, fs, r := fwEnv()
	got, err := FirewallPanelPort(context.Background(), e, 23456, true)
	if err != nil || got != "off" {
		t.Fatalf("%q %v", got, err)
	}
	seedFw(t, fs, fwConfig{Enabled: false})
	if got, _ = FirewallPanelPort(context.Background(), e, 23456, true); got != "off" {
		t.Fatalf("disabled state: %q", got)
	}
	if len(r.calls) != 0 || fs.Exists(fwRuleset) {
		t.Fatalf("something was changed: %v", r.calls)
	}
}

func TestPanelPortIsAddedOnceAndRemovedAgain(t *testing.T) {
	e, fs, r := fwEnv()
	seedFw(t, fs, fwConfig{Enabled: true, Rules: []FwRule{{ID: "a1", Proto: "tcp", Port: 443, Label: "HTTPS"}}})
	got, err := FirewallPanelPort(context.Background(), e, 23456, true)
	if err != nil || got != "added" {
		t.Fatalf("%q %v", got, err)
	}
	rules, _ := fs.ReadFile(fwRuleset)
	if !strings.Contains(string(rules), "tcp dport 23456 accept") || !strings.Contains(string(rules), "tcp dport 443 accept") || !strings.Contains(string(rules), "policy drop") {
		t.Fatalf("ruleset:\n%s", rules)
	}
	if len(r.calls) != 1 || !strings.Contains(r.calls[0], "nft") || !strings.Contains(r.calls[0], "-f "+fwRuleset) {
		t.Fatalf("calls %v", r.calls)
	}
	// Again: nothing more happens.
	if got, _ = FirewallPanelPort(context.Background(), e, 23456, true); got != "present" || len(r.calls) != 1 {
		t.Fatalf("second add: %q %v", got, r.calls)
	}
	state, _ := loadFw(e)
	if len(state.Rules) != 2 || state.Rules[1].Label != PanelFirewallLabel || state.Rules[1].Source != "" {
		t.Fatalf("state %+v", state.Rules)
	}
	// Removing takes only that rule.
	if got, _ = FirewallPanelPort(context.Background(), e, 23456, false); got != "removed" {
		t.Fatalf("remove: %q", got)
	}
	state, _ = loadFw(e)
	if len(state.Rules) != 1 || state.Rules[0].Port != 443 {
		t.Fatalf("state after removal %+v", state.Rules)
	}
	if got, _ = FirewallPanelPort(context.Background(), e, 23456, false); got != "absent" {
		t.Fatalf("remove again: %q", got)
	}
}

func TestPanelPortRefusesWhileAChangeWaitsAndBadPorts(t *testing.T) {
	e, fs, _ := fwEnv()
	seedFw(t, fs, fwConfig{Enabled: true})
	pend, _ := json.Marshal(fwPendingState{fwConfig: fwConfig{Enabled: true}, Expires: fwNow(e).Unix() + 60})
	_ = fs.WriteAtomic(fwPending, pend, 0o600)
	if _, err := FirewallPanelPort(context.Background(), e, 23456, true); err == nil {
		t.Fatal("changed the firewall while a change waits for confirmation")
	}
	for _, p := range []int{0, 80, 70000} {
		if _, err := FirewallPanelPort(context.Background(), e, p, true); err == nil {
			t.Errorf("port %d accepted", p)
		}
	}
}

func TestFirewallPortInfo(t *testing.T) {
	e, fs, _ := fwEnv()
	if on, _ := FirewallPortInfo(e); on {
		t.Fatal("no state means off")
	}
	seedFw(t, fs, fwConfig{Enabled: true, Rules: []FwRule{
		{ID: "a", Proto: "tcp", Port: 80, Label: "HTTP"},
		{ID: "b", Proto: "tcp", Port: 8080, Source: "10.0.0.0/8", Label: "inside"},
		{ID: "c", Proto: "udp", Port: 5353, Label: "mdns"},
	}})
	on, open := FirewallPortInfo(e)
	if !on || !open[80] || !open[22] || open[8080] || open[5353] {
		t.Fatalf("%v %v", on, open)
	}
}
