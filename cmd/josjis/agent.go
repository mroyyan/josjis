package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	"josjis/internal/actions"
	"josjis/internal/agent"
	"josjis/internal/audit"
)

func runAgent(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	sock := fs.String("socket", "/run/josjis/agent.sock", "unix socket path")
	group := fs.String("group", "josjis", "group that may connect to the socket")
	panelUser := fs.String("panel-user", "josjis", "the only user allowed to talk to the agent")
	auditPath := fs.String("audit", "/var/lib/josjis-agent/audit.log", "tamper evident audit log")
	allowNonRoot := fs.Bool("allow-non-root", false, "development only: run without root")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if os.Geteuid() != 0 && !*allowNonRoot {
		return errors.New("the agent must run as root (use --allow-non-root only for development)")
	}
	u, err := user.Lookup(*panelUser)
	if err != nil {
		return fmt.Errorf("panel user %q: %w", *panelUser, err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return err
	}
	if uid == 0 {
		return errors.New("the panel user must not be root")
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	logFile, err := audit.OpenFile(*auditPath, nil)
	if err != nil {
		return fmt.Errorf("audit log: %w", err)
	}
	defer logFile.Close()
	if n, err := audit.VerifyFile(*auditPath); err != nil {
		return err
	} else {
		log.Info("audit log verified", "entries", n)
	}

	if err := os.MkdirAll(filepath.Dir(*sock), 0o750); err != nil {
		return err
	}
	grp := *group
	if *allowNonRoot {
		grp = "" // cannot chown to another group without privilege
	}
	ln, err := agent.Listen(*sock, grp)
	if err != nil {
		return err
	}
	env := &actions.Env{Run: actions.SystemRunner{}, Proc: actions.OSProc{}, Files: actions.DefaultFS(), Sites: actions.OSSiteFiles{}}
	// Sites recorded before the product field existed get theirs once (the record only).
	actions.BackfillSiteProducts(env, log)
	// Database browser sessions end on their own; this makes sure of it, also after a restart.
	jctx, stopJanitor := context.WithCancel(context.Background())
	defer stopJanitor()
	go func() {
		actions.AdminerJanitor(jctx, env)
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-jctx.Done():
				return
			case <-t.C:
				actions.AdminerJanitor(jctx, env)
			}
		}
	}()
	srv := &agent.Server{
		Registry:    actions.Default(),
		Env:         env,
		Audit:       logFile,
		AllowedUIDs: []uint32{uint32(uid)},
		Log:         log,
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sigs; _ = ln.Close() }()
	// Verifying the audit log at start-up reads it all; give that memory back.
	debug.FreeOSMemory()
	log.Info("agent listening", "socket", *sock, "panel_uid", uid)
	return srv.Serve(ln)
}
