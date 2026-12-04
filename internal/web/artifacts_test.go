package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"josjis/internal/ratelimit"
)

type artEnt struct {
	name, link string
	typ        byte
	body       string
}

func buildArtifact(t *testing.T, ents ...artEnt) []byte {
	t.Helper()
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return raw.Bytes()
}

func goodBuild(t *testing.T) []byte {
	return buildArtifact(t, artEnt{name: "index.html", body: "<h1>build</h1>"}, artEnt{name: "a/b.css", body: "x{}"})
}

func sum256(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// artFixture is a panel with a data folder and one static site known to the agent.
func artFixture(t *testing.T) (*fixture, *browser) {
	t.Helper()
	f := setup(t, false)
	f.s.cfg.DataDir = t.TempDir()
	f.s.artifacts.limit = ratelimit.New(1000000, 1000000, 1000)
	f.agent.replies = map[string]string{"site.list": `{"sites":[{"domain":"example.com","kind":"static"},{"domain":"shop.example.com","kind":"php"}]}`}
	admin := f.browser()
	admin.signIn("owner")
	return f, admin
}

func (b *browser) makeArtifactKey(domain, name string, days int) string {
	b.f.t.Helper()
	b.reauth("owner")
	w := b.do("POST", "/api/v1/sites/"+domain+"/artifact-keys", map[string]any{"name": name, "expires_days": days})
	if w.Code != 201 {
		b.f.t.Fatalf("create artifact key: %d %s", w.Code, body(w))
	}
	var out struct{ Key string }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if !strings.HasPrefix(out.Key, "jja_") || len(out.Key) < 40 {
		b.f.t.Fatalf("key shape %q", out.Key)
	}
	return out.Key
}

func (f *fixture) upload(domain, sha, key string, payload []byte, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PUT", "/api/v1/sites/"+domain+"/artifacts/"+sha+query, bytes.NewReader(payload))
	req.Host = host
	req.RemoteAddr = "192.0.2.88:4000"
	req.Header.Set("Content-Type", "application/gzip")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	return w
}

func stagedFiles(t *testing.T, f *fixture, domain string) []string {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(f.s.cfg.DataDir, "artifacts", domain))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func auditText(t *testing.T, f *fixture) string {
	t.Helper()
	list, err := f.db.AuditList(t.Context(), 200)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(list)
	return string(b)
}

func TestArtifactKeyIsMadeByAnAdminWithASecondFactorAndShownOnce(t *testing.T) {
	f, admin := artFixture(t)
	op := f.browser()
	op.signIn("ops")
	if w := op.do("POST", "/api/v1/sites/example.com/artifact-keys", map[string]any{"name": "ci"}); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites/example.com/artifact-keys", map[string]any{"name": "ci"}); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("no second factor: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/sites/shop.example.com/artifact-keys", map[string]any{"name": "ci"}); w.Code != 400 {
		t.Fatalf("a PHP site: %d %s", w.Code, body(w))
	}
	key := admin.makeArtifactKey("example.com", "github ci", 0)
	k, err := f.db.ArtifactKeyByHash(t.Context(), hashToken(key))
	if err != nil || k.Domain != "example.com" || k.Name != "github ci" {
		t.Fatalf("not stored by hash: %v %+v", err, k)
	}
	if want := f.now.Add(90 * 24 * time.Hour).Unix(); k.ExpiresAt != want {
		t.Fatalf("expiry %d, want 90 days (%d)", k.ExpiresAt, want)
	}
	w := admin.do("GET", "/api/v1/sites/example.com/artifact-keys", nil)
	if w.Code != 200 || strings.Contains(body(w), key) || strings.Contains(body(w), "hash") {
		t.Fatalf("list leaks the secret: %d %s", w.Code, body(w))
	}
	if w := op.do("GET", "/api/v1/sites/example.com/artifact-keys", nil); w.Code != 403 {
		t.Fatalf("operator lists keys: %d", w.Code)
	}
	if !strings.Contains(auditText(t, f), "artifact.key.create") {
		t.Fatal("key creation is not audited")
	}
}

