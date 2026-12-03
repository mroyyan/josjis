package actions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// rootDiskUsage reports the size and use of /; tests replace it.
var rootDiskUsage = func() (total, used uint64, ok bool) {
	var st syscall.Statfs_t
	if syscall.Statfs("/", &st) != nil || st.Blocks == 0 {
		return 0, 0, false
	}
	bs := uint64(st.Bsize)
	return st.Blocks * bs, (st.Blocks - st.Bfree) * bs, true
}

// osPrettyName is PRETTY_NAME from os-release, or "".
func osPrettyName(b []byte) string {
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if len(v) > 60 {
				v = v[:60]
			}
			return v
		}
	}
	return ""
}

// serviceUnits maps the short names used by the panel to systemd units. The
// map is the only place unit names come from: a value sent by a client is
// looked up here and never passed on.
var serviceUnits = map[string]string{
	"nginx":            "nginx.service",
	"caddy":            "caddy.service",
	"apache":           "apache2.service",
	"openlitespeed":    "lshttpd.service",
	"postgresql":       "postgresql.service",
	"mysql":            "mysql.service",
	"mariadb":          "mariadb.service",
	"mongodb":          "mongod.service",
	"redis":            "redis-server.service",
	"docker":           "docker.service",
	"crowdsec":         "crowdsec.service",
	"crowdsec-bouncer": "crowdsec-firewall-bouncer.service",
	"keepalived":       "keepalived.service",
	"php8.5-fpm":       "php8.5-fpm.service",
	"php8.4-fpm":       "php8.4-fpm.service",
	"php8.3-fpm":       "php8.3-fpm.service",
	"php8.2-fpm":       "php8.2-fpm.service",
	"php8.1-fpm":       "php8.1-fpm.service",
}

// ServiceNames lists the services the agent is willing to manage.
func ServiceNames() []string {
	out := make([]string, 0, len(serviceUnits))
	for k := range serviceUnits {
		out = append(out, k)
	}
	return out
}

const systemctl = "/usr/bin/systemctl"

type serviceParams struct {
	Service string `json:"service"`
}

func unitFor(raw json.RawMessage) (string, string, error) {
	var p serviceParams
	if err := Decode(raw, &p); err != nil {
		return "", "", err
	}
	unit, ok := serviceUnits[p.Service]
	if !ok {
		return "", "", invalid("unknown service")
	}
	return p.Service, unit, nil
}

func serviceTarget(raw json.RawMessage) string {
	var p serviceParams
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if _, ok := serviceUnits[p.Service]; ok {
		return p.Service
	}
	return "invalid"
}

// ServiceStatus reports whether a managed service is running.
var ServiceStatus = &Def{
	Name:    "service.status",
	MinRole: RoleViewer,
	Timeout: 10 * time.Second,
	Target:  serviceTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		name, unit, err := unitFor(raw)
		if err != nil {
			return nil, err
		}
		// is-active exits non-zero for inactive units; that is a normal answer.
		out, _ := env.Run.Run(ctx, systemctl, "is-active", "--", unit)
		state := strings.TrimSpace(string(out))
		switch state {
		case "active", "inactive", "failed", "activating", "deactivating":
		default:
			state = "unknown"
		}
		return map[string]string{"service": name, "state": state}, nil
	},
}

// ServiceRestart restarts a managed service.
var ServiceRestart = &Def{
	Name:    "service.restart",
	MinRole: RoleOperator,
	Timeout: 60 * time.Second,
	Target:  serviceTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		name, unit, err := unitFor(raw)
		if err != nil {
			return nil, err
		}
		if _, err := env.Run.Run(ctx, systemctl, "restart", "--", unit); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the service could not be restarted"}
		}
		return map[string]string{"service": name, "result": "restarted"}, nil
	},
}

