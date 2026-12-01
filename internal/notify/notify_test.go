package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateURL(t *testing.T) {
	good := []string{"https://hooks.slack.com/services/T/B/x", "https://discord.com/api/webhooks/1/abc", "https://example.org:8443/hook?token=a", "https://8.8.8.8/x"}
	for _, u := range good {
		if _, err := ValidateURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{
		"", "http://hooks.example.com/x", "ftp://example.com", "https://", "//example.com", "example.com", "https://user:pw@example.com/x",
		"https://localhost/x", "https://a.localhost/x", "https://printer.local/x", "https://db.internal/x", "https://intranet/x",
		"https://127.0.0.1/x", "https://10.0.0.5/x", "https://192.168.1.1/x", "https://172.16.0.1/x", "https://169.254.169.254/latest/meta-data",
		"https://[::1]/x", "https://[fe80::1]/x", "https://[fd00::1]/x", "https://[::ffff:127.0.0.1]/x", "https://0.0.0.0/x", "https://100.64.0.1/x",
		"https://example.com/ x", "https://example.com/\nHost: evil", "https://example.com:0/x", "https://example.com:123456/x",
		"https://" + strings.Repeat("a", 600) + ".com", "javascript:alert(1)", "https:example.com",
	}
	for _, u := range bad {
		if _, err := ValidateURL(u); err == nil {
			t.Errorf("accepted %q", u)
		}
	}
}

func TestPublicIP(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.31.0.1", "192.168.0.1", "169.254.1.1", "::1", "fc00::1", "fe80::1", "224.0.0.1", "0.0.0.0", "::", "100.100.100.100", "198.18.0.1", "255.255.255.255", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "2002:7f00:1::1"} {
		if PublicIP(netip.MustParseAddr(s)) {
			t.Errorf("%s allowed", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"} {
		if !PublicIP(netip.MustParseAddr(s)) {
			t.Errorf("%s refused", s)
		}
	}
}

func TestTheDialRefusesInternalAddressesEvenWithoutValidation(t *testing.T) {
	hit := false
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer ts.Close()
	n := New(func(context.Context) (string, error) { return "", nil }, nil)
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader("{}"))
	_, err := n.client.Do(req)
	if err == nil || hit || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("connected to an internal address: err=%v hit=%v", err, hit)
	}
	// The address check also covers the hostname path used by validation.
	n2 := New(func(context.Context) (string, error) { return ts.URL, nil }, nil)
	if err := n2.Test(context.Background()); err == nil || hit {
		t.Fatalf("validation let an internal address through: %v", err)
	}
}

type recv struct {
	mu   sync.Mutex
	got  []payload
	code int
	hdr  http.Header
}

func (r *recv) handler(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(io.LimitReader(req.Body, 1<<16))
	var p payload
	_ = json.Unmarshal(b, &p)
	r.mu.Lock()
	r.got = append(r.got, p)
	r.hdr = req.Header
	r.mu.Unlock()
	if r.code != 0 {
		w.WriteHeader(r.code)
	}
}

func testNotifier(t *testing.T, r *recv, loc func() string) *Notifier {
	ts := httptest.NewTLSServer(http.HandlerFunc(r.handler))
	t.Cleanup(ts.Close)
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	n := New(func(context.Context) (string, error) { return loc2(ts.URL, loc), nil }, nil)
	n.AllowInternalForTests(&tls.Config{RootCAs: pool})
	return n
}

func loc2(base string, f func() string) string {
	if f == nil {
		return base + "/hook"
	}
	return f()
}

