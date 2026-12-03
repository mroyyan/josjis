package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"josjis/internal/validate"
)

// SFTP-only accounts of a PHP website (docs/sftp-design.md).
//
// An account is a second login name for the site's own user ID: files it
// writes belong to the site exactly as files PHP writes do, so the web server,
// PHP and every other feature (code mode, backups, the file manager) see the
// same owner, group and modes. It signs in with a public key only, has no
// shell, and sshd locks it into a root-owned folder that holds nothing but a
// bind mount of the site's own folder. Nothing a client sends becomes a word
// of a config file: the login name is derived from a hash, paths are fixed,
// and the account name is a short plain word kept only in the agent's state.

func init() {
	RegisterDefs(SFTPList, SFTPSave, SFTPDelete)
	for k, v := range map[string]permissionInfo{
		"sftp.list":   {EffectRead, "Lists a website's SFTP accounts: names, login names, key fingerprints and when they last changed. Nothing secret."},
		"sftp.save":   {EffectChange, "Creates an SFTP-only account of a PHP website (public-key login only, locked in a folder that holds only the site's files, writing as the site) or adds or removes one of its public keys; rewrites /etc/ssh/sshd_config.d/josjis-sftp.conf only after sshd -t accepts it, and restores the old file on any failure."},
		"sftp.delete": {EffectDestructive, "Deletes an SFTP account: its keys, open sessions, sshd block, folder mount and system user. The site's files are kept."},
	} {
		permissionDocs[k] = v
	}
}

const (
	sftpBase       = "/var/lib/josjis-sftp"
	sftpChroots    = sftpBase + "/chroot"
	sftpKeysDir    = sftpBase + "/keys"
	sftpConfPath   = "/etc/ssh/sshd_config.d/josjis-sftp.conf"
	sshdConfigPath = "/etc/ssh/sshd_config"
	sshdBin        = "/usr/sbin/sshd"
	sshService     = "ssh.service"
	sftpStatePath  = "/var/lib/josjis-agent/sftp.json"
	useraddBin     = "/usr/sbin/useradd"
	userdelBin     = "/usr/sbin/userdel"
	pkillBin       = "/usr/bin/pkill"
	// The account lands in the site's public folder; the rest of the site's
	// folder (one level up) is reachable as it is for the site's own PHP.
	sftpStartDir = "/site/public"
	// Symlinks and hard links are refused: the web server outside the chroot
	// would follow a link to wherever it points (see the design note). The
	// line of each account is sftpAccount.forceCommand.
	sftpMarker  = "# Managed by JosJis. Changes made here are overwritten.\n# SFTP-only accounts of websites (docs/sftp-design.md). Only Match blocks for users JosJis made.\n"
	maxSFTPSite = 10
	maxSFTPAll  = 50
	maxSFTPKeys = 5
)

var (
	sftpNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,23}$`)
	sftpUserRe = regexp.MustCompile(`^sf[0-9a-f]{10}$`)
	siteUserRe = regexp.MustCompile(`^p[0-9a-f]{10}$`)
	sitePathRe = regexp.MustCompile(`^/var/www/[a-z0-9][a-z0-9.-]{2,252}$`)
	sshPortRe  = regexp.MustCompile(`^[0-9]{1,5}$`)
)

// sftpUser is the system user of an account. It is derived from the site and
// the name, so no client ever chooses a system user name.
func sftpUser(domain, name string) string {
	sum := sha256.Sum256([]byte("sftp\x00" + domain + "\x00" + name))
	return "sf" + hex.EncodeToString(sum[:])[:10]
}

func sftpChroot(user string) string   { return sftpChroots + "/" + user }
func sftpMountDir(user string) string { return sftpChroot(user) + "/site" }
func sftpKeyFile(user string) string  { return sftpKeysDir + "/" + user }

// systemdEscapePath is systemd-escape --path for the characters these paths
// may have (a-z 0-9 / - .); anything else is refused by the caller's regex.
func systemdEscapePath(p string) string {
	p = strings.Trim(p, "/")
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '/':
			b.WriteByte('-')
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			b.WriteString(`\x` + hex.EncodeToString([]byte{c}))
		}
	}
	return b.String()
}

func sftpMountUnit(user string) string { return systemdEscapePath(sftpMountDir(user)) + ".mount" }

func userUnitMask(uid int) string { return unitsDir + "/user@" + strconv.Itoa(uid) + ".service" }

// sftpKey is one public key of an account. Public keys are not secret; the
// line is kept so the key file can be written again.
type sftpKey struct {
	Line        string `json:"line"`
	Type        string `json:"type"`
	Bits        int    `json:"bits,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
	Added       string `json:"added"`
}

type sftpAccount struct {
	Domain    string    `json:"domain"`
	Name      string    `json:"name"`
	User      string    `json:"user"`
	Keys      []sftpKey `json:"keys"`
	Updated   string    `json:"updated"`
	Suspended bool      `json:"suspended,omitempty"`
	// Start is where the account lands: "" the site's public/ folder, "data"
	// its data/ folder (a PHP site in release mode, whose code is read-only).
	Start string `json:"start,omitempty"`
}

// sftpDataDir is where an account of a PHP site in release mode lands.
const sftpDataDir = "/site/data"

// startDir is the folder the account lands in.
func (a sftpAccount) startDir() string {
	if a.Start == "data" {
		return sftpDataDir
	}
	return sftpStartDir
}

