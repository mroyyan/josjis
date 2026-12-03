// Package uptime holds the safe checker for uptime monitoring and the data
// model (validation, daily results) the panel stores.
//
// The checker makes requests to addresses an administrator typed, from the
// panel's own network position, so every address is treated as hostile: a name
// is resolved here, every answer must be a public address, and the connection
// is made to one of those addresses with a dialer that checks the address again
// when the socket is opened (so a name that changes its answer between the
// lookup and the connection, or a redirect to an internal address, still fails).
// Nothing from the response is ever returned except a status code, a latency
// and a fixed phrase.
//
// A ping check (ICMP echo) follows the same rules: the name is resolved here,
// every answer must be public, and the echo requests go to one of those
// addresses through an unprivileged ICMP datagram socket (see ping_linux.go),
// never through a raw socket or a ping program.
package uptime

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"josjis/internal/notify"
)

const (
	// MaxBody is how much of a response is read when a keyword is searched for.
	MaxBody       = 64 << 10
	maxRedirects  = 3
	checkTimeout  = 10 * time.Second
	dialTimeout   = 5 * time.Second
	maxHeaderSize = 16 << 10
)

// Target is what one check connects to. It is built from validated fields.
type Target struct {
	Type         string // http, tcp or ping
	Host         string
	Scheme       string // http or https
	Port         int    // 0 means the default of the scheme
	Path         string
	ExpectStatus int // 0 means any 2xx or 3xx
	Keyword      string
	// Local connects to this machine (port 80 or 443 only) instead of to what the
	// name resolves to. The name is still the Host header and the TLS name, so
	// the certificate is checked as a visitor would. For a site of this server.
	Local bool
}

// Result is the outcome of one check. Err is one of a fixed set of phrases.
type Result struct {
	OK      bool   `json:"ok"`
	Code    int    `json:"code,omitempty"`
	Millis  int64  `json:"ms"`
	Err     string `json:"err,omitempty"`
	Lost    int    `json:"lost,omitempty"` // ping: echo requests without a reply, of PingCount
	Refused bool   `json:"-"`              // the address was refused as non-public
	// Unavailable is set when a ping check could not be made at all because this
	// system does not let the panel open an ICMP datagram socket. It is not a
	// result about the target, so it must not count as a failure.
	Unavailable bool `json:"-"`
}

// Fixed phrases: the only error texts a check can produce.
const (
	ErrNonPublic = "the address is not a public one (refused)"
	ErrDNS       = "the name could not be resolved"
	ErrRefused   = "the connection was refused"
	ErrTimeout   = "timed out"
	ErrTLS       = "the TLS certificate could not be verified"
	ErrConnect   = "could not connect"
	ErrRedirects = "too many redirects"
	ErrRedirect  = "a redirect was refused"
	ErrKeyword   = "the expected text was not found"
	ErrRequest   = "the request failed"
	ErrPingLost  = "no reply to any of the echo requests"
	// ErrPingUnavailable is a note, not a check result: see Result.Unavailable.
	ErrPingUnavailable = "ping is not possible: this system does not let the panel open an ICMP echo socket (net.ipv4.ping_group_range does not include the panel's group)"
)

// Ping: a fixed number of echo requests, each waited for a fixed time. Nothing
// about them can be set from outside.
const (
	// PingCount echo requests make one ping check; it fails only when all are lost.
	PingCount   = 3
	pingWait    = 2 * time.Second        // how long one echo request is waited for
	pingGap     = 500 * time.Millisecond // the least time between two echo requests
	pingPayload = 16                     // random bytes carried by each request
)

// Checker runs checks. The zero value is ready to use.
type Checker struct {
	// Lookup resolves a name; nil uses the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// AllowPrivate is for tests only: it lets a check reach this machine.
	AllowPrivate bool
	// TLSConfig is for tests only.
	TLSConfig *tls.Config
	// Remap is for tests only: it changes the address that is really dialled
	// (after the public check) and skips the dialer's own check.
	Remap func(addr string) string
	// Echo is for tests only: it replaces the ICMP socket. It sends PingCount
	// echo requests to a and returns the round trip of each (0 when lost).
	Echo func(ctx context.Context, a netip.Addr) ([]time.Duration, error)
}

