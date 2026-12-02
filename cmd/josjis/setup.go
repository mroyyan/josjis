package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"josjis/deploy"
)

// setupEnv holds everything setup touches, so tests can point it at a
// temporary directory and a fake command runner.
type setupEnv struct {
	Root  string // prefix for all paths; "" on a real system
	Self  string // path of the running binary
	IsUID int    // effective uid
	Run   func(name string, args ...string) error
	Out   io.Writer
	// UnitsOnly rewrites the unit files and nothing else.
	UnitsOnly bool
}

// writableDirs are the folders the agent's unit lists as writable.
var writableDirs = []string{"/etc/caddy", "/etc/mysql", "/etc/postgresql", "/etc/php", "/etc/nginx", "/etc/apache2", "/var/www", "/etc/keepalived", "/etc/josjis-certs", "/etc/josjis-redis", "/var/lib/josjis-sftp"}

const (
	binPath  = "/usr/local/bin/josjis"
	unitsDir = "/etc/systemd/system"
	svcUser  = "josjis"
)

func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	refresh := fs.Bool("refresh-units", false, "only rewrite the systemd unit files (used by updates); installs nothing else")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return doSetup(setupEnv{
		Self: self, IsUID: os.Geteuid(), Out: os.Stdout, UnitsOnly: *refresh,
		Run: func(name string, a ...string) error {
			c := exec.Command(name, a...)
			c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
			c.Stdout, c.Stderr = os.Stderr, os.Stderr
			if name == "id" {
				c.Stdout, c.Stderr = nil, nil // only the exit status matters
			}
			return c.Run()
		},
	})
}

// doSetup installs the binary and the systemd units and creates the service
// user. It does not start anything: there is no administrator yet.
func doSetup(e setupEnv) error {
	if e.UnitsOnly {
		return refreshUnits(e)
	}
	if e.IsUID != 0 {
		return errors.New("setup must run as root")
	}
	if _, err := os.Stat(e.path("/run/systemd/system")); err != nil {
		return errors.New("systemd is required")
	}
	if err := e.Run("id", "-u", svcUser); err != nil {
		if err := e.Run("useradd", "--system", "--home-dir", "/var/lib/josjis",
			"--no-create-home", "--shell", "/usr/sbin/nologin", svcUser); err != nil {
			return fmt.Errorf("creating the %s user: %w", svcUser, err)
		}
	}
	// Data directories exist before the first command, so init-admin can run
	// as the service user without systemd having started anything yet.
	if err := e.Run("install", "-d", "-m", "0700", "-o", svcUser, "-g", svcUser, "/var/lib/josjis"); err != nil {
		return fmt.Errorf("creating /var/lib/josjis: %w", err)
	}
	if err := e.Run("install", "-d", "-m", "0700", "-o", svcUser, "-g", svcUser, "/var/lib/josjis-relay"); err != nil {
		return fmt.Errorf("creating /var/lib/josjis-relay: %w", err)
	}
	if err := e.Run("install", "-d", "-m", "0700", "-o", "root", "-g", "root", "/var/lib/josjis-agent"); err != nil {
		return fmt.Errorf("creating /var/lib/josjis-agent: %w", err)
	}
	// Folders the agent is allowed to write. They must exist before it starts,
	// because its sandbox lists them explicitly.
	for _, d := range writableDirs {
		if err := e.Run("install", "-d", "-m", "0755", "-o", "root", "-g", "root", d); err != nil {
			return fmt.Errorf("creating %s: %w", d, err)
		}
	}
	if err := e.Run("install", "-d", "-m", "0700", "-o", "root", "-g", "root", "/var/backups/josjis"); err != nil {
		return fmt.Errorf("creating /var/backups/josjis: %w", err)
	}
	if err := installBinary(e.Self, e.path(binPath)); err != nil {
		return err
	}
	entries, err := fs.ReadDir(deploy.Units, "systemd")
	if err != nil {
		return err
	}
	for _, ent := range entries {
		data, err := fs.ReadFile(deploy.Units, "systemd/"+ent.Name())
		if err != nil {
			return err
		}
		if err := writeAtomic(e.path(filepath.Join(unitsDir, ent.Name())), data, 0o644); err != nil {
			return err
		}
	}
	if err := e.Run("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w", err)
	}
	fmt.Fprint(e.Out, `Installed.

Next:
  sudo -u josjis josjis init-admin --data /var/lib/josjis
  sudo systemctl enable --now josjis-agent josjis-panel

The panel listens on 127.0.0.1:8888 only. From your computer:
  ssh -L 8888:127.0.0.1:8888 you@server
`)
	return nil
}

// refreshUnits rewrites the unit files from the ones built into this program,
// so an update that changes how a service is sandboxed takes effect at the next
// restart. The running services are not touched.
func refreshUnits(e setupEnv) error {
	if e.IsUID != 0 {
		return errors.New("refreshing units must run as root")
	}
	entries, err := fs.ReadDir(deploy.Units, "systemd")
	if err != nil {
		return err
	}
	// A unit may list a folder it needs; it must exist or the service will not start.
	for _, d := range writableDirs {
		if err := e.Run("install", "-d", "-m", "0755", "-o", "root", "-g", "root", d); err != nil {
			return fmt.Errorf("creating %s: %w", d, err)
		}
	}
	for _, ent := range entries {
		data, err := fs.ReadFile(deploy.Units, "systemd/"+ent.Name())
		if err != nil {
			return err
		}
		if err := writeAtomic(e.path(filepath.Join(unitsDir, ent.Name())), data, 0o644); err != nil {
			return err
		}
	}
	return e.Run("systemctl", "daemon-reload")
}

func (e setupEnv) path(p string) string { return filepath.Join(e.Root, p) }

func installBinary(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return writeFrom(dst, f, 0o755)
}

func writeAtomic(dst string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".josjis-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	return finishWrite(tmp, dst, mode)
}

func writeFrom(dst string, r io.Reader, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".josjis-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	return finishWrite(tmp, dst, mode)
}

// finishWrite fsyncs, sets the mode and renames over the destination, so a
// running binary or unit is replaced atomically and never half written.
func finishWrite(tmp *os.File, dst string, mode os.FileMode) error {
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
