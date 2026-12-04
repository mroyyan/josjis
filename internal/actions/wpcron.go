package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"josjis/internal/validate"
)

const (
	phpCLI        = "/usr/bin/php"
	wpCronMarker  = "// josjis:wpcron"
	wpCronDefine  = "define('DISABLE_WP_CRON', true); " + wpCronMarker + "\n"
	cronInterval  = "5min"
	cronMaxMemory = "256M"
)

func cronUnitBase(domain string) string { return "josjis-wpcron-" + siteUser(domain) }

// wpCronService runs wp-cron.php once as the site's own user, with the same
// view of the machine as its PHP service: only its own folder, no other site,
// no panel data. The site's network policy applies to it too, because that is
// keyed on the user.
func wpCronService(domain, php string) string {
	root := webRoot + "/" + domain
	return sandboxedSiteService(domain, "JosJis WordPress cron for "+domain, fmt.Sprintf("%s %s/public/wp-cron.php", php, root), 120)
}

// sandboxedSiteService is a one-shot service that runs one command as a site's
// own user, seeing only that site's folder, with no privileges. WordPress
// cron and the site's scheduled tasks both use it.
func sandboxedSiteService(domain, description, execStart string, timeoutSec int) string {
	return sandboxedSiteServiceIn(domain, description, execStart, timeoutSec, webRoot+"/"+domain+"/public")
}

// sandboxedSiteServiceIn is sandboxedSiteService with its working folder: a
// site in release mode runs its tasks in current/.
func sandboxedSiteServiceIn(domain, description, execStart string, timeoutSec int, workDir string) string {
	u := siteUser(domain)
	root := webRoot + "/" + domain
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\n\n[Service]\nType=oneshot\nUser=%s\nGroup=%s\nUMask=0027\n", description, u, u)
	// WordPress expects a host name even when it is started from a timer.
	fmt.Fprintf(&b, "Environment=\"HTTP_HOST=%s\" \"SERVER_NAME=%s\"\n", domain, domain)
	fmt.Fprintf(&b, "WorkingDirectory=%s\nExecStart=%s\nTimeoutStartSec=%d\n", workDir, execStart, timeoutSec)
	b.WriteString("NoNewPrivileges=yes\nCapabilityBoundingSet=\nProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nPrivateDevices=yes\n")
	b.WriteString("ProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectControlGroups=yes\nProtectClock=yes\nProtectHostname=yes\nProtectProc=invisible\nProcSubset=pid\n")
	b.WriteString("RestrictNamespaces=yes\nRestrictRealtime=yes\nRestrictSUIDSGID=yes\nLockPersonality=yes\nSystemCallArchitectures=native\nSystemCallFilter=@system-service\nSystemCallFilter=~@privileged @resources\n")
	b.WriteString("RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6\n")
	fmt.Fprintf(&b, "TemporaryFileSystem=/var/www:ro\nBindPaths=%s\nReadWritePaths=%s\n", root, root)
	b.WriteString("InaccessiblePaths=-/var/lib/josjis -/var/lib/josjis-agent -/var/backups -/etc/letsencrypt -/etc/ssh\n")
	fmt.Fprintf(&b, "MemoryMax=%s\nTasksMax=32\n", cronMaxMemory)
	return b.String()
}

func wpCronTimer(domain string) string {
	var b strings.Builder
	b.WriteString(unitMarker)
	fmt.Fprintf(&b, "[Unit]\nDescription=JosJis WordPress cron timer for %s\n\n[Timer]\nOnBootSec=2min\nOnUnitActiveSec=%s\nAccuracySec=30s\nRandomizedDelaySec=30s\nUnit=%s.service\n\n[Install]\nWantedBy=timers.target\n", domain, cronInterval, cronUnitBase(domain))
	return b.String()
}

var disableCronRe = regexp.MustCompile(`(?m)^.*` + regexp.QuoteMeta(wpCronMarker) + `.*\n?`)