func TestUploadStoresAnInertArchiveAndAuditsIt(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	w := f.upload("example.com", sha, key, b, "?branch=feature/login")
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	settle(f) // a tagged build makes the panel ask the agent whether the site auto-activates
	files := stagedFiles(t, f, "example.com")
	if len(files) != 2 || !strings.HasPrefix(strings.Join(files, ","), sha) {
		t.Fatalf("staged: %v", files)
	}
	got, _ := os.ReadFile(filepath.Join(f.s.cfg.DataDir, "artifacts", "example.com", sha+".tar.gz"))
	if !bytes.Equal(got, b) {
		t.Fatal("the stored file is not the upload, byte for byte")
	}
	if fi, _ := os.Stat(filepath.Join(f.s.cfg.DataDir, "artifacts", "example.com", sha+".tar.gz")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	a := auditText(t, f)
	for _, want := range []string{"key:gh", "artifact.upload", sha, "files"} {
		if !strings.Contains(a, want) {
			t.Errorf("audit lacks %q", want)
		}
	}
	// Nothing but a read of the auto-activation setting went to the agent (a
	// tagged build only): an upload never runs anything.
	for _, c := range f.agent.calls {
		if strings.HasPrefix(c, "artifact.auto.status") {
			continue
		}
		if strings.HasPrefix(c, "artifact.") || strings.HasPrefix(c, "deploy.") {
			t.Fatalf("the upload reached the agent: %s", c)
		}
	}
	// It shows as waiting, with the branch.
	op := f.browser()
	op.signIn("ops")
	lw := op.do("GET", "/api/v1/sites/example.com/artifacts", nil)
	if lw.Code != 200 || !strings.Contains(body(lw), sha) || !strings.Contains(body(lw), `"branch":"feature/login"`) || !strings.Contains(body(lw), `"key":"gh"`) {
		t.Fatalf("%d %s", lw.Code, body(lw))
	}
}

func TestUploadRefusesBadBodiesBeforeKeepingAnything(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	good := goodBuild(t)
	cases := []struct {
		name    string
		sha     string
		payload []byte
		query   string
		code    int
	}{
		{"wrong hash", strings.Repeat("a", 64), good, "", 400},
		{"short hash", "abc", good, "", 400},
		{"upper-case hash", strings.ToUpper(sum256(good)), good, "", 400},
		{"not gzip", sum256([]byte("hello")), []byte("hello"), "", 422},
		{"empty", sum256(nil), nil, "", 422},
		{"traversal", "", buildArtifact(t, artEnt{name: "../../etc/cron.d/x", body: "x"}), "", 422},
		{"absolute", "", buildArtifact(t, artEnt{name: "/etc/passwd", body: "x"}), "", 422},
		{"symlink", "", buildArtifact(t, artEnt{name: "ok", body: "x"}, artEnt{name: "l", typ: tar.TypeSymlink, link: "/etc"}), "", 422},
		{"hard link", "", buildArtifact(t, artEnt{name: "ok", body: "x"}, artEnt{name: "l", typ: tar.TypeLink, link: "ok"}), "", 422},
		{"device", "", buildArtifact(t, artEnt{name: "d", typ: tar.TypeChar}, artEnt{name: "ok", body: "x"}), "", 422},
		{"bad branch", "", good, "?branch=../../x", 400},
	}
	for _, c := range cases {
		sha := c.sha
		if sha == "" {
			sha = sum256(c.payload)
		}
		if w := f.upload("example.com", sha, key, c.payload, c.query); w.Code != c.code {
			t.Errorf("%s: %d %s (want %d)", c.name, w.Code, body(w), c.code)
		}
	}
	if left := stagedFiles(t, f, "example.com"); len(left) != 0 {
		t.Fatalf("refused uploads left files behind: %v", left)
	}
	if !strings.Contains(auditText(t, f), "refused") {
		t.Error("refusals are not audited")
	}
}

func TestUploadHasASizeCap(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	f.s.cfg.ArtifactMaxBytes = 2048
	big := buildArtifact(t, artEnt{name: "big.bin", body: randomish(8000)})
	if len(big) < 4096 {
		t.Fatalf("the test body is too small: %d", len(big))
	}
	if w := f.upload("example.com", sum256(big), key, big, ""); w.Code != 413 {
		t.Fatalf("oversize: %d %s", w.Code, body(w))
	}
	// A body that claims nothing but is longer than the cap is cut off.
	req := httptest.NewRequest("PUT", "/api/v1/sites/example.com/artifacts/"+sum256(big), bytes.NewReader(big))
	req.Host, req.RemoteAddr = host, "192.0.2.88:4000"
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	if w.Code != 413 {
		t.Fatalf("unknown length: %d %s", w.Code, body(w))
	}
	if left := stagedFiles(t, f, "example.com"); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func randomish(n int) string {
	var b strings.Builder
	x := uint32(12345)
	for i := 0; i < n; i++ {
		x = x*1664525 + 1013904223
		b.WriteByte(byte(x >> 24))
	}
	return b.String()
}

func TestAKeyOpensOneRouteForOneSiteOnly(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	if w := f.upload("shop.example.com", sha, key, b, ""); w.Code != 403 {
		t.Fatalf("another site: %d %s", w.Code, body(w))
	}
	if w := f.upload("example.com", sha, "", b, ""); w.Code != 401 {
		t.Fatalf("no key: %d", w.Code)
	}
	if w := f.upload("example.com", sha, "jja_"+strings.Repeat("A", 43), b, ""); w.Code != 401 {
		t.Fatalf("made-up key: %d", w.Code)
	}
	// An API token is not an artifact key, and a session is not either.
	admin.reauth("owner")
	tok := admin.makeToken("t", []string{"deployments:read"}, 30)
	if w := f.upload("example.com", sha, tok, b, ""); w.Code != 401 {
		t.Fatalf("API token on the upload route: %d", w.Code)
	}
	req := httptest.NewRequest("PUT", "/api/v1/sites/example.com/artifacts/"+sha, bytes.NewReader(b))
	req.Host, req.RemoteAddr = host, "192.0.2.89:4000"
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("X-CSRF-Token", admin.csrf)
	for _, c := range admin.cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("a signed-in session uploaded: %d %s", w.Code, body(w))
	}
	if left := stagedFiles(t, f, "example.com"); len(left) != 0 {
		t.Fatalf("a refused upload stored something: %v", left)
	}
}

// The artifact key must not be able to do anything but the upload: every other
// route in the table refuses it, and none answers with success.
func TestAnArtifactKeyReachesNoOtherRoute(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	routes, _ := routesFromSource(t)
	if len(routes) < 60 {
		t.Fatalf("only %d routes parsed", len(routes))
	}
	seenUpload := false
	for _, r := range routes {
		req := httptest.NewRequest(r.method, r.path, strings.NewReader(""))
		req.Host, req.RemoteAddr = host, "192.0.2.90:4000"
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		if r.wrap == "artifactKey" {
			seenUpload = true
			if r.path != "/api/v1/sites/example.com/artifacts/x" || w.Code != 400 {
				t.Errorf("%s %s: %d", r.method, r.path, w.Code)
			}
			continue
		}
		if r.wrap == "public" {
			continue // sign-in endpoints take no bearer at all
		}
		if w.Code != 401 && w.Code != 403 {
			t.Errorf("an artifact key got %d from %s %s", w.Code, r.method, r.path)
		}
	}
	if !seenUpload {
		t.Fatal("the upload route was not found in the table")
	}
	// And the same for the unlisted paths: the metrics scraper, the hooks, the
	// job stream, the static files.
	for _, p := range []string{"/api/v1/metrics/prometheus", "/api/v1/jobs/1", "/api/v1/nothing"} {
		req := httptest.NewRequest("GET", p, nil)
		req.Host, req.RemoteAddr = host, "192.0.2.90:4000"
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		if w.Code < 400 {
			t.Errorf("an artifact key got %d from GET %s", w.Code, p)
		}
	}
}

func TestAnAPITokenCanNeverActivateOrDiscardOrMakeKeys(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	if w := f.upload("example.com", sha, key, b, ""); w.Code != 201 {
		t.Fatal(w.Code)
	}
	admin.reauth("owner")
	tok := admin.makeToken("all", []string{"deployments:read", "services:write", "sites:read"}, 30)
	for _, c := range [][2]string{
		{"POST", "/api/v1/sites/example.com/artifacts/" + sha + "/activate"},
		{"DELETE", "/api/v1/sites/example.com/artifacts/" + sha},
		{"POST", "/api/v1/sites/example.com/artifact-keys"},
		{"GET", "/api/v1/sites/example.com/artifact-keys"},
		{"DELETE", "/api/v1/sites/example.com/artifact-keys/1"},
		{"POST", "/api/v1/sites/example.com/releases"},
		{"POST", "/api/v1/sites/example.com/rollback"},
		{"POST", "/api/v1/sites/example.com/deploy"},
		{"POST", "/api/v1/sites/example.com/releases/20261201-110000/switch"},
		{"POST", "/api/v1/sites/example.com/releases/20261201-110000/run"},
		{"DELETE", "/api/v1/sites/example.com/releases/20261201-110000"},
	} {
		if w := f.bearer(c[0], c[1], tok, "{}"); w.Code != 401 {
			t.Errorf("a token got %d from %s %s", w.Code, c[0], c[1])
		}
	}
	for _, c := range f.agent.calls {
		if strings.HasPrefix(c, "artifact.activate") || strings.HasPrefix(c, "site.releases ") || strings.HasPrefix(c, "deploy.") || strings.HasPrefix(c, "release.") {
			t.Fatalf("a token reached a change: %s", c)
		}
	}
	// An artifact key reaches no release-mode route.
	for _, c := range [][2]string{{"POST", "/api/v1/sites/example.com/releases"}, {"GET", "/api/v1/sites/example.com/releases"},
		{"POST", "/api/v1/sites/example.com/releases/20261201-110000/switch"}, {"POST", "/api/v1/sites/example.com/releases/20261201-110000/run"},
		{"DELETE", "/api/v1/sites/example.com/releases/20261201-110000"}} {
		if w := f.bearer(c[0], c[1], key, "{}"); w.Code != 401 {
			t.Errorf("an artifact key got %d from %s %s", w.Code, c[0], c[1])
		}
	}
	// Reading the waiting list is allowed with the deployments scope.
	if w := f.bearer("GET", "/api/v1/sites/example.com/artifacts", tok, ""); w.Code != 200 || !strings.Contains(body(w), sha) {
		t.Fatalf("%d %s", w.Code, body(w))
	}
}

func TestAKeyStopsWorkingWhenRevokedExpiredOrTheSiteIsRemoved(t *testing.T) {
	f, admin := artFixture(t)
	b := goodBuild(t)
	sha := sum256(b)

	k1 := admin.makeArtifactKey("example.com", "one", 0)
	if w := f.upload("example.com", sha, k1, b, ""); w.Code != 201 {
		t.Fatal(w.Code)
	}
	var list struct{ Keys []struct{ ID int64 } }
	_ = json.Unmarshal(admin.do("GET", "/api/v1/sites/example.com/artifact-keys", nil).Body.Bytes(), &list)
	if w := admin.do("DELETE", "/api/v1/sites/example.com/artifact-keys/"+strconv.FormatInt(list.Keys[0].ID, 10), nil); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, body(w))
	}
	if w := f.upload("example.com", sha, k1, b, ""); w.Code != 401 {
		t.Fatalf("revoked key: %d", w.Code)
	}

	k2 := admin.makeArtifactKey("example.com", "two", 1)
	if w := f.upload("example.com", sha, k2, b, ""); w.Code != 201 {
		t.Fatal(w.Code)
	}
	*f.now = f.now.Add(25 * time.Hour)
	if w := f.upload("example.com", sha, k2, b, ""); w.Code != 401 {
		t.Fatalf("expired key: %d", w.Code)
	}

	admin = f.browser()
	admin.signIn("owner")
	k3 := admin.makeArtifactKey("example.com", "three", 0)
	admin.reauth("owner")
	if w := admin.do("DELETE", "/api/v1/sites/example.com", nil); w.Code != 200 {
		t.Fatalf("remove site: %d %s", w.Code, body(w))
	}
	if w := f.upload("example.com", sha, k3, b, ""); w.Code != 401 {
		t.Fatalf("a removed site's key: %d", w.Code)
	}
	if left := stagedFiles(t, f, "example.com"); len(left) != 0 {
		t.Fatalf("the removed site's builds are still there: %v", left)
	}
}

