package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"josjis/internal/tuning"
	"josjis/internal/validate"
)

const (
	unitsDir   = "/etc/systemd/system"
	journalctl = "/usr/bin/journalctl"
	nodeBin    = "/usr/bin/node"
	unitMarker = "# Managed by JosJis. Changes made here are overwritten.\n"
)

// appUnit is the systemd unit of a site's application. The name comes from the
// domain through a fixed derivation; a client never supplies a unit name.
func appUnit(domain string) string { return "josjis-app-" + siteUser(domain) + ".service" }

// entryRe is deliberately narrow: the value ends up in a service's command
// line, where a space would start a new argument.
var entryRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,120}$`)

func (s Site) validateApp() error {
	switch s.Runtime {
	case "go":
		if s.Entry != "" {
			return invalid("a Go app always runs the file named app")
		}
	case "node":
		if s.Entry == "" || !entryRe.MatchString(s.Entry) || validate.RelPath(s.Entry) != nil || !(strings.HasSuffix(s.Entry, ".js") || strings.HasSuffix(s.Entry, ".mjs")) {
			return invalid("the entry file must be a .js or .mjs file inside the release")
		}
	case "python":
		if !pythonEntryRe.MatchString(s.Entry) || strings.Contains(s.Entry, "..") || strings.HasSuffix(strings.SplitN(s.Entry, ":", 2)[0], ".") {
			return invalid("the entry must be module:callable, for example app.wsgi:application")
		}
	default:
		return invalid("the runtime must be go, node or python")
	}
	return nil
}

// syscallDenied makes a system call outside the filter fail with EPERM instead
// of killing the process. Runtimes probe calls they can live without: Node.js
// (V8) calls pkey_alloc on CPUs with memory protection keys, and Gunicorn's
// workers call setgroups and ignore EPERM. With the default (SIGSYS) both die
// at start; checked on a real Debian 13 server.
const syscallDenied = "SystemCallErrorNumber=EPERM\n"

// renderUnit writes the service for one application. Everything variable has
// been validated; the command is fixed by the runtime, never free text.
func renderUnit(s Site, srv tuning.Server) string {
	u := siteUser(s.Domain)
	root := webRoot + "/" + s.Domain
	exec := root + "/current/app"
	mdwe := "yes" // Go does not need writable and executable memory
	if s.Runtime == "node" {
		exec = nodeBin + " " + root + "/current/" + s.Entry
		mdwe = "no" // V8 compiles code at run time
	}
	if s.Runtime == "python" {
		exec = pythonExec(s)
	}
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=JosJis app %s\nAfter=network.target\n\n[Service]\n", s.Domain)
	fmt.Fprintf(&b, "User=%s\nGroup=%s\nWorkingDirectory=%s/current\n", u, u, root)
	fmt.Fprintf(&b, "Environment=PORT=%d HOST=127.0.0.1\nEnvironmentFile=-%s/shared/.env\n", s.Port, root)
	fmt.Fprintf(&b, "ExecStart=%s\nRestart=on-failure\nRestartSec=2s\n\n", exec)
	b.WriteString("NoNewPrivileges=yes\nCapabilityBoundingSet=\nProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nPrivateDevices=yes\n")
	b.WriteString("ProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectControlGroups=yes\nProtectClock=yes\nProtectHostname=yes\nProtectProc=invisible\nProcSubset=pid\n")
	b.WriteString("RestrictNamespaces=yes\nRestrictRealtime=yes\nRestrictSUIDSGID=yes\nLockPersonality=yes\nSystemCallArchitectures=native\nSystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n")
	b.WriteString(syscallDenied)
	b.WriteString("RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX\n")
	fmt.Fprintf(&b, "MemoryDenyWriteExecute=%s\nReadWritePaths=%s/data\nMemoryMax=%dM\nTasksMax=256\n\n[Install]\nWantedBy=multi-user.target\n", mdwe, root, tuning.AppMemoryMax(srv))
	return b.String()
}

// prepareAppSite creates the user, folders and the (not yet started) unit.
func prepareAppSite(ctx context.Context, env *Env, s Site) error {
	uid, gid, err := ensureSiteUser(ctx, env, s.Domain)
	if err != nil {
		return err
	}
	base := webRoot + "/" + s.Domain
	for _, d := range []string{base + "/releases/initial", base + "/shared"} {
		if err := env.Files.MkdirAll(d, 0o755); err != nil {
			return &Error{Code: CodeFailed, Message: "the site folder could not be created"}
		}
	}
	data := base + "/data"
	if err := env.Files.MkdirAll(data, 0o750); err != nil {
		return &Error{Code: CodeFailed, Message: "the data folder could not be created"}
	}
	if err := env.Files.Chown(data, uid, gid); err != nil {
		return &Error{Code: CodeFailed, Message: "the data folder could not be prepared"}
	}
	if _, err := env.Files.Readlink(base + "/current"); err != nil {
		if err := env.Files.Symlink("releases/initial", base+"/current"); err != nil {
			return &Error{Code: CodeFailed, Message: "the site folder could not be linked"}
		}
	}
	if err := env.Files.WriteAtomic(unitsDir+"/"+appUnit(s.Domain), []byte(renderUnit(s, serverFacts(env))), 0o644); err != nil {
		return &Error{Code: CodeFailed, Message: "the service could not be written"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
		return &Error{Code: CodeFailed, Message: "systemd did not accept the service"}
	}
	return nil
}

// removeAppUnit stops and deletes a site's service. Files and user are kept.
func removeAppUnit(ctx context.Context, env *Env, domain string) {
	unit := appUnit(domain)
	_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", unit)
	_ = env.Files.Remove(unitsDir + "/" + unit)
	_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
}

// startApp makes the service run the current release.
func startApp(ctx context.Context, env *Env, domain string) error {
	unit := appUnit(domain)
	if _, err := env.Run.Run(ctx, systemctl, "enable", "--", unit); err != nil {
		return &Error{Code: CodeFailed, Message: "the service could not be enabled"}
	}
	if _, err := env.Run.Run(ctx, systemctl, "restart", "--", unit); err != nil {
		return &Error{Code: CodeFailed, Message: "the app did not start; check its logs"}
	}
	return nil
}

// restartAppSite writes the site's service again when this version renders it
// differently (a unit written by an older version keeps its old sandbox
// otherwise), then restarts it on the current release.
func restartAppSite(ctx context.Context, env *Env, s Site) error {
	path := unitsDir + "/" + appUnit(s.Domain)
	want := []byte(renderUnit(s, serverFacts(env)))
	if have, err := env.Files.ReadFile(path); err != nil || !bytes.Equal(have, want) {
		if err := env.Files.WriteAtomic(path, want, 0o644); err != nil {
			return &Error{Code: CodeFailed, Message: "the service could not be written"}
		}
		if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
			return &Error{Code: CodeFailed, Message: "systemd did not accept the service"}
		}
	}
	return startApp(ctx, env, s.Domain)
}

// appRuntimeMissing names the component an app's runtime needs when it is not
// installed. Without it the service fails at every start while a deploy would
// otherwise report the new release as live.
func appRuntimeMissing(pkgs map[string]string, s Site) error {
	switch s.Runtime {
	case "node":
		if _, ok := pkgs["nodejs"]; !ok {
			return invalid("install Node.js from Components first")
		}
	case "python":
		_, py := pkgs["python3"]
		_, gu := pkgs["gunicorn"]
		if !py || !gu {
			return invalid("install Python from Components first")
		}
	}
	return nil
}

// deployAppHealthy is the check after an app starts on a new release; a
// variable so tests without a real service can replace it.
var deployAppHealthy = appHealthy

func findApp(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain == domain && s.Kind == "app" {
			return s, nil
		}
	}
	return Site{}, invalid("no such app")
}

func appParams(raw json.RawMessage) (string, error) {
	var p struct {
		Domain string `json:"domain"`
	}
	if err := Decode(raw, &p); err != nil {
		return "", err
	}
	if validate.Domain(p.Domain) != nil {
		return "", invalid("the domain is not valid")
	}
	return p.Domain, nil
}

// AppStatus reports whether an app's service is running.
var AppStatus = &Def{
	Name: "app.status", MinRole: RoleOperator, Timeout: 10 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		d, err := appParams(raw)
		if err != nil {
			return nil, err
		}
		if _, err := findApp(env, d); err != nil {
			return nil, err
		}
		out, _ := env.Run.Run(ctx, systemctl, "is-active", "--", appUnit(d))
		state := strings.TrimSpace(string(out))
		switch state {
		case "active", "inactive", "failed", "activating", "deactivating":
		default:
			state = "unknown"
		}
		return map[string]string{"domain": d, "state": state}, nil
	},
}

// AppRestart restarts an app.
var AppRestart = &Def{
	Name: "app.restart", MinRole: RoleOperator, Timeout: 60 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		d, err := appParams(raw)
		if err != nil {
			return nil, err
		}
		s, err := findApp(env, d)
		if err != nil {
			return nil, err
		}
		if err := restartAppSite(ctx, env, s); err != nil {
			return nil, err
		}
		return map[string]string{"domain": d, "result": "restarted"}, nil
	},
}

// AppLogs returns the last lines of an app's journal. Logs can hold secrets,
// so this is for administrators.
var AppLogs = &Def{
	Name: "app.logs", MinRole: RoleAdmin, Timeout: 15 * time.Second, Target: deployTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		d, err := appParams(raw)
		if err != nil {
			return nil, err
		}
		if _, err := findApp(env, d); err != nil {
			return nil, err
		}
		out, _ := env.Run.Run(ctx, journalctl, "--no-pager", "--quiet", "-n", "100", "-o", "short-iso", "-u", appUnit(d))
		if len(out) > 32*1024 {
			out = out[len(out)-32*1024:]
		}
		return map[string]string{"domain": d, "logs": string(out)}, nil
	},
}