func TestMessagesAreSentAsJSONAndDeduplicated(t *testing.T) {
	r := &recv{}
	n := testNotifier(t, r, nil)
	var ticks atomic.Int64
	ticks.Store(1_800_000_000)
	now := func() time.Time { return time.Unix(ticks.Load(), 0) }
	n.SetClockForTests(now)
	n.Notify("job.failed", "wordpress.update:blog", "Task failed")
	n.Notify("job.failed", "wordpress.update:blog", "Task failed")
	n.Notify("job.failed", "backup.create:sites", "Other subject")
	n.Wait()
	if len(r.got) != 2 {
		t.Fatalf("%d sent, want 2 (one duplicate held back)", len(r.got))
	}
	var p payload
	for _, g := range r.got {
		if strings.Contains(g.Text, "Task failed") {
			p = g
		}
	}
	if !strings.Contains(p.Text, "Task failed") || p.Content != p.Text || p.Event != "job.failed" || p.Time != 1_800_000_000 {
		t.Fatalf("%+v", p)
	}
	if r.hdr.Get("Content-Type") != "application/json" {
		t.Fatal("content type")
	}
	ticks.Add(61 * 60)
	n.Notify("job.failed", "wordpress.update:blog", "Task failed")
	n.Wait()
	if len(r.got) != 3 {
		t.Fatalf("not resent after the cooldown: %d", len(r.got))
	}
	// Disk warnings wait a full day.
	n.Notify("disk.high", "/", "Disk 95%")
	ticks.Add(2 * 3600)
	n.Notify("disk.high", "/", "Disk 95%")
	n.Wait()
	if len(r.got) != 4 {
		t.Fatalf("disk cooldown: %d", len(r.got))
	}
}

func TestTestMessageIgnoresCooldownAndReportsFailure(t *testing.T) {
	r := &recv{}
	n := testNotifier(t, r, nil)
	for i := 0; i < 3; i++ {
		if err := n.Test(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.got) != 3 {
		t.Fatalf("%d", len(r.got))
	}
	r.code = 500
	if err := n.Test(context.Background()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("%v", err)
	}
	r.code = 302
	if err := n.Test(context.Background()); err == nil {
		t.Fatal("a redirect counted as success")
	}
}

func TestRedirectsAreNeverFollowed(t *testing.T) {
	internal := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { internal = true }))
	defer target.Close()
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer redir.Close()
	pool := x509.NewCertPool()
	pool.AddCert(redir.Certificate())
	pool.AddCert(target.Certificate())
	n := New(func(context.Context) (string, error) { return redir.URL, nil }, nil)
	n.AllowInternalForTests(&tls.Config{RootCAs: pool})
	_ = n.Test(context.Background())
	if internal {
		t.Fatal("followed a redirect")
	}
}

func TestNoWebhookMeansNoRequestAndNilNotifierIsSafe(t *testing.T) {
	n := New(func(context.Context) (string, error) { return "", nil }, nil)
	n.Notify("job.failed", "x", "y")
	n.Wait()
	if err := n.Test(context.Background()); err == nil {
		t.Fatal("test without a webhook succeeded")
	}
	var nilN *Notifier
	nilN.Notify("a", "b", "c")
}

func TestLongTextIsClipped(t *testing.T) {
	r := &recv{}
	n := testNotifier(t, r, nil)
	n.Notify("job.failed", "x", strings.Repeat("a", 5000))
	n.Wait()
	if len(r.got) != 1 || len(r.got[0].Text) > maxText {
		t.Fatalf("len %d", len(r.got[0].Text))
	}
}

func FuzzValidateURL(f *testing.F) {
	for _, s := range []string{"https://hooks.example.com/x", "https://127.0.0.1/x", "https://[::1]/", "https://a@b.com", "http://x.com", "https://0x7f000001/", "https://2130706433/", "https://127.1/", "https://[::ffff:7f00:1]/", "https://localhost./"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := ValidateURL(raw)
		if err != nil {
			return
		}
		if u.Scheme != "https" || u.User != nil || u.Host == "" {
			t.Fatalf("accepted %q", raw)
		}
		if a, perr := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); perr == nil && !PublicIP(a) {
			t.Fatalf("accepted a non-public address: %q", raw)
		}
	})
}
