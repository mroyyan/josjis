package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"josjis/internal/actions"
)

// runRollback goes back to the previous program on the server itself, for the
// case where the new one does not start and the web page cannot be reached.
func runRollback(args []string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("rollback must run as root")
	}
	env := &actions.Env{Run: actions.SystemRunner{}, Files: actions.DefaultFS()}
	if err := actions.SwapBack(context.Background(), env); err != nil {
		return err
	}
	fmt.Println("Switched back to the previous program. Restarting the services.")
	return exec.Command("/usr/bin/systemctl", "restart", "josjis-panel.service", "josjis-agent.service").Run()
}
