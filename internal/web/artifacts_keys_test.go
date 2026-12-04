package web

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type keyOut struct {
	Key            string   `json:"key"`
	Branch         string   `json:"branch"`
	AllowedSources []string `json:"allowed_sources"`
	Expires        int64    `json:"expires"`
}

func (b *browser) makeKeyWith(domain string, req map[string]any) (int, keyOut, string) {
	b.f.t.Helper()
	b.reauth("owner")
	w := b.do("POST", "/api/v1/sites/"+domain+"/artifact-keys", req)
	var out keyOut
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, body(w)
}

func TestKeyPinnedToABranchAutoActivatesOnlyThatBranch(t *testing.T) {
	f, admin := artFixture(t)
	ag := &autoAgent{other: f.agent}
	f.s.cfg.Agent = ag
	ag.st = autoState{Enabled: true, Branch: "main"}

	// Default life of a key that may auto-activate is 30 days, never more.
	code, k, msg := admin.makeKeyWith("example.com", map[string]any{"name": "pinned", "branch": "main"})
	if code != 201 || k.Branch != "main" {
		t.Fatalf("%d %s", code, msg)
	}
	if want := f.now.Add(30 * 24 * time.Hour).Unix(); k.Expires != want {
		t.Fatalf("expiry %d, want %d", k.Expires, want)
	}
	if code, _, _ := admin.makeKeyWith("example.com", map[string]any{"name": "long", "branch": "main", "expires_days": 90}); code != 400 {
		t.Fatalf("a pinned key of 90 days: %d", code)
	}
	if code, _, _ := admin.makeKeyWith("example.com", map[string]any{"name": "bad", "branch": "a b;c"}); code != 400 {
		t.Fatalf("a bad branch: %d", code)
	}

	// An upload without a branch is the pinned branch's and goes live...
	b1, sha1 := build(t, 1)
	if w := f.upload("example.com", sha1, k.Key, b1, ""); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if !waitCond(func() bool { return ag.has(`artifact.activate.auto {"branch":"main"`) }) {
		t.Fatalf("a pinned key did not activate: %v", ag.calls)
	}
	settle(f)
	// ...an upload for another branch is refused outright, and nothing is stored or activated.
	n := ag.count("artifact.activate.auto")
	b2, sha2 := build(t, 2)
	if w := f.upload("example.com", sha2, k.Key, b2, "?branch=evil"); w.Code != 403 {
		t.Fatalf("another branch: %d %s", w.Code, body(w))
	}
	if files := stagedFiles(t, f, "example.com"); len(files) != 0 {
		t.Fatalf("stored: %v", files)
	}
	if ag.count("artifact.activate.auto") != n {
		t.Fatal("a refused upload was activated")
	}
	// The pinned branch named explicitly is fine.
	b3, sha3 := build(t, 3)
	if w := f.upload("example.com", sha3, k.Key, b3, "?branch=main"); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	settle(f)
}

func TestKeyThatLivesLongerThanThirtyDaysNeverAutoActivates(t *testing.T) {
	f, admin := artFixture(t)
	ag := &autoAgent{other: f.agent}
	f.s.cfg.Agent = ag
	// A key made before auto-activation was turned on, with the usual 90 days.
	key := admin.makeArtifactKey("example.com", "old", 0)
	ag.st = autoState{Enabled: true, Branch: "main"}
	b, sha := build(t, 1)
	if w := f.upload("example.com", sha, key, b, "?branch=main"); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	settle(f)
	if ag.count("artifact.activate.auto") != 0 {
		t.Fatal("a 90-day key put a build live by itself")
	}
	if len(stagedFiles(t, f, "example.com")) == 0 {
		t.Fatal("the build is not waiting")
	}
	if !strings.Contains(auditText(t, f), "more than 30 days") {
		t.Fatal("the skip is not on record")
	}
	// With auto-activation on, a new key without a branch gets 30 days by default and cannot ask for more.
	code, k, _ := admin.makeKeyWith("example.com", map[string]any{"name": "new"})
	if code != 201 || k.Expires != f.now.Add(30*24*time.Hour).Unix() {
		t.Fatalf("%d %+v", code, k)
	}
	if code, _, _ := admin.makeKeyWith("example.com", map[string]any{"name": "new2", "expires_days": 31}); code != 400 {
		t.Fatalf("31 days on an auto site: %d", code)
	}
	// With it off, the old rules hold (90 days by default).
	ag.st = autoState{}
	if code, k, _ := admin.makeKeyWith("example.com", map[string]any{"name": "plain"}); code != 201 || k.Expires != f.now.Add(90*24*time.Hour).Unix() {
		t.Fatalf("%d %+v", code, k)
	}
}

