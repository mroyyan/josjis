package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

const (
	keepalivedConf = "/etc/keepalived/keepalived.conf"
	keepalivedBin  = "/usr/sbin/keepalived"
	ipBin          = "/usr/sbin/ip"
)

var (
	ifaceRe   = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,14}$`)
	vipPassRe = regexp.MustCompile(`^[A-Za-z0-9]{8}$`)
)

// vipParams describes the floating address two or more servers share. The one
// with the higher priority holds it; when its web server stops, the address
// moves to the next, so a visitor keeps reaching a server that works.
type vipParams struct {
	Enabled   bool   `json:"enabled"`
	Interface string `json:"interface"`
	Address   string `json:"address"` // 10.0.0.100/24
	RouterID  int    `json:"router_id"`
	Role      string `json:"role"` // primary or secondary
	Secret    string `json:"secret"`
}

func (p vipParams) validate() error {
	if !ifaceRe.MatchString(p.Interface) {
		return invalid("the network interface is not valid")
	}
	pf, err := netip.ParsePrefix(p.Address)
	if err != nil || !pf.Addr().Is4() || pf.Bits() < 8 || pf.Bits() > 30 || pf.Addr().IsUnspecified() || pf.Addr().IsLoopback() || pf.Addr().IsMulticast() {
		return invalid("the address must be an IPv4 address with a prefix, such as 10.0.0.100/24")
	}
	if p.RouterID < 1 || p.RouterID > 255 {
		return invalid("the router id must be between 1 and 255")
	}
	if p.Role != "primary" && p.Role != "secondary" {
		return invalid("the role must be primary or secondary")
	}
	if !vipPassRe.MatchString(p.Secret) {
		return invalid("the shared secret must be exactly 8 letters or digits")
	}
	return nil
}

// webProcess is the process whose presence says "this server can serve".
func webProcess(id string) string {
	switch id {
	case "caddy":
		return "caddy"
	case "nginx":
		return "nginx"
	case "apache":
		return "apache2"
	}
	return ""
}

// renderKeepalived writes the whole configuration from validated values.
func renderKeepalived(p vipParams, process string) string {
	prio := 150
	if p.Role == "secondary" {
		prio = 100
	}
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\n")
	// Debian's Keepalived is built without track_process, so the web server's
	// health is a small check script: the address leaves when it stops.
	b.WriteString("global_defs {\n\tenable_script_security\n\tscript_user root\n}\n\n")
	fmt.Fprintf(&b, "vrrp_script josjis_web {\n\tscript \"/usr/bin/pgrep -x %s\"\n\tinterval 2\n\tfall 2\n\trise 2\n}\n\n", process)
	fmt.Fprintf(&b, "vrrp_instance JOSJIS_%d {\n\tstate BACKUP\n\tinterface %s\n\tvirtual_router_id %d\n\tpriority %d\n\tadvert_int 1\n", p.RouterID, p.Interface, p.RouterID, prio)
	fmt.Fprintf(&b, "\tauthentication {\n\t\tauth_type PASS\n\t\tauth_pass %s\n\t}\n", p.Secret)
	fmt.Fprintf(&b, "\tvirtual_ipaddress {\n\t\t%s dev %s\n\t}\n\ttrack_script {\n\t\tjosjis_web\n\t}\n}\n", p.Address, p.Interface)
	return b.String()
}

// interfaces lists the IPv4 addresses of this machine by interface.
func interfaces(ctx context.Context, env *Env) map[string][]string {
	out, _ := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", ipBin, "-o", "-4", "addr", "show")
	res := map[string][]string{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		// "2: eth0    inet 10.0.0.1/24 brd ... scope global eth0"
		if len(f) >= 4 && f[2] == "inet" {
			name := strings.TrimSuffix(f[1], ":")
			res[name] = append(res[name], f[3])
		}
	}
	return res
}

// VIPStatus shows the current floating address setup.
var VIPStatus = &Def{
	Name: "vip.status", MinRole: RoleOperator, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		_, have := installedPackages(ctx, env)["keepalived"]
		res := map[string]any{"installed": have, "interfaces": interfaces(ctx, env)}
		if !have {
			return res, nil
		}
		res["service"] = unitState(ctx, env, "keepalived.service")
		res["configured"] = false
		if b, err := env.Files.ReadFile(keepalivedConf); err == nil && strings.HasPrefix(string(b), "# Managed by JosJis.") {
			res["configured"] = true
			for _, l := range strings.Split(string(b), "\n") {
				l = strings.TrimSpace(l)
				switch {
				case strings.HasPrefix(l, "interface "):
					res["interface"] = strings.TrimPrefix(l, "interface ")
				case strings.HasPrefix(l, "priority "):
					res["role"] = map[string]string{"150": "primary", "100": "secondary"}[strings.TrimPrefix(l, "priority ")]
				case strings.HasSuffix(l, "dev "+fmt.Sprint(res["interface"])) && strings.Contains(l, "/"):
					res["address"] = strings.Fields(l)[0]
				}
			}
			if a, ok := res["address"].(string); ok {
				if pf, err := netip.ParsePrefix(a); err == nil {
					for _, x := range interfaces(ctx, env)[fmt.Sprint(res["interface"])] {
						if xp, err := netip.ParsePrefix(x); err == nil && xp.Addr() == pf.Addr() {
							res["holds_address"] = true
						}
					}
				}
			}
		}
		return res, nil
	},
}

// VIPSet turns the floating address on or off. The secret is never returned.
var VIPSet = &Def{
	Name: "vip.set", MinRole: RoleAdmin, Sensitive: true, Timeout: 90 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p vipParams
		if json.Unmarshal(raw, &p) != nil || !p.Enabled {
			return "off"
		}
		return "on"
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p vipParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if _, ok := installedPackages(ctx, env)["keepalived"]; !ok {
			return nil, invalid("install Keepalived from Components first")
		}
		// An existing file that JosJis did not write is never touched.
		if b, err := env.Files.ReadFile(keepalivedConf); err == nil && !strings.HasPrefix(string(b), "# Managed by JosJis.") && strings.TrimSpace(string(b)) != "" {
			return nil, invalid("a Keepalived configuration that JosJis did not write already exists")
		}
		if !p.Enabled {
			if p.Interface != "" || p.Address != "" || p.RouterID != 0 || p.Role != "" || p.Secret != "" {
				return nil, invalid("unexpected field")
			}
			_, _ = env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", systemctl, "disable", "--now", "--", "keepalived.service")
			_ = env.Files.Remove(keepalivedConf)
			return map[string]any{"enabled": false}, nil
		}
		if err := p.validate(); err != nil {
			return nil, err
		}
		if _, ok := interfaces(ctx, env)[p.Interface]; !ok {
			return nil, invalid("this server has no such network interface with an IPv4 address")
		}
		ws, err := activeServer(ctx, env)
		if err != nil {
			return nil, invalid("choose and install a web server first: the address follows the web server's health")
		}
		conf := renderKeepalived(p, webProcess(ws.ID()))
		prev, hadPrev := env.Files.ReadFile(keepalivedConf)
		if err := env.Files.MkdirAll("/etc/keepalived", 0o755); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the Keepalived folder could not be created"}
		}
		if err := env.Files.WriteAtomic(keepalivedConf, []byte(conf), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the configuration could not be written"}
		}
		restore := func() {
			if hadPrev == nil {
				_ = env.Files.WriteAtomic(keepalivedConf, prev, 0o600)
			} else {
				_ = env.Files.Remove(keepalivedConf)
			}
		}
		if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", keepalivedBin, "--config-test", "--use-file="+keepalivedConf); err != nil {
			restore()
			return nil, &Error{Code: CodeFailed, Message: "Keepalived rejected the configuration; nothing was changed"}
		}
		if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", systemctl, "enable", "--", "keepalived.service"); err != nil {
			restore()
			return nil, &Error{Code: CodeFailed, Message: "Keepalived could not be enabled"}
		}
		if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", systemctl, "restart", "--", "keepalived.service"); err != nil {
			restore()
			return nil, &Error{Code: CodeFailed, Message: "Keepalived did not start with this configuration"}
		}
		return map[string]any{"enabled": true, "address": p.Address, "role": p.Role, "follows": webProcess(ws.ID())}, nil
	},
}
