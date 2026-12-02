// Package notify sends short messages to one webhook the administrator chose.
//
// The panel makes the request itself, so the address is treated as hostile
// input: it must be https, must not carry credentials, and the connection is
// refused when it would reach a private, loopback or otherwise internal
// address. That check runs on the address actually dialled, so a name that
// resolves to an internal address (or changes its answer between lookups) is
// still refused. Redirects are never followed.
package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxURL      = 512
	maxText     = 1000
	sendTimeout = 8 * time.Second
	// DefaultCooldown is how long the same event for the same subject is held back.
	DefaultCooldown = time.Hour
)

// cooldowns overrides DefaultCooldown for noisy events.
var cooldowns = map[string]time.Duration{"disk.high": 24 * time.Hour, "service.down": 15 * time.Minute, "service.healed": 5 * time.Minute, "test": 0, "monitor.down": 5 * time.Minute, "monitor.up": 5 * time.Minute}

var blocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16", "fec0::/10", "::/96", "192.88.99.0/24",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// PublicIP reports whether an address may be contacted.
func PublicIP(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// ValidateURL checks a webhook address and returns it parsed.
func ValidateURL(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > maxURL || strings.ContainsAny(raw, " \t\r\n\x00") {
		return nil, errors.New("the address is empty, too long or has spaces")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" {
		return nil, errors.New("the address must be a full https:// address")
	}
	if u.User != nil {
		return nil, errors.New("the address must not contain a user name or password")
	}
	h := strings.ToLower(u.Hostname())
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") || !strings.Contains(h, ".") && net.ParseIP(h) == nil {
		return nil, errors.New("the address must point to a public host")
	}
	if a, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil && !PublicIP(a) {
		return nil, errors.New("the address must not be a private or internal one")
	}
	if p := u.Port(); p != "" && (len(p) > 5 || p == "0") {
		return nil, errors.New("the port is not valid")
	}
	return u, nil
}

// Notifier sends messages, at most one per event and subject within a cooldown.
type Notifier struct {
	load func(context.Context) (string, error)
	log  *slog.Logger
	now  func() time.Time
	host string

	mu     sync.Mutex
	sent   map[string]time.Time
	client *http.Client
	wg     sync.WaitGroup

	private bool // tests only
	tlsConf *tls.Config
}

// New creates a notifier. load returns the current address, or "" when none is set.
func New(load func(context.Context) (string, error), log *slog.Logger) *Notifier {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	h, _ := os.Hostname()
	n := &Notifier{load: load, log: log, now: time.Now, host: h, sent: map[string]time.Time{}}
	n.client = n.newClient()
	return n
}

// AllowInternalForTests lets a test talk to a server on this machine, with its own certificate.
func (n *Notifier) AllowInternalForTests(c *tls.Config) {
	n.private, n.tlsConf = true, c
	n.client = n.newClient()
}

// SetClockForTests replaces the time source.
func (n *Notifier) SetClockForTests(f func() time.Time) { n.now = f }

func (n *Notifier) newClient() *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	d.Control = func(network, address string, _ syscall.RawConn) error {
		if n.private {
			return nil
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !PublicIP(ap.Addr()) {
			return errors.New("notify: refusing to connect to a non-public address")
		}
		return nil
	}
	return &http.Client{
		Timeout: sendTimeout,
		Transport: &http.Transport{
			Proxy: nil, DialContext: d.DialContext, DisableKeepAlives: true,
			TLSClientConfig: n.tlsConf, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 6 * time.Second, MaxResponseHeaderBytes: 16 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type payload struct {
	Text    string `json:"text"`
	Content string `json:"content"`
	Event   string `json:"event"`
	Host    string `json:"host"`
	Time    int64  `json:"time"`
}

func clip(s string) string {
	if len(s) > maxText {
		return s[:maxText]
	}
	return s
}

func (n *Notifier) post(ctx context.Context, event, text string) error {
	raw, err := n.load(ctx)
	if err != nil || raw == "" {
		return errors.New("no webhook is set")
	}
	u, err := ValidateURL(raw)
	if n.private {
		u, err = url.Parse(raw) // tests talk to a server on this machine
	}
	if err != nil {
		return err
	}
	text = clip(fmt.Sprintf("[%s] %s", n.host, text))
	b, _ := json.Marshal(payload{Text: text, Content: text, Event: event, Host: n.host, Time: n.now().Unix()})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Josjis")
	resp, err := n.client.Do(req)
	if err != nil {
		return errors.New("the webhook could not be reached")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the webhook answered %d", resp.StatusCode)
	}
	return nil
}

// Test sends one message now, ignoring the cooldown, and reports the result.
func (n *Notifier) Test(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return n.post(ctx, "test", "Josjis test message. Notifications are working.")
}

// Notify sends a message in the background. The same event and subject is sent
// at most once per cooldown, so a failing loop cannot flood the channel.
func (n *Notifier) Notify(event, subject, text string) {
	if n == nil {
		return
	}
	cd, ok := cooldowns[event]
	if !ok {
		cd = DefaultCooldown
	}
	key := event + "\x00" + subject
	now := n.now()
	n.mu.Lock()
	if last, seen := n.sent[key]; seen && now.Sub(last) < cd {
		n.mu.Unlock()
		return
	}
	if len(n.sent) > 1000 {
		n.sent = map[string]time.Time{}
	}
	n.sent[key] = now
	n.mu.Unlock()
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
		defer cancel()
		if err := n.post(ctx, event, text); err != nil && err.Error() != "no webhook is set" {
			n.log.Warn("notification not delivered", "event", event, "err", err)
		}
	}()
}

// Wait blocks until pending messages were tried. Tests use it.
func (n *Notifier) Wait() { n.wg.Wait() }