// forceCommand is the account's internal-sftp line.
func (a sftpAccount) forceCommand() string {
	return "internal-sftp -u 0027 -d " + a.startDir() + " -P symlink,hardlink"
}

type sftpState struct {
	Accounts []sftpAccount `json:"accounts"`
}

// check refuses an account the agent would not have written itself, so a
// changed state file cannot smuggle anything into sshd's configuration.
func (a sftpAccount) check() error {
	if validate.Domain(a.Domain) != nil || !sitePathRe.MatchString(webRoot+"/"+a.Domain) || !sftpNameRe.MatchString(a.Name) ||
		a.User != sftpUser(a.Domain, a.Name) || !sftpUserRe.MatchString(a.User) || len(a.Keys) == 0 || len(a.Keys) > maxSFTPKeys ||
		(a.Start != "" && a.Start != "data") {
		return errors.New("actions: a stored SFTP account is not valid")
	}
	for _, k := range a.Keys {
		if line, key, err := checkNewKey(k.Line); err != nil || line != k.Line || key.Fingerprint != k.Fingerprint {
			return errors.New("actions: a stored SFTP key is not valid")
		}
	}
	return nil
}

func loadSFTP(env *Env) (sftpState, error) {
	var st sftpState
	b, err := env.Files.ReadFile(sftpStatePath)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil || json.Unmarshal(b, &st) != nil {
		return st, &Error{Code: CodeFailed, Message: "the list of SFTP accounts could not be read"}
	}
	return st, nil
}

func saveSFTP(env *Env, st sftpState) error {
	sort.Slice(st.Accounts, func(i, j int) bool {
		a, b := st.Accounts[i], st.Accounts[j]
		return a.Domain < b.Domain || a.Domain == b.Domain && a.Name < b.Name
	})
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return env.Files.WriteAtomic(sftpStatePath, b, 0o600)
}

func (st sftpState) find(domain, name string) int {
	for i, a := range st.Accounts {
		if a.Domain == domain && a.Name == name {
			return i
		}
	}
	return -1
}

func (st sftpState) without(i int) sftpState {
	out := sftpState{Accounts: make([]sftpAccount, 0, len(st.Accounts))}
	out.Accounts = append(out.Accounts, st.Accounts[:i]...)
	out.Accounts = append(out.Accounts, st.Accounts[i+1:]...)
	return out
}

func (st sftpState) count(domain string) int {
	n := 0
	for _, a := range st.Accounts {
		if a.Domain == domain {
			n++
		}
	}
	return n
}

// sftpMu keeps two changes from writing sshd's file from different lists.
var sftpMu = make(chan struct{}, 1)

func lockSFTP(ctx context.Context) bool {
	select {
	case sftpMu <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}
func unlockSFTP() { <-sftpMu }

// ------------------------------------------------------------ rendering

// renderSFTPConf is the whole drop-in for a list of accounts, or "" when there
// are none. Every name in it matches a fixed pattern of hex digits; anything
// else is refused rather than written.
func renderSFTPConf(st sftpState) (string, error) {
	if len(st.Accounts) == 0 {
		return "", nil
	}
	list := append([]sftpAccount(nil), st.Accounts...)
	sort.Slice(list, func(i, j int) bool {
		return list[i].Domain < list[j].Domain || list[i].Domain == list[j].Domain && list[i].Name < list[j].Name
	})
	var b strings.Builder
	b.WriteString(sftpMarker)
	last := ""
	for _, a := range list {
		if err := a.check(); err != nil {
			return "", err
		}
		if a.Domain != last {
			last = a.Domain
			su := siteUser(a.Domain)
			if !siteUserRe.MatchString(su) {
				return "", errors.New("actions: unexpected site user")
			}
			// The site's own user never signs in: its folder is now reachable
			// over SFTP, and a key planted in it must not open a tunnel.
			b.WriteString("\nMatch User " + su + "\n")
			b.WriteString("\tAuthenticationMethods publickey\n\tAuthorizedKeysFile none\n\tAuthorizedKeysCommand none\n")
			b.WriteString("\tPasswordAuthentication no\n\tKbdInteractiveAuthentication no\n\tDisableForwarding yes\n\tPermitTTY no\n")
		}
		keys := sftpKeyFile(a.User)
		if a.Suspended {
			keys = "none"
		}
		b.WriteString("\nMatch User " + a.User + "\n")
		b.WriteString("\tChrootDirectory " + sftpChroot(a.User) + "\n")
		b.WriteString("\tForceCommand " + a.forceCommand() + "\n")
		b.WriteString("\tAuthenticationMethods publickey\n\tPubkeyAuthentication yes\n")
		b.WriteString("\tAuthorizedKeysFile " + keys + "\n\tAuthorizedKeysCommand none\n")
		b.WriteString("\tPasswordAuthentication no\n\tKbdInteractiveAuthentication no\n")
		b.WriteString("\tDisableForwarding yes\n\tAllowTcpForwarding no\n\tAllowStreamLocalForwarding no\n\tAllowAgentForwarding no\n")
		b.WriteString("\tX11Forwarding no\n\tPermitTunnel no\n\tPermitTTY no\n\tPermitUserRC no\n\tGatewayPorts no\n")
	}
	return b.String(), nil
}

// renderSFTPKeys is an account's key file: plain key lines, no options.
func renderSFTPKeys(a sftpAccount) (string, error) {
	if err := a.check(); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, k := range a.Keys {
		b.WriteString(k.Line + "\n")
	}
	return b.String(), nil
}

// sftpMountText is the mount unit that puts the site's folder into the
// account's chroot. /var/www belongs to root, so the site cannot swap its own
// folder for a link between the check and the mount.
func sftpMountText(a sftpAccount) (string, error) {
	what := webRoot + "/" + a.Domain
	if !sitePathRe.MatchString(what) || !sftpUserRe.MatchString(a.User) {
		return "", errors.New("actions: unexpected SFTP mount")
	}
	var b strings.Builder
	b.WriteString(unitMarker)
	b.WriteString("[Unit]\nDescription=JosJis SFTP folder of " + a.User + "\nRequiresMountsFor=" + webRoot + " " + sftpBase + "\n\n")
	b.WriteString("[Mount]\nWhat=" + what + "\nWhere=" + sftpMountDir(a.User) + "\nType=none\nOptions=bind,nosuid,nodev,noexec\nLazyUnmount=yes\n\n")
	b.WriteString("[Install]\nWantedBy=multi-user.target\n")
	return b.String(), nil
}

// ------------------------------------------------------------ sshd

// sshdIncludesDropins says whether the main configuration includes
// sshd_config.d/*.conf before any Match block of its own (after a Match line,
// an Include would only apply inside that block).
func sshdIncludesDropins(text string) bool {
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		kw, rest, _ := strings.Cut(strings.Replace(l, "=", " ", 1), " ")
		switch strings.ToLower(kw) {
		case "match":
			return false
		case "include":
			for _, f := range strings.Fields(rest) {
				if f == "/etc/ssh/sshd_config.d/*.conf" || f == "sshd_config.d/*.conf" {
					return true
				}
			}
		}
	}
	return false
}

