package actions

import (
	"context"
	"crypto/sha512"
	"errors"
	"strings"
)

// WP-CLI is the tool WordPress hosting panels use to manage a site from the
// outside. It is one pinned release: the download is checked against a
// SHA-512 that is part of this program, so a changed or swapped file is never
// run. It runs as the site's own user, inside the same view of the disk the
// site's PHP has, and with no network unless a task needs it.
const (
	wpcliVersion = "3.0.1"
	wpcliURL     = "https://github.com/wp-cli/wp-cli/releases/download/v" + wpcliVersion + "/wp-cli-" + wpcliVersion + ".phar"
	wpcliPath    = "/usr/local/bin/josjis-wp-cli.phar"
	phpBin       = "/usr/bin/php"
	// wpcliMax is the most the WP-CLI download may be.
	wpcliMax int64 = 20_000_000
)

// wpcliSHA512 is the SHA-512 of that release. It is a variable only so a test
// can stand in a small file; nothing in the program changes it.
var wpcliSHA512 = "1483f4d6e463633adf961044b8dee3d231e74a5b44351cc37705ae42d48314262bd8f026218347211fab8b515d270f678d9665b97359de90c050403c70b6b66d"

func wpcliOK(env *Env) bool {
	got, err := hashFileStream(env, wpcliPath, sha512.New(), wpcliMax)
	return err == nil && got == wpcliSHA512
}

// ensureWPCLI makes sure the pinned WP-CLI is in place and unchanged.
func ensureWPCLI(ctx context.Context, env *Env) error {
	if wpcliOK(env) {
		return nil
	}
	work := webRoot + "/.josjis-work-wpcli"
	_ = env.Files.RemoveAll(work)
	if err := env.Files.MkdirAll(work, 0o755); err != nil {
		return &Error{Code: CodeFailed, Message: "the work folder could not be created"}
	}
	defer env.Files.RemoveAll(work)
	if err := env.Files.Chown(work, unprivileged, unprivileged); err != nil {
		return &Error{Code: CodeFailed, Message: "the work folder could not be prepared"}
	}
	file := work + "/wp-cli.phar"
	args := []string{curlBin, "--fail", "--silent", "--show-error", "--location", "--proto", "=https", "--tlsv1.2", "--max-filesize", itoa64(wpcliMax), "-o", file, wpcliURL}
	if _, err := env.Run.Run(ctx, systemdRun, sandboxArgv(work, true, args...)...); err != nil {
		return &Error{Code: CodeFailed, Message: "WP-CLI could not be downloaded"}
	}
	// Checked and copied in one pass, in pieces: the file is up to 20 MB.
	if err := copyVerified(env, file, wpcliPath, 0o644, sha512.New(), wpcliSHA512, wpcliMax); err != nil {
		if errors.Is(err, errHashMismatch) {
			return &Error{Code: CodeFailed, Message: "the WP-CLI download did not match its pinned checksum, so it was discarded"}
		}
		return &Error{Code: CodeFailed, Message: "WP-CLI could not be put in place"}
	}
	return nil
}

// wpcliArgv is the whole command line to run WP-CLI for one site: as the
// site's user, seeing only that site's folder under /var/www, with the folder
// as the only writable place.
func wpcliArgv(domain, php string, network bool, args ...string) []string {
	root := webRoot + "/" + domain
	fam := "AF_UNIX"
	if network {
		fam = "AF_INET AF_INET6 AF_UNIX"
	}
	a := []string{
		"--quiet", "--pipe", "--wait", "--collect",
		"--property=User=" + siteUser(domain),
		"--property=NoNewPrivileges=yes", "--property=CapabilityBoundingSet=",
		"--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=LockPersonality=yes",
		"--property=RestrictAddressFamilies=" + fam,
		"--property=MemoryMax=384M", "--property=TasksMax=64", "--property=TimeoutStartSec=300",
		"--property=TemporaryFileSystem=/var/www:ro", "--property=BindPaths=" + root, "--property=ReadWritePaths=" + root,
		"--setenv=HOME=/tmp", "--setenv=WP_CLI_CACHE_DIR=/tmp/wp-cli-cache", "--setenv=WP_CLI_DISABLE_AUTO_CHECK_UPDATE=true",
	}
	if !network {
		a = append(a, "--property=PrivateNetwork=yes")
	} else {
		a = append(a, linkLocalDeny)
	}
	a = append(a, php, "-d", "memory_limit=256M", "-d", "display_errors=0", wpcliPath,
		"--path="+root+"/public", "--no-color", "--skip-plugins", "--skip-themes")
	return append(a, args...)
}

// runWPCLI runs one WP-CLI command for a site. Secrets go through stdin, never
// the command line, where other users' process listings could show them.
func runWPCLI(ctx context.Context, env *Env, domain string, stdin string, network bool, args ...string) ([]byte, error) {
	php := phpBin
	if list, err := loadSites(env); err == nil {
		for _, s := range list {
			if s.Domain == domain {
				php = phpCLIFor(env, s)
				// The Redis object-cache drop-in loads even with --skip-plugins and
				// needs the loopback address, or every command fails.
				// (A site with an instance of its own reaches it through a unix
				// socket, which needs no network.)
				if s.RedisCache && !s.RedisInstance {
					network = true
				}
			}
		}
	}
	argv := wpcliArgv(domain, php, network, args...)
	if stdin != "" {
		ir, ok := env.Run.(InputRunner)
		if !ok {
			return nil, &Error{Code: CodeFailed, Message: "this runner cannot pass input"}
		}
		return ir.RunInput(ctx, systemdRun, []byte(stdin), argv...)
	}
	return env.Run.Run(ctx, systemdRun, argv...)
}

func oneLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// redact removes a secret from WP-CLI's output. WP-CLI prints the command it
// would have needed when a value is read from a prompt, and that line holds
// the value itself.
func redact(out []byte, secrets ...string) []byte {
	s := string(out)
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "…")
		}
	}
	return []byte(s)
}
