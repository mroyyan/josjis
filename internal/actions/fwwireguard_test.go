package actions

import (
	"context"
	"strings"
	"testing"
)

func TestWireGuardUDPPortIsOpenedAndClosedWithoutTouchingTheOthers(t *testing.T) {
	e, fs, r := fwEnv()
	if got, err := FirewallWireGuardPort(context.Background(), e, 41234, true); err != nil || got != "off" {
		t.Fatalf("firewall off: %q %v", got, err)
	}
	seedFw(t, fs, fwConfig{Enabled: true, Rules: []FwRule{{ID: "a1", Proto: "tcp", Port: 23456, Label: PanelFirewallLabel}}})
	got, err := FirewallWireGuardPort(context.Background(), e, 41234, true)
	if err != nil || got != "added" {
		t.Fatalf("%q %v", got, err)
	}
	rules, _ := fs.ReadFile(fwRuleset)
	if !strings.Contains(string(rules), "udp dport 41234 accept") || !strings.Contains(string(rules), "tcp dport 23456 accept") {
		t.Fatalf("ruleset:\n%s", rules)
	}
	state, _ := loadFw(e)
	if len(state.Rules) != 2 || state.Rules[1].Proto != "udp" || state.Rules[1].Label != WireGuardFirewallLabel || state.Rules[1].Source != "" {
		t.Fatalf("state %+v", state.Rules)
	}
	// A TCP close of the same number is not the UDP rule.
	if got, _ = FirewallPanelPort(context.Background(), e, 41234, false); got != "absent" {
		t.Fatalf("tcp close of a udp rule: %q", got)
	}
	if got, _ = FirewallWireGuardPort(context.Background(), e, 41234, true); got != "present" {
		t.Fatalf("again: %q", got)
	}
	if got, _ = FirewallWireGuardPort(context.Background(), e, 41234, false); got != "removed" {
		t.Fatalf("remove: %q", got)
	}
	state, _ = loadFw(e)
	if len(state.Rules) != 1 || state.Rules[0].Port != 23456 {
		t.Fatalf("after removal %+v", state.Rules)
	}
	if len(r.calls) != 2 {
		t.Fatalf("nft calls %v", r.calls)
	}
}
