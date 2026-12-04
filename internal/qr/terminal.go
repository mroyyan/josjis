package qr

import (
	"fmt"
	"strings"
)

// QuietZone is the number of light modules drawn around the symbol.
const QuietZone = 2

const (
	sgrOn  = "\x1b[30;47m" // black on white, whatever the terminal theme is
	sgrOff = "\x1b[0m"
)

// TooNarrowError says the terminal cannot show the QR code.
type TooNarrowError struct{ Need, Have int }

func (e *TooNarrowError) Error() string {
	return fmt.Sprintf("this terminal is too narrow for a QR code (needs %d columns); use the key below", e.Need)
}

// Columns is the width in terminal columns of the rendered symbol, quiet zone included.
func (c *Code) Columns() int { return c.Size + 2*QuietZone }

// NoQRReason says why a QR code must not be drawn, or "" when it may be. It takes plain facts so it can be tested:
// whether standard output is a terminal, the value of NO_COLOR, and the --no-qr flag.
func NoQRReason(stdoutIsTerminal bool, noColorEnv string, noQRFlag bool) string {
	switch {
	case noQRFlag:
		return "--no-qr"
	case !stdoutIsTerminal:
		return "output is not a terminal"
	case noColorEnv != "":
		return "NO_COLOR is set"
	}
	return ""
}

// Terminal draws the symbol with Unicode half blocks, two module rows per text line, black on white so that it
// scans on dark and light terminals alike. Colours are reset at the end of every line. cols is the terminal
// width; 0 or less means unknown, and the code is drawn. A terminal that is too narrow gets *TooNarrowError.
func (c *Code) Terminal(cols int) (string, error) {
	if cols > 0 && cols < c.Columns() {
		return "", &TooNarrowError{Need: c.Columns(), Have: cols}
	}
	var b strings.Builder
	lo, hi := -QuietZone, c.Size+QuietZone // rows and columns lo..hi-1
	for y := lo; y < hi; y += 2 {
		b.WriteString(sgrOn)
		for x := lo; x < hi; x++ {
			top, bottom := c.Dark(x, y), c.Dark(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteByte(' ')
			}
		}
		b.WriteString(sgrOff)
		b.WriteByte('\n')
	}
	return b.String(), nil
}
