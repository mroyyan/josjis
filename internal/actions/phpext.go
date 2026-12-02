package actions

import (
	"context"
	"encoding/json"
	"strings"
)

// phpExtensions is the closed list of extra PHP extensions that can be added to
// a PHP version. Each one is the package "php<version>-<id>"; nothing outside
// this list can be installed from the panel. The extensions every WordPress
// site needs (mysql, curl, gd, mbstring, xml, zip, intl) come with each version.
var phpExtensions = []struct{ ID, Label, Desc string }{
	{"apcu", "APCu", "In-memory cache for PHP data"},
	{"bcmath", "BCMath", "Exact arithmetic on long numbers"},
	{"gmp", "GMP", "Big-number maths"},
	{"imagick", "Imagick", "Image processing with ImageMagick"},
	{"ldap", "LDAP", "Sign in against a directory server"},
	{"memcached", "Memcached", "Client for a Memcached server"},
	{"pgsql", "PostgreSQL", "Connect to PostgreSQL databases"},
	{"redis", "Redis", "Client for a Redis server"},
	{"soap", "SOAP", "SOAP web services"},
	{"sqlite3", "SQLite", "SQLite databases in a file"},
}

func phpExtKnown(id string) bool {
	for _, e := range phpExtensions {
		if e.ID == id {
			return true
		}
	}
	return false
}

func phpVersionKnown(v string) bool {
	for _, x := range phpVersions {
		if x == v {
			return true
		}
	}
	return false
}

type phpExtParams struct {
	Version string `json:"version"`
	Ext     string `json:"ext,omitempty"`
}

func phpExtTarget(raw json.RawMessage) string {
	var p phpExtParams
	if json.Unmarshal(raw, &p) != nil || !phpVersionKnown(p.Version) || (p.Ext != "" && !phpExtKnown(p.Ext)) {
		return "invalid"
	}
	if p.Ext == "" {
		return "php" + p.Version
	}
	return "php" + p.Version + "-" + p.Ext
}

func decodePHPExt(env *Env, raw json.RawMessage, wantExt bool) (phpExtParams, error) {
	var p phpExtParams
	if err := Decode(raw, &p); err != nil {
		return p, err
	}
	if !phpVersionKnown(p.Version) {
		return p, invalid("unknown PHP version")
	}
	if wantExt != (p.Ext != "") || (wantExt && !phpExtKnown(p.Ext)) {
		return p, invalid("choose one of the listed extensions")
	}
	if !phpInstalled(env, p.Version) {
		return p, invalid("PHP %s is not installed. Install it from Components first", p.Version)
	}
	return p, nil
}

func phpExtPackage(v, ext string) string { return "php" + v + "-" + ext }

// availablePackages asks apt which of the packages it has a candidate for.
func availablePackages(ctx context.Context, env *Env, pkgs []string) map[string]bool {
	args := append([]string{"--quiet", "--pipe", "--wait", "--collect", "--property=PrivateTmp=yes", aptCache, "madison", "--"}, pkgs...)
	out, _ := env.Run.Run(ctx, systemdRun, args...)
	have := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if name, _, ok := strings.Cut(line, "|"); ok {
			have[strings.TrimSpace(name)] = true
		}
	}
	return have
}

// PHPExtList lists the extra extensions of one PHP version: which are installed
// and which the system's repositories can provide.
var PHPExtList = &Def{
	Name: "php.ext.list", MinRole: RoleOperator, Timeout: pkgTimeout / 15, Target: phpExtTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		p, err := decodePHPExt(env, raw, false)
		if err != nil {
			return nil, err
		}
		var pkgs []string
		for _, e := range phpExtensions {
			pkgs = append(pkgs, phpExtPackage(p.Version, e.ID))
		}
		args := append([]string{"-W", "-f=${Package} ${db:Status-Abbrev} ${Version}\\n", "--"}, pkgs...)
		out, _ := env.Run.Run(ctx, dpkgQuery, args...)
		have := parseDpkg(out)
		avail := availablePackages(ctx, env, pkgs)
		type row struct {
			ID        string `json:"id"`
			Label     string `json:"label"`
			Desc      string `json:"desc"`
			Installed bool   `json:"installed"`
			Available bool   `json:"available"`
		}
		list := []row{}
		for _, e := range phpExtensions {
			pkg := phpExtPackage(p.Version, e.ID)
			_, in := have[pkg]
			list = append(list, row{e.ID, e.Label, e.Desc, in, in || avail[pkg]})
		}
		return map[string]any{"version": p.Version, "extensions": list}, nil
	},
}

// restartPHPVersion makes a PHP version pick up a changed extension: the shared
// service reloads, and the private services of the sites on that version restart.
func restartPHPVersion(ctx context.Context, env *Env, v string) {
	_ = refreshSharedFPM(ctx, env, v)
	list, err := loadSites(env)
	if err != nil {
		return
	}
	def, _ := phpVersion(env)
	for _, s := range list {
		if s.Kind != "php" || s.Isolation != "service" {
			continue
		}
		sv := s.PHPVersion
		if sv == "" {
			sv = def
		}
		if sv == v {
			_, _ = env.Run.Run(ctx, systemctl, "restart", "--", phpUnit(s.Domain))
		}
	}
}

func phpExtChange(install bool) *Def {
	name, fail := "php.ext.remove", "the extension could not be removed"
	if install {
		name, fail = "php.ext.install", "the extension could not be installed"
	}
	return &Def{
		Name: name, MinRole: RoleAdmin, Sensitive: true, Timeout: pkgTimeout, Target: phpExtTarget,
		Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
			p, err := decodePHPExt(env, raw, true)
			if err != nil {
				return nil, err
			}
			pkg := phpExtPackage(p.Version, p.Ext)
			installMu.Lock()
			defer installMu.Unlock()
			if install {
				if err := aptRun(ctx, env, "update", "-qq"); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the package lists could not be updated"}
				}
				if !availablePackages(ctx, env, []string{pkg})[pkg] {
					return nil, invalid("PHP %s has no %s extension in this system's repositories", p.Version, p.Ext)
				}
				if err := aptRun(ctx, env, "install", "-y", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold", "--", pkg); err != nil {
					return nil, &Error{Code: CodeFailed, Message: fail}
				}
			} else if err := aptRun(ctx, env, "remove", "-y", "--", pkg); err != nil {
				return nil, &Error{Code: CodeFailed, Message: fail}
			}
			restartPHPVersion(ctx, env, p.Version)
			result := "removed"
			if install {
				result = "installed"
			}
			return map[string]string{"version": p.Version, "ext": p.Ext, "result": result}, nil
		},
	}
}

// PHPExtInstall and PHPExtRemove add or take away one extension.
var (
	PHPExtInstall = phpExtChange(true)
	PHPExtRemove  = phpExtChange(false)
)
