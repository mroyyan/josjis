// Package tlsreload serves a TLS certificate and key from files and picks up a renewed pair
// without a restart: a certificate issued by certbot or another ACME client replaces the files,
// and the next handshake after the check interval uses it.
package tlsreload

import (
	"bytes"
	"crypto/tls"
	"errors"
	"os"
	"sync"
	"time"
)

// CheckEvery is how often the files are looked at (at most once per interval, on a handshake).
const CheckEvery = time.Minute

// Reloader hands out the current certificate.
type Reloader struct {
	certFile, keyFile string
	now               func() time.Time
	logf              func(msg string, err error)

	mu      sync.Mutex
	cert    *tls.Certificate
	certPEM []byte
	keyPEM  []byte
	checked time.Time
}

// New loads the pair once; a pair that cannot be loaded is an error, so a bad start is not silent.
// logf (may be nil) is told when a later reload fails; the old certificate then stays in use.
func New(certFile, keyFile string, logf func(msg string, err error)) (*Reloader, error) {
	r := &Reloader{certFile: certFile, keyFile: keyFile, now: time.Now, logf: logf}
	if err := r.load(); err != nil {
		return nil, err
	}
	r.checked = r.now()
	return r, nil
}

func (r *Reloader) load() error {
	c, err1 := os.ReadFile(r.certFile)
	k, err2 := os.ReadFile(r.keyFile)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(c, k)
	if err != nil {
		return err
	}
	r.cert, r.certPEM, r.keyPEM = &pair, c, k
	return nil
}

// GetCertificate is for tls.Config.GetCertificate.
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now := r.now(); now.Sub(r.checked) >= CheckEvery {
		r.checked = now
		c, e1 := os.ReadFile(r.certFile)
		k, e2 := os.ReadFile(r.keyFile)
		if e1 == nil && e2 == nil && (!bytes.Equal(c, r.certPEM) || !bytes.Equal(k, r.keyPEM)) {
			// A renewal writes two files; a pair that does not match yet is tried again next time.
			if err := r.load(); err != nil && r.logf != nil {
				r.logf("TLS certificate changed on disk but cannot be loaded; keeping the old one", err)
			}
		}
	}
	return r.cert, nil
}
