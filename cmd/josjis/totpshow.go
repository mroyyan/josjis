package main

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"josjis/internal/qr"
)

// totpScreen holds the facts that decide whether a QR code is drawn.
type totpScreen struct {
	Out        io.Writer
	IsTerminal bool   // standard output is a terminal
	Columns    int    // terminal width, 0 when unknown
	NoColorEnv string // the NO_COLOR variable
	NoQR       bool   // --no-qr
}

// stdoutScreen describes the real standard output.
func stdoutScreen(noQR bool) totpScreen {
	s := totpScreen{Out: os.Stdout, NoColorEnv: os.Getenv("NO_COLOR"), NoQR: noQR}
	fd := int(os.Stdout.Fd())
	if term.IsTerminal(fd) {
		s.IsTerminal = true
		if w, _, err := term.GetSize(fd); err == nil {
			s.Columns = w
		}
	}
	return s
}

// printTOTP prints step 1 of the new-account screen: the QR code when the terminal can show it, then the URI and
// the text key (always). The secret goes to the screen only: it is not logged and not written anywhere else.
func (s totpScreen) printTOTP(uri, key string) {
	w := s.Out
	var drawing, note string
	if qr.NoQRReason(s.IsTerminal, s.NoColorEnv, s.NoQR) == "" {
		if code, err := qr.Encode([]byte(uri)); err == nil {
			if out, err := code.Terminal(s.Columns); err == nil {
				drawing = out
			} else {
				note = err.Error()
			}
		}
	}
	switch {
	case drawing != "":
		fmt.Fprintln(w, "1. Scan this with your authenticator app (Google Authenticator, Authy, 1Password, Aegis...), or type the key below:")
		fmt.Fprintln(w)
		fmt.Fprint(w, drawing)
		fmt.Fprintln(w)
	case note != "":
		fmt.Fprintln(w, "1. Add the key below to your authenticator app.")
		fmt.Fprintln(w, "   ("+note+")")
	default:
		fmt.Fprintln(w, "1. Add this key to your authenticator app (or paste the URI into a QR generator you trust):")
	}
	fmt.Fprintln(w, "   ", uri)
	fmt.Fprintln(w, "    key:", key)
}
