package actions

import (
	"archive/tar"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type gitRunner struct{ *stageRunner }

func (g gitRunner) Run(ctx context.Context, bin string, args ...string) ([]byte, error) {
	return g.RunInput(ctx, bin, nil, args...)
}
func (g gitRunner) RunInput(ctx context.Context, bin string, in []byte, args ...string) ([]byte, error) {
	if bin == dpkgQuery {
		return []byte("php-fpm ii  2:8.4\nphp-cli ii  2:8.4\ncurl ii  8.14\nmariadb-server ii  1:11.8\npostgresql ii  16\npython3 ii  3.12\ngunicorn ii  23\nnodejs ii  20\ngit ii  1:2.47\n"), nil
	}
	return g.stageRunner.RunInput(ctx, bin, in, args...)
}

const pvDomain = "preview.example.com"

type previewWorld struct {
	*stageWorld
	stage string
}

// newPreviewWorld is a staging world with the artifact folders in temporary
// places, a stand-in for the unpacker and previews configured.
func newPreviewWorld(t *testing.T, kind string) *previewWorld {
	t.Helper()
	w := newStageWorld(t, kind)
	w.e.WebServer = "caddy"
	w.e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 2048000 kB\nMemAvailable: 1024000 kB\n"}}
	oldStage, oldCopy, oldFree, oldUnpack := artifactStageDir, artifactCopyDir, syncFree, unpackArtifact
	t.Cleanup(func() {
		artifactStageDir, artifactCopyDir, syncFree, unpackArtifact = oldStage, oldCopy, oldFree, oldUnpack
	})
	tmp := t.TempDir()
	artifactStageDir, artifactCopyDir = filepath.Join(tmp, "stage"), filepath.Join(tmp, "copy")
	syncFree = func(string) (uint64, error) { return 1 << 40, nil }
	unpackArtifact = func(archive, dest string, want ArtifactSummary) error {
		w.fs.dirs[dest] = true
		w.fs.files[dest+"/index.html"] = []byte("branch build")
		if kind == "app" {
			w.fs.files[dest+"/app/wsgi.py"] = []byte("branch app")
		}
		return nil
	}
	if _, err := w.call(PreviewConfig, `{"domain":"`+pvDomain+`"}`); err != nil {
		t.Fatal(err)
	}
	return &previewWorld{stageWorld: w, stage: artifactStageDir}
}

func (p *previewWorld) put(t *testing.T, b []byte) string {
	t.Helper()
	sha := shaOf(b)
	dir := filepath.Join(p.stage, sLive)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sha+".tar.gz"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return sha
}

func (p *previewWorld) records(t *testing.T) map[string]PreviewRec {
	t.Helper()
	st, err := loadPreviews(p.e)
	if err != nil {
		t.Fatal(err)
	}
	return st.Items
}

func TestPreviewSlugsAreDNSLabelsAndNeverCollide(t *testing.T) {
	cases := map[string]string{"main": "main", "feature-x": "feature-x"}
	for in, want := range cases {
		if got := previewSlug(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	a, b, c := previewSlug("feature/x"), previewSlug("feature-x"), previewSlug("Feature-X")
	if a == b || b == c || a == c {
		t.Fatalf("collision: %s %s %s", a, b, c)
	}
	long := previewSlug(strings.Repeat("a", 100) + "/b")
	if len(long) > 50 || strings.HasPrefix(long, "-") || strings.Contains(long, "/") {
		t.Fatalf("%q", long)
	}
	for _, in := range []string{"a/../b", "x y", "ünï/cødé", "--", "-leading", "trailing-", "UPPER", "a_b.c"} {
		s := previewSlug(in)
		if validateLabel(s) == false {
			t.Errorf("%q -> %q is not a DNS label", in, s)
		}
	}
	st := previewState{Domain: pvDomain, Items: map[string]PreviewRec{}}
	one := previewName(st, "a.example.com", "main")
	st.Items[one] = PreviewRec{Live: "a.example.com", Branch: "main"}
	if previewName(st, "a.example.com", "main") != one {
		t.Fatal("the same branch of the same site must keep its address")
	}
	if other := previewName(st, "b.example.com", "main"); other == one || !strings.HasSuffix(other, "."+pvDomain) {
		t.Fatalf("another site's preview took the address: %s", other)
	}
}

func validateLabel(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func TestPreviewsAreRefusedWithoutCaddy(t *testing.T) {
	w := newStageWorld(t, "static")
	for _, ws := range []string{"nginx", "apache"} {
		w.e.WebServer = ws
		if _, err := w.call(PreviewConfig, `{"domain":"`+pvDomain+`"}`); err == nil || !strings.Contains(err.Error(), "Caddy") || !strings.Contains(err.Error(), ws) {
			t.Errorf("%s config: %v", ws, err)
		}
		if _, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"main","sha256":"`+strings.Repeat("a", 64)+`"}`); err == nil || !strings.Contains(err.Error(), "Caddy") {
			t.Errorf("%s create: %v", ws, err)
		}
		st, err := w.call(PreviewStatus, `{}`)
		if err != nil || st["caddy"] != false || !strings.Contains(st["caddy_note"].(string), "Caddy") {
			t.Errorf("%s status: %v %v", ws, st, err)
		}
	}
	if strings.Contains(w.sitesJSON(), "preview") {
		t.Fatal("a site was made")
	}
}

func TestPreviewConfigIsChecked(t *testing.T) {
	w := newStageWorld(t, "static")
	w.e.WebServer = "caddy"
	for _, body := range []string{`{"domain":"nodots"}`, `{"domain":"../x.com"}`, `{"domain":"` + sLive + `"}`, `{"domain":"x.example.com","max":11}`, `{"domain":"x.example.com","days":31}`, `{"domain":"x.example.com","max":-1}`, `{"domain":"x.example.com","branch":"b"}`, `{"domain":"","max":3}`} {
		if _, err := w.call(PreviewConfig, body); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	res, err := w.call(PreviewConfig, `{"domain":"`+pvDomain+`","max":2,"days":3}`)
	if err != nil || res["max"].(float64) != 2 || res["days"].(float64) != 3 {
		t.Fatalf("%v %v", res, err)
	}
	if _, err := w.call(PreviewConfig, `{"domain":""}`); err != nil {
		t.Fatalf("turning off: %v", err)
	}
}

func TestPreviewFromAnArtifactIsAProtectedCopyAndLiveIsUntouched(t *testing.T) {
	w := newPreviewWorld(t, "static")
	sha := w.put(t, mkArtifact(t, tent{name: "index.html", body: "branch build"}))
	liveBefore := w.fs.links[webRoot+"/"+sLive+"/current"]
	liveFiles := treeOf(w.fs, webRoot+"/"+sLive+"/releases/20261101-100000")

	res, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"feature/login","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	domain, _ := res["domain"].(string)
	if !strings.HasSuffix(domain, "."+pvDomain) || !strings.HasPrefix(domain, "feature-login-") || res["url"] != "https://"+domain || res["preview"] != true {
		t.Fatalf("%v", res)
	}
	site := w.site(t, domain)
	if site.StagingOf != sLive || site.Access == nil || !site.Access.NoIndex || site.Access.Auth == nil {
		t.Fatalf("not a protected, hidden staging copy: %+v", site)
	}
	if res["password"] == nil || res["user"] != "staging" {
		t.Fatalf("the password of the preview was not handed back: %v", res)
	}
	// The branch's build is what the preview serves, with its release record.
	cur := w.fs.links[webRoot+"/"+domain+"/current"]
	m := releaseLinkRe.FindStringSubmatch(cur)
	if m == nil {
		t.Fatalf("current -> %q", cur)
	}
	rel := treeOf(w.fs, webRoot+"/"+domain+"/releases/"+m[1])
	if rel["index.html"] != "branch build" || rel["robots.txt"] != "User-agent: *\nDisallow: /\n" {
		t.Fatalf("release: %v", rel)
	}
	var meta ReleaseMeta
	_ = json.Unmarshal(w.fs.files[webRoot+"/"+domain+"/releases/"+m[1]+".json"], &meta)
	if meta.Artifact != sha || meta.Branch != "feature/login" {
		t.Fatalf("meta %+v", meta)
	}
	// An empty environment of its own: nothing of live's came along.
	if w.fs.files[webRoot+"/"+domain+"/shared/.env"] != nil {
		t.Fatal("the preview got an environment file")
	}
	// Live was only read.
	if w.fs.links[webRoot+"/"+sLive+"/current"] != liveBefore {
		t.Fatal("the live site was switched")
	}
	for k, v := range treeOf(w.fs, webRoot+"/"+sLive+"/releases/20261101-100000") {
		if liveFiles[k] != v {
			t.Fatalf("live file %s changed", k)
		}
	}
	rec := w.records(t)[domain]
	if rec.Live != sLive || rec.Branch != "feature/login" || rec.Source != "artifact" || rec.Expires <= rec.Created || rec.Expires-rec.Created != 7*24*3600 {
		t.Fatalf("record %+v", rec)
	}
	// The waiting artifact is still waiting for a decision about live.
	if _, err := os.Stat(artifactPath(sLive, sha)); err != nil {
		t.Fatal("the artifact was consumed")
	}
	// The status lists it.
	st, _ := w.call(PreviewStatus, `{"domain":"`+sLive+`"}`)
	if rows, _ := st["previews"].([]any); len(rows) != 1 {
		t.Fatalf("%v", st)
	}
}

func TestPreviewOfTheSameBranchIsRefreshedNotDuplicated(t *testing.T) {
	w := newPreviewWorld(t, "static")
	sha := w.put(t, mkArtifact(t, tent{name: "index.html", body: "one"}))
	res, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"main","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	domain := res["domain"].(string)
	first := w.records(t)[domain]
	sha2 := w.put(t, mkArtifact(t, tent{name: "index.html", body: "two"}))
	res2, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"main","sha256":"`+sha2+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res2["domain"] != domain || res2["updated"] != true || res2["password"] != nil {
		t.Fatalf("%v", res2)
	}
	if n := strings.Count(w.sitesJSON(), `"staging_of"`); n != 1 {
		t.Fatalf("%d copies", n)
	}
	second := w.records(t)[domain]
	if second.SHA != sha2 || second.Created != first.Created || second.Expires < first.Expires {
		t.Fatalf("%+v then %+v", first, second)
	}
}

func TestPreviewLimitsAreEnforcedIncludingMemory(t *testing.T) {
	w := newPreviewWorld(t, "static")
	if _, err := w.call(PreviewConfig, `{"domain":"`+pvDomain+`","max":1}`); err != nil {
		t.Fatal(err)
	}
	sha := w.put(t, mkArtifact(t, tent{name: "index.html", body: "x"}))
	if _, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"a","sha256":"`+sha+`"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"b","sha256":"`+sha+`"}`); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("a second preview over the limit: %v", err)
	}
	if n := strings.Count(w.sitesJSON(), `"staging_of"`); n != 1 {
		t.Fatalf("%d copies", n)
	}

	// An app needs memory too: a small server refuses, and says how much it has.
	a := newPreviewWorld(t, "app")
	a.e.Proc = fakeProc{files: map[string]string{"/proc/meminfo": "MemTotal: 524288 kB\nMemAvailable: 150000 kB\n"}}
	sha2 := a.put(t, mkArtifact(t, tent{name: "app/wsgi.py", body: "x"}))
	if _, err := a.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"a","sha256":"`+sha2+`"}`); err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("an app preview on a nearly full server: %v", err)
	}
	st, _ := a.call(PreviewStatus, `{}`)
	if st["app_room"].(float64) != 0 {
		t.Fatalf("%v", st)
	}
}

func TestAnAppPreviewRunsItsOwnReleaseOnItsOwnPort(t *testing.T) {
	a := newPreviewWorld(t, "app")
	sha := a.put(t, mkArtifact(t, tent{name: "app/wsgi.py", body: "branch app"}))
	res, err := a.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"main","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(a.r.calls, "\n"))
	}
	domain := res["domain"].(string)
	site := a.site(t, domain)
	if site.Port == 0 || site.Port == a.site(t, sLive).Port || site.StagingOf != sLive {
		t.Fatalf("%+v", site)
	}
	if rel := a.fs.files[webRoot+"/"+domain+"/shared/.env"]; rel != nil {
		t.Fatal("an app preview inherits the live environment")
	}
	// Tasks and processes of live came along switched off, never started.
	for _, p := range loadProcs(a.e) {
		if p.Domain == domain && p.Enabled {
			t.Fatalf("a process of the preview is on: %+v", p)
		}
	}
}