// sshdReady refuses when the OpenSSH server is missing or its configuration
// would not read the drop-in.
func sshdReady(env *Env) (string, error) {
	b, err := env.Files.ReadFile(sshdConfigPath)
	if err != nil {
		return "", invalid("the OpenSSH server is not installed (there is no /etc/ssh/sshd_config)")
	}
	if !sshdIncludesDropins(string(b)) {
		return "", invalid("/etc/ssh/sshd_config does not include /etc/ssh/sshd_config.d/*.conf before its Match blocks, so SFTP accounts would not be locked in. Add the line \"Include /etc/ssh/sshd_config.d/*.conf\" at the top (Debian 12+ and Ubuntu 24.04 have it) and try again")
	}
	return string(b), nil
}

// sshdPort is the first Port line of the main configuration, or 22.
func sshdPort(text string) int {
	for _, l := range strings.Split(text, "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && strings.EqualFold(f[0], "port") && sshPortRe.MatchString(f[1]) {
			if n, _ := strconv.Atoi(f[1]); n > 0 && n < 65536 {
				return n
			}
		}
	}
	return 22
}

// sshdEffective reads what sshd would apply to one user (sshd -T -C).
func sshdEffective(ctx context.Context, env *Env, user string) (map[string]string, error) {
	out, err := rootRun(ctx, env, 30, sshdBin, "-T", "-f", sshdConfigPath, "-C", "user="+user+",host=localhost,addr=127.0.0.1")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		if k == "" {
			continue
		}
		if _, seen := m[k]; !seen {
			m[k] = v
		}
	}
	return m, nil
}

// checkEffective makes sure no other setting of sshd (an earlier Match all, a
// global ForceCommand) takes precedence over what Josjis wrote for its users.
func checkEffective(ctx context.Context, env *Env, st sftpState) ([]string, error) {
	var warn []string
	seenSite := map[string]bool{}
	bad := &Error{Code: CodeFailed, Message: "another sshd setting takes precedence over the SFTP settings, so the accounts would not be locked in; nothing was changed"}
	allow := false
	for _, a := range st.Accounts {
		want := map[string]string{
			"chrootdirectory": sftpChroot(a.User), "forcecommand": a.forceCommand(), "authorizedkeysfile": sftpKeyFile(a.User),
			"authenticationmethods": "publickey", "passwordauthentication": "no", "permittty": "no", "allowtcpforwarding": "no",
			"x11forwarding": "no", "permittunnel": "no",
		}
		if a.Suspended {
			want["authorizedkeysfile"] = "none"
		}
		got, err := sshdEffective(ctx, env, a.User)
		if err != nil {
			return nil, &Error{Code: CodeFailed, Message: "sshd could not show its settings for the SFTP accounts; nothing was changed"}
		}
		for k, v := range want {
			if got[k] != v {
				return nil, bad
			}
		}
		if _, ok := got["allowusers"]; ok {
			allow = true
		}
		if _, ok := got["allowgroups"]; ok {
			allow = true
		}
		if su := siteUser(a.Domain); !seenSite[su] {
			seenSite[su] = true
			got, err := sshdEffective(ctx, env, su)
			if err != nil {
				return nil, &Error{Code: CodeFailed, Message: "sshd could not show its settings for the SFTP accounts; nothing was changed"}
			}
			if got["authorizedkeysfile"] != "none" || got["passwordauthentication"] != "no" || got["authenticationmethods"] != "publickey" {
				return nil, bad
			}
		}
	}
	if allow {
		warn = append(warn, "sshd only lets in the users or groups named by AllowUsers or AllowGroups: add the SFTP login names there by hand, or they cannot sign in")
	}
	return warn, nil
}

