package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"josjis/internal/cli"
)

// runClient runs the commands that talk to a panel.
func runClient(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return cli.Run(ctx, cli.Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv,
		ReadSecret:  readSecret,
		Interactive: term.IsTerminal(int(os.Stdin.Fd())),
	}, args)
}
