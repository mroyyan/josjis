// Package secretbox encrypts small secrets at rest with XChaCha20-Poly1305.
//
// Every sealed value is bound to a context string (additional data) so that a
// ciphertext copied from one place, for example a user's TOTP secret, cannot
// be replayed in another, for example an environment variable.
package secretbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	KeySize = chacha20poly1305.KeySize // 32
	version = byte(1)
)

var (
	ErrBadKey     = errors.New("secretbox: key must be 32 bytes")
	ErrCorrupt    = errors.New("secretbox: ciphertext is corrupt or the key or context is wrong")
	ErrKeyMode    = errors.New("secretbox: key file must not be readable by group or others")
	ErrKeyNotFile = errors.New("secretbox: key path is not a regular file")
)

// Box seals and opens values with one key.
type Box struct {
	key [KeySize]byte
}

// New returns a Box for a 32 byte key.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, ErrBadKey
	}
	b := &Box{}
	copy(b.key[:], key)
	return b, nil
}

// Seal encrypts plaintext. The output is version || nonce || ciphertext.
func (b *Box) Seal(plaintext []byte, context string) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(b.key[:])
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("secretbox: random: %w", err)
	}
	out := make([]byte, 0, 1+len(nonce)+len(plaintext)+aead.Overhead())
	out = append(out, version)
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, plaintext, aad(context))
	return out, nil
}

// Open decrypts a value produced by Seal with the same context.
func (b *Box) Open(sealed []byte, context string) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(b.key[:])
	if err != nil {
		return nil, err
	}
	if len(sealed) < 1+aead.NonceSize()+aead.Overhead() || sealed[0] != version {
		return nil, ErrCorrupt
	}
	nonce := sealed[1 : 1+aead.NonceSize()]
	pt, err := aead.Open(nil, nonce, sealed[1+aead.NonceSize():], aad(context))
	if err != nil {
		return nil, ErrCorrupt
	}
	return pt, nil
}

// Zero wipes the key from memory. The Box must not be used afterwards.
func (b *Box) Zero() {
	for i := range b.key {
		b.key[i] = 0
	}
}

func aad(context string) []byte { return []byte("josjis/v1/" + context) }

// LoadOrCreateKey reads a 32 byte key from path, creating it with a random
// value if it does not exist. The file must be a regular file with mode 0600
// (or stricter) and the containing directory must not be writable by others.
func LoadOrCreateKey(path string) ([]byte, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if di, err := os.Stat(dir); err != nil {
		return nil, err
	} else if di.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("secretbox: directory %s is writable by group or others", dir)
	}

	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		key := make([]byte, KeySize)
		if _, err := io.ReadFull(rand.Reader, key); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(key); err != nil {
			f.Close()
			return nil, err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		return key, nil
	case err != nil:
		return nil, err
	}

	if !fi.Mode().IsRegular() {
		return nil, ErrKeyNotFile
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, ErrKeyMode
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(key) != KeySize {
		return nil, ErrBadKey
	}
	return key, nil
}
