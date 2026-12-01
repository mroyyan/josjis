package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"josjis/internal/accounts"
	"josjis/internal/audit"
	"josjis/internal/secretbox"
	"josjis/internal/store"
)

func readSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("a terminal is required: passwords are never read from arguments, files or pipes")
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func runInitAdmin(args []string) error {
	fs := flag.NewFlagSet("init-admin", flag.ContinueOnError)
	data := fs.String("data", "/var/lib/josjis", "data directory")
	name := fs.String("user", "owner", "administrator username")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	key, err := secretbox.LoadOrCreateKey(filepath.Join(*data, "master.key"))
	if err != nil {
		return err
	}
	box, err := secretbox.New(key)
	if err != nil {
		return err
	}
	defer box.Zero()
	db, err := store.Open(filepath.Join(*data, "panel.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if n, err := db.CountUsers(context.Background()); err != nil {
		return err
	} else if n > 0 {
		return errors.New("an account already exists; this command only creates the first administrator")
	}

	p1, err := readSecret("Password (at least 12 characters): ")
	if err != nil {
		return err
	}
	p2, err := readSecret("Repeat password: ")
	if err != nil {
		return err
	}
	if p1 != p2 {
		return errors.New("the passwords do not match")
	}
	c, err := accounts.Create(context.Background(), db, box, "JosJis", *name, p1, store.RoleAdmin)
	if err != nil {
		return err
	}
	fmt.Println()
	fmt.Println("Administrator created:", *name)
	fmt.Println()
	fmt.Println("1. Add this key to your authenticator app (or paste the URI into a QR generator you trust):")
	fmt.Println("   ", c.OTPAuthURI)
	fmt.Println("   key:", c.SecretBase32)
	fmt.Println()
	fmt.Println("2. Save these recovery codes somewhere safe. Each works once and they are not shown again:")
	for _, r := range c.RecoveryCodes {
		fmt.Println("   ", r)
	}
	return nil
}

func runAuditVerify(args []string) error {
	fs := flag.NewFlagSet("audit-verify", flag.ContinueOnError)
	dbPath := fs.String("db", "", "panel database")
	file := fs.String("file", "", "agent audit log")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	switch {
	case *dbPath != "" && *file == "":
		db, err := store.Open(*dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		n, err := db.AuditVerify(context.Background())
		if err != nil {
			return err
		}
		fmt.Printf("ok: %d entries, chain intact\n", n)
	case *file != "" && *dbPath == "":
		n, err := audit.VerifyFile(*file)
		if err != nil {
			return err
		}
		fmt.Printf("ok: %d entries, chain intact\n", n)
	default:
		return usageError("give exactly one of --db or --file")
	}
	return nil
}
