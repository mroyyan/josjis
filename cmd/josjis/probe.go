package main

import (
	"context"
	"fmt"
	"os"

	"josjis/internal/actions"
)

// runProbeTCP is the program of the agent's throwaway probe unit (see
// actions.replDial): one TCP connection to ADDR:PORT, one word on standard
// output, nothing sent. The unit allows only that one address.
func runProbeTCP(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: josjis probe-tcp ADDR:PORT")
	}
	fmt.Fprintln(os.Stdout, actions.ProbeTCP(context.Background(), args[0]))
	return nil
}
