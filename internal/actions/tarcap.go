package actions

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"sync"

	"golang.org/x/sys/unix"
)

// Root's GNU tar unpacks streams that a site's own user produced (a staging
// copy, a push, a restore). Such a stream could claim huge or sparse files, or
// millions of empty ones, and fill the disk or its inodes. Every such stream
// is therefore read through a guard that parses it as it passes and stops it
// once it goes over what the destination can take.

// tarLimits bound one unpack.
type tarLimits struct {
	Bytes    int64 // bytes of the stream itself
	Unpacked int64 // sum of the sizes the members declare (sparse files count in full)
	Entries  int64 // members of any kind
}

var errTarOverLimit = errors.New("actions: the archive is larger than the space or file count allowed for it")

const (
	tarDefaultBytes   = 64 << 30
	tarDefaultEntries = 2_000_000
	tarSpaceReserve   = 1 << 30 // left free on the disk whatever happens
	tarInodeReserve   = 20_000
)

// unpackLimits is what an unpack into dest may use: the free space of its file
// system less a reserve, never more than the defaults. A test may replace it.
var unpackLimits = func(dest string) tarLimits {
	l := tarLimits{Bytes: tarDefaultBytes, Unpacked: tarDefaultBytes, Entries: tarDefaultEntries}
	var st unix.Statfs_t
	if unix.Statfs(dest, &st) != nil {
		return l
	}
	if free := int64(st.Bavail)*int64(st.Bsize) - tarSpaceReserve; free < l.Bytes {
		if free < 0 {
			free = 0
		}
		l.Bytes, l.Unpacked = free, free
	}
	if st.Files > 0 { // file systems without an inode count report 0
		if files := int64(st.Ffree) - tarInodeReserve; files < l.Entries {
			if files < 0 {
				files = 0
			}
			l.Entries = files
		}
	}
	return l
}

// guardTarStream wraps a tar stream on its way to root's tar. A test whose
// fake tar is not a real archive replaces it.
var guardTarStream = func(r io.Reader, dest string) (io.Reader, func() error) {
	g := newTarGuard(r, unpackLimits(dest))
	return g, g.Close
}

// tarGuard passes a stream through unchanged while a second reader parses a
// copy of it as a tar archive and counts. Once a limit is passed, or the copy is
// not a valid archive, the stream ends with an error.
type tarGuard struct {
	r    io.Reader
	lim  tarLimits
	n    int64
	pw   *io.PipeWriter
	done chan struct{}

	mu  sync.Mutex
	bad error
	end bool
}

func newTarGuard(r io.Reader, lim tarLimits) *tarGuard {
	pr, pw := io.Pipe()
	g := &tarGuard{r: r, lim: lim, pw: pw, done: make(chan struct{})}
	go g.inspect(pr)
	return g
}

func (g *tarGuard) fail(err error) {
	g.mu.Lock()
	if g.bad == nil {
		g.bad = err
	}
	g.mu.Unlock()
}

func (g *tarGuard) failed() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.bad
}

func (g *tarGuard) inspect(pr *io.PipeReader) {
	defer close(g.done)
	defer func() { _, _ = io.Copy(io.Discard, pr) }()
	tr := tar.NewReader(pr)
	var entries, unpacked int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			g.fail(fmt.Errorf("actions: the archive is not valid: %w", err))
			return
		}
		entries++
		if h.Size > 0 {
			unpacked += h.Size
		}
		if entries > g.lim.Entries || unpacked > g.lim.Unpacked || h.Size < 0 {
			g.fail(errTarOverLimit)
			return
		}
	}
}

func (g *tarGuard) Read(p []byte) (int, error) {
	if err := g.failed(); err != nil {
		return 0, err
	}
	if g.end {
		return 0, io.EOF
	}
	n, err := g.r.Read(p)
	if n > 0 {
		g.n += int64(n)
		if g.n > g.lim.Bytes {
			g.fail(errTarOverLimit)
			_ = g.pw.CloseWithError(errTarOverLimit)
			return 0, errTarOverLimit
		}
		if _, werr := g.pw.Write(p[:n]); werr != nil {
			if e := g.failed(); e != nil {
				return 0, e
			}
		}
		if e := g.failed(); e != nil {
			return 0, e
		}
	}
	if err == io.EOF {
		// The whole stream was seen: wait for the parser's verdict before tar
		// is told that the archive is complete.
		_ = g.pw.Close()
		<-g.done
		g.end = true
		if e := g.failed(); e != nil {
			return n, e
		}
		return n, io.EOF
	}
	if err != nil {
		_ = g.pw.CloseWithError(err)
	}
	return n, err
}

// Close stops the parser; it reports a limit that was passed.
func (g *tarGuard) Close() error {
	_ = g.pw.CloseWithError(io.ErrClosedPipe)
	<-g.done
	return g.failed()
}
