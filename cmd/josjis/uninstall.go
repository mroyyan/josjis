package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"josjis/deploy"
)

// `josjis uninstall` takes Josjis itself off the server and leaves everything the panel made for
// the owner's sites alone. See docs/uninstall.md for the same steps by hand.

const (
	// Data of the panel itself, deleted only with --purge-data. /var/lib/josjis-sftp (the
	// accounts of the sites' SFTP users) is not the panel's own data and is never touched.
	dataDirsOfThePanel = "/var/lib/josjis, /var/lib/josjis-agent, /var/lib/josjis-relay, /var/backups/josjis"
	etcJosjis          = "/etc/josjis"
)

var panelDataDirs = []string{"/var/lib/josjis", "/var/lib/josjis-agent", "/var/lib/josjis-relay", "/var/backups/josjis"}

type uninstallOpts struct {
	Purge bool
}

func parseUninstallArgs(args []string) (uninstallOpts, error) {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	keep := fs.Bool("keep-data", false, "keep the panel's data (the default)")
	purge := fs.Bool("purge-data", false, "also delete the panel's own data and the josjis user (asks you to type the host name)")
	if err := fs.Parse(args); err != nil {
		return uninstallOpts{}, usageError(err.Error() + "\nusage: josjis uninstall [--keep-data | --purge-data]")
	}
	if fs.NArg() > 0 {
		return uninstallOpts{}, usageError("unexpected argument " + fs.Arg(0) + "\nusage: josjis uninstall [--keep-data | --purge-data]")
	}
	if *keep && *purge {
		return uninstallOpts{}, usageError("--keep-data and --purge-data exclude each other")
	}
	return uninstallOpts{Purge: *purge}, nil
}

func runUninstall(args []string) error {
	o, err := parseUninstallArgs(args)
	if err != nil {
		return err
	}
	return uninstall(realPublicEnv(), func() string { h, _ := os.Hostname(); return h }, o)
}

// ownUnits are the unit files that come with Josjis (the same list setup writes).
func ownUnits() []string {
	entries, _ := fs.ReadDir(deploy.Units, "systemd")
	var out []string
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".service") || strings.HasSuffix(ent.Name(), ".timer") {
			out = append(out, ent.Name())
		}
	}
	sort.Strings(out)
	return out
}

func (e publicEnv) installed() bool {
	for _, p := range []string{binPath, etcJosjis, unitsDir + "/josjis-panel.service", unitsDir + "/josjis-agent.service"} {
		if _, err := os.Lstat(e.path(p)); err == nil {
			return true
		}
	}
	return false
}