func (c *Checker) public(a netip.Addr) bool {
	return c.AllowPrivate || notify.PublicIP(a)
}

func (c *Checker) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return []netip.Addr{a}, nil
	}
	if c.Lookup != nil {
		return c.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// resolve returns the addresses of host, only when every one of them is public.
func (c *Checker) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := c.lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, errors.New(ErrDNS)
	}
	for _, a := range addrs {
		if !c.public(a) {
			return nil, errors.New(ErrNonPublic)
		}
	}
	return addrs, nil
}

// control runs when a socket is about to connect, on the address in use.
func (c *Checker) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !c.public(ap.Addr()) {
		return errors.New(ErrNonPublic)
	}
	return nil
}

// dialLocal connects to this machine's web ports, whatever the address asked
// for; any other port is refused, so a redirect cannot probe other services.
func dialLocal(ctx context.Context, network, address string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(address)
	if err != nil || (port != "80" && port != "443") {
		return nil, errors.New(ErrNonPublic)
	}
	d := &net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
}

func (c *Checker) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New(ErrConnect)
	}
	addrs, err := c.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: dialTimeout, Control: c.control}
	var last error
	for _, a := range addrs {
		target := net.JoinHostPort(a.String(), port)
		if c.Remap != nil {
			d = &net.Dialer{Timeout: dialTimeout}
			target = c.Remap(target)
		}
		conn, err := d.DialContext(ctx, network, target)
		if err == nil {
			return conn, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// classify turns an error into one of the fixed phrases.
func classify(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, ErrNonPublic):
		return ErrNonPublic, true
	case strings.Contains(msg, ErrDNS):
		return ErrDNS, false
	case strings.Contains(msg, ErrRedirects):
		return ErrRedirects, false
	case strings.Contains(msg, ErrRedirect):
		return ErrRedirect, true
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return ErrTimeout, false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return ErrRefused, false
	}
	if strings.Contains(msg, "x509:") || strings.Contains(msg, "tls:") || strings.Contains(msg, "certificate") {
		return ErrTLS, false
	}
	return ErrConnect, false
}

func (t Target) port() int {
	if t.Port != 0 {
		return t.Port
	}
	if t.Scheme == "http" {
		return 80
	}
	return 443
}

// Check runs one check.
func (c *Checker) Check(ctx context.Context, t Target) Result {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	start := time.Now()
	if t.Type == "ping" {
		// Millis is the mean round trip of the replies, not the time the check took.
		return c.ping(ctx, t.Host)
	}
	res := c.run(ctx, t)
	res.Millis = time.Since(start).Milliseconds()
	return res
}

// pingHostOK accepts a lower-case DNS name, or an address without a zone (only
// reached by tests: monitors never hold addresses). Anything else (an option
// such as -f, spaces, shell text, a zone) never gets as far as a lookup. Nothing
// is ever passed to a program, but a strange name is still refused here.
func pingHostOK(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Zone() == ""
	}
	return ValidHost(h) == nil
}

