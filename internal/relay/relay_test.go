package relay

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"josjis/internal/agentclient"
	"josjis/internal/wire"
)

type rig struct {
	addr      string
	serverFP  string
	clientTLS func(fp string) *tls.Config
	authPath  string
	clientFP  string
	ln        net.Listener
	hits      chan wire.Request
}

func newRig(t *testing.T, agentUp bool) *rig {
	t.Helper()
	dir := t.TempDir()
	sc, sfp, err := LoadOrCreateIdentity(filepath.Join(dir, "server"), "relay")
	if err != nil {
		t.Fatal(err)
	}
	cc, cfp, err := LoadOrCreateIdentity(filepath.Join(dir, "client"), "panel")
	if err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(dir, "authorized")
	if err := Authorize(auth, cfp, "main panel"); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "a.sock")
	r := &rig{serverFP: sfp, authPath: auth, clientFP: cfp, hits: make(chan wire.Request, 100)}
	if agentUp {
		al, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = al.Close() })
		go func() {
			for {
				c, err := al.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					var req wire.Request
					if wire.ReadFrame(c, &req) != nil {
						return
					}
					r.hits <- req
					_ = wire.WriteFrame(c, wire.Response{ID: req.ID, OK: true, Result: json.RawMessage(`{"hello":"` + req.Action + `"}`)})
				}()
			}
		}()
	}
	ln, err := Listen("127.0.0.1:0", ServerTLS(sc, auth))
	if err != nil {
		t.Fatal(err)
	}
	r.ln, r.addr = ln, ln.Addr().String()
	srv := &Server{Socket: sock, IdleTimeout: 5 * time.Second, AgentTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() { _ = srv.Serve(ln); close(done) }()
	t.Cleanup(func() { _ = ln.Close(); <-done })
	r.clientTLS = func(fp string) *tls.Config { return ClientTLS(cc, fp) }
	return r
}

func (r *rig) client(cfg *tls.Config) *agentclient.Client {
	c := agentclient.New("")
	c.Timeout = 5 * time.Second
	c.Dial = func(ctx context.Context) (net.Conn, error) {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 3 * time.Second}, Config: cfg}
		return d.DialContext(ctx, "tcp", r.addr)
	}
	return c
}

var actor = wire.Actor{User: "owner", Role: "admin", IP: "127.0.0.1"}

func TestAnAuthorizedPanelReachesTheAgentAndTheRequestArrivesIntact(t *testing.T) {
	r := newRig(t, true)
	c := r.client(r.clientTLS(r.serverFP))
	res, err := c.Do(context.Background(), "system.info", nil, actor, 12345)
	if err != nil || !strings.Contains(string(res), "system.info") {
		t.Fatalf("%s %v", res, err)
	}
	req := <-r.hits
	if req.Action != "system.info" || req.Actor != actor || req.ReauthAt != 12345 {
		t.Fatalf("%+v", req)
	}
	// Several requests on separate connections keep working.
	for i := 0; i < 5; i++ {
		if _, err := c.Do(context.Background(), "service.status", map[string]string{"service": "nginx"}, actor, 0); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnUnknownPanelCertificateIsRefused(t *testing.T) {
	r := newRig(t, true)
	other, _, _ := LoadOrCreateIdentity(t.TempDir(), "intruder")
	c := r.client(ClientTLS(other, r.serverFP))
	if _, err := c.Do(context.Background(), "system.info", nil, actor, 0); err == nil {
		t.Fatal("an unauthorized certificate got through")
	}
	select {
	case req := <-r.hits:
		t.Fatalf("the agent saw %+v", req)
	default:
	}
	// No certificate at all.
	cfg := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13} //nolint:gosec
	if _, err := r.client(cfg).Do(context.Background(), "system.info", nil, actor, 0); err == nil {
		t.Fatal("a client without a certificate got through")
	}
	// TLS 1.2 is refused.
	cfg12 := &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12} //nolint:gosec
	if _, err := r.client(cfg12).Do(context.Background(), "system.info", nil, actor, 0); err == nil {
		t.Fatal("TLS 1.2 accepted")
	}
}

