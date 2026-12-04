package web

import (
	"net"
	"net/netip"
	"sync"

	"josjis/internal/ratelimit"
)

// Limits on connections to the panel's listener, so slow or idle connections cannot use up its
// descriptors and memory: this many at once in all, and this many from one address (an IPv6
// client counted by its /64). Loopback and the trusted proxies are exempt from the per-address
// cap, because every visitor behind a proxy arrives from the proxy's address.
const (
	MaxConns        = 256
	MaxConnsPerAddr = 16
)

type limitListener struct {
	net.Listener
	sem     chan struct{}
	perAddr int
	exempt  func(netip.Addr) bool
	done    chan struct{}
	once    sync.Once

	mu     sync.Mutex
	counts map[string]int
}

// LimitListener wraps l with the connection caps. total and perAddr below 1 mean no cap of that kind.
// trusted are the proxies (besides loopback) that are exempt from the per-address cap.
func LimitListener(l net.Listener, total, perAddr int, trusted []netip.Prefix) net.Listener {
	ll := &limitListener{Listener: l, perAddr: perAddr, done: make(chan struct{}), counts: map[string]int{}}
	if total > 0 {
		ll.sem = make(chan struct{}, total)
	}
	ll.exempt = func(a netip.Addr) bool {
		if a.IsLoopback() {
			return true
		}
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	return ll
}

func (l *limitListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

func (l *limitListener) acquire() bool {
	if l.sem == nil {
		return true
	}
	select {
	case l.sem <- struct{}{}:
		return true
	case <-l.done:
		return false
	}
}

func (l *limitListener) release() {
	if l.sem != nil {
		<-l.sem
	}
}

// Accept blocks while the total cap is reached (waiting connections queue in the kernel's backlog)
// and closes at once a connection that would exceed its address's cap.
func (l *limitListener) Accept() (net.Conn, error) {
	for {
		if !l.acquire() {
			return nil, net.ErrClosed
		}
		c, err := l.Listener.Accept()
		if err != nil {
			l.release()
			return nil, err
		}
		key := ""
		if l.perAddr > 0 {
			if ap, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil && !l.exempt(ap.Addr().Unmap()) {
				key = ratelimit.Bucket(ap.Addr().String())
			}
		}
		if key != "" {
			l.mu.Lock()
			if l.counts[key] >= l.perAddr {
				l.mu.Unlock()
				_ = c.Close()
				l.release()
				continue
			}
			l.counts[key]++
			l.mu.Unlock()
		}
		return &limitConn{Conn: c, l: l, key: key}, nil
	}
}

type limitConn struct {
	net.Conn
	l    *limitListener
	key  string
	once sync.Once
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if c.key != "" {
			c.l.mu.Lock()
			if c.l.counts[c.key]--; c.l.counts[c.key] <= 0 {
				delete(c.l.counts, c.key)
			}
			c.l.mu.Unlock()
		}
		c.l.release()
	})
	return err
}