// applySFTPConf makes /etc/ssh/sshd_config.d/josjis-sftp.conf match st. The
// new file is checked by sshd together with the main configuration before it
// replaces the old one, checked again in place, its effect on each user is
// verified, and only then is sshd reloaded. On any failure the previous file
// is put back byte for byte (or removed if there was none) and sshd keeps
// running with what it had.
func applySFTPConf(ctx context.Context, env *Env, st sftpState) ([]string, error) {
	text, err := renderSFTPConf(st)
	if err != nil {
		return nil, &Error{Code: CodeFailed, Message: "the stored SFTP accounts are not valid; nothing was changed"}
	}
	if _, err := sshdReady(env); err != nil {
		return nil, err
	}
	old, rerr := env.Files.ReadFile(sftpConfPath)
	had := rerr == nil
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return nil, &Error{Code: CodeFailed, Message: "the current SFTP settings of sshd could not be read"}
	}
	if (had && string(old) == text) || (!had && text == "") {
		return nil, nil
	}
	refused := &Error{Code: CodeFailed, Message: "sshd did not accept the new SFTP settings; nothing was changed"}
	// 1. The candidate, read after the whole current configuration, before anything changes.
	if text != "" {
		if err := env.Files.MkdirAll(opsStage, 0o700); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the SFTP settings could not be prepared"}
		}
		cand, test := opsStage+"/josjis-sftp.candidate", opsStage+"/sshd-sftp-test.conf"
		defer func() { _ = env.Files.Remove(cand); _ = env.Files.Remove(test) }()
		if env.Files.WriteAtomic(cand, []byte(text), 0o600) != nil ||
			env.Files.WriteAtomic(test, []byte("Include "+sshdConfigPath+"\nInclude "+cand+"\n"), 0o600) != nil {
			return nil, &Error{Code: CodeFailed, Message: "the SFTP settings could not be prepared"}
		}
		if _, err := rootRun(ctx, env, 30, sshdBin, "-t", "-f", test); err != nil {
			return nil, refused
		}
	}
	restore := func() {
		if had {
			_ = replaceFile(ctx, env, "josjis-sftp.conf", sftpConfPath, old, "0644")
		} else {
			_, _ = rootRun(ctx, env, 60, rmBin, "-f", "--", sftpConfPath)
		}
	}
	// 2. Put it in place (atomically), and check the real configuration again.
	if text == "" {
		if _, err := rootRun(ctx, env, 60, rmBin, "-f", "--", sftpConfPath); err != nil {
			return nil, &Error{Code: CodeFailed, Message: "the SFTP settings of sshd could not be removed"}
		}
	} else if err := replaceFile(ctx, env, "josjis-sftp.conf", sftpConfPath, []byte(text), "0644"); err != nil {
		restore()
		return nil, &Error{Code: CodeFailed, Message: "the SFTP settings of sshd could not be written; nothing was changed"}
	}
	if _, err := rootRun(ctx, env, 30, sshdBin, "-t", "-f", sshdConfigPath); err != nil {
		restore()
		return nil, refused
	}
	// 3. What sshd would really do for each user.
	warn, err := checkEffective(ctx, env, st)
	if err != nil {
		restore()
		return nil, err
	}
	// 4. Reload: running sessions, the operator's included, are kept.
	if _, err := env.Run.Run(ctx, systemctl, "try-reload-or-restart", "--", sshService); err != nil {
		restore()
		_, _ = env.Run.Run(ctx, systemctl, "try-reload-or-restart", "--", sshService)
		return nil, &Error{Code: CodeFailed, Message: "sshd could not be reloaded; the previous SFTP settings were put back"}
	}
	return warn, nil
}

// ------------------------------------------------------------ system pieces

func sftpRun(ctx context.Context, env *Env, bin string, args ...string) error {
	_, err := env.Run.Run(ctx, systemdRun, append([]string{"--quiet", "--pipe", "--wait", "--collect", bin}, args...)...)
	return err
}

// ensureSFTPUser creates the account's system user: the site's user ID (so
// files are the site's), the web server's group (so files it writes can be
// served, as PHP's are), the site's group as an extra one (so the read-only
// code mode's root:<site> files stay readable), no home, no shell and a
// password that matches nothing ("*", not locked, so key logins work with or
// without PAM). Returns whether it was created now.
func ensureSFTPUser(ctx context.Context, env *Env, user string, siteUID, siteGID, webGID int) (bool, error) {
	if !sftpUserRe.MatchString(user) {
		return false, errors.New("actions: bad SFTP user")
	}
	if uid, gid, err := lookupUser(env, user); err == nil {
		if uid != siteUID || gid != webGID {
			return false, invalid("the system user %s exists but does not belong to this site; remove it by hand", user)
		}
		return false, nil
	}
	if err := sftpRun(ctx, env, useraddBin, "--system", "--non-unique", "--uid", strconv.Itoa(siteUID), "--gid", strconv.Itoa(webGID),
		"--groups", strconv.Itoa(siteGID), "--no-create-home", "--home-dir", "/", "--shell", "/usr/sbin/nologin", "--password", "*", "--", user); err != nil {
		return false, &Error{Code: CodeFailed, Message: "the SFTP user could not be created"}
	}
	if uid, gid, err := lookupUser(env, user); err != nil || uid != siteUID || gid != webGID {
		_ = sftpRun(ctx, env, userdelBin, "--", user)
		return false, &Error{Code: CodeFailed, Message: "the SFTP user could not be created"}
	}
	return true, nil
}