func TestThePanelRefusesAServerThatIsNotTheOnePinned(t *testing.T) {
	r := newRig(t, true)
	c := r.client(r.clientTLS(strings.Repeat("0", 64)))
	if _, err := c.Do(context.Background(), "system.info", nil, actor, 0); err == nil {
		t.Fatal("connected to an unpinned server")
	}
	select {
	case <-r.hits:
		t.Fatal("a request was sent to an unpinned server")
	default:
	}
}

func TestRemovingAnAuthorizationTakesEffectAtOnce(t *testing.T) {
	r := newRig(t, true)
	c := r.client(r.clientTLS(r.serverFP))
	if _, err := c.Do(context.Background(), "system.info", nil, actor, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.authPath, []byte("# nobody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), "system.info", nil, actor, 0); err == nil {
		t.Fatal("still authorized after the line was removed")
	}
}

func TestHostileFramesAreDroppedAndAgentOutageIsReported(t *testing.T) {
	r := newRig(t, true)
	// Garbage, an oversized length and an unknown field must not reach the agent.
	for _, raw := range [][]byte{
		[]byte("not a frame at all"),
		{0xff, 0xff, 0xff, 0xff},
		{0, 0, 0, 0},
	} {
		c, err := tls.Dial("tcp", r.addr, r.clientTLS(r.serverFP))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write(raw)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 16)
		if n, _ := c.Read(buf); n != 0 {
			t.Errorf("answer to garbage: %q", buf[:n])
		}
		c.Close()
	}
	c, _ := tls.Dial("tcp", r.addr, r.clientTLS(r.serverFP))
	body := `{"id":"abc","action":"x","actor":{"user":"owner","role":"admin"},"evil":true}`
	hdr := []byte{0, 0, 0, byte(len(body))}
	_, _ = c.Write(append(hdr, body...))
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 16)
	if n, _ := c.Read(buf); n != 0 {
		t.Error("an unknown field was forwarded")
	}
	c.Close()
	select {
	case req := <-r.hits:
		t.Fatalf("hostile input reached the agent: %+v", req)
	default:
	}

	down := newRig(t, false)
	_, err := down.client(down.clientTLS(down.serverFP)).Do(context.Background(), "system.info", nil, actor, 0)
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("%v", err)
	}
}

func TestFingerprintsAndAuthorizationFile(t *testing.T) {
	for _, s := range []string{strings.Repeat("a", 64), strings.ToUpper(strings.Repeat("ab", 32)), "sha256=" + strings.Repeat("cd", 32)} {
		if _, err := NormalizeFingerprint(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	colons := strings.Repeat("ab:", 31) + "ab"
	if fp, err := NormalizeFingerprint(colons); err != nil || len(fp) != 64 {
		t.Errorf("colon form: %v", err)
	}
	for _, s := range []string{"", "xyz", strings.Repeat("a", 63), strings.Repeat("g", 64), strings.Repeat("a", 65)} {
		if _, err := NormalizeFingerprint(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	p := filepath.Join(t.TempDir(), "sub", "authorized")
	if err := Authorize(p, strings.Repeat("a", 64), "x\ny"); err == nil {
		t.Error("label with a newline accepted")
	}
	if err := Authorize(p, strings.Repeat("a", 64), "home"); err != nil {
		t.Fatal(err)
	}
	if err := Authorize(p, strings.Repeat("a", 64), "again"); err != nil {
		t.Fatal(err)
	}
	m, _ := ReadAuthorized(p)
	if len(m) != 1 || m[strings.Repeat("a", 64)] != "home" {
		t.Fatalf("%v", m)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestIdentityIsStableAndPrivate(t *testing.T) {
	dir := t.TempDir()
	_, fp1, err := LoadOrCreateIdentity(dir, "x")
	if err != nil {
		t.Fatal(err)
	}
	_, fp2, _ := LoadOrCreateIdentity(dir, "x")
	if fp1 != fp2 || len(fp1) != 64 {
		t.Fatal("the identity changed between loads")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "key.pem")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
}
