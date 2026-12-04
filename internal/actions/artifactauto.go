package actions

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"josjis/internal/validate"
)

// Opt-in auto-activation of a build from CI (docs/artifact-deploy-design.md,
// "Auto-activation").
//
// Today a build an artifact key uploaded waits until an administrator activates
// it with a fresh second factor. A site may instead be set, by an administrator
// with a fresh second factor and a typed confirmation of the domain, to switch
// to a build by itself when the build was uploaded with a branch tag equal to
// one fixed branch. The setting lives in the site's own record (Site.AutoActivate)
// and only artifact.auto.set can write it; the agent checks it again on every
// activation, so a panel that is wrong, or a caller that lies about the branch,
// gets nowhere on a site that has not opted in.

// AutoActivate is the site's opt-in. Failures counts activations that failed in a
// row; at autoActivateBrake the setting switches itself off, with Reason.
type AutoActivate struct {
	Enabled  bool   `json:"enabled"`
	Branch   string `json:"branch,omitempty"`
	Failures int    `json:"failures,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// autoActivateBrake is how many failed auto-activations in a row switch the setting off.
const autoActivateBrake = 3

const maxAutoBranchLen = 100

type autoSetParams struct {
	Domain  string `json:"domain"`
	Enabled bool   `json:"enabled"`
	Branch  string `json:"branch"`
	Confirm string `json:"confirm"`
}

// ArtifactAutoSet turns auto-activation on for one branch, or off. It is the
// only code that can enable it: administrator, fresh second factor, and the
// domain typed again. An artifact key, an API token and every other caller of
// the panel have no route to it.
var ArtifactAutoSet = &Def{
	Name: "artifact.auto.set", MinRole: RoleAdmin, Sensitive: true, Timeout: 15 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p autoSetParams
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
		if p.Enabled {
			if p.Branch == "" || len(p.Branch) > maxAutoBranchLen || validate.GitRef(p.Branch) != nil {
				return nil, invalid("a branch name is needed: only builds uploaded with that branch go live by themselves")
			}
			if p.Confirm != p.Domain {
				return nil, invalid("type the site's domain to confirm")
			}
		} else if p.Confirm != "" && p.Confirm != p.Domain {
			return nil, invalid("the confirmation does not match the domain")
		}
		var want *AutoActivate
		if p.Enabled {
			want = &AutoActivate{Enabled: true, Branch: p.Branch}
		}
		if err := stageApply2(env, p.Domain, func(s *Site) { s.AutoActivate = want }); err != nil {
			return nil, err
		}
		res := map[string]any{"domain": p.Domain, "enabled": p.Enabled, "branch": p.Branch}
		if site.Kind == "php" && p.Enabled {
			res["warning"] = "a build goes live without its database migrations: auto-activation only switches the release, no command is run; run migrations yourself or activate such a build by hand (prepare, migrate, switch)"
		}
		return res, nil
	},
}

// ArtifactAutoStatus reports the setting. It reveals nothing a site list does not.
var ArtifactAutoStatus = &Def{
	Name: "artifact.auto.status", MinRole: RoleOperator, Timeout: 10 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p autoRunParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		sitesMu.Lock()
		list, err := loadSites(env)
		sitesMu.Unlock()
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be read"}
		}
		out := AutoActivate{}
		for _, s := range list {
			if s.Domain == p.Domain && s.AutoActivate != nil {
				out = *s.AutoActivate
			}
		}
		return out, nil
	},
}

type autoActivateParams struct {
	Domain string `json:"domain"`
	SHA256 string `json:"sha256"`
	Branch string `json:"branch"`
}

func refusedAuto(msg string) error { return &Error{Code: CodeForbidden, Message: msg} }

// stagedBranch is the branch the panel recorded with a waiting build. The
// record is next to the archive, written by the panel (which also checks the
// hash); it is opened without following links.
func stagedBranch(domain, sha string) (string, bool) {
	fd, err := syscall.Open(filepath.Join(artifactStageDir, domain, sha+".json"), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	f := os.NewFile(uintptr(fd), "record")
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return "", false
	}
	var m struct {
		SHA256 string `json:"sha256"`
		Branch string `json:"branch"`
	}
	if json.Unmarshal(b, &m) != nil || m.SHA256 != sha {
		return "", false
	}
	return m.Branch, true
}

// autoOutcome records how an auto-activation ended: success clears the count of
// failures, a failure adds one and, at the brake, switches auto-activation off.
// It reports whether the brake came on.
func autoOutcome(env *Env, domain string, ok bool) (brake bool) {
	_ = stageApply2(env, domain, func(s *Site) {
		if s.AutoActivate == nil || !s.AutoActivate.Enabled {
			return
		}
		if ok {
			s.AutoActivate.Failures = 0
			return
		}
		s.AutoActivate.Failures++
		if s.AutoActivate.Failures >= autoActivateBrake {
			s.AutoActivate.Enabled = false
			s.AutoActivate.Reason = "switched off after 3 failed activations in a row"
			brake = true
		}
	})
	return brake
}

// ArtifactActivateAuto activates a waiting build with no person present. It is
// not Sensitive (nobody is there to give a code) and is meant for the panel's
// own upload path only: no route gives it to an API token, an artifact key or a
// request body. It refuses unless the site record says auto-activation is on,
// the waiting build exists, and the branch the build was uploaded with (as the
// caller says and as the record next to the archive says) is the configured
// one. Then it is exactly artifact.activate: same checks, unpacking, health
// check and put-back of the previous release. A PHP release is only switched:
// no command or migration runs.
var ArtifactActivateAuto = &Def{
	Name: "artifact.activate.auto", MinRole: RoleOperator, Timeout: 15 * time.Minute, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p autoActivateParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if !ArtifactSHARe.MatchString(p.SHA256) {
			return nil, invalid("the hash must be 64 lowercase hexadecimal characters")
		}
		if p.Branch == "" || len(p.Branch) > maxAutoBranchLen || validate.GitRef(p.Branch) != nil {
			return nil, invalid("the build has no valid branch")
		}
		site, err := deployableSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		a := site.AutoActivate
		if a == nil || !a.Enabled || a.Branch == "" {
			return nil, refusedAuto("auto-activation is not turned on for this site")
		}
		if p.Branch != a.Branch {
			return nil, refusedAuto("this build's branch is not the one auto-activation is set for")
		}
		recorded, found := stagedBranch(p.Domain, p.SHA256)
		if !found {
			return nil, refusedAuto("no waiting build with that hash for this site")
		}
		if recorded != a.Branch {
			return nil, refusedAuto("this build's recorded branch is not the one auto-activation is set for")
		}
		res, err := artifactRelease(ctx, env, p.Domain, p.SHA256, site, a.Branch, false)
		if err != nil {
			if autoOutcome(env, p.Domain, false) {
				if ae, ok := err.(*Error); ok {
					err = &Error{Code: ae.Code, Message: ae.Message + " Auto-activation was switched off after 3 failed attempts in a row."}
				}
			}
			return nil, err
		}
		autoOutcome(env, p.Domain, true)
		return res, nil
	},
}

func init() {
	RegisterDefs(ArtifactAutoSet, ArtifactAutoStatus, ArtifactActivateAuto)
	permissionDocs["artifact.auto.set"] = permissionInfo{EffectChange, "Turns on or off the opt-in that lets a build from CI go live with no person present, for one branch of one site (static, app or PHP in release mode). Turning it on needs the site's domain typed again; whoever holds an artifact key for the site can then change what the site serves, by uploading a build tagged with that branch. No artifact key, API token or other caller can set it."}
	permissionDocs["artifact.auto.status"] = permissionInfo{EffectRead, "Shows whether a build from CI may go live by itself for a site, for which branch, and how many auto-activations failed in a row."}
	permissionDocs["artifact.activate.auto"] = permissionInfo{EffectChange, "Used by the panel's own upload path only: unpacks a waiting build into a new release and switches the site to it, with no second factor, but only if the site has auto-activation turned on and the build was uploaded with exactly the configured branch (checked here again). Same checks and health check as an administrator's activation; the previous release is put back on failure. A PHP release is only switched: no migration or command runs. Three failures in a row switch auto-activation off."}
}