// killSFTPSessions ends the open sessions of one account. The site's own
// processes share the user ID, so only sshd's processes of that login name
// are matched (euid of the site and a title naming the account).
func killSFTPSessions(ctx context.Context, env *Env, uid int, user string) {
	if !sftpUserRe.MatchString(user) {
		return
	}
	_ = sftpRun(ctx, env, pkillBin, "--signal", "KILL", "--euid", strconv.Itoa(uid), "--full", "^sshd(-session)?: "+user+"([@ ]|$)")
}

// maskUserManager keeps systemd from starting a user manager for the site's
// user ID when an SFTP session opens: PHP shares that ID and could otherwise
// ask that manager to run programs outside PHP's sandbox.
func maskUserManager(env *Env, uid int) (bool, error) {
	p := userUnitMask(uid)
	if t, err := env.Files.Readlink(p); err == nil && t == "/dev/null" {
		return false, nil
	}
	if env.Files.Exists(p) {
		return false, nil // someone else's file: leave it
	}
	return true, env.Files.Symlink("/dev/null", p)
}

func unmaskUserManager(env *Env, uid int) {
	p := userUnitMask(uid)
	if t, err := env.Files.Readlink(p); err == nil && t == "/dev/null" {
		_ = env.Files.Remove(p)
	}
}

func startSFTPMount(ctx context.Context, env *Env, a sftpAccount) error {
	unit, err := sftpMountText(a)
	if err != nil {
		return err
	}
	if err := env.Files.MkdirAll(sftpMountDir(a.User), 0o755); err != nil {
		return err
	}
	for _, d := range []string{sftpBase + "/chroot", sftpChroot(a.User), sftpMountDir(a.User)} {
		_ = env.Files.Chown(d, 0, 0)
	}
	if err := env.Files.WriteAtomic(unitsDir+"/"+sftpMountUnit(a.User), []byte(unit), 0o644); err != nil {
		return err
	}
	if _, err := env.Run.Run(ctx, systemctl, "daemon-reload"); err != nil {
		return err
	}
	_, err = env.Run.Run(ctx, systemctl, "enable", "--now", "--", sftpMountUnit(a.User))
	return err
}

// dropSFTPMount stops the mount and removes its unit and the (then empty)
// folders. Never a recursive delete: if the folder is still mounted or not
// empty, it stays, and that is reported.
func dropSFTPMount(ctx context.Context, env *Env, user string) []string {
	var notes []string
	unit := sftpMountUnit(user)
	_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", unit)
	_ = env.Files.Remove(unitsDir + "/" + unit)
	_, _ = env.Run.Run(ctx, systemctl, "daemon-reload")
	if env.Files.Remove(sftpMountDir(user)) != nil || env.Files.Remove(sftpChroot(user)) != nil {
		if env.Files.Exists(sftpMountDir(user)) {
			notes = append(notes, "the folder "+sftpChroot(user)+" could not be removed (still mounted?); it is harmless and can be removed after a restart")
		}
	}
	return notes
}

// restartSFTPMounts mounts a site's folder again for its accounts. A bind mount
// follows the folder it was made from: when /var/www/<domain> itself is
// swapped for another folder (a restore), the mounts keep showing the old one
// until they are restarted. Suspended accounts have no mount to restart.
func restartSFTPMounts(ctx context.Context, env *Env, domain string) {
	if !lockSFTP(ctx) {
		slog.Warn("sftp mounts not restarted: another SFTP change is running", "domain", domain)
		return
	}
	defer unlockSFTP()
	st, err := loadSFTP(env)
	if err != nil {
		return
	}
	for _, a := range st.Accounts {
		if a.Domain != domain || a.Suspended || !sftpUserRe.MatchString(a.User) {
			continue
		}
		if _, err := env.Run.Run(ctx, systemctl, "restart", "--", sftpMountUnit(a.User)); err != nil {
			slog.Warn("sftp mount not restarted", "user", a.User, "err", err)
		}
	}
}

func writeSFTPKeys(env *Env, a sftpAccount) error {
	text, err := renderSFTPKeys(a)
	if err != nil {
		return err
	}
	if err := env.Files.MkdirAll(sftpKeysDir, 0o755); err != nil {
		return err
	}
	_ = env.Files.Chown(sftpKeysDir, 0, 0)
	// sshd reads the file as the user, so it is world-readable; public keys are not secret.
	return env.Files.WriteAtomic(sftpKeyFile(a.User), []byte(text), 0o644)
}

// sftpSiteIDs are the user IDs an account needs.
func sftpSiteIDs(ctx context.Context, env *Env, domain string) (siteUID, siteGID, webGID int, err error) {
	ws, err := activeServer(ctx, env)
	if err != nil {
		return 0, 0, 0, err
	}
	siteUID, siteGID, err = lookupUser(env, siteUser(domain))
	if err != nil || siteUID <= 0 {
		return 0, 0, 0, invalid("the site has no user yet")
	}
	_, webGID, err = lookupUser(env, ws.User())
	if err != nil {
		return 0, 0, 0, &Error{Code: CodeFailed, Message: "the web server's account could not be found"}
	}
	return siteUID, siteGID, webGID, nil
}

