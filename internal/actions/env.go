package actions

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"josjis/internal/validate"
)

const maxEnvVars = 100

type envParams struct {
	Domain string            `json:"domain"`
	Vars   map[string]string `json:"vars"`
}

func envTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
	}
	// Decode loosely on purpose: only the domain is read, never the values.
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// RenderEnv writes variables in the format systemd's EnvironmentFile reads:
// NAME="value" with backslash and double quote escaped, sorted by name.
func RenderEnv(vars map[string]string) string {
	names := make([]string, 0, len(vars))
	for n := range vars {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		v := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(vars[n])
		b.WriteString(n + `="` + v + "\"\n")
	}
	return b.String()
}

// EnvApply writes a site's variables to shared/.env with mode 0600. The audit
// log records the domain only, never a name or a value.
var EnvApply = &Def{
	Name: "env.apply", MinRole: RoleAdmin, Sensitive: true, Timeout: 20 * time.Second, Target: envTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p envParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if err := validate.Domain(p.Domain); err != nil {
			return nil, invalid("the domain is not valid")
		}
		if len(p.Vars) > maxEnvVars {
			return nil, invalid("too many variables")
		}
		for n, v := range p.Vars {
			if validate.EnvName(n) != nil || validate.EnvValue(v) != nil {
				return nil, invalid("a variable is not valid")
			}
		}
		site := webRoot + "/" + p.Domain
		if !env.Files.Exists(site) {
			return nil, invalid("the site has no folder yet")
		}
		dir := site + "/shared"
		if err := env.Files.MkdirAll(dir, 0o750); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the folder could not be created"}
		}
		if err := env.Files.WriteAtomic(dir+"/.env", []byte(RenderEnv(p.Vars)), 0o600); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the file could not be written"}
		}
		return map[string]any{"domain": p.Domain, "count": len(p.Vars)}, nil
	},
}