func TestAFailedDeployRemovesTheNewPreview(t *testing.T) {
	w := newPreviewWorld(t, "static")
	evil := w.put(t, mkArtifact(t, tent{name: "ok", body: "x"}, tent{name: "l", typ: tar.TypeSymlink, link: "/etc"}))
	_, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"evil","sha256":"`+evil+`"}`)
	if err == nil || !strings.Contains(err.Error(), "preview was removed") {
		t.Fatalf("%v", err)
	}
	if n := strings.Count(w.sitesJSON(), `"staging_of"`); n != 0 {
		t.Fatalf("a half-made preview is left: %s", w.sitesJSON())
	}
	if len(w.records(t)) != 0 {
		t.Fatal("a record of a failed preview was kept")
	}
	if _, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"x","sha256":"`+strings.Repeat("0", 64)+`"}`); err == nil {
		t.Fatal("a preview from an artifact that does not wait was made")
	}
}

func TestPreviewFromGitUsesOnlyTheSitesOwnRepository(t *testing.T) {
	w := newPreviewWorld(t, "static")
	g := gitRunner{w.r}
	w.e.Run = g
	// No repository known for the site: refused with a way forward.
	if _, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"feature/x"}`); err == nil || !strings.Contains(err.Error(), "repository is not known") {
		t.Fatalf("%v", err)
	}
	// A repository cannot be named: that would let a fork's code in.
	for _, body := range []string{`{"domain":"` + sLive + `","branch":"x","repo":"https://github.com/evil/fork.git"}`, `{"domain":"` + sLive + `","branch":"x","ref":"main"}`} {
		if _, err := w.call(PreviewCreate, body); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
	w.fs.files[autoDeployPath] = []byte(`{"` + sLive + `":{"repo":"https://github.com/acme/site.git","ref":"main"}}`)
	res, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"feature/x"}`)
	// The fake clone leaves no files, so a static release with nothing in it is made; what matters is where it came from.
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.r.calls, "\n"))
	}
	var clone string
	for _, c := range w.r.calls {
		if strings.Contains(c, "clone") {
			clone = c
		}
	}
	domain := res["domain"].(string)
	if !strings.Contains(clone, "https://github.com/acme/site.git") || !strings.Contains(clone, "--branch feature/x") || !strings.Contains(clone, "/var/www/"+domain+"/releases/") || strings.Contains(clone, "/var/www/"+sLive+"/") {
		t.Fatalf("clone: %s", clone)
	}
	if w.records(t)[domain].Source != "git" {
		t.Fatalf("%+v", w.records(t))
	}
}