func TestKeyAndUploadRateLimits(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	// Bad keys draw from the sign-in budget of the address.
	f.s.ipLimit = ratelimit.New(1, 3, 100)
	got429 := false
	for i := 0; i < 8; i++ {
		if w := f.upload("example.com", strings.Repeat("a", 64), "jja_"+strings.Repeat("B", 43), []byte("x"), ""); w.Code == 429 {
			got429 = true
		}
	}
	if !got429 {
		t.Error("guessing keys is not rate limited")
	}
	// The upload route has its own budget per key and per address.
	f.s.artifacts.limit = ratelimit.New(1, 2, 100)
	codes := []int{}
	for i := 0; i < 4; i++ {
		b := buildArtifact(t, artEnt{name: "f" + string(rune('a'+i)), body: "x"})
		codes = append(codes, f.upload("example.com", sum256(b), key, b, "").Code)
	}
	if codes[0] != 201 || codes[1] != 201 || codes[2] != 429 {
		t.Fatalf("codes %v", codes)
	}
}

func TestNoMoreThanFiveBuildsWaitAtOnce(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	for i := 0; i < 7; i++ {
		b := buildArtifact(t, artEnt{name: "f", body: strings.Repeat("x", i+1)})
		w := f.upload("example.com", sum256(b), key, b, "")
		want := 201
		if i >= 5 {
			want = 409
		}
		if w.Code != want {
			t.Fatalf("upload %d: %d %s", i, w.Code, body(w))
		}
	}
	// Uploading one that already waits is not a new one.
	b := buildArtifact(t, artEnt{name: "f", body: "x"})
	if w := f.upload("example.com", sum256(b), key, b, ""); w.Code != 201 {
		t.Fatalf("again: %d", w.Code)
	}
}

