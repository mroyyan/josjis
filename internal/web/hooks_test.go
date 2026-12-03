package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (f *fixture) hookPost(domain string, body []byte, h map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://"+host+"/hooks/"+domain, bytes.NewReader(body))
	r.RemoteAddr = "198.51.100.7:4444"
	for k, v := range h {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func enableHook(t *testing.T, f *fixture, provider string) (secret string) {
	t.Helper()
	f.agent.replies = map[string]string{"deploy.autostatus": `{"enabled":true,"ref":"main","repo":"https://github.com/a/b.git"}`}
	admin := f.browser()
	admin.signIn("owner")
	admin.reauthed("owner")
	w := admin.do("POST", "/api/v1/sites/example.com/webhook", map[string]string{"provider": provider, "repo": "https://github.com/a/b.git", "ref": "main"})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	var out struct{ Secret, Path string }
	decodeBody(t, w.Body.String(), &out)
	if len(out.Secret) != 64 || out.Path != "/hooks/example.com" {
		t.Fatalf("%+v", out)
	}
	return out.Secret
}

func waitFor(t *testing.T, f *fixture, want string) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if strings.Contains(f.agentCalls(), want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never saw %q in %s", want, f.agentCalls())
}

func TestWebhookSetupNeedsAdminReauthAndKeepsTheSecretSealed(t *testing.T) {
	f := setup(t, false)
	ops, admin := f.browser(), f.browser()
	ops.signIn("ops")
	admin.signIn("owner")
	good := map[string]string{"provider": "github", "repo": "https://github.com/a/b.git", "ref": "main"}
	if w := ops.do("POST", "/api/v1/sites/example.com/webhook", good); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites/example.com/webhook", good); w.Code != 403 {
		t.Fatalf("no reauth: %d", w.Code)
	}
	admin.reauthed("owner")
	for _, b := range []map[string]string{
		{"provider": "bitbucket", "repo": "https://github.com/a/b.git", "ref": "main"},
		{"provider": "github", "repo": "http://github.com/a/b.git", "ref": "main"},
		{"provider": "github", "repo": "https://github.com/a/b.git", "ref": "--upload-pack=x"},
		{"provider": "github", "repo": "https://github.com/a/b.git", "ref": "main", "dir": "../x"},
	} {
		if w := admin.do("POST", "/api/v1/sites/example.com/webhook", b); w.Code != 400 {
			t.Errorf("%v: %d", b, w.Code)
		}
	}
	if strings.Contains(f.agentCalls(), "deploy.autoset") {
		t.Fatal("agent called for invalid input")
	}
	admin.reauthed("owner")
	w := admin.do("POST", "/api/v1/sites/example.com/webhook", good)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	var out struct{ Secret string }
	decodeBody(t, w.Body.String(), &out)
	raw, err := f.db.GetSetting(context.Background(), hookKey("example.com"))
	if err != nil || strings.Contains(string(raw), out.Secret) || strings.Contains(string(raw), "github") {
		t.Fatalf("secret stored in the clear: %q %v", raw, err)
	}
	f.agent.replies = map[string]string{"deploy.autostatus": `{"enabled":true,"ref":"main"}`}
	st := admin.do("GET", "/api/v1/sites/example.com/webhook", nil)
	if strings.Contains(body(st), out.Secret) || !strings.Contains(body(st), `"provider":"github"`) {
		t.Fatalf("status: %s", body(st))
	}
	list, _ := f.db.AuditList(context.Background(), 100)
	for _, e := range list {
		if strings.Contains(e.Target+e.Action+e.Result, out.Secret) {
			t.Fatal("secret in the audit log")
		}
	}
	admin.reauthed("owner")
	if w := admin.do("DELETE", "/api/v1/sites/example.com/webhook", nil); w.Code != 200 {
		t.Fatalf("clear %d", w.Code)
	}
	if w := f.hookPost("example.com", []byte(`{}`), nil); w.Code != 404 {
		t.Fatalf("hook still answers: %d", w.Code)
	}
}

func TestGitHubPushDeploysOnlyWithAValidSignatureOnTheConfiguredBranch(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	push := []byte(`{"ref":"refs/heads/main"}`)
	hdr := func(b []byte, ev, id string) map[string]string {
		return map[string]string{"X-Hub-Signature-256": sign(secret, b), "X-GitHub-Event": ev, "X-GitHub-Delivery": id}
	}
	before := f.agentCalls()

	for name, h := range map[string]map[string]string{
		"no signature":    {"X-GitHub-Event": "push"},
		"wrong signature": {"X-Hub-Signature-256": sign("wrong", push), "X-GitHub-Event": "push"},
		"bad hex":         {"X-Hub-Signature-256": "sha256=zz", "X-GitHub-Event": "push"},
		"sha1 only":       {"X-Hub-Signature": "sha1=abc", "X-GitHub-Event": "push"},
		"gitlab style":    {"X-Gitlab-Token": secret, "X-GitHub-Event": "push"},
	} {
		if w := f.hookPost("example.com", push, h); w.Code != 404 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w := f.hookPost("nosuch.example.com", push, hdr(push, "push", "x")); w.Code != 404 {
		t.Errorf("unknown site: %d", w.Code)
	}
	if f.agentCalls() != before {
		t.Fatalf("the agent was called for an invalid request: %s", f.agentCalls())
	}
	if w := f.hookPost("example.com", []byte(`{}`), hdr([]byte(`{}`), "ping", "p1")); w.Code != 200 || !strings.Contains(body(w), "pong") {
		t.Fatalf("ping: %d %s", w.Code, body(w))
	}
	other := []byte(`{"ref":"refs/heads/feature"}`)
	if w := f.hookPost("example.com", other, hdr(other, "push", "d0")); w.Code != 202 || !strings.Contains(body(w), "ignored") {
		t.Fatalf("other branch: %d %s", w.Code, body(w))
	}
	gone := []byte(`{"ref":"refs/heads/main","deleted":true}`)
	if w := f.hookPost("example.com", gone, hdr(gone, "push", "d00")); !strings.Contains(body(w), "ignored") {
		t.Fatalf("deleted branch deployed: %s", body(w))
	}
	if strings.Contains(f.agentCalls(), "deploy.auto {") {
		t.Fatal("deployed for a branch that was not configured")
	}
	if w := f.hookPost("example.com", push, hdr(push, "push", "d1")); w.Code != 202 || !strings.Contains(body(w), "deploying") {
		t.Fatalf("push: %d %s", w.Code, body(w))
	}
	waitFor(t, f, `deploy.auto {"domain":"example.com"} by webhook/operator`)
	if w := f.hookPost("example.com", push, hdr(push, "push", "d1")); !strings.Contains(body(w), "duplicate") {
		t.Fatalf("replay of a delivery: %s", body(w))
	}
	// A replay under a fresh delivery id (the header is not signed) is still a duplicate.
	if w := f.hookPost("example.com", push, hdr(push, "push", "forged-new-id")); !strings.Contains(body(w), "duplicate") {
		t.Fatalf("replay with a new delivery id: %s", body(w))
	}
	if w := f.hookPost("example.com", push, hdr(push, "issues", "d2")); !strings.Contains(body(w), "ignored") {
		t.Fatalf("other event: %s", body(w))
	}
}

func TestGitLabTokenAndOversizedBodies(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "gitlab")
	push := []byte(`{"ref":"refs/heads/main"}`)
	if w := f.hookPost("example.com", push, map[string]string{"X-Gitlab-Token": "nope", "X-Gitlab-Event": "Push Hook"}); w.Code != 404 {
		t.Fatalf("wrong token: %d", w.Code)
	}
	if w := f.hookPost("example.com", push, map[string]string{"X-Hub-Signature-256": sign(secret, push), "X-Gitlab-Event": "Push Hook"}); w.Code != 404 {
		t.Fatalf("github signature accepted for a gitlab hook: %d", w.Code)
	}
	if w := f.hookPost("example.com", push, map[string]string{"X-Gitlab-Token": secret, "X-Gitlab-Event": "Push Hook", "X-Gitlab-Event-UUID": "u1"}); w.Code != 202 {
		t.Fatalf("valid push: %d %s", w.Code, body(w))
	}
	waitFor(t, f, "deploy.auto")
	big := bytes.Repeat([]byte("a"), maxHookBody+1)
	if w := f.hookPost("example.com", big, map[string]string{"X-Gitlab-Token": secret, "X-Gitlab-Event": "Push Hook"}); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", w.Code)
	}
	var j map[string]any
	_ = json.Unmarshal([]byte(`{}`), &j)
}

