// Package validate holds strict validators for every value that crosses a
// trust boundary. Nothing here ever "cleans" input: a value is either valid
// as written or it is rejected.
package validate

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalid = errors.New("invalid value")

	labelRe      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	usernameRe   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	identifierRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	appUserRe    = regexp.MustCompile(`^[a-z][a-z0-9]{0,30}$`)
)

// reservedUsers are never allowed as site or database users.
var reservedUsers = map[string]bool{
	"root": true, "daemon": true, "bin": true, "sys": true, "sync": true,
	"nobody": true, "www-data": true, "postgres": true, "mysql": true,
	"redis": true, "admin": true, "sshd": true, "josjis": true,
	"josjis-agent": true, "systemd-network": true, "messagebus": true,
}

func fail(what string, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrInvalid, what, why)
}

// Domain validates a fully qualified domain name. It must be lower case,
// ASCII (use punycode for IDN), have at least two labels and must not be an
// IP address. Wildcards are rejected on purpose.
func Domain(s string) error {
	if s == "" || len(s) > 253 {
		return fail("domain", "length")
	}
	if strings.ToLower(s) != s {
		return fail("domain", "must be lower case")
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return fail("domain", "IP addresses are not domains")
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return fail("domain", "needs at least two labels")
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return fail("domain", "bad label")
		}
	}
	// A numeric-only TLD is never valid and is a common trick to smuggle IPs.
	last := labels[len(labels)-1]
	allDigits := true
	for _, r := range last {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return fail("domain", "numeric top-level label")
	}
	return nil
}

// Port validates a TCP/UDP port number. Port 0 is invalid.
func Port(n int) error {
	if n < 1 || n > 65535 {
		return fail("port", "out of range")
	}
	return nil
}

// UnprivilegedPort additionally rejects ports below 1024.
func UnprivilegedPort(n int) error {
	if err := Port(n); err != nil {
		return err
	}
	if n < 1024 {
		return fail("port", "privileged port")
	}
	return nil
}

var artifactActorRe = regexp.MustCompile(`^artifact key [A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

// AgentActor validates the name the panel gives the agent as the one asking: a panel account name,
// or "artifact key NAME" for an automatic activation started by a CI upload (key names may hold
// capitals and spaces). It is only ever written to the audit log.
func AgentActor(s string) error {
	if artifactActorRe.MatchString(s) {
		return nil
	}
	return PanelUsername(s)
}

// PanelUsername validates a panel account name.
func PanelUsername(s string) error {
	if len(s) < 3 || len(s) > 32 {
		return fail("username", "length must be 3 to 32")
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !ok {
			return fail("username", "allowed characters are a-z 0-9 . _ -")
		}
	}
	return nil
}

// SystemUser validates the name of a Linux user the panel may create for a
// site. Reserved names are refused.
func SystemUser(s string) error {
	if !usernameRe.MatchString(s) {
		return fail("system user", "format")
	}
	if reservedUsers[s] {
		return fail("system user", "reserved name")
	}
	return nil
}

// AppUser validates a short lower case app/site user (letters and digits).
func AppUser(s string) error {
	if !appUserRe.MatchString(s) {
		return fail("app user", "format")
	}
	if reservedUsers[s] {
		return fail("app user", "reserved name")
	}
	return nil
}

// Identifier validates a database or role name. It is deliberately narrow so
// that it is safe even when a driver offers no placeholder for identifiers.
func Identifier(s string) error {
	if !identifierRe.MatchString(s) {
		return fail("identifier", "format")
	}
	return nil
}

// RelPath validates a relative path that must stay inside a base directory.
// It rejects absolute paths, parent references, NUL bytes, backslashes and
// non-canonical forms. It does not touch the file system.
func RelPath(rel string) error {
	if rel == "" || len(rel) > 1024 {
		return fail("path", "length")
	}
	if !utf8.ValidString(rel) {
		return fail("path", "not utf-8")
	}
	if strings.ContainsAny(rel, "\x00\\") {
		return fail("path", "forbidden character")
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f {
			return fail("path", "control character")
		}
	}
	if filepath.IsAbs(rel) {
		return fail("path", "absolute")
	}
	// Any ".." is refused, even inside a longer name, so no path can be read as a parent reference.
	if strings.Contains(rel, "..") {
		return fail("path", "contains ..")
	}
	if filepath.Clean(rel) != rel {
		return fail("path", "not canonical")
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".." || part == "." || part == "" {
			return fail("path", "bad segment")
		}
	}
	return nil
}

// RepoURL accepts only SSH style git remotes (git@host:owner/name.git) and
// https remotes. It refuses local paths, file:// and ext:: transports, which
// are classic git command execution vectors.
var (
	sshRepoRe   = regexp.MustCompile(`^git@[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?:[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+){1,4}(\.git)?$`)
	httpsRepoRe = regexp.MustCompile(`^https://[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?/[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+){1,4}(\.git)?$`)
)

func RepoURL(s string) error {
	if len(s) > 512 {
		return fail("repository", "too long")
	}
	if sshRepoRe.MatchString(s) || httpsRepoRe.MatchString(s) {
		if strings.Contains(s, "..") {
			return fail("repository", "bad path")
		}
		return nil
	}
	return fail("repository", "only git@host:owner/name and https remotes are allowed")
}

// GitRef validates a branch, tag or commit reference.
var gitRefRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

func GitRef(s string) error {
	if !gitRefRe.MatchString(s) || strings.Contains(s, "..") || strings.HasSuffix(s, "/") ||
		strings.HasSuffix(s, ".lock") || strings.Contains(s, "//") {
		return fail("git ref", "format")
	}
	return nil
}

// EnvName validates an environment variable name.
var envNameRe = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

func EnvName(s string) error {
	if !envNameRe.MatchString(s) {
		return fail("env name", "format")
	}
	return nil
}

// EnvValue validates an environment variable value. Newlines and NUL bytes
// are refused because the value is written into an env file.
func EnvValue(s string) error {
	if len(s) > 8192 {
		return fail("env value", "too long")
	}
	if !utf8.ValidString(s) || strings.ContainsAny(s, "\x00\r\n") {
		return fail("env value", "forbidden character")
	}
	return nil
}