// uninstall removes Josjis: the access mode first, then the services, units, program and state.
// What the panel made for sites is never removed. Every step can be run again.
func uninstall(e publicEnv, hostname func() string, o uninstallOpts) error {
	if e.IsUID != 0 {
		return errors.New("must run as root (sudo)")
	}
	if !e.installed() {
		return errors.New("Josjis is not installed on this server: nothing to remove")
	}
	if o.Purge {
		host := hostname()
		e.say("--purge-data deletes the panel's own data for good: %s, and the josjis user.\nThe database of the panel (accounts, settings, API keys, the master key that unlocks stored secrets) and the\npanel's backups are gone afterwards and cannot be brought back. Sites, their databases and certificates stay.\n", dataDirsOfThePanel)
		if !e.Interactive || e.Ask == nil {
			return errors.New("--purge-data needs a terminal to confirm: you type the host name of this server")
		}
		ans := strings.TrimSpace(e.ask("Type the host name of this server (" + host + ") to go on: "))
		if host == "" || ans != host {
			return errors.New("the host name was not typed: nothing was removed")
		}
	}
	var removed, left, warns []string
	do := func(what string, err error) {
		if err != nil {
			warns = append(warns, what+": "+err.Error())
		}
	}

	// 1. Stop the services first, so that nothing is restarted while the access mode is undone.
	units := ownUnits()
	order := []string{"josjis-panel.service", "josjis-relay.service", "josjis-agent.service"}
	stop := append([]string{}, order...)
	for _, u := range units {
		if !contains(order, u) {
			stop = append(stop, u)
		}
	}
	for _, u := range stop {
		// A unit without an [Install] part cannot be disabled (systemctl prints a long help); it is only stopped.
		if text, err := os.ReadFile(e.path(unitsDir + "/" + u)); err == nil && !strings.Contains(string(text), "[Install]") {
			e.quiet("systemctl", "stop", u)
		} else {
			e.quiet("systemctl", "disable", "--now", u)
		}
	}
	removed = append(removed, "stopped and disabled the services and timers of Josjis")

	// 2. The way the panel was reached: WireGuard interface and keys, the private-network drop-in,
	// the public mode's certificate renewal and firewall rule. Same code as `access ssh enable`.
	mode, _, _ := e.currentMode()
	q := e
	q.Out = io.Discard
	if _, err := q.leaveNetworkModes("ssh"); err != nil {
		do("switching the access mode off", err)
	} else if mode != "ssh" {
		switch mode {
		case "wireguard":
			removed = append(removed, "the WireGuard access: interface wg-josjis, its key files, the drop-in and its firewall rule")
		case "public":
			removed = append(removed, "the public access: certificate renewal and its firewall rule (the certificate files went with /etc/josjis)")
		default:
			removed = append(removed, "the "+mode+" access (Tailscale itself stays installed and signed in)")
		}
	}
	e.recoverACME()

	// 3. Units, the drop-in folder, the program and the state folder.
	for _, u := range units {
		if rmFile(e.path(unitsDir + "/" + u)) {
			removed = append(removed, unitsDir+"/"+u)
		}
	}
	if rmTree(e.path(dropinDir)) {
		removed = append(removed, dropinDir)
	}
	for _, b := range []string{binPath, binPath + ".prev", binPath + ".new", binPath + ".swap"} {
		if rmFile(e.path(b)) {
			removed = append(removed, b)
		}
	}
	if rmTree(e.path(etcJosjis)) {
		removed = append(removed, etcJosjis+" (the settings: panel.env, access.json, public mode files)")
	}
	_ = e.Run("systemctl", "daemon-reload")
	_ = e.Run("systemctl", "reset-failed")

	// 4. The panel's data.
	if o.Purge {
		for _, d := range panelDataDirs {
			if rmTree(e.path(d)) {
				removed = append(removed, d)
			}
		}
		if err := e.quiet("id", "-u", svcUser); err == nil {
			do("removing the "+svcUser+" user", e.Run("userdel", svcUser))
			removed = append(removed, "the "+svcUser+" user")
		}
	} else {
		for _, d := range panelDataDirs {
			if _, err := os.Stat(e.path(d)); err == nil {
				left = append(left, d+" (the panel's own data; --purge-data deletes it)")
			}
		}
		if _, err := os.Stat(e.path("/var/lib/josjis")); err == nil {
			left = append(left, "the "+svcUser+" user (it owns that data)")
		}
	}

	// 5. What is left on purpose.
	for _, d := range []string{"/var/www", "/var/lib/josjis-sftp", "/etc/josjis-certs", "/etc/josjis-redis"} {
		if _, err := os.Stat(e.path(d)); err == nil {
			left = append(left, d+" (made for your sites)")
		}
	}
	if m, _ := filepath.Glob(e.path(unitsDir + "/josjis-*")); len(m) > 0 {
		left = append(left, fmt.Sprintf("%d systemd files named josjis-* in %s that belong to your sites (PHP pools, apps, jobs, cron); list them: ls %s/josjis-*", len(m), unitsDir, unitsDir))
	}
	if m, _ := filepath.Glob(e.path("/usr/local/bin/josjis-*")); len(m) > 0 {
		left = append(left, fmt.Sprintf("%d helper tools named /usr/local/bin/josjis-* (WP-CLI, Adminer)", len(m)))
	}
	left = append(left, "the web servers (nginx, Apache, Caddy), databases, PHP and everything installed through the panel, with every site, its web server configuration, databases, certificates and Docker containers")
	if _, err := os.Stat(e.path("/var/lib/josjis-agent/firewall.nft")); err == nil {
		left = append(left, "the firewall rules of Josjis stay loaded until the next restart of this server (table josjis, remove now with: sudo nft delete table inet josjis; its egress table is josjis_egress). The rules file stays in /var/lib/josjis-agent unless you purge")
	}

	e.say("\nJosjis was removed from this server.\n\nRemoved:\n")
	for _, r := range removed {
		e.say("  - %s\n", r)
	}
	e.say("\nLeft in place:\n")
	for _, l := range left {
		e.say("  - %s\n", l)
	}
	if len(warns) > 0 {
		e.say("\nSome steps did not work; check them by hand (docs/uninstall.md):\n")
		for _, w := range warns {
			e.say("  - %s\n", w)
		}
	}
	e.say("\nThe cloud firewall (security group) may still have a port open for the panel or WireGuard: close it there.\n")
	return nil
}

// quiet runs a command and keeps its output to itself, falling back to Run when the environment
// has no way to capture it.
func (e publicEnv) quiet(name string, args ...string) error {
	if e.Capture != nil {
		_, err := e.Capture("", name, args...)
		return err
	}
	return e.Run(name, args...)
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// rmFile removes a file or link and reports whether there was one.
func rmFile(p string) bool {
	if _, err := os.Lstat(p); err != nil {
		return false
	}
	return os.Remove(p) == nil
}

func rmTree(p string) bool {
	if _, err := os.Lstat(p); err != nil {
		return false
	}
	return os.RemoveAll(p) == nil
}