func TestKeySourceAllowlist(t *testing.T) {
	f, admin := artFixture(t)
	if code, _, _ := admin.makeKeyWith("example.com", map[string]any{"name": "x", "allowed_sources": []string{"nonsense"}}); code != 400 {
		t.Fatalf("bad source: %d", code)
	}
	if code, _, _ := admin.makeKeyWith("example.com", map[string]any{"name": "x", "allowed_sources": []string{"0.0.0.0/0"}}); code != 400 {
		t.Fatalf("everything: %d", code)
	}
	many := make([]string, maxAllowedSources+1)
	for i := range many {
		many[i] = "192.0.2.1"
	}
	if code, _, _ := admin.makeKeyWith("example.com", map[string]any{"name": "x", "allowed_sources": many}); code != 400 {
		t.Fatalf("too many: %d", code)
	}
	code, k, msg := admin.makeKeyWith("example.com", map[string]any{"name": "ci", "allowed_sources": []string{"192.0.2.0/24", "2001:db8:5::/48", "198.51.100.7"}})
	if code != 201 {
		t.Fatalf("%d %s", code, msg)
	}
	if len(k.AllowedSources) != 3 || k.AllowedSources[2] != "198.51.100.7/32" {
		t.Fatalf("%v", k.AllowedSources)
	}
	// f.upload comes from 192.0.2.88: inside.
	b, sha := build(t, 1)
	if w := f.upload("example.com", sha, k.Key, b, ""); w.Code != 201 {
		t.Fatalf("from an allowed address: %d %s", w.Code, body(w))
	}
	// A key restricted to another range is refused from here, before it spends anything.
	_, k2, _ := admin.makeKeyWith("example.com", map[string]any{"name": "other", "allowed_sources": []string{"203.0.113.0/24"}})
	b2, sha2 := build(t, 2)
	w := f.upload("example.com", sha2, k2.Key, b2, "")
	if w.Code != 403 || !strings.Contains(body(w), "may not be used from this address") {
		t.Fatalf("from a forbidden address: %d %s", w.Code, body(w))
	}
	if files := stagedFiles(t, f, "example.com"); len(files) != 2 {
		t.Fatalf("a refused upload left files: %v", files)
	}
	if !strings.Contains(auditText(t, f), "artifact.denied") {
		t.Fatal("the refusal is not on record")
	}
	// The key list shows what each key is limited to.
	lw := admin.do("GET", "/api/v1/sites/example.com/artifact-keys", nil)
	if !strings.Contains(body(lw), `"allowed_sources":["203.0.113.0/24"]`) || !strings.Contains(body(lw), `"branch":""`) {
		t.Fatalf("%s", body(lw))
	}
}

func TestSourceAllowedRules(t *testing.T) {
	list := []string{"192.0.2.0/24", "2001:db8:5::/48"}
	for ip, want := range map[string]bool{
		"192.0.2.5":                 true,
		"192.0.3.5":                 false,
		"::ffff:192.0.2.5":          true,
		"2001:db8:5:9::1":           true,
		"2001:db8:6::1":             false,
		"proxied-unknown:127.0.0.1": false,
		"":                          false,
		"garbage":                   false,
	} {
		if sourceAllowed(list, ip) != want {
			t.Errorf("%q: want %v", ip, want)
		}
	}
}

// Two slow uploads to one site must not take both global slots and block the other sites.
func TestOneUploadPerSiteAtATime(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "ci", 0)
	release, ok := f.s.artifacts.siteSlot("example.com")
	if !ok {
		t.Fatal("slot")
	}
	b, sha := build(t, 1)
	w := f.upload("example.com", sha, key, b, "")
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("a second upload to a busy site: %d", w.Code)
	}
	// The global slots were not touched by the refused one.
	if len(f.s.artifacts.sem) != 0 {
		t.Fatalf("global slots in use: %d", len(f.s.artifacts.sem))
	}
	release()
	if w := f.upload("example.com", sha, key, b, ""); w.Code != 201 {
		t.Fatalf("after release: %d %s", w.Code, body(w))
	}
	// Different sites do not wait for each other.
	r1, ok1 := f.s.artifacts.siteSlot("a.example.com")
	r2, ok2 := f.s.artifacts.siteSlot("b.example.com")
	if !ok1 || !ok2 {
		t.Fatal("two sites could not upload at once")
	}
	r1()
	r2()
}
