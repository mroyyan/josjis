package actions

import (
	"archive/tar"
	"bufio"
	"bytes"
	"io"
	"os"
	"testing"
)

// Many tests fake root's tar with a line-based stream that is not an archive.
// The guard on tar streams (tarcap.go) would refuse those, so in tests it lets
// a stream through unchanged when its first block is not a tar header; a real
// archive still goes through the real guard.
func TestMain(m *testing.M) {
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
