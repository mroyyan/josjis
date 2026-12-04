package web

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

type fakeConn struct {
	net.Conn
	remote string
	closed chan struct{}
}

func (c *fakeConn) RemoteAddr() net.Addr { return fakeAddr(c.remote) }
func (c *fakeConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}

type fakeListener struct {
	in    chan *fakeConn
	close chan struct{}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.in:
		return c, nil
	case <-l.close:
		return nil, net.ErrClosed
	}
}
func (l *fakeListener) Close() error   { close(l.close); return nil }
func (l *fakeListener) Addr() net.Addr { return fakeAddr("0.0.0.0:1") }

func newFake() *fakeListener {
	return &fakeListener{in: make(chan *fakeConn, 100), close: make(chan struct{})}
}

func (l *fakeListener) dial(remote string) *fakeConn {
	c := &fakeConn{remote: remote, closed: make(chan struct{})}
	l.in <- c
	return c
}

// acceptor runs one Accept loop for a listener, so a pending Accept is never lost.
type acceptor struct{ ch chan net.Conn }

func startAcceptor(l net.Listener) *acceptor {
	a := &acceptor{ch: make(chan net.Conn, 100)}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			a.ch <- c
		}
	}()
	return a
}

func (a *acceptor) next(wait time.Duration) (net.Conn, bool) {
	select {
	case c := <-a.ch:
		return c, true
	case <-time.After(wait):
		return nil, false
	}
}

func TestPerAddressConnectionCap(t *testing.T) {
	fl := newFake()
	l := LimitListener(fl, 100, 3, nil)
	defer l.Close()
	acc := startAcceptor(l)
	var held []net.Conn
	for i := 0; i < 3; i++ {
		fl.dial("203.0.113.5:" + itoa(1000+i))
		c, ok := acc.next(time.Second)
		if !ok {
			t.Fatalf("connection %d refused", i)
		}
		held = append(held, c)
	}
	// The fourth from the same address is closed at once and never handed to the server.
	over := fl.dial("203.0.113.5:2000")
	if _, ok := acc.next(200 * time.Millisecond); ok {
		t.Fatal("a connection over the per-address cap was accepted")
	}
	select {
	case <-over.closed:
	case <-time.After(time.Second):
		t.Fatal("the connection over the cap was not closed")
	}
	// Another address is fine.
	fl.dial("203.0.113.6:1")
	if _, ok := acc.next(time.Second); !ok {
		t.Fatal("another address was refused")
	}
	// Closing one frees a place.
	_ = held[0].Close()
	fl.dial("203.0.113.5:3000")
	if _, ok := acc.next(time.Second); !ok {
		t.Fatal("a place freed by Close was not reusable")
	}
}

func TestIPv6ConnectionCapIsPerSlash64(t *testing.T) {
	fl := newFake()
	l := LimitListener(fl, 100, 2, nil)
	defer l.Close()
	acc := startAcceptor(l)
	for i := 1; i <= 2; i++ {
		fl.dial("[2001:db8:1:2::" + itoa(i) + "]:5")
		if _, ok := acc.next(time.Second); !ok {
			t.Fatal("refused")
		}
	}
	fl.dial("[2001:db8:1:2:aaaa::9]:5")
	if _, ok := acc.next(200 * time.Millisecond); ok {
		t.Fatal("a third address of the same /64 was accepted")
	}
	fl.dial("[2001:db8:1:3::1]:5")
	if _, ok := acc.next(time.Second); !ok {
		t.Fatal("another /64 was refused")
	}
}

func TestLoopbackAndTrustedProxiesAreExemptFromThePerAddressCap(t *testing.T) {
	fl := newFake()
	l := LimitListener(fl, 100, 1, []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")})
	defer l.Close()
	acc := startAcceptor(l)
	for _, a := range []string{"127.0.0.1", "[::1]", "10.9.1.1"} {
		for i := 0; i < 4; i++ {
			fl.dial(a + ":" + itoa(100+i))
			if _, ok := acc.next(time.Second); !ok {
				t.Fatalf("%s connection %d refused", a, i)
			}
		}
	}
}

func TestTotalConnectionCapBlocksUntilOneCloses(t *testing.T) {
	fl := newFake()
	l := LimitListener(fl, 2, 0, nil)
	defer l.Close()
	acc := startAcceptor(l)
	var held []net.Conn
	for i := 0; i < 2; i++ {
		fl.dial("198.51.100." + itoa(i+1) + ":1")
		c, ok := acc.next(time.Second)
		if !ok {
			t.Fatal("refused under the cap")
		}
		held = append(held, c)
	}
	fl.dial("198.51.100.9:1")
	if _, ok := acc.next(200 * time.Millisecond); ok {
		t.Fatal("accepted over the total cap")
	}
	_ = held[1].Close()
	if _, ok := acc.next(time.Second); !ok {
		t.Fatal("not accepted after a connection closed")
	}
}