func (c *Checker) ping(ctx context.Context, host string) Result {
	if !pingHostOK(host) {
		return Result{Err: ErrRequest}
	}
	addrs, err := c.resolve(ctx, host)
	if err != nil {
		e, refused := classify(err)
		return Result{Err: e, Refused: refused}
	}
	echo := c.Echo
	if echo == nil {
		echo = systemEcho
	}
	last := errors.New(ErrConnect)
	for _, a := range addrs {
		// The same check as the TCP dialer makes when the socket opens: the address
		// in use, not the name. A zone never belongs to a public address.
		if a.Zone() != "" || !c.public(a) {
			return Result{Err: ErrNonPublic, Refused: true}
		}
		rtts, err := echo(ctx, a.Unmap())
		if errors.Is(err, errPingUnavailable) {
			return Result{Err: ErrPingUnavailable, Unavailable: true}
		}
		if err != nil {
			// This address could not be sent to (no route for its family, for
			// example): try the next one, as the TCP dialer does.
			last = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		return pingResult(rtts)
	}
	e, refused := classify(last)
	return Result{Err: e, Refused: refused}
}

// pingResult turns the round trips of PingCount requests (0 = lost) into a
// result: up when at least one came back, with the mean of those that did.
func pingResult(rtts []time.Duration) Result {
	var sum time.Duration
	got := 0
	for _, d := range rtts {
		if d > 0 {
			sum += d
			got++
		}
	}
	lost := PingCount - got
	if lost < 0 {
		lost = 0
	}
	if got == 0 {
		return Result{Err: ErrPingLost, Lost: PingCount}
	}
	return Result{OK: true, Lost: lost, Millis: (sum / time.Duration(got)).Milliseconds()}
}

func (c *Checker) run(ctx context.Context, t Target) Result {
	if t.Type == "tcp" {
		conn, err := c.dial(ctx, "tcp", net.JoinHostPort(t.Host, strconv.Itoa(t.Port)))
		if err != nil {
			e, refused := classify(err)
			return Result{Err: e, Refused: refused}
		}
		_ = conn.Close()
		return Result{OK: true}
	}
	if t.Type != "http" || (t.Scheme != "http" && t.Scheme != "https") || t.Path == "" || t.Path[0] != '/' {
		return Result{Err: ErrRequest}
	}
	u := url.URL{Scheme: t.Scheme, Host: t.Host, Path: "/"}
	if p := t.port(); (t.Scheme == "http" && p != 80) || (t.Scheme == "https" && p != 443) {
		u.Host = net.JoinHostPort(t.Host, strconv.Itoa(p))
	}
	raw := u.String()
	// The path is set as written (it was validated to be plain characters).
	raw = strings.TrimSuffix(raw, "/") + t.Path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return Result{Err: ErrRequest}
	}
	req.Header.Set("User-Agent", "Josjis-Uptime/1")
	req.Header.Set("Accept", "*/*")
	dialFn := c.dial
	if t.Local {
		dialFn = dialLocal
	}
	followRedirects := t.ExpectStatus < 300 || t.ExpectStatus > 399
	client := &http.Client{
		Timeout: checkTimeout,
		Transport: &http.Transport{
			Proxy: nil, DialContext: dialFn, DisableKeepAlives: true, DisableCompression: true,
			TLSClientConfig: c.TLSConfig, TLSHandshakeTimeout: dialTimeout, ResponseHeaderTimeout: 8 * time.Second, MaxResponseHeaderBytes: maxHeaderSize,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if !followRedirects {
				return http.ErrUseLastResponse
			}
			if len(via) > maxRedirects {
				return errors.New(ErrRedirects)
			}
			if (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.User != nil || r.URL.Hostname() == "" {
				return errors.New(ErrRedirect)
			}
			// Refuse early, with a clear reason; the dialer checks again.
			if t.Local {
				// A local check always dials this machine, so a redirect may only stay on the
				// monitored host: another name would reach a different site or a loopback-only
				// virtual host here. A move to https on the same name is fine.
				if !sameHost(r.URL, t.Host) {
					return errors.New(ErrRedirect)
				}
				return nil
			}
			if _, err := c.resolve(r.Context(), r.URL.Hostname()); err != nil {
				return errors.New(ErrRedirect + ": " + err.Error())
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		e, refused := classify(unwrapURL(err))
		return Result{Err: e, Refused: refused}
	}
	defer resp.Body.Close()
	out := Result{Code: resp.StatusCode}
	switch {
	case t.ExpectStatus != 0 && resp.StatusCode != t.ExpectStatus:
		out.Err = "unexpected status " + strconv.Itoa(resp.StatusCode)
		return out
	case t.ExpectStatus == 0 && (resp.StatusCode < 200 || resp.StatusCode > 399):
		out.Err = "unexpected status " + strconv.Itoa(resp.StatusCode)
		return out
	}
	if t.Keyword != "" {
		b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
		if err != nil && len(b) == 0 {
			out.Err = ErrRequest
			return out
		}
		if !strings.Contains(string(b), t.Keyword) {
			out.Err = ErrKeyword
			return out
		}
	}
	out.OK = true
	return out
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue
	}
	return err
}

// sameHost reports whether a redirect target names the monitored host.
func sameHost(u *url.URL, host string) bool {
	return strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), strings.TrimSuffix(host, "."))
}