// createSFTP makes a new account. Every step taken is undone if a later one
// fails, so a failure leaves nothing behind.
func createSFTP(ctx context.Context, env *Env, st sftpState, a sftpAccount) ([]string, error) {
	var undo []func()
	rollback := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	siteUID, siteGID, webGID, err := sftpSiteIDs(ctx, env, a.Domain)
	if err != nil {
		return nil, err
	}
	// The site's folder is a real folder in root's /var/www, never a link.
	root := webRoot + "/" + a.Domain
	if !sitePathRe.MatchString(root) || !env.Files.Exists(root) {
		return nil, invalid("the site has no folder yet")
	}
	if _, err := env.Files.Readlink(root); err == nil {
		return nil, invalid("the site's folder is a link; SFTP needs a real folder")
	}
	made, err := ensureSFTPUser(ctx, env, a.User, siteUID, siteGID, webGID)
	if err != nil {
		return nil, err
	}
	if made {
		undo = append(undo, func() { _ = sftpRun(ctx, env, userdelBin, "--", a.User) })
	}
	fail := func(msg string) ([]string, error) {
		rollback()
		return nil, &Error{Code: CodeFailed, Message: msg}
	}
	if err := writeSFTPKeys(env, a); err != nil {
		return fail("the account's keys could not be written")
	}
	undo = append(undo, func() { _ = env.Files.Remove(sftpKeyFile(a.User)) })
	if st.count(a.Domain) == 0 {
		masked, err := maskUserManager(env, siteUID)
		if err != nil {
			return fail("the account could not be prepared")
		}
		if masked {
			undo = append(undo, func() { unmaskUserManager(env, siteUID) })
		}
	}
	undo = append(undo, func() { _ = dropSFTPMount(ctx, env, a.User) })
	if err := startSFTPMount(ctx, env, a); err != nil {
		return fail("the site's folder could not be mounted for the account")
	}
	next := sftpState{Accounts: append(append([]sftpAccount(nil), st.Accounts...), a)}
	warn, err := applySFTPConf(ctx, env, next)
	if err != nil {
		rollback()
		return nil, err
	}
	if err := saveSFTP(env, next); err != nil {
		_, _ = applySFTPConf(ctx, env, st)
		return fail("the list of SFTP accounts could not be saved; nothing was changed")
	}
	return warn, nil
}

// deleteSFTP removes one account: first its keys and sessions (so it can no
// longer do anything), then its sshd block, its folder and its user.
func deleteSFTP(ctx context.Context, env *Env, st sftpState, i int) (sftpState, []string, error) {
	a := st.Accounts[i]
	if !sftpUserRe.MatchString(a.User) {
		return st, nil, &Error{Code: CodeFailed, Message: "the stored account is not valid"}
	}
	_ = env.Files.Remove(sftpKeyFile(a.User))
	uid, _, uerr := lookupUser(env, a.User)
	if uerr == nil {
		killSFTPSessions(ctx, env, uid, a.User)
	}
	next := st.without(i)
	warn, err := applySFTPConf(ctx, env, next)
	if err != nil {
		if !a.Suspended {
			_ = writeSFTPKeys(env, a)
		}
		return st, nil, err
	}
	notes := append(warn, dropSFTPMount(ctx, env, a.User)...)
	if uerr == nil {
		if err := sftpRun(ctx, env, userdelBin, "--", a.User); err != nil {
			notes = append(notes, "the system user "+a.User+" could not be removed; remove it with userdel")
		}
	}
	if next.count(a.Domain) == 0 {
		if suid, _, err := lookupUser(env, siteUser(a.Domain)); err == nil && suid > 0 {
			unmaskUserManager(env, suid)
		}
	}
	if err := saveSFTP(env, next); err != nil {
		return st, nil, &Error{Code: CodeFailed, Message: "the list of SFTP accounts could not be saved"}
	}
	return next, notes, nil
}

// ------------------------------------------------------------ site lifecycle

// removeSFTP deletes every account of a site that is being removed.
func removeSFTP(ctx context.Context, env *Env, domain string) {
	if !lockSFTP(ctx) {
		return
	}
	defer unlockSFTP()
	st, err := loadSFTP(env)
	if err != nil {
		return
	}
	for i := len(st.Accounts) - 1; i >= 0; i-- {
		if st.Accounts[i].Domain != domain {
			continue
		}
		if next, _, err := deleteSFTP(ctx, env, st, i); err == nil {
			st = next
		} else {
			// sshd refused the smaller file: the account cannot sign in
			// anyway (its keys are gone), but its folder must not stay mounted.
			_ = env.Files.Remove(sftpKeyFile(st.Accounts[i].User))
			_ = dropSFTPMount(ctx, env, st.Accounts[i].User)
			// The entry goes anyway: a site created again with this domain must
			// not inherit accounts whose keys, sessions and mount are gone. The
			// next change of sshd's file is written from the shorter list.
			st = st.without(i)
			_ = saveSFTP(env, st)
		}
	}
}

