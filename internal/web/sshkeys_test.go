package web

import (
	"strings"
	"testing"
)

func TestSSHKeyRoutes(t *testing.T) {
	f := setup(t, false)
	admin, ops := f.browser(), f.browser()
	admin.signIn("owner")
	ops.signIn("ops")
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl laptop"
	const fp = "SHA256:" + "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
	if w := ops.do("GET", "/api/v1/server/ssh-keys", nil); w.Code != 200 {
		t.Fatalf("operator list: %d", w.Code)
	}
	if w := ops.do("POST", "/api/v1/server/ssh-keys", map[string]string{"key": key}); w.Code != 403 {
		t.Fatalf("operator add: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/server/ssh-keys", map[string]string{"key": key}); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("add without a code: %d", w.Code)
	}
	admin.reauthed("owner")
	n := len(f.agent.calls)
	for _, bad := range []string{`{"key":""}`, `{"key":"` + key + `\n` + key + `"}`, `{"key":"` + strings.Repeat("A", 9000) + `"}`, `{"key":"x","options":"command=sh"}`} {
		if w := admin.do("POST", "/api/v1/server/ssh-keys", bad); w.Code != 400 {
			t.Errorf("%.40s: %d", bad, w.Code)
		}
	}
	for _, bad := range []string{`{"fingerprint":"SHA256:../../x"}`, `{"fingerprint":"` + fp + `x"}`, `{"fingerprint":"MD5:00"}`, `{}`} {
		if w := admin.do("POST", "/api/v1/server/ssh-keys/remove", bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if len(f.agent.calls) != n {
		t.Fatalf("hostile input reached the agent: %v", f.agent.calls[n:])
	}
	if w := admin.do("POST", "/api/v1/server/ssh-keys", map[string]string{"key": " " + key + " "}); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, body(w))
	}
	if c := f.lastCall(); c != `ssh.keys.add {"key":"`+key+`"} by owner/admin` {
		t.Fatal(c)
	}
	if w := admin.do("POST", "/api/v1/server/ssh-keys/remove", map[string]any{"fingerprint": fp, "confirm_last": true}); w.Code != 200 {
		t.Fatalf("remove: %d %s", w.Code, body(w))
	}
	if c := f.lastCall(); c != `ssh.keys.remove {"confirm_last":true,"fingerprint":"`+fp+`"} by owner/admin` {
		t.Fatal(c)
	}
}
