package web

import (
	"strings"
	"testing"
	"time"
)

func (f *fixture) lastCall() string {
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	if len(f.agent.calls) == 0 {
		return ""
	}
	return f.agent.calls[len(f.agent.calls)-1]
}

func (f *fixture) jobRunning() bool {
	f.s.jobs.mu.Lock()
	defer f.s.jobs.mu.Unlock()
	return f.s.jobs.running
}

func (f *fixture) waitCalls(n int) {
	for i := 0; i < 200; i++ {
		f.agent.mu.Lock()
		got := len(f.agent.calls)
		f.agent.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("the agent was not called %d times", n)
}

func TestServerOpsNeedAFreshSecondFactorAndValidInput(t *testing.T) {
	f := setup(t, false)
	admin := f.browser()
	admin.signIn("owner")
	changes := []struct {
		path string
		body any
	}{
		{"/api/v1/os/updates/apply", map[string]bool{"security_only": true}},
		{"/api/v1/os/unattended", map[string]bool{"enabled": true}},
		{"/api/v1/server/swap", map[string]int{"size_mb": 1024}},
		{"/api/v1/server/timezone", map[string]string{"timezone": "Asia/Jakarta"}},
		{"/api/v1/server/hostname", map[string]string{"hostname": "web1"}},
	}
	for _, c := range changes {
		if w := admin.do("POST", c.path, c.body); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
			t.Errorf("%s without a fresh code: %d %s", c.path, w.Code, body(w))
		}
	}
	if len(f.agent.calls) != 0 {
		t.Fatalf("the agent was called: %v", f.agent.calls)
	}
	admin.reauthed("owner")
	hostile := []struct {
		path string
		body string
	}{
		{"/api/v1/server/hostname", `{"hostname":"web1;reboot"}`},
		{"/api/v1/server/hostname", `{"hostname":"web1\nx"}`},
		{"/api/v1/server/hostname", `{"hostname":"../etc"}`},
		{"/api/v1/server/hostname", `{"hostname":"` + strings.Repeat("a", 64) + `"}`},
		{"/api/v1/server/hostname", `{"hostname":"web1","x":1}`},
		{"/api/v1/server/timezone", `{"timezone":"../../etc/passwd"}`},
		{"/api/v1/server/timezone", `{"timezone":"Asia/Jakarta\u0000"}`},
		{"/api/v1/server/timezone", `{"timezone":"posix/UTC"}`},
		{"/api/v1/server/swap", `{"size_mb":1000}`},
		{"/api/v1/server/swap", `{"size_mb":-1}`},
		{"/api/v1/server/swap", `{"size_mb":"1024"}`},
		{"/api/v1/server/swap", `{}`},
		{"/api/v1/os/unattended", `{}`},
		{"/api/v1/os/unattended", `{"enabled":"yes"}`},
		{"/api/v1/os/updates/apply", `{"packages":["bash"]}`},
	}
	for _, h := range hostile {
		if w := admin.do("POST", h.path, h.body); w.Code != 400 {
			t.Errorf("%s %s: %d %s", h.path, h.body, w.Code, body(w))
		}
	}
	if len(f.agent.calls) != 0 {
		t.Fatalf("hostile input reached the agent: %v", f.agent.calls)
	}

	if w := admin.do("POST", "/api/v1/server/hostname", map[string]string{"hostname": "web1"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if c := f.lastCall(); c != `sys.hostname.set {"hostname":"web1"} by owner/admin` {
		t.Fatal(c)
	}
	if w := admin.do("POST", "/api/v1/server/timezone", map[string]string{"timezone": "America/Argentina/Buenos_Aires"}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	jobs := []struct{ path, body, call string }{
		{"/api/v1/server/swap", `{"size_mb":2048}`, `sys.swap.set {"size_mb":2048} by owner/admin`},
		{"/api/v1/server/swap", `{"size_mb":0}`, `sys.swap.set {"size_mb":0} by owner/admin`},
		{"/api/v1/os/updates/apply", `{"security_only":true}`, `os.updates.apply {"security_only":true} by owner/admin`},
		{"/api/v1/os/unattended", `{"enabled":false}`, `os.unattended.set {"enabled":false} by owner/admin`},
	}
	n := len(f.agent.calls)
	for _, j := range jobs {
		w := admin.do("POST", j.path, j.body)
		if w.Code != 202 {
			t.Fatalf("%s: %d %s", j.path, w.Code, body(w))
		}
		n++
		f.waitCalls(n)
		if c := f.lastCall(); c != j.call {
			t.Fatalf("%s: %s", j.path, c)
		}
		// Let the task finish before the next one starts.
		for i := 0; i < 200 && f.jobRunning(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestServerOpsReadsForOperators(t *testing.T) {
	f := setup(t, false)
	ops, reader := f.browser(), f.browser()
	ops.signIn("ops")
	reader.signIn("reader")
	for _, p := range []string{"/api/v1/os/updates", "/api/v1/os/unattended", "/api/v1/server/system"} {
		if w := reader.do("GET", p, nil); w.Code != 403 {
			t.Errorf("viewer %s: %d", p, w.Code)
		}
		if w := ops.do("GET", p, nil); w.Code != 200 {
			t.Errorf("operator %s: %d", p, w.Code)
		}
	}
	// An operator may refresh the package lists, but not install anything.
	if w := ops.do("POST", "/api/v1/os/updates/check", nil); w.Code != 202 {
		t.Fatalf("check: %d %s", w.Code, body(w))
	}
	f.waitCalls(4)
	if c := f.lastCall(); c != `os.updates.list {"refresh":true} by ops/operator` {
		t.Fatal(c)
	}
	if w := ops.do("POST", "/api/v1/os/updates/apply", map[string]bool{}); w.Code != 403 {
		t.Fatalf("operator apply: %d", w.Code)
	}
}
