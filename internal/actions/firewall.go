package actions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	nftBin        = "/usr/sbin/nft"
	fwDir         = "/var/lib/josjis-agent"
	fwConfirmed   = fwDir + "/firewall.json"
	fwPending     = fwDir + "/firewall.pending.json"
	fwRuleset     = fwDir + "/firewall.nft"
	fwCandidate   = fwDir + "/firewall.new.nft"
	fwRevertUnit  = "josjis-fw-revert"
	fwWindow      = 90 * time.Second
	fwBootUnit    = "josjis-firewall.service"
	maxFwRules    = 100
	sshConfigPath = "/etc/ssh/sshd_config"
)

var fwLabelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._()-]{0,39}$`)

// FwRule allows one port, optionally only from one network.
type FwRule struct {
	ID     string `json:"id"`
	Proto  string `json:"proto"` // tcp or udp
	Port   int    `json:"port"`
	Source string `json:"source"` // empty for anywhere, or an address or network
	Label  string `json:"label"`
}

type fwConfig struct {
	Enabled bool     `json:"enabled"`
	Rules   []FwRule `json:"rules"`
}

type fwPendingState struct {
	fwConfig
	Expires int64 `json:"expires"`
}

func (r FwRule) validate() error {
	if r.Proto != "tcp" && r.Proto != "udp" {
		return invalid("the protocol must be tcp or udp")
	}
	if r.Port < 1 || r.Port > 65535 {
		return invalid("the port must be between 1 and 65535")
	}
	if r.Source != "" {
		if p, err := netip.ParsePrefix(r.Source); err == nil {
			if p.Addr().Zone() != "" || p.Masked() != p {
				return invalid("the network must be written in its canonical form, such as 203.0.113.0/24")
			}
		} else if a, err := netip.ParseAddr(r.Source); err != nil || a.Zone() != "" {
			return invalid("the source must be an address or a network")
		}
	}
	if !fwLabelRe.MatchString(r.Label) {
		return invalid("the label must be 1 to 40 letters, digits, spaces, dots, dashes or brackets")
	}
	return nil
}

// sshPorts reads the ports sshd listens on. They are always allowed, so the
// firewall cannot lock you out of the server.
func sshPorts(env *Env) []int {
	seen := map[int]bool{}
	read := func(path string) {
		b, err := env.Files.ReadFile(path)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 && strings.EqualFold(f[0], "Port") {
				if n, err := strconv.Atoi(f[1]); err == nil && n > 0 && n < 65536 {
					seen[n] = true
				}
			}
		}
	}
	read(sshConfigPath)
	if names, err := env.Files.ReadDir("/etc/ssh/sshd_config.d"); err == nil {
		for _, n := range names {
			if strings.HasSuffix(n, ".conf") {
				read("/etc/ssh/sshd_config.d/" + n)
			}
		}
	}
	if len(seen) == 0 {
		seen[22] = true
	}
	out := make([]int, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

// renderRuleset writes the nftables file. It replaces only the "josjis" table,
// in one step, and leaves every other table (Docker's, for example) alone.
func renderRuleset(c fwConfig, ssh []int) string {
	var b strings.Builder
	b.WriteString("# Managed by JosJis. Changes made here are overwritten.\ntable inet josjis\ndelete table inet josjis\n")
	if !c.Enabled {
		return b.String()
	}
	b.WriteString("table inet josjis {\n\tchain input {\n\t\ttype filter hook input priority 0; policy drop;\n")
	b.WriteString("\t\tct state established,related accept\n\t\tct state invalid drop\n\t\tiif \"lo\" accept\n\t\tmeta l4proto { icmp, ipv6-icmp } accept\n")
	ports := make([]string, len(ssh))
	for i, p := range ssh {
		ports[i] = strconv.Itoa(p)
	}
	fmt.Fprintf(&b, "\t\ttcp dport { %s } accept comment \"ssh\"\n", strings.Join(ports, ", "))
	for _, r := range c.Rules {
		src := ""
		if r.Source != "" {
			fam := "ip"
			if strings.Contains(r.Source, ":") {
				fam = "ip6"
			}
			src = fmt.Sprintf("%s saddr %s ", fam, r.Source)
		}
		fmt.Fprintf(&b, "\t\t%s%s dport %d accept comment \"%s\"\n", src, r.Proto, r.Port, r.ID)
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

func nftRun(ctx context.Context, env *Env, args ...string) ([]byte, error) {
	return env.Run.Run(ctx, systemdRun, append([]string{"--quiet", "--pipe", "--wait", "--collect", nftBin}, args...)...)
}

func fwNow(env *Env) time.Time {
	if env.Now != nil {
		return env.Now()
	}
	return time.Now()
}

func loadFw(env *Env) (confirmed fwConfig, pending *fwPendingState) {
	if b, err := env.Files.ReadFile(fwConfirmed); err == nil {
		_ = json.Unmarshal(b, &confirmed)
	}
	if b, err := env.Files.ReadFile(fwPending); err == nil {
		var p fwPendingState
		if json.Unmarshal(b, &p) == nil && p.Expires > fwNow(env).Unix() {
			pending = &p
		}
	}
	return
}

// workingConfig is what a change starts from: the pending state if there is
// one, otherwise the confirmed one.
func workingConfig(env *Env) fwConfig {
	c, p := loadFw(env)
	if p != nil {
		return p.fwConfig
	}
	return c
}

func fwInstalled(ctx context.Context, env *Env) bool {
	_, ok := installedPackages(ctx, env)["nftables"]
	return ok
}

// fwApply checks the new rules, applies them, and arms a timer that puts the
// confirmed rules back unless the change is confirmed in time.
func fwApply(ctx context.Context, env *Env, c fwConfig) error {
	if !fwInstalled(ctx, env) {
		return invalid("install nftables from Components first")
	}
	if len(c.Rules) > maxFwRules {
		return invalid("too many rules")
	}
	if !env.Files.Exists(fwRuleset) { // the "off" state to fall back to
		if err := env.Files.WriteAtomic(fwRuleset, []byte(renderRuleset(fwConfig{}, nil)), 0o600); err != nil {
			return &Error{Code: CodeFailed, Message: "the firewall state could not be saved"}
		}
	}
	text := renderRuleset(c, sshPorts(env))
	if err := env.Files.WriteAtomic(fwCandidate, []byte(text), 0o600); err != nil {
		return &Error{Code: CodeFailed, Message: "the firewall rules could not be written"}
	}
	if _, err := nftRun(ctx, env, "-c", "-f", fwCandidate); err != nil {
		return invalid("nftables rejected these rules")
	}
	_, _ = env.Run.Run(ctx, systemctl, "stop", "--", fwRevertUnit+".timer")
	if _, err := nftRun(ctx, env, "-f", fwCandidate); err != nil {
		return &Error{Code: CodeFailed, Message: "the rules could not be applied"}
	}
	if _, err := env.Run.Run(ctx, systemdRun, "--quiet", "--unit="+fwRevertUnit, fmt.Sprintf("--on-active=%ds", int(fwWindow.Seconds())), nftBin, "-f", fwRuleset); err != nil {
		// Without a way back, do not leave unconfirmed rules in force.
		_, _ = nftRun(ctx, env, "-f", fwRuleset)
		return &Error{Code: CodeFailed, Message: "the safety timer could not be set, so the change was undone"}
	}
	pend, _ := json.Marshal(fwPendingState{fwConfig: c, Expires: fwNow(env).Add(fwWindow).Unix()})
	if err := env.Files.WriteAtomic(fwPending, pend, 0o600); err != nil {
		return &Error{Code: CodeFailed, Message: "the change could not be recorded"}
	}
	return nil
}

func fwPendingResult() map[string]any {
	return map[string]any{"pending": true, "confirm_within": int(fwWindow.Seconds())}
}

// FirewallStatus describes the firewall.
var FirewallStatus = &Def{
	Name: "firewall.status", MinRole: RoleViewer, Timeout: 15 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		c, p := loadFw(env)
		if c.Rules == nil {
			c.Rules = []FwRule{}
		}
		out := map[string]any{"installed": fwInstalled(ctx, env), "enabled": c.Enabled, "rules": c.Rules, "ssh_ports": sshPorts(env)}
		if p != nil {
			if p.Rules == nil {
				p.Rules = []FwRule{}
			}
			out["pending"] = map[string]any{"enabled": p.Enabled, "rules": p.Rules, "expires": p.Expires}
		}
		return out, nil
	},
}

type fwParams struct {
	Proto  string `json:"proto"`
	Port   int    `json:"port"`
	Source string `json:"source"`
	Label  string `json:"label"`
	ID     string `json:"id"`
}

func fwTarget(raw json.RawMessage) string {
	var p fwParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if p.ID != "" {
		return p.ID
	}
	if p.Port > 0 && p.Port < 65536 && (p.Proto == "tcp" || p.Proto == "udp") {
		return fmt.Sprintf("%s/%d", p.Proto, p.Port)
	}
	return ""
}

func newFwID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// FirewallAdd allows a port. The change is live at once and must be confirmed.
var FirewallAdd = &Def{
	Name: "firewall.add", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: fwTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fwParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.ID != "" {
			return nil, invalid("unexpected field")
		}
		r := FwRule{Proto: p.Proto, Port: p.Port, Source: p.Source, Label: p.Label}
		if err := r.validate(); err != nil {
			return nil, err
		}
		c := workingConfig(env)
		for _, o := range c.Rules {
			if o.Proto == r.Proto && o.Port == r.Port && o.Source == r.Source {
				return nil, invalid("that rule already exists")
			}
		}
		r.ID = newFwID()
		c.Rules = append(append([]FwRule(nil), c.Rules...), r)
		if err := fwApply(ctx, env, c); err != nil {
			return nil, err
		}
		return fwPendingResult(), nil
	},
}

// FirewallRemove removes a rule by its id.
var FirewallRemove = &Def{
	Name: "firewall.remove", MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second, Target: fwTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p fwParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Proto != "" || p.Port != 0 || p.Source != "" || p.Label != "" {
			return nil, invalid("unexpected field")
		}
		c := workingConfig(env)
		next := make([]FwRule, 0, len(c.Rules))
		found := false
		for _, r := range c.Rules {
			if r.ID == p.ID {
				found = true
				continue
			}
			next = append(next, r)
		}
		if !found {
			return nil, invalid("no such rule")
		}
		c.Rules = next
		if err := fwApply(ctx, env, c); err != nil {
			return nil, err
		}
		return fwPendingResult(), nil
	},
}

func fwSwitch(name string, on bool) *Def {
	return &Def{
		Name: name, MinRole: RoleAdmin, Sensitive: true, Timeout: 60 * time.Second,
		Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
			var none struct{}
			if err := Decode(raw, &none); err != nil {
				return nil, err
			}
			c := workingConfig(env)
			c.Enabled = on
			if err := fwApply(ctx, env, c); err != nil {
				return nil, err
			}
			return fwPendingResult(), nil
		},
	}
}

// FirewallEnable and FirewallDisable switch the default-deny policy.
var (
	FirewallEnable  = fwSwitch("firewall.enable", true)
	FirewallDisable = fwSwitch("firewall.disable", false)
)

// FirewallConfirm keeps the pending change, makes it permanent across
// reboots, and cancels the safety timer.
var FirewallConfirm = &Def{
	Name: "firewall.confirm", MinRole: RoleAdmin, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		_, p := loadFw(env)
		if p == nil {
			return nil, invalid("there is nothing to confirm; the change may have been undone already")
		}
		_, _ = env.Run.Run(ctx, systemctl, "stop", "--", fwRevertUnit+".timer")
		b, _ := json.Marshal(p.fwConfig)
		if err := env.Files.WriteAtomic(fwRuleset, []byte(renderRuleset(p.fwConfig, sshPorts(env))), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the rules could not be made permanent"}
		}
		if err := env.Files.WriteAtomic(fwConfirmed, b, 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the rules could not be saved"}
		}
		_ = env.Files.Remove(fwPending)
		if _, err := env.Run.Run(ctx, systemctl, "enable", "--", fwBootUnit); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the rules are active but will not load at boot"}
		}
		return map[string]any{"confirmed": true, "enabled": p.Enabled}, nil
	},
}

// FirewallCancel puts the confirmed rules back at once.
var FirewallCancel = &Def{
	Name: "firewall.cancel", MinRole: RoleAdmin, Timeout: 30 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		_, _ = env.Run.Run(ctx, systemctl, "stop", "--", fwRevertUnit+".timer")
		if env.Files.Exists(fwRuleset) {
			if _, err := nftRun(ctx, env, "-f", fwRuleset); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the previous rules could not be restored"}
			}
		}
		err := env.Files.Remove(fwPending)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, &Error{Code: CodeFailed, Message: "the pending change could not be cleared"}
		}
		return map[string]any{"cancelled": true}, nil
	},
}