// SystemInfo returns basic facts about the server.
var SystemInfo = &Def{
	Name:    "system.info",
	MinRole: RoleViewer,
	Timeout: 5 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		info := map[string]any{}
		if h, err := env.Proc.Hostname(); err == nil {
			info["hostname"] = h
		}
		// CPU, system and disk are this server's own: a panel that manages
		// several servers shows these through their agents, never its own.
		info["cpu_cores"] = runtime.NumCPU()
		if b, err := env.Proc.ReadFile("/etc/os-release"); err == nil {
			if d := osPrettyName(b); d != "" {
				info["distro"] = d
			}
		}
		if total, used, ok := rootDiskUsage(); ok {
			info["disk_total"], info["disk_used"] = total, used
		}
		if b, err := env.Proc.ReadFile("/proc/meminfo"); err == nil {
			mem := parseMeminfo(b)
			info["mem_total_kb"] = mem["MemTotal"]
			info["mem_available_kb"] = mem["MemAvailable"]
			info["swap_total_kb"] = mem["SwapTotal"]
		}
		if b, err := env.Proc.ReadFile("/proc/loadavg"); err == nil {
			f := strings.Fields(string(b))
			if len(f) >= 3 {
				info["load"] = []string{f[0], f[1], f[2]}
			}
		}
		if b, err := env.Proc.ReadFile("/proc/uptime"); err == nil {
			f := strings.Fields(string(b))
			if len(f) >= 1 {
				if secs, err := strconv.ParseFloat(f[0], 64); err == nil {
					info["uptime_seconds"] = int64(secs)
				}
			}
		}
		if b, err := env.Proc.ReadFile("/proc/net/dev"); err == nil {
			rx, tx := netTotals(b)
			info["net_rx"], info["net_tx"] = rx, tx
		}
		// The agent may not open network sockets, so the addresses come from /proc.
		var trie, route []byte
		if b, err := env.Proc.ReadFile("/proc/net/fib_trie"); err == nil {
			trie = b
		}
		if b, err := env.Proc.ReadFile("/proc/net/route"); err == nil {
			route = b
		}
		if primary, all := serverAddresses(trie, route); primary != "" {
			info["ip"] = primary
			info["ips"] = all
		}
		return info, nil
	},
}

// serverAddresses finds this server's addresses from /proc/net/fib_trie (every
// local IPv4 address) and /proc/net/route (which subnet is reached through the
// default route). The primary one is the address on the default route's own
// network, which is the one other machines use to reach this server; the others
// (loopback, container bridges) are listed after it.
func serverAddresses(fibTrie, route []byte) (primary string, all []string) {
	var local []netip.Addr
	var last netip.Addr
	sc := bufio.NewScanner(bytes.NewReader(fibTrie))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, "|-- "); ok {
			if a, err := netip.ParseAddr(strings.TrimSpace(rest)); err == nil && a.Is4() {
				last = a
			} else {
				last = netip.Addr{}
			}
			continue
		}
		if strings.HasPrefix(line, "/32 host LOCAL") && last.IsValid() {
			if !last.IsLoopback() && !last.IsUnspecified() {
				local = append(local, last)
			}
			last = netip.Addr{}
		}
	}
	type rt struct {
		iface      string
		dest, mask uint32
	}
	var routes []rt
	defIface := ""
	rs := bufio.NewScanner(bytes.NewReader(route))
	rs.Scan() // header
	for rs.Scan() {
		f := strings.Fields(rs.Text())
		if len(f) < 8 {
			continue
		}
		d, err1 := strconv.ParseUint(f[1], 16, 32)
		m, err2 := strconv.ParseUint(f[7], 16, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		if d == 0 && m == 0 && defIface == "" {
			defIface = f[0]
			continue
		}
		routes = append(routes, rt{f[0], uint32(d), uint32(m)})
	}
	seen := map[netip.Addr]bool{}
	uniq := local[:0]
	for _, a := range local {
		if !seen[a] {
			seen[a] = true
			uniq = append(uniq, a)
		}
	}
	local = uniq
	// /proc/net/route prints addresses as little-endian hex.
	le := func(a netip.Addr) uint32 {
		b := a.As4()
		return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
	}
	for _, a := range local {
		for _, r := range routes {
			if r.iface == defIface && r.mask != 0 && le(a)&r.mask == r.dest && primary == "" {
				primary = a.String()
			}
		}
	}
	if primary == "" && len(local) > 0 {
		primary = local[0].String()
	}
	if primary == "" {
		return "", nil
	}
	all = append(all, primary)
	for _, a := range local {
		if a.String() != primary {
			all = append(all, a.String())
		}
	}
	return primary, all
}

func parseMeminfo(b []byte) map[string]int64 {
	out := map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		if n, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			out[k] = n
		}
	}
	return out
}

// netTotals adds up received and sent bytes of every interface but loopback
// and container bridges and virtual pairs, which would count traffic twice.
func netTotals(b []byte) (rx, tx uint64) {
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "veth") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, err1 := strconv.ParseUint(f[0], 10, 64)
		t, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 == nil && err2 == nil {
			rx += r
			tx += t
		}
	}
	return rx, tx
}
