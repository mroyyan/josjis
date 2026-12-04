package actions

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"os/user"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSH keys of the one login account. The installer makes no account of its
// own, so the account is the first ordinary user (UID 1000 in /etc/passwd),
// the one a Debian or Ubuntu installer or cloud image creates and gives sudo.
// The agent's sandbox cannot see /home, and it should not reach into a user's
// folder as root anyway: every read and write runs as that user, in a
// throwaway unit, so a link planted in the folder can only ever lead to files
// the user could change already. Lines Josjis did not write (keys with
// options, comments) are kept exactly as they are.

func init() {
	RegisterDefs(SSHKeysList, SSHKeysAdd, SSHKeysRemove)
	for k, v := range map[string]permissionInfo{
		"ssh.keys.list":   {EffectRead, "Lists the SSH public keys that may sign in to the server's login account (the user with UID 1000)."},
		"ssh.keys.add":    {EffectChange, "Adds one SSH public key (Ed25519, ECDSA or RSA of 3072 bits or more, without options) to the login account's authorized_keys, written as that user. Needs a one-time approval made on the server (`sudo josjis ssh-keys allow`), which the panel cannot give."},
		"ssh.keys.remove": {EffectChange, "Removes one SSH public key from the login account's authorized_keys; the last key only with an explicit confirmation. Needs the same one-time approval made on the server."},
	} {
		permissionDocs[k] = v
	}
}

const (
	loginUID      = "1000"
	maxSSHKeys    = 20
	maxKeyText    = 8 * 1024
	catBin        = "/usr/bin/cat"
	teeBin        = "/usr/bin/tee"
	testBin       = "/usr/bin/test"
	authKeysLimit = 48 * 1024 // well under what a command's output may be, so a read is never cut short
)

var (
	unixUserRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	homeRe     = regexp.MustCompile(`^/home/[a-z_][a-z0-9_.-]{0,63}$`)
	commentRe  = regexp.MustCompile(`[^A-Za-z0-9 @._+-]`)
	fpRe       = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
)

type loginAccount struct {
	Name, Home string
}

// lookupLoginUser finds the user with UID 1000 (os/user reads /etc/passwd
// itself; the agent's file reader is deliberately not allowed to). Tests replace it.
var lookupLoginUser = func() (name, home, gid string, err error) {
	u, err := user.LookupId(loginUID)
	if err != nil {
		return "", "", "", err
	}
	return u.Username, u.HomeDir, u.Gid, nil
}

// findLoginAccount finds the account whose keys are managed.
func findLoginAccount(env *Env) (loginAccount, error) {
	name, home, gid, err := lookupLoginUser()
	if err != nil {
		return loginAccount{}, invalid("this server has no login account with UID 1000; manage SSH keys by hand")
	}
	if !unixUserRe.MatchString(name) || !homeRe.MatchString(home) || strings.Contains(home, "..") || gid != loginUID {
		return loginAccount{}, invalid("the login account has an unusual name, group or home folder; manage its keys by hand")
	}
	return loginAccount{Name: name, Home: home}, nil
}

// asUser runs a fixed program as the login account in a throwaway unit.
func asUser(ctx context.Context, env *Env, a loginAccount, input []byte, bin string, args ...string) ([]byte, error) {
	argv := append([]string{"--quiet", "--pipe", "--wait", "--collect", "--uid=" + a.Name, "--gid=" + loginUID, "--property=PrivateTmp=yes", "--property=UMask=0077", "--property=TimeoutStartSec=30", bin}, args...)
	if input == nil {
		return env.Run.Run(ctx, systemdRun, argv...)
	}
	ir, ok := env.Run.(InputRunner)
	if !ok {
		return nil, errors.New("actions: the runner cannot pass input")
	}
	return ir.RunInput(ctx, systemdRun, input, argv...)
}

func authKeysPath(a loginAccount) string { return a.Home + "/.ssh/authorized_keys" }

// readAuthKeys returns the file, or "" when there is none.
func readAuthKeys(ctx context.Context, env *Env, a loginAccount) (string, error) {
	p := authKeysPath(a)
	out, err := asUser(ctx, env, a, nil, catBin, "--", p)
	if err != nil {
		if _, terr := asUser(ctx, env, a, nil, testBin, "-e", p); terr != nil {
			return "", nil // no file yet
		}
		return "", &Error{Code: CodeFailed, Message: "authorized_keys could not be read"}
	}
	if len(out) > authKeysLimit {
		return "", invalid("authorized_keys is larger than Josjis edits; manage it by hand")
	}
	return string(out), nil
}

