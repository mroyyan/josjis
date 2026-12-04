package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"josjis/internal/store"
)

// runUnlockUser is the break-glass for a locked account: it clears every failure count and lock of
// one user. It works on the database directly, so it needs the same rights as init-admin: root, or
// the user that owns the data directory.
func runUnlockUser(args []string) error {
	fs := flag.NewFlagSet("unlock-user", flag.ContinueOnError)
	data := fs.String("data", "/var/lib/josjis", "data directory")
	name := fs.String("user", "", "username to unlock")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if *name == "" {
		return usageError("give the account with --user NAME")
	}
	dbPath := filepath.Join(*data, "panel.db")
	if err := mayOpenDatabase(dbPath); err != nil {
		return err
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	u, err := db.UserByName(ctx, *name)
	if err != nil {
		return fmt.Errorf("no such account: %s", *name)
	}
	if err := db.ResetFailures(ctx, u.ID); err != nil {
		return err
	}
	if _, err := db.AuditAppend(ctx, "console", "account.unlock", u.Username, "local", "ok", "failures and locks cleared on the server"); err != nil {
		return err
	}
	fmt.Println("Unlocked:", u.Username)
	return nil
}

// mayOpenDatabase allows root and the owner of the database file, nobody else: the command is
// the way back in for an administrator who has shell access, not something other accounts get.
func mayOpenDatabase(path string) error {
	euid := os.Geteuid()
	if euid == 0 {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) == euid {
		return nil
	}
	return errors.New("run this as root or as the user that owns " + path + " (sudo -u josjis josjis unlock-user ...)")
}
