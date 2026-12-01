package actions

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const cscliBin = "/usr/bin/cscli"

func unitState(ctx context.Context, env *Env, unit string) string {
	out, _ := env.Run.Run(ctx, systemctl, "is-active", "--", unit)
	switch s := strings.TrimSpace(string(out)); s {
	case "active", "inactive", "failed", "activating":
		return s
	}
	return "unknown"
}

// CrowdSecStatus reports whether CrowdSec and its firewall bouncer run, and
// how many addresses are banned right now.
var CrowdSecStatus = &Def{
	Name: "crowdsec.status", MinRole: RoleOperator, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		have := installedPackages(ctx, env)
		_, agent := have["crowdsec"]
		_, bouncer := have["crowdsec-firewall-bouncer"]
		res := map[string]any{"installed": agent && bouncer}
		if !agent {
			return res, nil
		}
		res["agent"] = unitState(ctx, env, serviceUnits["crowdsec"])
		res["bouncer"] = unitState(ctx, env, serviceUnits["crowdsec-bouncer"])
		bans := -1
		if out, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", cscliBin, "decisions", "list", "-o", "json"); err == nil {
			var list []json.RawMessage
			trimmed := strings.TrimSpace(string(out))
			if trimmed == "null" || trimmed == "" {
				bans = 0
			} else if json.Unmarshal([]byte(trimmed), &list) == nil {
				bans = len(list)
			}
		}
		res["bans"] = bans
		return res, nil
	},
}