func TestActivationNeedsAnAdminAndASecondFactorAndRemovesTheWaitingBuild(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	if w := f.upload("example.com", sha, key, b, ""); w.Code != 201 {
		t.Fatal(w.Code)
	}
	op := f.browser()
	op.signIn("ops")
	path := "/api/v1/sites/example.com/artifacts/" + sha + "/activate"
	if w := op.do("POST", path, nil); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	f.now2()
	*f.now = f.now.Add(10 * time.Minute)
	if w := admin.do("POST", path, nil); w.Code != 403 || !strings.Contains(body(w), "reauth_required") {
		t.Fatalf("stale second factor: %d %s", w.Code, body(w))
	}
	if w := admin.do("POST", "/api/v1/sites/example.com/artifacts/"+strings.Repeat("0", 64)+"/activate", nil); w.Code != 404 {
		t.Fatalf("unknown build: %d", w.Code)
	}
	admin.reauth("owner")
	w := admin.do("POST", path, nil)
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(stagedFiles(t, f, "example.com")) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if left := stagedFiles(t, f, "example.com"); len(left) != 0 {
		t.Fatalf("the activated build still waits: %v", left)
	}
	var sawIt bool
	f.agent.mu.Lock()
	for _, c := range f.agent.calls {
		sawIt = sawIt || (strings.HasPrefix(c, "artifact.activate") && strings.Contains(c, sha) && strings.Contains(c, `"domain":"example.com"`) && strings.HasSuffix(c, "by owner/admin"))
	}
	f.agent.mu.Unlock()
	if !sawIt {
		t.Fatalf("the agent was not asked: %v", f.agent.calls)
	}
}