// SSHKey describes one key line.
type SSHKey struct {
	Type        string `json:"type"`
	Bits        int    `json:"bits,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment,omitempty"`
	Options     bool   `json:"options,omitempty"`
}

func keyBits(k ssh.PublicKey) int {
	if ck, ok := k.(ssh.CryptoPublicKey); ok {
		if r, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok {
			return r.N.BitLen()
		}
	}
	switch k.Type() {
	case ssh.KeyAlgoED25519:
		return 256
	case ssh.KeyAlgoECDSA256:
		return 256
	case ssh.KeyAlgoECDSA384:
		return 384
	case ssh.KeyAlgoECDSA521:
		return 521
	}
	return 0
}

func cleanComment(c string) string {
	c = commentRe.ReplaceAllString(c, "")
	c = strings.TrimSpace(c)
	if len(c) > 64 {
		c = c[:64]
	}
	return c
}

// parseAuthKeys reads every key line; lines it cannot parse are not keys
// (comments, blank lines) or are someone else's business, and are kept.
func parseAuthKeys(text string) []SSHKey {
	var out []SSHKey
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, comment, opts, _, err := ssh.ParseAuthorizedKey([]byte(t))
		if err != nil {
			continue
		}
		out = append(out, SSHKey{Type: k.Type(), Bits: keyBits(k), Fingerprint: ssh.FingerprintSHA256(k), Comment: cleanComment(comment), Options: len(opts) > 0})
	}
	return out
}

// checkNewKey accepts exactly one public key line without options, of an
// allowed type and size, and returns the line Josjis writes for it.
func checkNewKey(text string) (string, SSHKey, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > maxKeyText || strings.ContainsAny(text, "\r\n\x00") {
		return "", SSHKey{}, invalid("paste one public key on one line")
	}
	k, comment, opts, rest, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil {
		return "", SSHKey{}, invalid("that is not an SSH public key")
	}
	if len(opts) > 0 {
		return "", SSHKey{}, invalid("keys with options (command=, from= and so on) are not accepted here")
	}
	if len(rest) > 0 {
		return "", SSHKey{}, invalid("paste one public key on one line")
	}
	bits := keyBits(k)
	switch k.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
	case ssh.KeyAlgoRSA:
		if bits < 3072 {
			return "", SSHKey{}, invalid("RSA keys must have at least 3072 bits; this one has %d", bits)
		}
	default:
		return "", SSHKey{}, invalid("only Ed25519, ECDSA and RSA keys are accepted")
	}
	c := cleanComment(comment)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	if c != "" {
		line += " " + c
	}
	return line, SSHKey{Type: k.Type(), Bits: bits, Fingerprint: ssh.FingerprintSHA256(k), Comment: c}, nil
}

// withoutKey drops every line of the key with this fingerprint and reports how many.
func withoutKey(text, fp string) (string, int) {
	lines := strings.SplitAfter(text, "\n")
	var b strings.Builder
	n := 0
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") {
			if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(t)); err == nil && ssh.FingerprintSHA256(k) == fp {
				n++
				continue
			}
		}
		b.WriteString(l)
	}
	return b.String(), n
}

// writeAuthKeys replaces the file as the user: written next to it, made 0600
// and renamed over it, after the .ssh folder exists with mode 0700.
func writeAuthKeys(ctx context.Context, env *Env, a loginAccount, text string) error {
	dir := a.Home + "/.ssh"
	tmp := dir + "/authorized_keys.josjis-new"
	fail := &Error{Code: CodeFailed, Message: "authorized_keys could not be written"}
	if _, err := asUser(ctx, env, a, nil, installBin, "-d", "-m", "0700", "--", dir); err != nil {
		return fail
	}
	if _, err := asUser(ctx, env, a, []byte(text), teeBin, "--", tmp); err != nil {
		_, _ = asUser(ctx, env, a, nil, rmBin, "-f", "--", tmp)
		return fail
	}
	if _, err := asUser(ctx, env, a, nil, chmodBin, "0600", "--", tmp); err != nil {
		_, _ = asUser(ctx, env, a, nil, rmBin, "-f", "--", tmp)
		return fail
	}
	if _, err := asUser(ctx, env, a, nil, mvBin, "-f", "-T", "--", tmp, authKeysPath(a)); err != nil {
		_, _ = asUser(ctx, env, a, nil, rmBin, "-f", "--", tmp)
		return fail
	}
	return nil
}

