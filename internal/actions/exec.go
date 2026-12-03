package actions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// maxOutput bounds how much a child process may write that we keep.
const maxOutput = 64 * 1024

type limitedBuffer struct {
	b bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil // never block the child
}

// SystemRunner runs programs without a shell, with a minimal environment.
type SystemRunner struct{}

// allowedBinaries is the complete list of programs that may be started.
var allowedBinaries = map[string]bool{
	"/usr/bin/systemctl":    true,
	"/usr/bin/systemd-run":  true, // package installs and downloads, in throwaway sandboxed units
	"/usr/bin/dpkg-query":   true,
	"/usr/bin/journalctl":   true, // app logs
	"/usr/bin/tar":          true, // site backups
	"/usr/bin/mariadb-dump": true, // database backups
	"/usr/bin/mariadb":      true,
}

func (r SystemRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return r.RunInput(ctx, bin, nil, args...)
}

// RunInput is Run with data on standard input. Secrets go this way so they
// never appear in a process's argument list.
func (SystemRunner) RunInput(ctx context.Context, bin string, input []byte, args ...string) ([]byte, error) {
	if !allowedBinaries[bin] || filepath.Clean(bin) != bin {
		return nil, fmt.Errorf("actions: %q is not an allowed program", bin)
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return nil, errors.New("actions: NUL byte in argument")
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "DEBIAN_FRONTEND=noninteractive"}
	cmd.Dir = "/"
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var out limitedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		logFailure(bin, err, out.b.Bytes())
	}
	return out.b.Bytes(), err
}

// OSProc reads real files.
type OSProc struct{}

func (OSProc) ReadFile(path string) ([]byte, error) {
	switch path {
	case "/proc/meminfo", "/proc/loadavg", "/proc/uptime", "/var/run/reboot-required", "/proc/net/fib_trie", "/proc/net/route", "/proc/net/dev", "/etc/os-release":
		return os.ReadFile(path)
	// Server operations (serverops.go): what needs a reboot, automatic updates, swap, host name.
	case "/var/run/reboot-required.pkgs", autoUpgradesConf, "/proc/swaps", fstabPath, hostnamePath, hostsPath, mongodConf,
		// Whether a third-party repository was added (mongorepo.go, phprepo.go).
		mongoList, suryList:
		return readSmall(path)
	}
	return nil, fmt.Errorf("actions: %q is not readable", path)
}

func (OSProc) Hostname() (string, error) { return os.Hostname() }

// logFailure records why a command failed, for the operator's journal. The
// database clients are left out: their error messages can quote the statement,
// and a statement can contain a password.
func logFailure(bin string, err error, out []byte) {
	if bin == "/usr/bin/dpkg-query" {
		return // it exits 1 whenever a package in the list is not known, which is normal
	}
	if bin == "/usr/bin/mariadb" {
		slog.Warn("command failed", "bin", bin, "err", err)
		return
	}
	if len(out) > 400 {
		out = out[len(out)-400:]
	}
	slog.Warn("command failed", "bin", bin, "err", err, "output", strings.TrimSpace(string(out)))
}

// StreamRunner is a Runner that can send a command's output to a writer
// instead of keeping it in memory, for backups that are larger than memory.
type StreamRunner interface {
	RunStream(ctx context.Context, bin string, stdout io.Writer, args ...string) error
}

func (SystemRunner) RunStream(ctx context.Context, bin string, stdout io.Writer, args ...string) error {
	if !allowedBinaries[bin] || filepath.Clean(bin) != bin {
		return fmt.Errorf("actions: %q is not an allowed program", bin)
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return errors.New("actions: NUL byte in argument")
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.Dir = "/"
	var errs limitedBuffer
	cmd.Stdout = stdout
	cmd.Stderr = &errs
	err := cmd.Run()
	if err != nil {
		logFailure(bin, err, errs.b.Bytes())
	}
	return err
}

// PipeRunner is a Runner that can feed a command's input from a reader, for
// restoring a backup straight from its decrypted stream.
type PipeRunner interface {
	RunPipe(ctx context.Context, bin string, stdin io.Reader, args ...string) error
}

func (SystemRunner) RunPipe(ctx context.Context, bin string, stdin io.Reader, args ...string) error {
	if !allowedBinaries[bin] || filepath.Clean(bin) != bin {
		return fmt.Errorf("actions: %q is not an allowed program", bin)
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return errors.New("actions: NUL byte in argument")
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.Dir = "/"
	cmd.Stdin = stdin
	var out, errs limitedBuffer
	cmd.Stdout, cmd.Stderr = &out, io.MultiWriter(&out, &errs)
	err := cmd.Run()
	if err != nil {
		logFailure(bin, err, out.b.Bytes())
		return &pipeFailure{err: err, stderr: errs.b.Bytes()}
	}
	return err
}

// pipeFailure is a failed RunPipe with what the program wrote on its standard
// error. Its text is the error alone: the output reaches a caller only when it
// asks for it (dbErrorText reads a database client's own reason from it).
type pipeFailure struct {
	err    error
	stderr []byte
}

func (p *pipeFailure) Error() string { return p.err.Error() }
func (p *pipeFailure) Unwrap() error { return p.err }
