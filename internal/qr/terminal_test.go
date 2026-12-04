package qr

import (
	"errors"
	"strings"
	"testing"
)

const goldenOne = "\x1b[30;47m                         \x1b[0m\n" +
	"\x1b[30;47m  █▀▀▀▀▀█ █▄█▀  █▀▀▀▀▀█  \x1b[0m\n" +
	"\x1b[30;47m  █ ███ █ ▀▄█ █ █ ███ █  \x1b[0m\n" +
	"\x1b[30;47m  █ ▀▀▀ █ ▀▄ ▀▀ █ ▀▀▀ █  \x1b[0m\n" +
	"\x1b[30;47m  ▀▀▀▀▀▀▀ ▀ █ ▀ ▀▀▀▀▀▀▀  \x1b[0m\n" +
	"\x1b[30;47m  █▄▄█▀█▀█▀  █▄█ ▄█▄▀▀█  \x1b[0m\n" +
	"\x1b[30;47m  ▄▀█▄▄█▀ ▄▄▄▀█▄▄█▄▀ ▄▀  \x1b[0m\n" +
	"\x1b[30;47m   ▀ ▀ ▀▀ ▄▀ ▀███▀▀▀█▀▀  \x1b[0m\n" +
	"\x1b[30;47m  █▀▀▀▀▀█ █ █▀  ▄  ▀██▄  \x1b[0m\n" +
	"\x1b[30;47m  █ ███ █ █▄▀ ▄██▄█ ▀ ▀  \x1b[0m\n" +
	"\x1b[30;47m  █ ▀▀▀ █  ████▀ █▀█ ██  \x1b[0m\n" +
	"\x1b[30;47m  ▀▀▀▀▀▀▀ ▀   ▀▀ ▀▀ ▀    \x1b[0m\n" +
	"\x1b[30;47m                         \x1b[0m\n"

func TestTerminalGolden(t *testing.T) {
	c, err := Encode([]byte("1"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Terminal(80)
	if err != nil {
		t.Fatal(err)
	}
	if got != goldenOne {
		t.Errorf("output differs from the golden text:\n%s", got)
	}
}

func TestTerminalQuietZoneAndColours(t *testing.T) {
	c, _ := Encode([]byte(sampleURI))
	got, err := c.Terminal(0)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if want := (c.Size + 2*QuietZone + 1) / 2; len(lines) != want {
		t.Errorf("%d lines, want %d", len(lines), want)
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, "\x1b[30;47m") || !strings.HasSuffix(l, "\x1b[0m") {
			t.Errorf("line %d does not set explicit colours and reset them: %q", i, l)
		}
		body := strings.TrimSuffix(strings.TrimPrefix(l, "\x1b[30;47m"), "\x1b[0m")
		r := []rune(body)
		if len(r) != c.Columns() {
			t.Fatalf("line %d is %d columns, want %d", i, len(r), c.Columns())
		}
		for k := 0; k < QuietZone; k++ {
			if r[k] != ' ' || r[len(r)-1-k] != ' ' {
				t.Errorf("line %d: the quiet zone is not blank: %q", i, body)
			}
		}
	}
	if strings.Trim(lines[0], "\x1b[30;47m ") != "" || strings.Trim(lines[len(lines)-1], "\x1b[30;47m ") != "" {
		// top quiet rows (and, as the height is odd here, bottom ones) hold no dark module
		t.Errorf("the top or bottom line is not blank")
	}
}

func TestTerminalTooNarrow(t *testing.T) {
	c, _ := Encode([]byte(sampleURI))
	_, err := c.Terminal(c.Columns() - 1)
	var tn *TooNarrowError
	if !errors.As(err, &tn) || tn.Need != c.Columns() {
		t.Fatalf("err %v, want TooNarrowError needing %d", err, c.Columns())
	}
	want := "this terminal is too narrow for a QR code (needs 49 columns); use the key below"
	if err.Error() != want {
		t.Errorf("message %q, want %q", err.Error(), want)
	}
	if out, err := c.Terminal(c.Columns()); err != nil || out == "" {
		t.Errorf("exactly wide enough must draw: %v", err)
	}
	if _, err := c.Terminal(0); err != nil {
		t.Errorf("unknown width must draw: %v", err)
	}
}

func TestNoQRReason(t *testing.T) {
	cases := []struct {
		tty    bool
		env    string
		flag   bool
		wantIn string
	}{
		{true, "", false, ""},
		{false, "", false, "not a terminal"},
		{true, "1", false, "NO_COLOR"},
		{true, "", true, "--no-qr"},
		{false, "1", true, "--no-qr"},
	}
	for _, c := range cases {
		got := NoQRReason(c.tty, c.env, c.flag)
		if (c.wantIn == "") != (got == "") || !strings.Contains(got, c.wantIn) {
			t.Errorf("%+v: reason %q", c, got)
		}
	}
}
