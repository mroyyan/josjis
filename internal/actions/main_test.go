package actions

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"testing"
)

// Many tests fake root's tar with a line-based stream that is not an archive.
// The guard on tar streams (tarcap.go) would refuse those, so in tests it lets
// a stream through unchanged when its first block is not a tar header; a real
// archive still goes through the real guard.
//
// Most fake runners do not answer systemctl is-active or curl, so the check
// after an app starts on a new release passes by default; the tests in
// deploy_health_test.go put the real check back.
func TestMain(m *testing.M) {
	deployAppHealthy = func(context.Context, *Env, Site) error { return nil }
	deployPHPHealthy = func(context.Context, *Env, Site, int) phpHealth {
		return phpHealth{Checked: false, Note: "not checked in tests", passed: true}
	}
	// The check straight to PHP-FPM before a switch dials a socket; tests that
	// are about it (phprun_test.go, fcgicheck_test.go) put it back.
	preSwitchCheck = func(context.Context, *Env, Site, string) phpHealth {
		return phpHealth{Checked: false, Note: "not checked in tests", passed: true}
	}
	real := guardTarStream
	guardTarStream = func(r io.Reader, dest string) (io.Reader, func() error) {
		br := bufio.NewReaderSize(r, 512)
		head, _ := br.Peek(512)
		if _, err := tar.NewReader(bytes.NewReader(head)).Next(); err != nil {
			return br, func() error { return nil }
		}
		return real(br, dest)
	}
	os.Exit(m.Run())
}
