package actions

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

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
		return info, nil
	},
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
