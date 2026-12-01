package web

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"josjis/internal/notify"
)

type hookServer struct {
	ts   *httptest.Server
	mu   sync.Mutex
	msgs []map[string]any
}

func (f *fixture) hook() *hookServer {
	h := &hookServer{}
	h.ts = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		h.mu.Lock()
		h.msgs = append(h.msgs, m)
		h.mu.Unlock()
	}))
	f.t.Cleanup(h.ts.Close)
	pool := x509.NewCertPool()
	pool.AddCert(h.ts.Certificate())
	n := notify.New(f.s.loadWebhook, nil)
	n.AllowInternalForTests(&tls.Config{RootCAs: pool})
	f.s.notifier = n
	sealed, err := f.box.Seal([]byte(h.ts.URL+"/secret-token-123"), webhookContext)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.db.SetSetting(context.Background(), webhookKey, sealed); err != nil {
		f.t.Fatal(err)
	}
	return h
}

func (h *hookServer) text(t *testing.T, f *fixture) string {
	t.Helper()
	f.s.notifier.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, m := range h.msgs {
		out = append(out, m["text"].(string))
	}
	return strings.Join(out, "\n")
}

func TestNotificationSettingsAreAdminOnlyValidatedAndSealed(t *testing.T) {
	f := setup(t, false)
	admin, ops := f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	for _, m := range []struct{ method, path string }{{"GET", "/api/v1/notifications"}, {"POST", "/api/v1/notifications"}, {"POST", "/api/v1/notifications/test"}} {
		if w := ops.do(m.method, m.path, map[string]string{"url": "https://hooks.example.com/x"}); w.Code != 403 {
			t.Errorf("operator %s %s: %d", m.method, m.path, w.Code)
		}
	}
	if w := admin.do("POST", "/api/v1/notifications", map[string]string{"url": "https://hooks.example.com/x"}); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	admin.reauthed("owner")
	for _, u := range []string{"http://hooks.example.com/x", "https://127.0.0.1/x", "https://169.254.169.254/latest", "https://user:pw@hooks.example.com/x", "https://localhost/x", "javascript:alert(1)"} {
		if w := admin.do("POST", "/api/v1/notifications", map[string]string{"url": u}); w.Code != 400 {
			t.Errorf("%s accepted: %d", u, w.Code)
		}
	}
	if _, err := f.db.GetSetting(context.Background(), webhookKey); err == nil {
		t.Fatal("a refused address was stored")
	}
	const full = "https://hooks.example.com/services/T000/B000/SECRETTOKEN"
	if w := admin.do("POST", "/api/v1/notifications", map[string]string{"url": full}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	raw, err := f.db.GetSetting(context.Background(), webhookKey)
	if err != nil || strings.Contains(string(raw), "hooks.example.com") || strings.Contains(string(raw), "SECRETTOKEN") {
		t.Fatalf("the address is stored in the clear: %q %v", raw, err)
	}
	w := admin.do("GET", "/api/v1/notifications", nil)
	if !strings.Contains(body(w), `"configured":true`) || !strings.Contains(body(w), "hooks.example.com") || strings.Contains(body(w), "SECRETTOKEN") {
		t.Fatalf("GET leaks or hides: %s", body(w))
	}
	list, _ := f.db.AuditList(context.Background(), 100)
	for _, e := range list {
		if strings.Contains(e.Target+e.Action+e.Result, "SECRETTOKEN") {
			t.Fatalf("token in the audit log: %+v", e)
		}
	}
	admin.reauthed("owner")
	if w := admin.do("POST", "/api/v1/notifications", map[string]string{"url": ""}); w.Code != 200 {
		t.Fatalf("clear: %d", w.Code)
	}
	if w := admin.do("GET", "/api/v1/notifications", nil); !strings.Contains(body(w), `"configured":false`) {
		t.Fatalf("%s", body(w))
	}
}

func TestAlertsAreSentForFailedTasksIsolationAndLockouts(t *testing.T) {
	f := setup(t, false)
	h := f.hook()
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")

	if w := admin.do("POST", "/api/v1/notifications/test", nil); w.Code != 200 {
		t.Fatalf("test message: %d %s", w.Code, body(w))
	}
	if !strings.Contains(h.text(t, f), "test message") {
		t.Fatal("no test message")
	}

	f.agent.err = errors.New("boom")
	w := admin.do("POST", "/api/v1/components/nginx/install", "")
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	id := jobID(t, body(w))
	for i := 0; !strings.Contains(body(admin.do("GET", "/api/v1/jobs/"+id, nil)), `"state":"failed"`); i++ {
		if i > 300 {
			t.Fatal("job never failed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := h.text(t, f)
	if !strings.Contains(got, "component.install") || !strings.Contains(got, "failed") {
		t.Fatalf("no failure alert: %q", got)
	}
	if strings.Contains(got, "secret-token") {
		t.Fatal("the webhook address leaked into a message")
	}

	f.agent.err = nil
	if w := admin.do("POST", "/api/v1/sites/blog.example.com/isolate", nil); w.Code != 200 {
		t.Fatalf("isolate: %d %s", w.Code, body(w))
	}
	if !strings.Contains(h.text(t, f), "blog.example.com was isolated") {
		t.Fatalf("no isolation alert: %q", h.text(t, f))
	}

	bad := f.browser()
	for i := 0; i < lockAfter; i++ {
		bad.do("POST", "/api/v1/auth/login", map[string]string{"username": "reader", "password": "wrong password here"})
	}
	if !strings.Contains(h.text(t, f), "Account reader was locked") {
		t.Fatalf("no lockout alert: %q", h.text(t, f))
	}
}

func TestNoWebhookMeansNoAlertsAndNoErrors(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	f.agent.err = errors.New("boom")
	admin.reauthed("owner")
	w := admin.do("POST", "/api/v1/components/nginx/install", "")
	if w.Code != 202 {
		t.Fatal(w.Code)
	}
	f.s.notifier.Wait()
	if w := admin.do("POST", "/api/v1/notifications/test", nil); w.Code != 502 {
		t.Fatalf("test without a webhook: %d", w.Code)
	}
}
