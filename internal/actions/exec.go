package actions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	"/usr/bin/systemctl":  true,
	"/usr/bin/apt-get":    true,
	"/usr/bin/dpkg-query": true,
	"/usr/bin/caddy":      true,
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
	return out.b.Bytes(), err
}

// OSProc reads real files.
type OSProc struct{}

func (OSProc) ReadFile(path string) ([]byte, error) {
	switch path {
	case "/proc/meminfo", "/proc/loadavg", "/proc/uptime":
		return os.ReadFile(path)
	}
	return nil, fmt.Errorf("actions: %q is not readable", path)
}

func (OSProc) Hostname() (string, error) { return os.Hostname() }
