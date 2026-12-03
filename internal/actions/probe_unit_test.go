package actions

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
)

type probeRunner struct {
	out  string
	err  error
	args []string
	bin  string
}

func (p *probeRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	p.bin, p.args = bin, args
	return []byte(p.out + "\n"), p.err
}

// The agent's own process may only use Unix sockets, so the probe's
// connection is made by a throwaway unit that can reach that one address only.
func TestTheProbeRunsInAThrowawayUnitThatReachesOnlyThatAddress(t *testing.T) {
	cases := map[string]struct {
		out  string
		err  error
		want error
	}{
		"ok":          {"ok", nil, nil},
		"refused":     {"refused", errors.New("exit status 1"), syscall.ECONNREFUSED},
		"timeout":     {"timeout", errors.New("exit status 1"), context.DeadlineExceeded},
		"unreachable": {"unreachable", errors.New("exit status 1"), nil},
		"no systemd":  {"", errors.New("exec failed"), nil},
	}
	for name, c := range cases {
		r := &probeRunner{out: c.out, err: c.err}
		err := replDial(context.Background(), &Env{Run: r}, "10.0.0.2:3306")
		switch {
		case name == "ok" && err != nil, name == "unreachable" && err == nil, name == "no systemd" && err == nil:
			t.Errorf("%s: %v", name, err)
		case c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: %v", name, err)
		}
		if r.bin != "/usr/bin/systemd-run" {
			t.Fatalf("%s: ran %s", name, r.bin)
		}
		j := strings.Join(r.args, " ")
		for _, must := range []string{"DynamicUser=yes", "RestrictAddressFamilies=AF_INET", "IPAddressDeny=any", "IPAddressAllow=10.0.0.2", "CapabilityBoundingSet=", "probe-tcp 10.0.0.2:3306"} {
			if !strings.Contains(j, must) {
				t.Fatalf("%s: %q missing from %s", name, must, j)
			}
		}
	}
}

func TestProbeTCPSaysOneWord(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	addr := l.Addr().String()
	if got := ProbeTCP(context.Background(), addr); got != "ok" {
		t.Fatalf("%q", got)
	}
	l.Close()
	if got := ProbeTCP(context.Background(), addr); got != "refused" {
		t.Fatalf("%q", got)
	}
}
