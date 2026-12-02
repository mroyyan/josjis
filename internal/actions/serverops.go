package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Operating system updates and automatic updates. Everything that changes the
// system runs in a throwaway systemd unit, like component installs, because
// the agent's own sandbox cannot write to /usr, /etc or /var/lib/apt.

func init() {
	RegisterDefs(OSUpdatesList, OSUpdatesApply, OSUnattendedGet, OSUnattendedSet)
	for k, v := range map[string]permissionInfo{
		"os.updates.list":   {EffectRead, "Lists the operating system packages that have a newer version and which of them are security updates (a simulated apt upgrade); can first refresh the package lists."},
		"os.updates.apply":  {EffectChange, "Installs operating system updates with apt, all of them or security updates only, in a sandboxed unit, keeping changed configuration files. Never reboots."},
		"os.unattended.get": {EffectRead, "Says whether automatic security updates (unattended-upgrades) are installed and switched on."},
		"os.unattended.set": {EffectChange, "Switches automatic security updates on or off: installs unattended-upgrades if needed and writes a fixed /etc/apt/apt.conf.d/20auto-upgrades."},
	} {
		permissionDocs[k] = v
	}
}

const (
	autoUpgradesConf = "/etc/apt/apt.conf.d/20auto-upgrades"
	opsStage         = "/var/lib/josjis-agent/serverops"
	mvBin            = "/usr/bin/mv"
	osUpgradeTimeout = 45 * time.Minute
	maxUpdates       = 2000
	smallFileLimit   = 256 * 1024
)

// readSmall reads a small regular file without following a link at the end and
// without blocking on a pipe planted at the path.
func readSmall(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("actions: not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, smallFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > smallFileLimit {
		return nil, errors.New("actions: file too large")
	}
	return b, nil
}

// rootRun runs one fixed program as root in a throwaway unit whose files are
// private to root from the moment they are made, and returns its output.
func rootRun(ctx context.Context, env *Env, timeoutSec int, bin string, args ...string) ([]byte, error) {
	argv := []string{"--quiet", "--pipe", "--wait", "--collect", "--property=PrivateTmp=yes", "--property=UMask=0077", "--property=TimeoutStartSec=" + strconv.Itoa(timeoutSec), bin}
	return env.Run.Run(ctx, systemdRun, append(argv, args...)...)
}

// aptOut is aptRun with a chosen time limit, returning the output.
func aptOut(ctx context.Context, env *Env, timeoutSec int, args ...string) ([]byte, error) {
	argv := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--setenv=DEBIAN_FRONTEND=noninteractive", "--setenv=LANG=C",
		"--property=PrivateTmp=yes", "--property=NoNewPrivileges=no", "--property=TimeoutStartSec=" + strconv.Itoa(timeoutSec),
		aptGet,
	}
	return env.Run.Run(ctx, systemdRun, append(argv, args...)...)
}

// replaceFile puts data at target (root:root, mode) atomically: it is staged in
// the agent's own folder, copied next to the target and renamed over it, so a
// crash leaves either the old file or the new one, never half of one.
func replaceFile(ctx context.Context, env *Env, name, target string, data []byte, mode string) error {
	if err := env.Files.MkdirAll(opsStage, 0o700); err != nil {
		return err
	}
	stage := opsStage + "/" + name
	if err := env.Files.WriteAtomic(stage, data, 0o600); err != nil {
		return err
	}
	defer func() { _ = env.Files.Remove(stage) }()
	tmp := target + ".josjis-new"
	if _, err := rootRun(ctx, env, 60, installBin, "-o", "root", "-g", "root", "-m", mode, "--", stage, tmp); err != nil {
		return err
	}
	if _, err := rootRun(ctx, env, 60, mvBin, "-f", "-T", "--", tmp, target); err != nil {
		_, _ = rootRun(ctx, env, 60, rmBin, "-f", "--", tmp)
		return err
	}
	return nil
}

// ---- Upgradable packages ----------------------------------------------------

// Update is one package that has a newer version.
type Update struct {
	Name     string `json:"name"`
	Current  string `json:"current,omitempty"`
	Version  string `json:"version"`
	Origin   string `json:"origin,omitempty"`
	Security bool   `json:"security"`
}