// sshKeysMu keeps two changes from reading the same old file.
var sshKeysMu = make(chan struct{}, 1)

func lockSSHKeys(ctx context.Context) bool {
	select {
	case sshKeysMu <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}
func unlockSSHKeys() { <-sshKeysMu }

// SSHKeysList lists the keys.
var SSHKeysList = &Def{
	Name: "ssh.keys.list", MinRole: RoleOperator, Timeout: time.Minute,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var none struct{}
		if err := Decode(raw, &none); err != nil {
			return nil, err
		}
		a, err := findLoginAccount(env)
		if err != nil {
			return nil, err
		}
		text, err := readAuthKeys(ctx, env, a)
		if err != nil {
			return nil, err
		}
		keys := parseAuthKeys(text)
		if keys == nil {
			keys = []SSHKey{}
		}
		return map[string]any{"account": a.Name, "keys": keys, "max": maxSSHKeys}, nil
	},
}

type sshAddParams struct {
	Key string `json:"key"`
}

// SSHKeysAdd adds a key.
var SSHKeysAdd = &Def{
	Name: "ssh.keys.add", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute,
	Target: func(raw json.RawMessage) string {
		var p sshAddParams
		if json.Unmarshal(raw, &p) != nil {
			return "invalid"
		}
		if _, k, err := checkNewKey(p.Key); err == nil {
			return k.Fingerprint
		}
		return "invalid"
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p sshAddParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		line, key, err := checkNewKey(p.Key)
		if err != nil {
			return nil, err
		}
		a, err := findLoginAccount(env)
		if err != nil {
			return nil, err
		}
		if !lockSSHKeys(ctx) {
			return nil, &Error{Code: CodeTimeout, Message: "another change to the keys is running"}
		}
		defer unlockSSHKeys()
		text, err := readAuthKeys(ctx, env, a)
		if err != nil {
			return nil, err
		}
		have := parseAuthKeys(text)
		for _, k := range have {
			if k.Fingerprint == key.Fingerprint {
				return nil, invalid("that key is already there")
			}
		}
		if len(have) >= maxSSHKeys {
			return nil, invalid("there are already %d keys; remove one first", maxSSHKeys)
		}
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if err := consumeSSHApproval(env.now()); err != nil {
			return nil, err
		}
		if err := writeAuthKeys(ctx, env, a, text+line+"\n"); err != nil {
			return nil, err
		}
		return map[string]any{"account": a.Name, "added": key}, nil
	},
}

type sshRemoveParams struct {
	Fingerprint string `json:"fingerprint"`
	ConfirmLast bool   `json:"confirm_last,omitempty"`
}

// SSHKeysRemove removes a key. The last one needs confirm_last, so nobody
// locks themselves out of the server by accident.
var SSHKeysRemove = &Def{
	Name: "ssh.keys.remove", MinRole: RoleAdmin, Sensitive: true, Timeout: 2 * time.Minute,
	Target: func(raw json.RawMessage) string {
		var p sshRemoveParams
		if json.Unmarshal(raw, &p) != nil || !fpRe.MatchString(p.Fingerprint) {
			return "invalid"
		}
		return p.Fingerprint
	},
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) (any, error) {
		var p sshRemoveParams
		if err := Decode(raw, &p); err != nil {
			return nil, err
		}
		if !fpRe.MatchString(p.Fingerprint) {
			return nil, invalid("unknown key")
		}
		a, err := findLoginAccount(env)
		if err != nil {
			return nil, err
		}
		if !lockSSHKeys(ctx) {
			return nil, &Error{Code: CodeTimeout, Message: "another change to the keys is running"}
		}
		defer unlockSSHKeys()
		text, err := readAuthKeys(ctx, env, a)
		if err != nil {
			return nil, err
		}
		next, n := withoutKey(text, p.Fingerprint)
		if n == 0 {
			return nil, invalid("unknown key")
		}
		if len(parseAuthKeys(next)) == 0 && !p.ConfirmLast {
			return nil, invalid("this is the last key: without it nobody can sign in with a key. Confirm to remove it anyway")
		}
		if err := consumeSSHApproval(env.now()); err != nil {
			return nil, err
		}
		if err := writeAuthKeys(ctx, env, a, next); err != nil {
			return nil, err
		}
		return map[string]any{"account": a.Name, "removed": p.Fingerprint, "left": len(parseAuthKeys(next))}, nil
	},
}
