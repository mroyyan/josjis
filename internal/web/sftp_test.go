package web

import (
	"strings"
	"testing"
)

func TestSFTPRoutesCallTheAgentWithTheSiteFromThePath(t *testing.T) {
	f := setup(t, false)
	b := f.browser()
	b.signIn("owner")
	base := "/api/v1/sites/blog.example.com/sftp"
	if w := b.do("GET", base, nil); w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, body(w))
	}
	if w := b.do("POST", base, map[string]any{"name": "ann", "add": "ssh-ed25519 AAAA x"}); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, body(w))
	}
	if w := b.do("POST", base, map[string]any{"name": "ann", "remove": "SHA256:abc"}); w.Code != 200 {
		t.Fatalf("remove key: %d %s", w.Code, body(w))
	}
	if w := b.do("POST", base, map[string]any{"name": "ann", "domain": "other.example.com"}); w.Code != 400 {
		t.Errorf("an extra field was accepted: %d", w.Code)
	}
	if w := b.do("DELETE", base+"/ann", nil); w.Code != 200 {
		t.Errorf("delete: %d", w.Code)
	}
	if w := b.do("GET", "/api/v1/sites/..%2fetc/sftp", nil); w.Code == 200 {
		t.Errorf("a bad domain reached the agent: %d", w.Code)
	}
	got := strings.Join(f.agent.calls, "\n")
	for _, want := range []string{
		`sftp.list {"domain":"blog.example.com"} by owner/admin`,
		`sftp.save {"add":"ssh-ed25519 AAAA x","domain":"blog.example.com","name":"ann"} by owner/admin`,
		`sftp.save {"domain":"blog.example.com","name":"ann","remove":"SHA256:abc"} by owner/admin`,
		`sftp.delete {"domain":"blog.example.com","name":"ann"} by owner/admin`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing call %s\n%s", want, got)
		}
	}
	if strings.Contains(got, "other.example.com") || strings.Contains(got, "etc") {
		t.Error("a domain not from the path reached the agent")
	}
}