var (
	debPkgRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{1,99}(?::[a-z0-9]{1,16})?$`)
	debVerRe  = regexp.MustCompile(`^[A-Za-z0-9.+~:-]{1,120}$`)
	originRe  = regexp.MustCompile(`^[A-Za-z0-9 ._:/,+-]{1,200}$`)
	instLine  = regexp.MustCompile(`^Inst (\S+) (?:\[([^\]]*)\] )?\((\S+) (.*) \[([^\]]*)\]\)`)
	secOrigin = regexp.MustCompile(`(?i)(^|[ ,])[^ ,]*-security(?:$|[ ,])|Debian-Security:`)
)

// parseAptSimulation reads the "Inst" lines of apt-get -s. Lines that do not
// look exactly like that, or whose name or version break Debian's rules, are
// left out and counted.
func parseAptSimulation(out []byte) (list []Update, skipped int, truncated bool) {
	seen := map[string]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "Inst ") {
			continue
		}
		m := instLine.FindStringSubmatch(line)
		if m == nil || !debPkgRe.MatchString(m[1]) || !debVerRe.MatchString(m[3]) || (m[2] != "" && !debVerRe.MatchString(m[2])) || seen[m[1]] {
			skipped++
			continue
		}
		if len(list) >= maxUpdates {
			truncated = true
			break
		}
		seen[m[1]] = true
		u := Update{Name: m[1], Current: m[2], Version: m[3]}
		if originRe.MatchString(m[4]) {
			u.Origin = m[4]
			u.Security = secOrigin.MatchString(m[4])
		}
		list = append(list, u)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Security != list[j].Security {
			return list[i].Security
		}
		return list[i].Name < list[j].Name
	})
	return list, skipped, truncated
}

// simulateUpgrade asks apt what an upgrade would do. It needs no lock and changes nothing.
func simulateUpgrade(ctx context.Context, env *Env) ([]Update, int, bool, error) {
	out, err := aptOut(ctx, env, 300, "-s", "-o", "Debug::NoLocking=1", "upgrade", "--with-new-pkgs")
	if err != nil {
		return nil, 0, false, err
	}
	list, skipped, trunc := parseAptSimulation(out)
	return list, skipped, trunc, nil
}

// rebootInfo says whether a reboot is pending and, when the system says so, for which packages.
func rebootInfo(env *Env) (bool, []string) {
	if _, err := env.Proc.ReadFile("/var/run/reboot-required"); err != nil {
		return false, nil
	}
	var pkgs []string
	if b, err := env.Proc.ReadFile("/var/run/reboot-required.pkgs"); err == nil {
		seen := map[string]bool{}
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(l)
			if debPkgRe.MatchString(l) && !seen[l] && len(pkgs) < 50 {
				seen[l] = true
				pkgs = append(pkgs, l)
			}
		}
	}
	return true, pkgs
}

type updatesParams struct {
	Refresh bool `json:"refresh,omitempty"`
}

// OSUpdatesList lists packages with a newer version.
var OSUpdatesList = &Def{
	Name: "os.updates.list", MinRole: RoleOperator, Timeout: 10 * time.Minute,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p updatesParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Refresh {
			if !installMu.TryLock() {
				return nil, invalid("another package task is running; try again when it is done")
			}
			err := aptRun(ctx, env, "update", "-qq")
			installMu.Unlock()
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the package lists could not be updated"}
			}
		}
		list, skipped, trunc, err := simulateUpgrade(ctx, env)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "apt could not work out the updates"}
		}
		sec := 0
		for _, u := range list {
			if u.Security {
				sec++
			}
		}
		reboot, pkgs := rebootInfo(env)
		return map[string]any{"updates": list, "count": len(list), "security": sec, "skipped": skipped, "truncated": trunc, "reboot_required": reboot, "reboot_packages": pkgs}, nil
	},
}

type applyParams struct {
	SecurityOnly bool `json:"security_only,omitempty"`
}

var upgradeOpts = []string{"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}

// OSUpdatesApply installs updates. It never reboots; it says when a reboot is needed.
var OSUpdatesApply = &Def{
	Name: "os.updates.apply", MinRole: RoleAdmin, Sensitive: true, Timeout: osUpgradeTimeout,
	Target: func(raw json.RawMessage) string {
		var p applyParams
		if json.Unmarshal(raw, &p) != nil {
			return "invalid"
		}
		if p.SecurityOnly {
			return "security"
		}
		return "all"
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p applyParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		installMu.Lock()
		defer installMu.Unlock()
		if err := aptRun(ctx, env, "update", "-qq"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the package lists could not be updated"}
		}
		limit := int(osUpgradeTimeout/time.Second) - 120
		count := 0
		if p.SecurityOnly {
			list, _, _, err := simulateUpgrade(ctx, env)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "apt could not work out the updates"}
			}
			var names []string
			for _, u := range list {
				if u.Security {
					names = append(names, u.Name)
				}
			}
			count = len(names)
			if count > 0 {
				args := append(append([]string{"install", "-y", "--only-upgrade", "--no-install-recommends"}, upgradeOpts...), "--")
				if _, err := aptOut(ctx, env, limit, append(args, names...)...); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the security updates could not be installed"}
				}
			}
		} else {
			if list, _, _, err := simulateUpgrade(ctx, env); err == nil {
				count = len(list)
			}
			args := append([]string{"upgrade", "-y", "--with-new-pkgs"}, upgradeOpts...)
			if _, err := aptOut(ctx, env, limit, args...); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the updates could not be installed"}
			}
		}
		reboot, pkgs := rebootInfo(env)
		return map[string]any{"result": "updated", "security_only": p.SecurityOnly, "count": count, "reboot_required": reboot, "reboot_packages": pkgs}, nil
	},
}

// ---- Automatic updates -------------------------------------------------------

// The file Debian's and Ubuntu's own "dpkg-reconfigure unattended-upgrades"
// writes. What gets installed automatically (security updates by default) is
// decided by the package's own 50unattended-upgrades, which is left alone.
func autoUpgradesFile(on bool) []byte {
	v := "0"
	if on {
		v = "1"
	}
	return []byte("// Written by Josjis (Server page, automatic updates). It is replaced when the switch is changed there.\n" +
		"APT::Periodic::Update-Package-Lists \"" + v + "\";\n" +
		"APT::Periodic::Unattended-Upgrade \"" + v + "\";\n")
}

var periodicRe = regexp.MustCompile(`^\s*APT::Periodic::(Update-Package-Lists|Unattended-Upgrade)\s+"(\d+)"\s*;`)

// parseAutoUpgrades reports whether both periodic settings are on.
func parseAutoUpgrades(b []byte) bool {
	vals := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if m := periodicRe.FindStringSubmatch(l); m != nil {
			vals[m[1]] = m[2]
		}
	}
	on := func(k string) bool { n, err := strconv.Atoi(vals[k]); return err == nil && n > 0 }
	return on("Update-Package-Lists") && on("Unattended-Upgrade")
}

func unattendedState(ctx context.Context, env *Env) map[string]any {
	out, _ := env.Run.Run(ctx, dpkgQuery, "-W", "-f=${Package} ${db:Status-Abbrev} ${Version}\\n", "--", "unattended-upgrades")
	_, installed := parseDpkg(out)["unattended-upgrades"]
	enabled := false
	if b, err := env.Proc.ReadFile(autoUpgradesConf); err == nil {
		enabled = parseAutoUpgrades(b)
	}
	return map[string]any{"installed": installed, "enabled": installed && enabled}
}

// OSUnattendedGet reports whether automatic updates are on.
var OSUnattendedGet = &Def{
	Name: "os.unattended.get", MinRole: RoleOperator, Timeout: 15 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		return unattendedState(ctx, env), nil
	},
}

type unattendedParams struct {
	Enabled *bool `json:"enabled"`
}

// OSUnattendedSet switches automatic updates on or off.
var OSUnattendedSet = &Def{
	Name: "os.unattended.set", MinRole: RoleAdmin, Sensitive: true, Timeout: pkgTimeout,
	Target: func(raw json.RawMessage) string {
		var p unattendedParams
		if json.Unmarshal(raw, &p) != nil || p.Enabled == nil {
			return "invalid"
		}
		if *p.Enabled {
			return "on"
		}
		return "off"
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p unattendedParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Enabled == nil {
			return nil, invalid("say whether automatic updates should be on or off")
		}
		installMu.Lock()
		defer installMu.Unlock()
		if *p.Enabled {
			if st := unattendedState(ctx, env); st["installed"] != true {
				if err := aptRun(ctx, env, "update", "-qq"); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "the package lists could not be updated"}
				}
				if err := aptRun(ctx, env, "install", "-y", "--no-install-recommends", "-o", "Dpkg::Options::=--force-confold", "--", "unattended-upgrades"); err != nil {
					return nil, &Error{Code: CodeFailed, Message: "unattended-upgrades could not be installed"}
				}
			}
		}
		if err := replaceFile(ctx, env, "20auto-upgrades", autoUpgradesConf, autoUpgradesFile(*p.Enabled), "0644"); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the setting could not be written"}
		}
		return map[string]any{"enabled": *p.Enabled}, nil
	},
}

// bytesTrim is a tiny helper for files that end in a newline.
func bytesTrim(b []byte) string { return string(bytes.TrimSpace(b)) }
