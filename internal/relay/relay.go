package relay

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"josjis/internal/wire"
)

// ServerTLS returns the TLS settings for the listening side: TLS 1.3, a client
// certificate is mandatory, and it must be one whose fingerprint is currently
// in the authorization file (read at every handshake, so removing a line takes
// effect at once).
func ServerTLS(cert tls.Certificate, authorizedPath string) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
		ClientAuth:   tls.RequireAnyClientCert,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("relay: no client certificate")
			}
			cert, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return errors.New("relay: bad client certificate")
			}
			if time.Now().After(cert.NotAfter) || time.Now().Before(cert.NotBefore) {
				return errors.New("relay: client certificate is not valid now")
			}
			auth, err := ReadAuthorized(authorizedPath)
			if err != nil {
				return errors.New("relay: cannot read the authorization file")
			}
			got := Fingerprint(raw[0])
			for fp := range auth {
				if subtle.ConstantTimeCompare([]byte(fp), []byte(got)) == 1 {
					return nil
				}
			}
			return errors.New("relay: this panel is not authorized")
		},
	}
}

// ClientTLS returns the settings for the panel's side: it presents its own
// certificate and accepts only the server certificate with the pinned
// fingerprint.
func ClientTLS(cert tls.Certificate, serverFingerprint string) *tls.Config {
	return &tls.Config{
		Certificates:       []tls.Certificate{cert},
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, //nolint:gosec // replaced by pinning below
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("relay: the server presented no certificate")
			}
			if subtle.ConstantTimeCompare([]byte(Fingerprint(raw[0])), []byte(serverFingerprint)) != 1 {
				return errors.New("relay: the server's certificate is not the one you pinned")
			}
			return nil
		},
	}
}

// Server forwards authorized panels' requests to the local agent.
type Server struct {
	Socket       string
	Log          *slog.Logger
	MaxConns     int
	MaxRequests  int
	IdleTimeout  time.Duration
	AgentTimeout time.Duration

	sem chan struct{}
	wg  sync.WaitGroup
}

func (s *Server) init() {
	if s.Log == nil {
		s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if s.MaxConns == 0 {
		s.MaxConns = 8
	}
	if s.MaxRequests == 0 {
		s.MaxRequests = 1000
	}
	if s.IdleTimeout == 0 {
		s.IdleTimeout = 2 * time.Minute
	}
	if s.AgentTimeout == 0 {
		s.AgentTimeout = 25 * time.Minute
	}
	s.sem = make(chan struct{}, s.MaxConns)
}

// Serve accepts connections from an already TLS-wrapped listener until it is closed.
func (s *Server) Serve(ln net.Listener) error {
	s.init()
	for {
		s.sem <- struct{}{}
		c, err := ln.Accept()
		if err != nil {
			<-s.sem
			s.wg.Wait()
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.sem }()
			s.handle(c)
		}()
	}
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	if tc, ok := c.(*tls.Conn); ok {
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			s.Log.Warn("relay handshake refused", "from", c.RemoteAddr().String(), "err", err)
			return
		}
	}
	for i := 0; i < s.MaxRequests; i++ {
		_ = c.SetDeadline(time.Now().Add(s.IdleTimeout))
		var req wire.Request
		if err := wire.ReadFrame(c, &req); err != nil {
			return
		}
		resp := s.forward(&req)
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := wire.WriteFrame(c, resp); err != nil {
			return
		}
	}
}

// forward sends one request to the local agent on its own connection.
func (s *Server) forward(req *wire.Request) wire.Response {
	unavailable := wire.Response{ID: req.ID, OK: false, Error: &wire.ErrorBody{Code: "failed", Message: "the agent on that server is not reachable"}}
	d := net.Dialer{Timeout: 3 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), s.AgentTimeout)
	defer cancel()
	uc, err := d.DialContext(ctx, "unix", s.Socket)
	if err != nil {
		return unavailable
	}
	defer uc.Close()
	_ = uc.SetDeadline(time.Now().Add(s.AgentTimeout))
	if err := wire.WriteFrame(uc, req); err != nil {
		return unavailable
	}
	var resp wire.Response
	if err := wire.ReadFrame(uc, &resp); err != nil {
		return unavailable
	}
	return resp
}

// Listen starts a TLS listener.
func Listen(addr string, cfg *tls.Config) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return tls.NewListener(ln, cfg), nil
}