func TestRemovingPreviewsByHandByBranchAndByAge(t *testing.T) {
	w := newPreviewWorld(t, "static")
	if _, err := w.call(PreviewConfig, `{"domain":"`+pvDomain+`","max":5}`); err != nil {
		t.Fatal(err)
	}
	sha := w.put(t, mkArtifact(t, tent{name: "index.html", body: "x"}))
	mk := func(branch string) string {
		res, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"`+branch+`","sha256":"`+sha+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		return res["domain"].(string)
	}
	a, b, c := mk("a"), mk("b"), mk("c")
	// A site that merely looks like a preview is never touched.
	stranger := "stranger." + pvDomain
	list, _ := loadSites(w.e)
	if err := saveSites(w.e, append(list, Site{Domain: stranger, Kind: "static"})); err != nil {
		t.Fatal(err)
	}

	if _, err := w.call(PreviewBranchGone, `{"domain":"`+sLive+`","branch":"stranger"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.call(PreviewBranchGone, `{"domain":"other.example.com","branch":"a"}`); err != nil {
		t.Fatal(err)
	}
	if len(w.records(t)) != 3 {
		t.Fatal("a branch of another site removed a preview")
	}
	res, err := w.call(PreviewBranchGone, `{"domain":"`+sLive+`","branch":"a"}`)
	if err != nil || len(res["removed"].([]any)) != 1 || res["removed"].([]any)[0] != a {
		t.Fatalf("%v %v", res, err)
	}
	if strings.Contains(w.sitesJSON(), a) || !strings.Contains(w.sitesJSON(), b) || !strings.Contains(w.sitesJSON(), stranger) {
		t.Fatalf("sites: %s", w.sitesJSON())
	}
	// By hand: the preview must belong to the live site named.
	if _, err := w.call(PreviewRemove, `{"domain":"other.example.com","preview":"`+b+`"}`); err == nil {
		t.Fatal("removed a preview through the wrong site")
	}
	if _, err := w.call(PreviewRemove, `{"domain":"`+sLive+`","preview":"`+stranger+`"}`); err == nil {
		t.Fatal("removed a site that is not a preview")
	}
	if _, err := w.call(PreviewRemove, `{"domain":"`+sLive+`","preview":"`+b+`"}`); err != nil {
		t.Fatal(err)
	}
	// By age: c is past its time.
	w.e.Now = func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) }
	res, err = w.call(PreviewExpire, `{}`)
	if err != nil || len(res["removed"].([]any)) != 1 || res["removed"].([]any)[0] != c {
		t.Fatalf("%v %v", res, err)
	}
	if len(w.records(t)) != 0 || !strings.Contains(w.sitesJSON(), stranger) {
		t.Fatalf("records %v sites %s", w.records(t), w.sitesJSON())
	}
	if w.fs.dirs[webRoot+"/"+c] {
		t.Fatal("the folder of an expired preview is still there")
	}
}

func TestExpireAlsoRemovesPreviewsOfAVanishedLiveSite(t *testing.T) {
	w := newPreviewWorld(t, "static")
	sha := w.put(t, mkArtifact(t, tent{name: "index.html", body: "x"}))
	res, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"a","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	d := res["domain"].(string)
	// Live site removed by hand: the pair record is dropped, the preview stays until expire.
	if _, err := w.call(SiteRemove, `{"domain":"`+sLive+`"}`); err != nil {
		t.Fatal(err)
	}
	out, err := w.call(PreviewExpire, `{}`)
	if err != nil || len(out["removed"].([]any)) != 1 || out["removed"].([]any)[0] != d {
		t.Fatalf("%v %v", out, err)
	}
}

func TestPreviewCannotStartFromAStagingCopy(t *testing.T) {
	w := newPreviewWorld(t, "static")
	sha := w.put(t, mkArtifact(t, tent{name: "index.html", body: "x"}))
	res, err := w.call(PreviewCreate, `{"domain":"`+sLive+`","branch":"a","sha256":"`+sha+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	pv := res["domain"].(string)
	if _, err := w.call(PreviewCreate, `{"domain":"`+pv+`","branch":"b","sha256":"`+sha+`"}`); err == nil {
		t.Fatal("a preview of a preview was made")
	}
	for _, body := range []string{`{"domain":"` + sLive + `","branch":"../x"}`, `{"domain":"` + sLive + `","branch":""}`, `{"domain":"` + sLive + `","branch":"a b"}`, `{"domain":"` + sLive + `","branch":"a","sha256":"nope"}`} {
		if _, err := w.call(PreviewCreate, body); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}