// setCronConstant adds or removes the line that stops WordPress from running
// its tasks on page loads. Only the line JosJis wrote is ever removed.
func setCronConstant(config string, on bool) (string, bool) {
	has := disableCronRe.MatchString(config)
	if on {
		if has {
			return config, true
		}
		i := strings.Index(config, "<?php")
		if i < 0 {
			return config, false
		}
		j := strings.Index(config[i:], "\n")
		if j < 0 {
			return config, false
		}
		at := i + j + 1
		return config[:at] + wpCronDefine + config[at:], true
	}
	return disableCronRe.ReplaceAllString(config, ""), true
}

func removeWPCronUnits(ctx context.Context, env *Env, domain string) {
	base := cronUnitBase(domain)
	if !env.Files.Exists(unitsDir+"/"+base+".timer") && !env.Files.Exists(unitsDir+"/"+base+".service") {
		return
	}
	_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", base+".timer")
	_ = env.Files.Remove(unitsDir + "/" + base + ".timer")
	_ = env.Files.Remove(unitsDir + "/" + base + ".service")
	_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
}

type wpCronParams struct {
	Domain  string `json:"domain"`
	Enabled bool   `json:"enabled"`
}

func wpCronTarget(raw json.RawMessage) string {
	var p wpCronParams
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	return p.Domain
}

// SiteWPCron moves WordPress's scheduled tasks from page loads to a timer.
// That makes them run on time on quiet sites, and keeps a slow task from
// slowing a visitor's request.
var SiteWPCron = &Def{
	Name: "site.wpcron", MinRole: RoleAdmin, Sensitive: true, Timeout: 5 * time.Minute, Target: wpCronTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p wpCronParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		s, err := wordPressSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		if _, ok := installedPackages(ctx, env)["php-cli"]; !ok && p.Enabled {
			return nil, invalid("install PHP from Components first")
		}
		cfgPath := webRoot + "/" + p.Domain + "/public/wp-config.php"
		old, err := readBounded(env, cfgPath, smallSiteFile)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be read"}
		}
		text, ok := setCronConstant(string(old), p.Enabled)
		if !ok {
			return nil, invalid("wp-config.php is not in a form JosJis can edit")
		}
		base := cronUnitBase(p.Domain)
		if p.Enabled {
			// Units first, so that WordPress is never left with no cron at all.
			if err := env.Files.WriteAtomic(unitsDir+"/"+base+".service", []byte(wpCronService(p.Domain, phpCLIFor(env, s))), 0o644); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the timer could not be written"}
			}
			if err := env.Files.WriteAtomic(unitsDir+"/"+base+".timer", []byte(wpCronTimer(p.Domain)), 0o644); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the timer could not be written"}
			}
			if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "systemd did not accept the timer"}
			}
			if _, err := env.Run.Run(ctx, systemctl, "enable", "--now", "--", base+".timer"); err != nil {
				removeWPCronUnits(ctx, env, p.Domain)
				return nil, &Error{Code: CodeFailed, Message: "the timer could not be started"}
			}
		}
		if text != string(old) {
			if err := env.Files.WriteAtomic(cfgPath, []byte(text), 0o640); err != nil {
				if p.Enabled {
					removeWPCronUnits(ctx, env, p.Domain)
				}
				return nil, &Error{Code: CodeFailed, Message: "wp-config.php could not be written; nothing was changed"}
			}
			if err := applyCodeMode(ctx, env, s, s.ReadOnlyCode); err != nil {
				return nil, err
			}
		}
		if !p.Enabled {
			removeWPCronUnits(ctx, env, p.Domain)
		}
		s.WPCron = p.Enabled
		if err := saveSite(env, s); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the site list could not be saved"}
		}
		return map[string]any{"domain": p.Domain, "enabled": p.Enabled, "every": cronInterval}, nil
	},
}
