// Package remote is the panel's side of managing other servers: it keeps the
// panel's own client certificate and builds an agent client for a registered
// server, pinned to that server's certificate.
package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/relay"
	"josjis/internal/store"
)

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)

// ValidateName accepts short lower-case names; "local" is this server.
func ValidateName(n string) error {
	if n == "local" || !nameRe.MatchString(n) {
		return errors.New("the name must be 2 to 31 lower case letters, digits or - and start with a letter; \"local\" is taken")
	}
	return nil
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// ValidateAddr accepts host:port with a name or an IP address.
func ValidateAddr(a string) error {
	host, port, err := net.SplitHostPort(a)
	if err != nil {
		return errors.New("the address must look like host:port")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return errors.New("the port is not valid")
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err != nil && !hostRe.MatchString(host) {
		return errors.New("the host is not a valid name or address")
	}
	return nil
}

// Manager builds clients for registered servers.
type Manager struct {
	DB   *store.DB
	cert tls.Certificate
	fp   string
}

// New loads or creates the panel's client identity inside dir.
func New(db *store.DB, dir string) (*Manager, error) {
	cert, fp, err := relay.LoadOrCreateIdentity(filepath.Join(dir, "remote"), "josjis-panel")
	if err != nil {
		return nil, err
	}
	return &Manager{DB: db, cert: cert, fp: fp}, nil
}

// Fingerprint is what the other server must authorize.
func (m *Manager) Fingerprint() string { return m.fp }

// ErrUnknown is returned for a name that is not registered.
var ErrUnknown = errors.New("remote: no such server")

// Client returns an agent client for one registered server.
func (m *Manager) Client(ctx context.Context, name string) (*agentclient.Client, error) {
	s, err := m.DB.GetServer(ctx, name)
	if err != nil {
		return nil, ErrUnknown
	}
	return m.ClientFor(*s), nil
}

// ClientFor builds a client for a server that may not be saved yet.
func (m *Manager) ClientFor(s store.Server) *agentclient.Client {
	cfg := relay.ClientTLS(m.cert, s.Fingerprint)
	c := agentclient.New("")
	c.Dial = func(ctx context.Context) (net.Conn, error) {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: cfg}
		return d.DialContext(ctx, "tcp", s.Addr)
	}
	return c
}
