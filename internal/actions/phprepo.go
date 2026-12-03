package actions

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"strings"
)

// The Sury repository (packages.sury.org/php) is the one source of several PHP
// versions side by side on Debian and Ubuntu. It is a third-party repository
// run by Ondřej Surý, a PHP maintainer of Debian, so it is never added unless
// an administrator asks for it. Its signing key is built into this program
// (fingerprint 1505 8500 A023 5D97 F5D1 0063 B188 E2B6 95BD 4743) and apt is
// told to trust that key for this one source only. Packages from it have a
// low priority, so they are used only when the system's own repositories do
// not have them. The exception is php-common: the versions from this source
// need its matching copy, and with it the system's own PHP packages may be
// replaced by this source's builds of the same version when apt upgrades them.
//
//go:embed keys/sury.gpg
var suryKey []byte

const (
	suryKeyring = "/usr/share/keyrings/josjis-sury.gpg"
	suryList    = "/etc/apt/sources.list.d/josjis-sury.list"
	suryPrefs   = "/etc/apt/preferences.d/josjis-sury"
	suryStage   = "/var/lib/josjis-agent/sury"
	installBin  = "/usr/bin/install"
	rmBin       = "/usr/bin/rm"
	aptCache    = "/usr/bin/apt-cache"
)

// suryCodenames are the releases the repository is known to serve and that Josjis supports.
var suryCodenames = map[string]bool{"bookworm": true, "trixie": true, "noble": true}

// suryEnabled: see mongoRepoEnabled; /etc/apt is read through env.Proc.
func suryEnabled(env *Env) bool { return systemFileExists(env, suryList) }

// systemFileExists says whether a file the system reader may read is there.
func systemFileExists(env *Env, path string) bool {
	if env.Proc == nil {
		return false
	}
	_, err := env.Proc.ReadFile(path)
	return err == nil
}

// osCodename reads VERSION_CODENAME from /etc/os-release.
func osCodename(env *Env) string {
	b, err := env.Proc.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_CODENAME="); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// asRoot runs one fixed program in a throwaway service that may write anywhere,
// because the agent's own sandbox cannot write to /etc/apt.
func asRoot(ctx context.Context, env *Env, bin string, args ...string) error {
	argv := []string{"--quiet", "--pipe", "--wait", "--collect", "--property=PrivateTmp=yes", "--property=TimeoutStartSec=60", bin}
	_, err := env.Run.Run(ctx, systemdRun, append(argv, args...)...)
	return err
}

func suryFiles(codename string) (list, prefs string) {
	list = "deb [signed-by=" + suryKeyring + "] https://packages.sury.org/php/ " + codename + " main\n"
	prefs = "# Added by Josjis. Packages from this source have a low priority, so they are used\n# only when the system's own repositories do not have them, with one exception:\n# the shared php-common package has to match the versions installed from here.\nPackage: *\nPin: origin packages.sury.org\nPin-Priority: 100\n\nPackage: php-common\nPin: origin packages.sury.org\nPin-Priority: 600\n"
	return
}

// RepoSuryEnable adds the Sury repository.
var RepoSuryEnable = &Def{
	Name: "repo.sury.enable", MinRole: RoleAdmin, Sensitive: true, Timeout: pkgTimeout,
	Target: func(json.RawMessage) string { return "sury" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		code := osCodename(env)
		if !suryCodenames[code] {
			return nil, invalid("this system's release is not served by the Sury repository")
		}
		installMu.Lock()
		defer installMu.Unlock()
		list, prefs := suryFiles(code)
		if err := env.Files.MkdirAll(suryStage, 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the repository could not be prepared"}
		}
		for name, data := range map[string][]byte{"key.gpg": suryKey, "sury.list": []byte(list), "sury.pref": []byte(prefs)} {
			if err := env.Files.WriteAtomic(suryStage+"/"+name, data, 0o644); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the repository could not be prepared"}
			}
		}
		fail := &Error{Code: CodeFailed, Message: "the repository could not be added"}
		for _, f := range [][2]string{{"key.gpg", suryKeyring}, {"sury.pref", suryPrefs}, {"sury.list", suryList}} {
			if err := asRoot(ctx, env, installBin, "-m", "0644", "--", suryStage+"/"+f[0], f[1]); err != nil {
				return nil, fail
			}
		}
		if err := aptRun(ctx, env, "update", "-qq"); err != nil {
			_ = removeSury(ctx, env)
			return nil, &Error{Code: CodeFailed, Message: "the repository was added but its package list could not be read; it was removed again"}
		}
		return map[string]string{"repo": "sury", "result": "enabled"}, nil
	},
}

func removeSury(ctx context.Context, env *Env) error {
	return asRoot(ctx, env, rmBin, "-f", "--", suryList, suryPrefs, suryKeyring)
}

// RepoSuryDisable removes the repository. PHP versions installed from it stay,
// but get no more updates from it.
var RepoSuryDisable = &Def{
	Name: "repo.sury.disable", MinRole: RoleAdmin, Sensitive: true, Timeout: pkgTimeout,
	Target: func(json.RawMessage) string { return "sury" },
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		installMu.Lock()
		defer installMu.Unlock()
		if err := removeSury(ctx, env); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the repository could not be removed"}
		}
		_ = aptRun(ctx, env, "update", "-qq")
		return map[string]string{"repo": "sury", "result": "disabled"}, nil
	},
}

// packageAvailable says whether apt knows a candidate for the package in the
// repositories that are set up now.
func packageAvailable(ctx context.Context, env *Env, pkg string) bool {
	out, err := env.Run.Run(ctx, systemdRun, "--quiet", "--pipe", "--wait", "--collect", "--property=PrivateTmp=yes", aptCache, "madison", "--", pkg)
	return err == nil && len(bytes.TrimSpace(out)) > 0
}
