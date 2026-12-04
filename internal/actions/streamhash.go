package actions

import (
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
)

// The agent runs with MemoryMax=64M, so a download or a file a site can write
// is never read whole into memory: it is streamed through a hash and, when it
// has to be kept, copied in pieces.

// errHashMismatch is returned when a streamed file does not match its checksum.
var errHashMismatch = errors.New("actions: the file does not match its checksum")

// hashFileStream hashes a file in pieces and returns the hex digest. A file
// larger than max is refused with ErrTooBig, so a file that grew cannot be
// read without end.
func hashFileStream(env *Env, path string, h hash.Hash, max int64) (string, error) {
	in, err := env.Files.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	n, err := io.Copy(h, io.LimitReader(in, max+1))
	if err != nil {
		return "", err
	}
	if n > max {
		return "", ErrTooBig
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// aborter is implemented by a writer that can drop what it has written
// instead of committing it on Close.
type aborter interface{ Abort() }

// copyVerified copies src to dst in pieces, hashing what is written, and
// leaves dst in place only when the digest is want. The same bytes are hashed
// and written, so the file cannot change between the check and the copy.
func copyVerified(env *Env, src, dst string, mode os.FileMode, h hash.Hash, want string, max int64) error {
	in, err := env.Files.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := env.Files.Create(dst, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.TeeReader(io.LimitReader(in, max+1), h))
	bad := err
	if bad == nil && n > max {
		bad = ErrTooBig
	}
	if bad == nil && hex.EncodeToString(h.Sum(nil)) != want {
		bad = errHashMismatch
	}
	if bad != nil {
		if a, ok := out.(aborter); ok {
			a.Abort()
		} else {
			_ = out.Close()
			_ = env.Files.Remove(dst)
		}
		return bad
	}
	return out.Close()
}

// linkLocalDeny is added to every short-lived unit that is allowed network
// access (downloads, git clones, WP-CLI, release commands): link-local
// addresses are where cloud providers keep the instance metadata service
// (169.254.169.254, with credentials), and nothing these units do needs them.
// Loopback (the databases) and private ranges are not affected.
const linkLocalDeny = "--property=IPAddressDeny=169.254.0.0/16 fe80::/10"

// Caps for files a site (or its user) controls and the agent reads whole.
const (
	// smallSiteFile bounds wp-config.php and similar configuration files.
	smallSiteFile = 256 << 10
	// pluginHeadBytes is how much of a plugin's main file is searched for its header.
	pluginHeadBytes = 8 << 10
)

// readBounded reads a file of at most max bytes. A larger file is refused with
// ErrTooBig; it is never read past max+1 bytes.
func readBounded(env *Env, path string, max int64) ([]byte, error) {
	in, err := env.Files.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	b, err := io.ReadAll(io.LimitReader(in, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrTooBig
	}
	return b, nil
}

// readHead reads at most n bytes from the start of a file, however large it is.
func readHead(env *Env, path string, n int64) ([]byte, error) {
	in, err := env.Files.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return io.ReadAll(io.LimitReader(in, n))
}