func TestAFailedActivationKeepsTheBuildWaiting(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	if w := f.upload("example.com", sha, key, b, ""); w.Code != 201 {
		t.Fatal(w.Code)
	}
	f.agent.err = os.ErrInvalid
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/sites/example.com/artifacts/"+sha+"/activate", nil); w.Code != 202 {
		t.Fatalf("%d", w.Code)
	}
	time.Sleep(300 * time.Millisecond)
	if left := stagedFiles(t, f, "example.com"); len(left) != 2 {
		t.Fatalf("a failed activation lost the build: %v", left)
	}
}

func TestDiscardingAWaitingBuild(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "gh", 0)
	b := goodBuild(t)
	sha := sum256(b)
	_ = f.upload("example.com", sha, key, b, "")
	op := f.browser()
	op.signIn("ops")
	if w := op.do("DELETE", "/api/v1/sites/example.com/artifacts/"+sha, nil); w.Code != 403 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := admin.do("DELETE", "/api/v1/sites/example.com/artifacts/"+sha, nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	if left := stagedFiles(t, f, "example.com"); len(left) != 0 {
		t.Fatalf("%v", left)
	}
	if w := admin.do("DELETE", "/api/v1/sites/example.com/artifacts/"+sha, nil); w.Code != 404 {
		t.Fatalf("twice: %d", w.Code)
	}
	if w := admin.do("DELETE", "/api/v1/sites/example.com/artifacts/..%2F..%2Fx", nil); w.Code != 404 {
		t.Fatalf("traversal: %d", w.Code)
	}
	_ = http.StatusOK
}

