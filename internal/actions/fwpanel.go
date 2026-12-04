package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// PanelFirewallLabel names the rule that opens the panel's port when it is made public.
const PanelFirewallLabel = "JosJis panel"

// WireGuardFirewallLabel names the rule that opens the UDP port of the private WireGuard network.
const WireGuardFirewallLabel = "JosJis WireGuard"

// FirewallPortInfo says whether the firewall of this project is active and which TCP ports it
// opens to every address. It reads the confirmed state only, so it works without the agent.
func FirewallPortInfo(env *Env) (enabled bool, open map[int]bool) {
	c, _ := loadFw(env)
	open = map[int]bool{}
	if !c.Enabled {
		return false, open
	}
	for _, p := range sshPorts(env) {
		open[p] = true
	}
	for _, r := range c.Rules {
		if r.Proto == "tcp" && r.Source == "" {
			open[r.Port] = true
		}
	}
	return true, open
}

// FirewallPanelPort opens (add) or closes (not add) one TCP port for the panel in the project's
// firewall, and only if that firewall is active: it never turns a firewall on. It returns
// "off" when the firewall is not active (nothing was changed), "added", "present", "removed" or
// "absent". An opening cannot lock anyone out, so it is made permanent at once, without the
// confirmation window a risky change gets. Only the rule labelled PanelFirewallLabel is touched.
func FirewallPanelPort(ctx context.Context, env *Env, port int, add bool) (string, error) {
	return firewallOpenPort(ctx, env, "tcp", PanelFirewallLabel, port, add)
}

// FirewallWireGuardPort does the same for the UDP port of the WireGuard access mode (rule labelled
// WireGuardFirewallLabel). Only that rule is touched, and only if the firewall is active.
func FirewallWireGuardPort(ctx context.Context, env *Env, port int, add bool) (string, error) {
	return firewallOpenPort(ctx, env, "udp", WireGuardFirewallLabel, port, add)
}

func firewallOpenPort(ctx context.Context, env *Env, proto, label string, port int, add bool) (string, error) {
	if port < 1024 || port > 65535 {
		return "", errors.New("the port must be between 1024 and 65535")
	}
	c, pending := loadFw(env)
	if !c.Enabled {
		return "off", nil
	}
	if pending != nil {
		return "", errors.New("a firewall change is waiting for confirmation (Firewall page); confirm or cancel it first")
	}
	idx := -1
	for i, r := range c.Rules {
		if r.Label == label && r.Proto == proto && r.Port == port && r.Source == "" {
			idx = i
		}
	}
	switch {
	case add && idx >= 0:
		return "present", nil
	case !add && idx < 0:
		return "absent", nil
	case add:
		c.Rules = append(c.Rules, FwRule{ID: newFwID(), Proto: proto, Port: port, Label: label})
	default:
		c.Rules = append(c.Rules[:idx:idx], c.Rules[idx+1:]...)
	}
	if len(c.Rules) > maxFwRules {
		return "", errors.New("the firewall already has the most rules it can hold")
	}
	b, _ := json.Marshal(c)
	if err := env.Files.WriteAtomic(fwRuleset, []byte(renderRuleset(c, sshPorts(env))), 0o600); err != nil {
		return "", fmt.Errorf("the firewall rules could not be saved: %w", err)
	}
	if err := env.Files.WriteAtomic(fwConfirmed, b, 0o600); err != nil {
		return "", fmt.Errorf("the firewall state could not be saved: %w", err)
	}
	if _, err := nftRun(ctx, env, "-f", fwRuleset); err != nil {
		return "", fmt.Errorf("the rules are saved but could not be applied now (they load at the next boot): %w", err)
	}
	if add {
		return "added", nil
	}
	return "removed", nil
}
