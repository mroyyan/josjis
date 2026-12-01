package actions

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Check is one line of the hardening checklist. It only reports; nothing here
// changes the server.
type Check struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"` // ok, warn or info
	Detail string `json:"detail"`
}

const (
	statusOK   = "ok"
	statusWarn = "warn"
	statusInfo = "info"
)

// sshSettings returns the effective value of the options we care about. sshd
// uses the first value it sees; on Debian the .d files are included first.
func sshSettings(env *Env) map[string]string {
	want := map[string]bool{"permitrootlogin": true, "passwordauthentication": true}
	out := map[string]string{}
	read := func(path string) {
		b, err := env.Files.ReadFile(path)
		if err != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) == 2 && want[strings.ToLower(f[0])] {
				k := strings.ToLower(f[0])
				if _, seen := out[k]; !seen {
					out[k] = strings.ToLower(f[1])
				}
			}
		}
	}
	if names, err := env.Files.ReadDir("/etc/ssh/sshd_config.d"); err == nil {
		sort.Strings(names)
		for _, n := range names {
			if strings.HasSuffix(n, ".conf") {
				read("/etc/ssh/sshd_config.d/" + n)
			}
		}
	}
	read(sshConfigPath)
	return out
}

func hardeningPackages(ctx context.Context, env *Env) map[string]bool {
	out, _ := env.Run.Run(ctx, dpkgQuery, "-W", "-f=${Package} ${db:Status-Abbrev}\\n", "--", "unattended-upgrades", "fail2ban", "crowdsec", "crowdsec-firewall-bouncer", "nftables")
	have := map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && strings.HasPrefix(f[1], "ii") {
			have[f[0]] = true
		}
	}
	return have
}

// RunChecks gathers the checklist.
func RunChecks(ctx context.Context, env *Env) []Check {
	var cs []Check
	add := func(id, title, status, detail string) { cs = append(cs, Check{id, title, status, detail}) }

	ssh := sshSettings(env)
	switch v := ssh["permitrootlogin"]; v {
	case "yes":
		add("ssh-root", "SSH root login", statusWarn, "Root can sign in over SSH. Use a normal user with sudo and set PermitRootLogin no.")
	default:
		add("ssh-root", "SSH root login", statusOK, "Root cannot sign in with a password over SSH.")
	}
	if ssh["passwordauthentication"] == "no" {
		add("ssh-password", "SSH passwords", statusOK, "Only keys are accepted over SSH.")
	} else {
		add("ssh-password", "SSH passwords", statusWarn, "SSH accepts passwords. Add your key, test it, then set PasswordAuthentication no.")
	}

	have := hardeningPackages(ctx, env)
	fw, _ := loadFw(env)
	switch {
	case fw.Enabled:
		add("firewall", "Firewall", statusOK, "The panel's firewall is on.")
	case have["nftables"]:
		add("firewall", "Firewall", statusWarn, "nftables is installed but the panel's firewall is off. Turn it on in Security.")
	default:
		add("firewall", "Firewall", statusWarn, "No firewall is managed. Install nftables from Components, then turn the firewall on in Security.")
	}
	if have["unattended-upgrades"] {
		add("updates", "Automatic security updates", statusOK, "unattended-upgrades is installed.")
	} else {
		add("updates", "Automatic security updates", statusWarn, "Install the unattended-upgrades package so security fixes arrive without you.")
	}
	if procExists(env, "/var/run/reboot-required") {
		add("reboot", "Restart needed", statusWarn, "Updates are waiting for a restart of the server.")
	} else {
		add("reboot", "Restart needed", statusOK, "No restart is pending.")
	}
	switch {
	case have["crowdsec"]:
		a, b := unitState(ctx, env, serviceUnits["crowdsec"]), unitState(ctx, env, serviceUnits["crowdsec-bouncer"])
		if !have["crowdsec-firewall-bouncer"] {
			add("bruteforce", "Brute-force protection", statusWarn, "CrowdSec is installed without its firewall bouncer, so it detects attacks but blocks nothing. Install CrowdSec again from Components.")
		} else if a != "active" || b != "active" {
			add("bruteforce", "Brute-force protection", statusWarn, "CrowdSec is installed but not running (agent "+a+", bouncer "+b+").")
		} else {
			add("bruteforce", "Brute-force protection", statusOK, "CrowdSec and its firewall bouncer are running.")
		}
	case have["fail2ban"]:
		add("bruteforce", "Brute-force protection", statusOK, "fail2ban is installed.")
	default:
		add("bruteforce", "Brute-force protection", statusInfo, "Optional: fail2ban or CrowdSec bans addresses that keep guessing passwords. The panel already locks accounts and needs a second factor.")
	}

	names, _ := env.Files.ReadDir(backupDir)
	newest := ""
	for _, n := range names {
		if m := backupNameRe.FindStringSubmatch(n); m != nil && m[3] > newest {
			newest = m[3]
		}
	}
	now := time.Now()
	if env.Now != nil {
		now = env.Now()
	}
	if t, err := time.Parse("20060102-150405", newest); err != nil {
		add("backup", "Backups", statusWarn, "No backup exists yet. Create one in Backups.")
	} else if now.Sub(t) > 8*24*time.Hour {
		add("backup", "Backups", statusWarn, "The newest backup is older than 8 days. Schedule daily backups with --backup-daily.")
	} else {
		add("backup", "Backups", statusOK, "A backup was made in the last 8 days. Copy backups off this server too.")
	}

	if sites, err := loadSites(env); err == nil {
		open := 0
		for _, s := range sites {
			if s.Kind == "php" && !s.ReadOnlyCode && env.Files.Exists(webRoot+"/"+s.Domain+"/public/wp-config.php") {
				open++
			}
		}
		if open > 0 {
			add("wp-code", "WordPress code", statusInfo, strconv.Itoa(open)+" WordPress site(s) can write their own code. Read-only code mode stops most malware from persisting; switch it on in the site's protection page.")
		}
	}

	if b, err := env.Proc.ReadFile("/proc/meminfo"); err == nil {
		swap := true
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "SwapTotal:") && strings.Fields(l)[1] == "0" {
				swap = false
			}
		}
		if !swap {
			add("swap", "Swap", statusInfo, "There is no swap. On a small server a little swap prevents the kernel from killing the database under a spike.")
		}
	}
	return cs
}

func procExists(env *Env, path string) bool {
	_, err := env.Proc.ReadFile(path)
	return err == nil
}

// HardeningCheck reports the state of common protections.
var HardeningCheck = &Def{
	Name: "hardening.check", MinRole: RoleOperator, Timeout: 20 * time.Second,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		return map[string]any{"checks": RunChecks(ctx, env)}, nil
	},
}
