package main

import (
	"bytes"
	"strings"
	"testing"
)

const testURI = "otpauth://totp/Josjis:owner?algorithm=SHA1&digits=6&issuer=Josjis&period=30&secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
const testKey = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func screenOut(s totpScreen) string {
	var b bytes.Buffer
	s.Out = &b
	s.printTOTP(testURI, testKey)
	return b.String()
}

func TestTOTPScreenDrawsQRInATerminal(t *testing.T) {
	out := screenOut(totpScreen{IsTerminal: true, Columns: 100})
	for _, want := range []string{"Scan this with your authenticator app (Google Authenticator, Authy, 1Password, Aegis...), or type the key below", "\x1b[30;47m", "\x1b[0m", "█", testURI, "key: " + testKey} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// the QR comes before the text key
	if strings.Index(out, "█") > strings.Index(out, "key:") {
		t.Error("the QR code must be above the key")
	}
	if strings.Contains(out, "\x1b[0m"+testKey) {
		t.Error("unexpected layout")
	}
}

func TestTOTPScreenFallsBackToText(t *testing.T) {
	cases := map[string]totpScreen{
		"not a terminal": {IsTerminal: false},
		"NO_COLOR":       {IsTerminal: true, Columns: 100, NoColorEnv: "1"},
		"--no-qr":        {IsTerminal: true, Columns: 100, NoQR: true},
	}
	for name, s := range cases {
		out := screenOut(s)
		if strings.Contains(out, "\x1b[") || strings.ContainsAny(out, "█▀▄") {
			t.Errorf("%s: drew a QR code:\n%s", name, out)
		}
		if !strings.Contains(out, testURI) || !strings.Contains(out, "key: "+testKey) || !strings.HasPrefix(out, "1. Add this key") {
			t.Errorf("%s: the text key is missing:\n%s", name, out)
		}
	}
}

func TestTOTPScreenTooNarrow(t *testing.T) {
	out := screenOut(totpScreen{IsTerminal: true, Columns: 40})
	if strings.Contains(out, "\x1b[") || strings.ContainsAny(out, "█▀▄") {
		t.Errorf("drew a QR code in a narrow terminal:\n%s", out)
	}
	for _, want := range []string{"this terminal is too narrow for a QR code (needs 49 columns); use the key below", testURI, "key: " + testKey} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
