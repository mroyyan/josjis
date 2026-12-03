package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"josjis/internal/validate"
)

const autoDeployPath = "/var/lib/josjis-agent/autodeploy.json"

// autoDeployMu serializes changes to the auto-deploy list.
var autoDeployMu sync.Mutex

// AutoDeploy is what a site may be redeployed from without a person present.
// An administrator sets it (with a fresh second factor); a webhook can then only
// ask for exactly this, never for another repository or branch.
type AutoDeploy struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
	Dir  string `json:"dir,omitempty"`
}

func loadAutoDeploy(env *Env) (map[string]AutoDeploy, error) {
	b, err := env.Files.ReadFile(autoDeployPath)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]AutoDeploy{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]AutoDeploy{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func saveAutoDeploy(env *Env, m map[string]AutoDeploy) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(autoDeployPath, b, 0o600)
}

type autoParams struct {
	Domain  string `json:"domain"`
	Repo    string `json:"repo"`
	Ref     string `json:"ref"`
	Dir     string `json:"dir"`
	Enabled bool   `json:"enabled"`
}

// DeployAutoSet turns automatic deployment on or off for a site.
var DeployAutoSet = &Def{
	Name: "deploy.autoset", MinRole: RoleAdmin, Sensitive: true, Timeout: 15 * time.Second,
	Target: func(raw json.RawMessage) string {
		var p autoParams
		if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
			return "invalid"
		}
		return p.Domain
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p autoParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		site, err := deployableSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if site.Kind == "php" && p.Enabled && p.Dir != "" {
			return nil, invalid("a PHP site is deployed from the top of the repository: leave the folder empty")
		}
		autoDeployMu.Lock()
		defer autoDeployMu.Unlock()
		m, err := loadAutoDeploy(env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the auto-deploy list could not be read"}
		}
		if !p.Enabled {
			if p.Repo != "" || p.Ref != "" || p.Dir != "" {
				return nil, invalid("unexpected field")
			}
			delete(m, p.Domain)
		} else {
			if validate.RepoURL(p.Repo) != nil {
				return nil, invalid("only git@host:owner/name and https repositories are allowed")
			}
			if validate.GitRef(p.Ref) != nil {
				return nil, invalid("the branch or tag is not valid")
			}
			if p.Dir != "" && validate.RelPath(p.Dir) != nil {
				return nil, invalid("the folder is not valid")
			}
			if strings.HasPrefix(p.Repo, "git@") && !env.Files.Exists(keysDir+"/"+p.Domain) {
				return nil, invalid("create the deploy key first")
			}
			if len(m) >= 200 {
				return nil, invalid("too many sites use auto-deploy")
			}
			m[p.Domain] = AutoDeploy{Repo: p.Repo, Ref: p.Ref, Dir: p.Dir}
		}
		if err := saveAutoDeploy(env, m); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the setting could not be saved"}
		}
		res := map[string]any{"domain": p.Domain, "enabled": p.Enabled}
		if site.Kind == "php" && p.Enabled {
			// A push deploys and switches; nothing runs on the server, so a
			// release that needs a migration runs on the old schema until
			// someone runs it.
			res["warning"] = "a pushed release goes live without its database migrations: a push never runs a command, so run them yourself (Run a command on the live release, with a backup first, or a scheduled task on artisan or bin/console) right after a push that needs them, or deploy such a release by hand: prepare, migrate, switch"
		}
		return res, nil
	},
}

type autoRunParams struct {
	Domain string `json:"domain"`
}

// DeployAuto redeploys what an administrator set up, and nothing else. It is
// meant for webhooks, so it needs no second factor: there is no parameter that
// could choose a different repository, branch or folder.
var DeployAuto = &Def{
	Name: "deploy.auto", MinRole: RoleOperator, Timeout: deployTimeout, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p autoRunParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		autoDeployMu.Lock()
		m, err := loadAutoDeploy(env)
		autoDeployMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the auto-deploy list could not be read"}
		}
		a, ok := m[p.Domain]
		if !ok {
			return nil, invalid("auto-deploy is not turned on for this site")
		}
		return runDeploy(ctx, env, deployParams{Domain: p.Domain, Repo: a.Repo, Ref: a.Ref, Dir: a.Dir})
	},
}

// DeployAutoStatus tells the panel what is configured, without secrets.
var DeployAutoStatus = &Def{
	Name: "deploy.autostatus", MinRole: RoleOperator, Timeout: 10 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p autoRunParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		autoDeployMu.Lock()
		m, err := loadAutoDeploy(env)
		autoDeployMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the auto-deploy list could not be read"}
		}
		a, ok := m[p.Domain]
		return map[string]any{"enabled": ok, "repo": a.Repo, "ref": a.Ref, "dir": a.Dir}, nil
	},
}