func TestHookRateLimit(t *testing.T) {
	f := setup(t, false)
	n := 0
	for i := 0; i < 200; i++ {
		if w := f.hookPost("example.com", []byte(`{}`), nil); w.Code == 429 {
			n++
		}
	}
	if n == 0 {
		t.Fatal("no rate limit on the public webhook route")
	}
}

func TestWebhookRateLimitIsPerSenderBehindALocalProxy(t *testing.T) {
	f := setup(t, false)
	post := func(remote, xff string) int {
		r := httptest.NewRequest("POST", "http://"+host+"/hooks/example.com", strings.NewReader("{}"))
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		return w.Code
	}
	// A noisy sender behind the proxy uses up only its own allowance.
	limited := false
	for i := 0; i < 200; i++ {
		if post("127.0.0.1:5000", "203.0.113.9") == 429 {
			limited = true
		}
	}
	if !limited {
		t.Fatal("the noisy sender was never limited")
	}
	if post("127.0.0.1:5000", "198.51.100.20") == 429 {
		t.Fatal("another sender behind the same proxy was blocked by the first one")
	}
	// The last entry is the one the proxy added; earlier ones can be forged by the sender.
	for i := 0; i < 200; i++ {
		post("127.0.0.1:5000", "198.51.100.77, 203.0.113.9")
	}
	if post("127.0.0.1:5000", "198.51.100.30, 198.51.100.77") == 429 {
		t.Fatal("a forged first entry was trusted")
	}
	// From a non-loopback address the header means nothing.
	for i := 0; i < 200; i++ {
		post("192.0.2.5:4000", "198.51.100.99")
	}
	if post("192.0.2.5:4001", "198.51.100.98") != 429 {
		t.Fatal("X-Forwarded-For let a direct sender dodge the limit")
	}
}
