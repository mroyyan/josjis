package web

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// countingBody counts how much of a request body was read.
type countingBody struct {
	r io.Reader
	n *atomic.Int64
}

func (c countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func TestHookBodyIsCappedAtOneMiB(t *testing.T) {
	if maxHookBody != 1<<20 {
		t.Fatalf("the cap is %d", maxHookBody)
	}
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	// A body with no Content-Length (chunked) is cut at the cap, not read to the end.
	var read atomic.Int64
	huge := countingBody{r: io.LimitReader(zeros{}, 50<<20), n: &read}
	r := httptest.NewRequest("POST", "http://"+host+"/hooks/example.com", huge)
	r.ContentLength = -1
	r.RemoteAddr = "198.51.100.7:4444"
	r.Header.Set("X-Hub-Signature-256", sign(secret, []byte("x")))
	r.Header.Set("X-GitHub-Event", "push")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d", w.Code)
	}
	if read.Load() > maxHookBody+64<<10 {
		t.Fatalf("read %d bytes of a 50 MiB body", read.Load())
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func TestHookWithoutTheRightHeadersReadsNoBody(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	for name, h := range map[string]map[string]string{
		"no signature":          {"X-GitHub-Event": "push"},
		"short signature":       {"X-Hub-Signature-256": "sha256=abcd", "X-GitHub-Event": "push"},
		"not hexadecimal":       {"X-Hub-Signature-256": "sha256=" + strings.Repeat("z", 64), "X-GitHub-Event": "push"},
		"wrong prefix":          {"X-Hub-Signature-256": "sha1=" + strings.Repeat("a", 64), "X-GitHub-Event": "push"},
		"a gitlab token only":   {"X-Gitlab-Token": secret},
		"an oversize signature": {"X-Hub-Signature-256": "sha256=" + strings.Repeat("a", 4096)},
	} {
		var read atomic.Int64
		r := httptest.NewRequest("POST", "http://"+host+"/hooks/example.com", countingBody{r: io.LimitReader(zeros{}, 1<<20), n: &read})
		r.ContentLength = -1
		r.RemoteAddr = "198.51.100.7:4444"
		for k, v := range h {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Errorf("%s: %d", name, w.Code)
		}
		if read.Load() != 0 {
			t.Errorf("%s: read %d bytes before the headers were checked", name, read.Load())
		}
	}
	// A wrong GitLab token reads nothing either.
	f2 := setup(t, false)
	enableHook(t, f2, "gitlab")
	var read atomic.Int64
	r := httptest.NewRequest("POST", "http://"+host+"/hooks/example.com", countingBody{r: io.LimitReader(zeros{}, 1<<20), n: &read})
	r.ContentLength = -1
	r.RemoteAddr = "198.51.100.7:4444"
	r.Header.Set("X-Gitlab-Token", "wrong")
	w := httptest.NewRecorder()
	f2.h.ServeHTTP(w, r)
	if w.Code != 404 || read.Load() != 0 {
		t.Fatalf("%d, read %d", w.Code, read.Load())
	}
}

func TestHookOversizedContentLengthIsRefusedBeforeReading(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	body := bytes.Repeat([]byte("a"), maxHookBody+1)
	w := f.hookPost("example.com", body, map[string]string{"X-Hub-Signature-256": sign(secret, body), "X-GitHub-Event": "push"})
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d", w.Code)
	}
}

func TestHookInflightCap(t *testing.T) {
	f := setup(t, false)
	secret := enableHook(t, f, "github")
	f.s.hooks.inflight.Store(maxHookInflight) // four deliveries are being read right now
	body := []byte(`{"ref":"refs/heads/main"}`)
	w := f.hookPost("example.com", body, map[string]string{"X-Hub-Signature-256": sign(secret, body), "X-GitHub-Event": "push"})
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	if f.s.hooks.inflight.Load() != maxHookInflight {
		t.Fatal("a refused delivery changed the count")
	}
	f.s.hooks.inflight.Store(0)
	w = f.hookPost("example.com", body, map[string]string{"X-Hub-Signature-256": sign(secret, body), "X-GitHub-Event": "push", "X-GitHub-Delivery": "d1"})
	if w.Code != 202 {
		t.Fatalf("after the slots freed: %d %s", w.Code, body)
	}
	if f.s.hooks.inflight.Load() != 0 {
		t.Fatal("the count was not released")
	}
}