// A PHP site in release mode takes builds from CI; one in the old layout does not.
func TestAnArtifactKeyCanBeMadeForAPHPSiteInReleaseMode(t *testing.T) {
	f, admin := artFixture(t)
	f.agent.replies["site.list"] = `{"sites":[{"domain":"shop.example.com","kind":"php","releases":true},{"domain":"old.example.com","kind":"php"}]}`
	if k := admin.makeArtifactKey("shop.example.com", "ci", 0); !strings.HasPrefix(k, "jja_") {
		t.Fatal(k)
	}
	admin.reauth("owner")
	if w := admin.do("POST", "/api/v1/sites/old.example.com/artifact-keys", map[string]any{"name": "ci"}); w.Code != 400 || !strings.Contains(body(w), "release mode") {
		t.Fatalf("%d %s", w.Code, body(w))
	}
}

func TestReleaseSettingsGoToTheAgentAsTyped(t *testing.T) {
	f, admin := artFixture(t)
	admin.reauth("owner")
	w := admin.do("POST", "/api/v1/sites/shop.example.com/releases", map[string]any{"enabled": true, "preset": "laravel", "links": []string{"public/uploads"}, "health_path": "/up"})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	last := f.agent.calls[len(f.agent.calls)-1]
	for _, want := range []string{"site.releases", `"enabled":true`, `"preset":"laravel"`, `"links":["public/uploads"]`, `"health_path":"/up"`} {
		if !strings.Contains(last, want) {
			t.Fatalf("%s: %s", want, last)
		}
	}
	if strings.Contains(last, "web_dir") {
		t.Fatalf("an absent web_dir was sent: %s", last)
	}
	if w := admin.do("POST", "/api/v1/sites/shop.example.com/releases", map[string]any{"enabled": true, "links": []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/sites/shop.example.com/releases", map[string]any{"enabled": true, "command": "migrate"}); w.Code != 400 {
		t.Fatalf("an unknown field was accepted: %d", w.Code)
	}
	if w := admin.do("GET", "/api/v1/sites/shop.example.com/releases", nil); w.Code != 200 || !strings.Contains(f.agent.calls[len(f.agent.calls)-1], "site.releases.info") {
		t.Fatalf("%d %v", w.Code, f.agent.calls)
	}
}