// suspendSFTP blocks or allows again the logins of a site's accounts, for
// when the site is isolated or brought back. Blocking removes the key files
// first, so even if sshd could not be reloaded nobody can sign in; then the
// sessions end and the folder mounts stop.
func suspendSFTP(ctx context.Context, env *Env, domain string, on bool) error {
	if !lockSFTP(ctx) {
		return &Error{Code: CodeTimeout, Message: "another SFTP change is running"}
	}
	defer unlockSFTP()
	st, err := loadSFTP(env)
	if err != nil {
		return err
	}
	changed := false
	for i, a := range st.Accounts {
		if a.Domain != domain || a.Suspended == on {
			continue
		}
		st.Accounts[i].Suspended = on
		changed = true
		if on {
			_ = env.Files.Remove(sftpKeyFile(a.User))
			if uid, _, err := lookupUser(env, a.User); err == nil {
				killSFTPSessions(ctx, env, uid, a.User)
			}
			_, _ = env.Run.Run(ctx, systemctl, "disable", "--now", "--", sftpMountUnit(a.User))
		}
	}
	if !changed {
		return nil
	}
	if err := saveSFTP(env, st); err != nil {
		return &Error{Code: CodeFailed, Message: "the list of SFTP accounts could not be saved"}
	}
	var firstErr error
	if !on {
		for _, a := range st.Accounts {
			if a.Domain != domain {
				continue
			}
			if err := startSFTPMount(ctx, env, a); err != nil && firstErr == nil {
				firstErr = &Error{Code: CodeFailed, Message: "a folder of the SFTP accounts could not be mounted again"}
			}
		}
	}
	if _, err := applySFTPConf(ctx, env, st); err != nil && firstErr == nil {
		firstErr = err
	}
	if !on && firstErr == nil {
		for _, a := range st.Accounts {
			if a.Domain == domain {
				if err := writeSFTPKeys(env, a); err != nil && firstErr == nil {
					firstErr = &Error{Code: CodeFailed, Message: "the keys of the SFTP accounts could not be written again"}
				}
			}
		}
	}
	return firstErr
}

// ------------------------------------------------------------ actions

// sftpSite finds a site that can have SFTP accounts.
func sftpSite(env *Env, domain string) (Site, error) {
	sitesMu.Lock()
	defer sitesMu.Unlock()
	return sftpSiteIn(env, domain)
}

// sftpSiteIn reads the site list without the lock (the file is replaced
// atomically), for use while the SFTP lock is held.
func sftpSiteIn(env *Env, domain string) (Site, error) {
	list, err := loadSites(env)
	if err != nil {
		return Site{}, &Error{Code: CodeFailed, Message: "the site list could not be read"}
	}
	for _, s := range list {
		if s.Domain != domain {
			continue
		}
		switch s.Kind {
		case "php":
			return s, nil
		case "static":
			return Site{}, invalid("SFTP accounts are for PHP sites: a static site's files belong to root and change through deployments")
		}
		return Site{}, invalid("SFTP accounts are for PHP sites")
	}
	return Site{}, invalid("no such site")
}

type sftpDomainParams struct {
	Domain string `json:"domain"`
}

type sftpSaveParams struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Add    string `json:"add,omitempty"`
	Remove string `json:"remove,omitempty"`
}

type sftpDeleteParams struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
}

func sftpTarget(raw json.RawMessage) string {
	var p struct {
		Domain string `json:"domain"`
		Name   string `json:"name"`
	}
	if json.Unmarshal(raw, &p) != nil || validate.Domain(p.Domain) != nil {
		return "invalid"
	}
	if p.Name == "" {
		return p.Domain
	}
	if !sftpNameRe.MatchString(p.Name) {
		return p.Domain + "/invalid"
	}
	return p.Domain + "/" + p.Name
}

// SFTPAccountView is what the panel sees of an account.
type SFTPAccountView struct {
	Name      string   `json:"name"`
	User      string   `json:"user"`
	Keys      []SSHKey `json:"keys"`
	Updated   string   `json:"updated"`
	Suspended bool     `json:"suspended"`
}

// SFTPList lists a site's accounts.
var SFTPList = &Def{
	Name: "sftp.list", MinRole: RoleOperator, Timeout: 30 * time.Second, Target: sftpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p sftpDomainParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		s, err := sftpSite(env, p.Domain)
		if err != nil {
			return nil, err
		}
		st, err := loadSFTP(env)
		if err != nil {
			return nil, err
		}
		out := []SFTPAccountView{}
		for _, a := range st.Accounts {
			if a.Domain != p.Domain {
				continue
			}
			v := SFTPAccountView{Name: a.Name, User: a.User, Updated: a.Updated, Suspended: a.Suspended, Keys: []SSHKey{}}
			for _, k := range a.Keys {
				v.Keys = append(v.Keys, SSHKey{Type: k.Type, Bits: k.Bits, Fingerprint: k.Fingerprint, Comment: k.Comment})
			}
			out = append(out, v)
		}
		start := sftpStartDir
		if s.Kind == "php" && s.Releases {
			start = sftpDataDir
		}
		res := map[string]any{"domain": p.Domain, "accounts": out, "max": maxSFTPSite, "max_keys": maxSFTPKeys, "path": start,
			"isolated": s.Isolated, "readonly_code": s.ReadOnlyCode}
		if text, err := sshdReady(env); err == nil {
			res["port"] = sshdPort(text)
			res["ready"] = true
		} else {
			res["ready"] = false
			res["problem"] = err.(*Error).Message
		}
		return res, nil
	},
}

