package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"josjis/internal/netpolicy"
	"josjis/internal/relay"
)

const relayDirDefault = "/var/lib/josjis-relay"

// runRelay lets another server's panel manage this server. It is off until
// the owner starts it, and it only talks to panels whose fingerprint was
// authorized here.
func runRelay(args []string) error {
	fs := flag.NewFlagSet("relay", flag.ContinueOnError)
	listen := fs.String("listen", "", "address to listen on, for example 10.0.0.2:7443 (private network only; required)")
	data := fs.String("data", relayDirDefault, "data directory")
	sock := fs.String("agent-socket", "/run/josjis/agent.sock", "agent socket")
	allowPublic := fs.Bool("allow-public", false, "DANGEROUS: allow listening on a public IP address")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if *listen == "" {
		return usageError("--listen is required: choose the private address this server shares with the other servers")
	}
	if os.Geteuid() == 0 {
		return errors.New("refusing to run the relay as root; it runs as the josjis user")
	}
	if err := netpolicy.CheckBind(*listen, *allowPublic); err != nil {
		return fmt.Errorf("%w: use a private network such as WireGuard or Tailscale", err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cert, fp, err := relay.LoadOrCreateIdentity(*data, "josjis-relay")
	if err != nil {
		return err
	}
	authPath := filepath.Join(*data, "authorized")
	auth, err := relay.ReadAuthorized(authPath)
	if err != nil {
		return err
	}
	ln, err := relay.Listen(*listen, relay.ServerTLS(cert, authPath))
	if err != nil {
		return err
	}
	srv := &relay.Server{Socket: *sock, Log: log}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sigs; _ = ln.Close() }()
	log.Info("relay listening", "addr", *listen, "fingerprint", fp, "authorized_panels", len(auth))
	if len(auth) == 0 {
		log.Warn("no panel is authorized yet; run: josjis relay-authorize <fingerprint> <label>")
	}
	return srv.Serve(ln)
}

// runRelayInfo prints this server's fingerprint, to be pinned by the panel.
func runRelayInfo(args []string) error {
	fs := flag.NewFlagSet("relay-info", flag.ContinueOnError)
	data := fs.String("data", relayDirDefault, "data directory")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	_, fp, err := relay.LoadOrCreateIdentity(*data, "josjis-relay")
	if err != nil {
		return err
	}
	fmt.Println("Fingerprint of this server (give it to the panel):")
	fmt.Println(" ", fp)
	auth, _ := relay.ReadAuthorized(filepath.Join(*data, "authorized"))
	fmt.Printf("Authorized panels: %d\n", len(auth))
	for k, v := range auth {
		fmt.Printf("  %s  %s\n", k, v)
	}
	return nil
}

// runRelayAuthorize lets one panel manage this server.
func runRelayAuthorize(args []string) error {
	fs := flag.NewFlagSet("relay-authorize", flag.ContinueOnError)
	data := fs.String("data", relayDirDefault, "data directory")
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if fs.NArg() < 1 {
		return usageError("usage: josjis relay-authorize [--data DIR] <panel fingerprint> [label]")
	}
	label := ""
	if fs.NArg() > 1 {
		label = fs.Arg(1)
	}
	if err := relay.Authorize(filepath.Join(*data, "authorized"), fs.Arg(0), label); err != nil {
		return err
	}
	fmt.Println("Authorized. Remove the line from", filepath.Join(*data, "authorized"), "to revoke it; it takes effect at once.")
	return nil
}
