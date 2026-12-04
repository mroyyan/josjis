package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"josjis/internal/actions"
)

// runSSHKeys is `josjis ssh-keys allow`: the one-time approval, made on the
// server by root, without which the agent refuses to add or remove SSH keys.
func runSSHKeys(args []string) error {
	if len(args) == 0 || args[0] != "allow" {
		return usageError("usage: sudo josjis ssh-keys allow [--minutes 10]")
	}
	fs := flag.NewFlagSet("ssh-keys allow", flag.ContinueOnError)
	minutes := fs.Int("minutes", actions.SSHApprovalDefaultMinutes, fmt.Sprintf("how long the approval lasts (1 to %d)", actions.SSHApprovalMaxMinutes))
	if err := fs.Parse(args[1:]); err != nil {
		return usageError(err.Error())
	}
	if os.Geteuid() != 0 {
		return usageError("run this as root: sudo josjis ssh-keys allow")
	}
	exp, err := actions.WriteSSHApproval(time.Now(), *minutes)
	if err != nil {
		return err
	}
	fmt.Printf("Approved: the panel may add or remove one SSH key until %s (%d minutes). It is used up by the first change.\n", exp.Format("15:04:05 MST"), *minutes)
	return nil
}