// SFTPSave creates an account with its first key, or adds or removes a key.
var SFTPSave = &Def{
	Name: "sftp.save", MinRole: RoleAdmin, Sensitive: true, Timeout: 5 * time.Minute, Target: sftpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p sftpSaveParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if !sftpNameRe.MatchString(p.Name) {
			return nil, invalid("the name must be 2 to 24 lower-case letters, digits or dashes, starting with a letter")
		}
		if (p.Add == "") == (p.Remove == "") {
			return nil, invalid("give one key to add or one fingerprint to remove")
		}
		var line string
		var key SSHKey
		if p.Add != "" {
			var err error
			if line, key, err = checkNewKey(p.Add); err != nil {
				return nil, err
			}
		} else if !fpRe.MatchString(p.Remove) {
			return nil, invalid("unknown key")
		}
		if _, err := sftpSite(env, p.Domain); err != nil {
			return nil, err
		}
		if !lockSFTP(ctx) {
			return nil, &Error{Code: CodeTimeout, Message: "another SFTP change is running"}
		}
		defer unlockSFTP()
		// Read again under the SFTP lock: an isolation that finished meanwhile wins.
		s, err := sftpSiteIn(env, p.Domain)
		if err != nil {
			return nil, err
		}
		st, err := loadSFTP(env)
		if err != nil {
			return nil, err
		}
		now := env.now().UTC().Format(time.RFC3339)
		i := st.find(p.Domain, p.Name)
		if i < 0 {
			if p.Remove != "" {
				return nil, invalid("no such account")
			}
			if s.Isolated {
				return nil, invalid("the site is isolated; bring it back before adding SFTP accounts")
			}
			if st.count(p.Domain) >= maxSFTPSite {
				return nil, invalid("a site can have at most %d SFTP accounts", maxSFTPSite)
			}
			if len(st.Accounts) >= maxSFTPAll {
				return nil, invalid("this server has the most SFTP accounts it can have (%d)", maxSFTPAll)
			}
			a := sftpAccount{Domain: p.Domain, Name: p.Name, User: sftpUser(p.Domain, p.Name), Updated: now,
				Keys: []sftpKey{{Line: line, Type: key.Type, Bits: key.Bits, Fingerprint: key.Fingerprint, Comment: key.Comment, Added: now}}}
			if s.Kind == "php" && s.Releases {
				a.Start = "data" // the code is read-only; the site's data is what changes
			}
			for _, o := range st.Accounts {
				if o.User == a.User {
					return nil, invalid("choose another name")
				}
			}
			warn, err := createSFTP(ctx, env, st, a)
			if err != nil {
				return nil, err
			}
			return map[string]any{"domain": p.Domain, "name": p.Name, "user": a.User, "result": "created", "added": key, "warnings": nonNil(warn)}, nil
		}
		a := st.Accounts[i]
		old := a
		a.Keys = append([]sftpKey(nil), a.Keys...)
		if p.Add != "" {
			if s.Isolated || a.Suspended {
				return nil, invalid("the site is isolated; bring it back before adding keys")
			}
			for _, k := range a.Keys {
				if k.Fingerprint == key.Fingerprint {
					return nil, invalid("that key is already there")
				}
			}
			if len(a.Keys) >= maxSFTPKeys {
				return nil, invalid("an account can have at most %d keys; remove one first", maxSFTPKeys)
			}
			a.Keys = append(a.Keys, sftpKey{Line: line, Type: key.Type, Bits: key.Bits, Fingerprint: key.Fingerprint, Comment: key.Comment, Added: now})
		} else {
			keep := a.Keys[:0]
			for _, k := range a.Keys {
				if k.Fingerprint != p.Remove {
					keep = append(keep, k)
				}
			}
			if len(keep) == len(a.Keys) {
				return nil, invalid("unknown key")
			}
			if len(keep) == 0 {
				return nil, invalid("this is the account's last key; delete the account instead")
			}
			a.Keys = keep
		}
		a.Updated = now
		if !a.Suspended {
			if err := writeSFTPKeys(env, a); err != nil {
				return nil, &Error{Code: CodeFailed, Message: "the account's keys could not be written"}
			}
		}
		st.Accounts[i] = a
		if err := saveSFTP(env, st); err != nil {
			if !old.Suspended {
				_ = writeSFTPKeys(env, old)
			}
			return nil, &Error{Code: CodeFailed, Message: "the list of SFTP accounts could not be saved; nothing was changed"}
		}
		res := map[string]any{"domain": p.Domain, "name": p.Name, "user": a.User, "keys": len(a.Keys)}
		if p.Add != "" {
			res["result"], res["added"] = "added", key
		} else {
			res["result"], res["removed"] = "removed", p.Remove
		}
		return res, nil
	},
}

// SFTPDelete deletes an account. The site's files are not touched.
var SFTPDelete = &Def{
	Name: "sftp.delete", MinRole: RoleAdmin, Sensitive: true, Timeout: 5 * time.Minute, Target: sftpTarget,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p sftpDeleteParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if validate.Domain(p.Domain) != nil {
			return nil, invalid("the domain is not valid")
		}
		if !sftpNameRe.MatchString(p.Name) {
			return nil, invalid("no such account")
		}
		if !lockSFTP(ctx) {
			return nil, &Error{Code: CodeTimeout, Message: "another SFTP change is running"}
		}
		defer unlockSFTP()
		st, err := loadSFTP(env)
		if err != nil {
			return nil, err
		}
		i := st.find(p.Domain, p.Name)
		if i < 0 {
			return nil, invalid("no such account")
		}
		_, notes, err := deleteSFTP(ctx, env, st, i)
		if err != nil {
			return nil, err
		}
		return map[string]any{"domain": p.Domain, "name": p.Name, "result": "deleted", "warnings": nonNil(notes)}, nil
	},
}
