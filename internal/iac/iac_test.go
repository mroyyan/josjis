package iac

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"josjis/internal/panelclient"
)

// fakePanel serves the read endpoints and records every call.
type fakePanel struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string]string
	failOn string // "METHOD path" that answers 500
	srv    *httptest.Server
	sites  string
}

const liveSites = `{"sites":[
 {"domain":"a.example.com","kind":"php","php_version":"8.3","php_memory":128,"aliases":["www.a.example.com"],"preset":"wordpress","page_cache":true,"cache_ttl":600,"isolated":false,
  "access":{"auth":{"users":[{"name":"bob","hash":"$2a$09$SECRETHASHSECRETHASHSECRETHASHSECRETHASHSECRETHASHSECRE"}]},"ip":{"mode":"allow","list":["10.0.0.0/8"]},"hsts":"1y"}},
 {"domain":"b.example.com","kind":"static"},
 {"domain":"d.example.com","kind":"static"}]}`

func newFake(t *testing.T) *fakePanel {
	p := &fakePanel{bodies: map[string]string{}, sites: liveSites}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		p.mu.Lock()
		p.calls = append(p.calls, key)
		p.bodies[key] = b.String()
		fail := p.failOn == key
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "GET" {
			if fail {
				w.WriteHeader(500)
				_, _ = w.Write([]byte(`{"error":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/sites":
			_, _ = w.Write([]byte(p.sites))
		case "/api/v1/sites/a.example.com/tasks":
			_, _ = w.Write([]byte(`{"tasks":[{"id":"0a1b2c3d","domain":"a.example.com","name":"nightly","kind":"php","script":"cron.php","schedule":{"every":"daily","hour":3},"timeout":300,"enabled":true,"state":"active"},
			 {"id":"1a1b2c3d","name":"old","kind":"php","script":"old.php","schedule":{"every":"hourly"},"timeout":300,"enabled":true}]}`))
		case "/api/v1/sites/a.example.com/processes":
			_, _ = w.Write([]byte(`{"processes":[{"id":"2a1b2c3d","name":"queue","script":"artisan.php","args":["queue:work"],"memory":256,"enabled":true,"active":"active"}]}`))
		case "/api/v1/backups/schedule":
			_, _ = w.Write([]byte(`{"enabled":true,"time":"02:30"}`))
		case "/api/v1/sites/b.example.com/processes", "/api/v1/sites/d.example.com/processes":
			// The real panel refuses processes for a static site; export must go on without them.
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"processes are for PHP sites and apps"}`))
		default:
			_, _ = w.Write([]byte(`{"tasks":[],"processes":[]}`))
		}
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakePanel) client(t *testing.T) *panelclient.Client {
	c, err := panelclient.New(p.srv.URL, "jj_test", false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (p *fakePanel) writes() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var w []string
	for _, c := range p.calls {
		if !strings.HasPrefix(c, "GET ") {
			w = append(w, c)
		}
	}
	return w
}

func exported(t *testing.T, p *fakePanel) *File {
	live, err := ReadLive(context.Background(), p.client(t))
	if err != nil {
		t.Fatal(err)
	}
	return Export(live)
}

func marshal(t *testing.T, f *File) []byte {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestExportHasNoSecretsAndRoundTrips(t *testing.T) {
	p := newFake(t)
	f := exported(t, p)
	b := marshal(t, f)
	for _, bad := range []string{"SECRETHASH", "$2a$", `"hash"`, `"password"`} {
		if strings.Contains(string(b), bad) {
			t.Errorf("export contains %q:\n%s", bad, b)
		}
	}
	if !strings.Contains(string(b), `"bob"`) || !strings.Contains(string(b), "managed") || !strings.Contains(string(b), "NOT included") {
		t.Errorf("export lacks the user name, the managed set or the notice:\n%s", b)
	}
	if got := f.Managed.Tasks; len(got) != 2 || got[0] != "a.example.com/nightly" {
		t.Errorf("managed tasks = %v", got)
	}
	if len(p.writes()) != 0 {
		t.Errorf("export wrote: %v", p.writes())
	}
	// What was exported is valid and describes the server exactly: an empty plan.
	f2, err := Parse(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	live, _ := ReadLive(context.Background(), p.client(t))
	if pl := BuildPlan(f2, live, true); !pl.Empty() {
		t.Errorf("round trip plan is not empty: %+v", pl.Steps)
	}
}

func parse(t *testing.T, s string) *File {
	f, err := Parse(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPlanCreateAndUpdate(t *testing.T) {
	p := newFake(t)
	f := parse(t, `{"josjis_iac":1,"sites":[
	 {"domain":"a.example.com","kind":"php","php_version":"8.3","php_memory":256,"aliases":["www.a.example.com","m.a.example.com"],"preset":"wordpress","page_cache":true,"cache_ttl":600,
	  "access":{"auth":{"users":[{"name":"bob"}]},"ip":{"mode":"allow","list":["10.0.0.0/8"]},"hsts":"1y"},
	  "tasks":[{"name":"nightly","kind":"php","script":"cron.php","schedule":{"every":"daily","hour":4},"enabled":true},{"name":"fresh","kind":"php","script":"f.php","schedule":{"every":"hourly"},"enabled":true}],
	  "processes":[{"name":"queue","script":"artisan.php","args":["queue:work"],"memory":256,"enabled":true}]},
	 {"domain":"b.example.com","kind":"static"},
	 {"domain":"n.example.com","kind":"static","redirects":["old.example.com"]}],
	 "backups":{"schedule":{"enabled":true,"time":"03:00"}}}`)
	live, err := ReadLive(context.Background(), p.client(t))
	if err != nil {
		t.Fatal(err)
	}
	plan := BuildPlan(f, live, false)
	var got []string
	for _, s := range plan.Steps {
		got = append(got, s.Op+" "+s.Target)
	}
	want := []string{"set-backup-schedule backups", "update-options a.example.com", "set-hosts a.example.com", "create-task a.example.com/fresh",
		"update-task a.example.com/nightly", "create-site n.example.com", "set-hosts n.example.com"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("steps:\n got %v\nwant %v", got, want)
	}
	// old task and site d are on the server, not in the file, and not deleted.
	if len(plan.Kept) != 2 {
		t.Errorf("kept = %v", plan.Kept)
	}
	for _, s := range plan.Steps {
		if s.Delete {
			t.Errorf("delete without --prune: %+v", s)
		}
	}
	// the task update carries the id the server reported
	for _, s := range plan.Steps {
		if s.Op == "update-task" && s.Body.(map[string]any)["id"] != "0a1b2c3d" {
			t.Errorf("task body = %v", s.Body)
		}
	}
	if len(p.writes()) != 0 {
		t.Errorf("planning made write calls: %v", p.writes())
	}
}

func TestNewPasswordUserIsManual(t *testing.T) {
	p := newFake(t)
	f := parse(t, `{"josjis_iac":1,"sites":[{"domain":"b.example.com","kind":"static","access":{"auth":{"users":[{"name":"carol"}]},"hsts":"6m"}}]}`)
	live, _ := ReadLive(context.Background(), p.client(t))
	plan := BuildPlan(f, live, false)
	if len(plan.Steps) != 1 || plan.Steps[0].Manual == "" || plan.Steps[0].Method != "" {
		t.Fatalf("plan = %+v", plan.Steps)
	}
	out, err := Execute(context.Background(), p.client(t), plan, false)
	if err != nil || out[0].Status != Owner || len(p.writes()) != 0 {
		t.Errorf("out=%v err=%v writes=%v", out, err, p.writes())
	}
}

func TestPruneOnlyManagedAndOnlyWithFlag(t *testing.T) {
	p := newFake(t)
	// b is managed, d is not; "old" task is managed, nothing else is.
	f := parse(t, `{"josjis_iac":1,
	 "managed":{"sites":["b.example.com","ghost.example.com"],"tasks":["a.example.com/old"],"processes":[]},
	 "sites":[{"domain":"a.example.com","kind":"php","php_version":"8.3","php_memory":128,"aliases":["www.a.example.com"],"preset":"wordpress","page_cache":true,"cache_ttl":600,
	   "access":{"auth":{"users":[{"name":"bob"}]},"ip":{"mode":"allow","list":["10.0.0.0/8"]},"hsts":"1y"},
	   "tasks":[{"name":"nightly","kind":"php","script":"cron.php","schedule":{"every":"daily","hour":3},"enabled":true}],
	   "processes":[]}]}`)
	live, _ := ReadLive(context.Background(), p.client(t))

	plain := BuildPlan(f, live, false)
	for _, s := range plain.Steps {
		if s.Delete {
			t.Fatalf("delete without --prune: %+v", s)
		}
	}
	pruned := BuildPlan(f, live, true)
	var del []string
	for _, s := range pruned.Steps {
		if s.Delete {
			del = append(del, s.Method+" "+s.Path)
		}
	}
	// queue process is unmanaged (kept), d unmanaged (kept), ghost does not exist.
	want := "DELETE /api/v1/sites/a.example.com/tasks/1a1b2c3d|DELETE /api/v1/sites/b.example.com"
	if strings.Join(del, "|") != want {
		t.Errorf("deletes = %v", del)
	}
	kept := strings.Join(pruned.Kept, ",")
	if !strings.Contains(kept, "site d.example.com") || !strings.Contains(kept, "process a.example.com/queue") {
		t.Errorf("kept = %v", pruned.Kept)
	}
}

func TestExecutePartialFailureStops(t *testing.T) {
	p := newFake(t)
	f := parse(t, `{"josjis_iac":1,"sites":[
	 {"domain":"x.example.com","kind":"static","redirects":["r.example.com"],"preset":"spa"},
	 {"domain":"y.example.com","kind":"static"}]}`)
	live, _ := ReadLive(context.Background(), p.client(t))
	plan := BuildPlan(f, live, false)
	p.failOn = "POST /api/v1/sites/x.example.com/hosts"
	out, err := Execute(context.Background(), p.client(t), plan, false)
	if err == nil || !strings.Contains(err.Error(), "set-hosts") {
		t.Fatalf("err = %v", err)
	}
	var st []string
	for _, o := range out {
		st = append(st, o.Status)
	}
	// create ok, hosts failed, then everything after is not run.
	if st[0] != Done || st[1] != Failed {
		t.Errorf("statuses = %v", st)
	}
	for _, s := range st[2:] {
		if s != NotRun {
			t.Errorf("statuses = %v", st)
		}
	}
	if w := p.writes(); len(w) != 2 {
		t.Errorf("writes after a failure = %v", w)
	}
}

func TestTokenNeverWrites(t *testing.T) {
	p := newFake(t)
	f := parse(t, `{"josjis_iac":1,"sites":[{"domain":"n.example.com","kind":"static"}],"managed":{"sites":["b.example.com"],"tasks":[],"processes":[]}}`)
	live, _ := ReadLive(context.Background(), p.client(t))
	plan := BuildPlan(f, live, true)
	out, err := Execute(context.Background(), p.client(t), plan, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range out {
		if o.Status != Owner {
			t.Errorf("%+v", o)
		}
	}
	if len(p.writes()) != 0 {
		t.Errorf("a token run wrote: %v", p.writes())
	}
	var buf bytes.Buffer
	WritePlan(&buf, plan, true)
	if !strings.Contains(buf.String(), "owner:") || strings.Contains(buf.String(), "static") && strings.Contains(buf.String(), "{") {
		t.Errorf("plan text:\n%s", buf.String())
	}
}

func TestHostileFiles(t *testing.T) {
	big := `{"josjis_iac":1,"notice":"` + strings.Repeat("a", MaxFileSize) + `","sites":[]}`
	site := func(extra string) string {
		return `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"php"` + extra + `}]}`
	}
	cases := map[string]string{
		"oversize":         big,
		"trailing":         `{"josjis_iac":1,"sites":[]} {"x":1}`,
		"not json":         `josjis_iac: 1`,
		"wrong version":    `{"josjis_iac":2,"sites":[]}`,
		"unknown field":    site(`,"command":"rm -rf /"`),
		"password":         `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","access":{"auth":{"users":[{"name":"bob","password":"hunter2hunter2"}]}}}]}`,
		"hash":             `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","access":{"auth":{"users":[{"name":"bob","hash":"x"}]}}}]}`,
		"bad domain":       `{"josjis_iac":1,"sites":[{"domain":"a.example.com/../x","kind":"static"}]}`,
		"upper domain":     `{"josjis_iac":1,"sites":[{"domain":"A.example.com","kind":"static"}]}`,
		"duplicate":        `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static"},{"domain":"a.example.com","kind":"static"}]}`,
		"bad kind":         `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"shell"}]}`,
		"script injection": site(`,"tasks":[{"name":"t","kind":"php","script":"a.php; rm -rf /","schedule":{"every":"hourly"},"enabled":true}]`),
		"script dotdot":    site(`,"tasks":[{"name":"t","kind":"php","script":"../../etc/x.php","schedule":{"every":"hourly"},"enabled":true}]`),
		"arg injection":    site(`,"processes":[{"name":"p","script":"a.js","args":["$(id)"],"memory":64,"enabled":true}]`),
		"task name":        site(`,"tasks":[{"name":"a\nb","kind":"php","script":"a.php","schedule":{"every":"hourly"},"enabled":true}]`),
		"php memory":       site(`,"php_memory":99999`),
		"php version":      site(`,"php_version":"8.3;id"`),
		"alias":            site(`,"aliases":["x y.example.com"]`),
		"ip":               site(`,"access":{"ip":{"mode":"allow","list":["not-an-ip"]}}`),
		"managed key":      `{"josjis_iac":1,"sites":[],"managed":{"sites":[],"tasks":["../../etc"],"processes":[]}}`,
		"clock":            `{"josjis_iac":1,"sites":[],"backups":{"schedule":{"enabled":true,"time":"25:99"}}}`,
		"null bytes":       "{\"josjis_iac\":1,\"sites\":[{\"domain\":\"a.example.com\\u0000\",\"kind\":\"static\"}]}",
	}
	for name, in := range cases {
		if _, err := Parse(strings.NewReader(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Errors never echo a long or multi-line value.
	_, err := Parse(strings.NewReader(site(`,"tasks":[{"name":"` + strings.Repeat("x\\n", 500) + `","kind":"php"}]`)))
	if err == nil || len(err.Error()) > 300 || strings.Contains(err.Error(), "\n") {
		t.Errorf("error = %v", err)
	}
}

func TestExecuteSendsExpectedCalls(t *testing.T) {
	p := newFake(t)
	f := parse(t, `{"josjis_iac":1,"sites":[{"domain":"n.example.com","kind":"php","php_version":"8.3","php_memory":256,"page_cache":true,"cache_ttl":300}]}`)
	live, _ := ReadLive(context.Background(), p.client(t))
	plan := BuildPlan(f, live, false)
	if _, err := Execute(context.Background(), p.client(t), plan, false); err != nil {
		t.Fatal(err)
	}
	want := "POST /api/v1/sites|POST /api/v1/sites/n.example.com/options|POST /api/v1/sites/n.example.com/cache"
	if got := strings.Join(p.writes(), "|"); got != want {
		t.Errorf("writes = %s", got)
	}
	if b := p.bodies["POST /api/v1/sites"]; !strings.Contains(b, `"php_version":"8.3"`) || strings.Contains(b, "password") {
		t.Errorf("create body = %s", b)
	}
}

// An exported Python app has an entry like app:app; the file must read back.
func TestPythonEntryRoundTrips(t *testing.T) {
	f := parse(t, `{"josjis_iac":1,"sites":[{"domain":"p.example.com","kind":"app","port":5100,"runtime":"python","entry":"app:app"}]}`)
	if got := f.Sites[0].Entry; got != "app:app" {
		t.Fatalf("entry %q", got)
	}
	if _, err := Parse(strings.NewReader(`{"josjis_iac":1,"sites":[{"domain":"p.example.com","kind":"app","port":5100,"runtime":"python","entry":"../etc/passwd"}]}`)); err == nil {
		t.Error("a path out of the site was accepted")
	}
}

func planOf(t *testing.T, doc string) *Plan {
	p := newFake(t)
	live, err := ReadLive(context.Background(), p.client(t))
	if err != nil {
		t.Fatal(err)
	}
	return BuildPlan(parse(t, doc), live, false)
}

// A reviewer must see everything a create will do, and which upstream points back at this machine.
func TestPlanShowsEverythingACreateWillDo(t *testing.T) {
	plan := planOf(t, `{"josjis_iac":1,"sites":[
	 {"domain":"x.example.com","kind":"proxy","port":0,"upstreams":["127.0.0.1:8888","203.0.113.9:80"]},
	 {"domain":"a.example.com","kind":"php","php_version":"8.3","php_memory":128,"aliases":["www.a.example.com"],"preset":"wordpress","page_cache":true,"cache_ttl":600,
	  "access":{"auth":{"users":[{"name":"bob"}]},"ip":{"mode":"allow","list":["10.0.0.0/8"]},"hsts":"1y"},
	  "tasks":[{"name":"nightly","kind":"php","script":"cron.php","schedule":{"every":"daily","hour":3},"timeout":300,"enabled":true},{"name":"fresh","kind":"php","script":"evil.php","args":["--token=abc"],"schedule":{"every":"hourly"},"enabled":true}],
	  "processes":[{"name":"queue","script":"artisan.php","args":["queue:work"],"memory":256,"enabled":true},{"name":"extra","script":"loop.php","args":["--forever"],"memory":64,"enabled":true}]}]}`)
	text := map[string]string{}
	for _, s := range plan.Steps {
		text[s.Op+" "+s.Target] = strings.Join(s.Detail, "\n")
	}
	if d := text["create-site x.example.com"]; !strings.Contains(d, "upstream 127.0.0.1:8888  (!)") || strings.Contains(strings.Split(d, "203.0.113.9:80")[1], "(!)") {
		t.Errorf("create-site detail:\n%s", d)
	}
	if d := text["create-task a.example.com/fresh"]; !strings.Contains(d, "script evil.php") || !strings.Contains(d, "args --token=abc") {
		t.Errorf("create-task detail:\n%s", d)
	}
	if d := text["create-process a.example.com/extra"]; !strings.Contains(d, "script loop.php") || !strings.Contains(d, "args --forever") {
		t.Errorf("create-process detail:\n%s", d)
	}
}

// An explicit empty access on a site that has a password and address rules removes them; the plan must say so.
func TestPlanMarksStepsThatRemoveProtection(t *testing.T) {
	plan := planOf(t, `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"php","php_version":"8.3","php_memory":128,"aliases":["www.a.example.com"],"preset":"wordpress","page_cache":true,"cache_ttl":600,"access":{}}]}`)
	if plan.Weakening() != 1 {
		t.Fatalf("steps that remove protection: %d, plan: %+v", plan.Weakening(), plan.Steps)
	}
	same := planOf(t, `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"php","php_version":"8.3","php_memory":128,"aliases":["www.a.example.com"],"preset":"wordpress","page_cache":true,"cache_ttl":600,"access":{"auth":{"users":[{"name":"bob"}]},"ip":{"mode":"allow","list":["10.0.0.0/8"]},"hsts":"1y"}}]}`)
	if same.Weakening() != 0 {
		t.Errorf("an unchanged policy was marked as removing protection")
	}
}

// siteDoc wraps the members of a.example.com (which has protection, aliases, a preset, tasks and a process live).
func siteDoc(members string) string {
	if members != "" {
		members = "," + members
	}
	return `{"josjis_iac":1,"managed":{"sites":["a.example.com"],"tasks":["a.example.com/nightly","a.example.com/old"],"processes":["a.example.com/queue"]},"sites":[{"domain":"a.example.com","kind":"php"` + members + `}]}`
}

func stepOps(p *Plan) []string {
	var o []string
	for _, s := range p.Steps {
		o = append(o, s.Op)
	}
	return o
}

func TestAbsentKeysAreNotTouched(t *testing.T) {
	plan := planOf(t, siteDoc(""))
	if !plan.Empty() || plan.Weakening() != 0 {
		t.Fatalf("a minimal file must change nothing, got %v", stepOps(plan))
	}
	if len(plan.Untouched) != 1 || !strings.Contains(plan.Untouched[0], "access") || !strings.Contains(plan.Untouched[0], "tasks") {
		t.Errorf("untouched note: %v", plan.Untouched)
	}
	var out bytes.Buffer
	WritePlan(&out, plan, false)
	if !strings.Contains(out.String(), "untouched a.example.com") {
		t.Errorf("the plan does not say what was left alone:\n%s", out.String())
	}
	// A site that has nothing set has nothing worth a note.
	if p := planOf(t, `{"josjis_iac":1,"sites":[{"domain":"b.example.com","kind":"static"}]}`); len(p.Untouched) != 0 {
		t.Errorf("noise: %v", p.Untouched)
	}
}

func TestExplicitEmptyMeansNone(t *testing.T) {
	cases := []struct {
		member, op string
		weakens    bool
	}{
		{`"access":{}`, "update-access", true},
		{`"aliases":[]`, "set-hosts", false},
		{`"redirects":["r.a.example.com"]`, "set-hosts", false},
		{`"preset":""`, "set-preset", false},
		{`"page_cache":false`, "set-cache", false},
		{`"php_memory":0`, "update-options", false},
		{`"php_version":""`, "update-options", false},
		{`"tasks":[]`, "", false},
		{`"processes":[]`, "", false},
	}
	for _, c := range cases {
		p := planOf(t, siteDoc(c.member))
		if c.op == "" {
			if !p.Empty() || len(p.Kept) == 0 {
				t.Errorf("%s without --prune must keep, got %v kept %v", c.member, stepOps(p), p.Kept)
			}
			continue
		}
		if len(p.Steps) != 1 || p.Steps[0].Op != c.op || (p.Weakening() == 1) != c.weakens {
			t.Errorf("%s: steps %v weakening %d", c.member, stepOps(p), p.Weakening())
		}
	}
	// Tasks and processes are deleted by an explicit empty list only with --prune and a managed entry.
	f := parse(t, siteDoc(`"tasks":[],"processes":[]`))
	live, err := ReadLive(context.Background(), newFake(t).client(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := stepOps(BuildPlan(f, live, true)); strings.Join(got, ",") != "delete-task,delete-task,delete-process" {
		t.Errorf("prune steps: %v", got)
	}
}

func TestAbsentAccessMakesNoAccessCall(t *testing.T) {
	p := newFake(t)
	f := parse(t, siteDoc(`"php_memory":256`))
	live, err := ReadLive(context.Background(), p.client(t))
	if err != nil {
		t.Fatal(err)
	}
	plan := BuildPlan(f, live, false)
	if plan.Weakening() != 0 {
		t.Fatal("must not weaken")
	}
	if _, err := Execute(context.Background(), p.client(t), plan, false); err != nil {
		t.Fatal(err)
	}
	for _, w := range p.writes() {
		if strings.Contains(w, "/access") || strings.Contains(w, "/hosts") || strings.Contains(w, "/preset") || strings.Contains(w, "/tasks") {
			t.Errorf("unexpected call %s", w)
		}
	}
	if w := p.writes(); len(w) != 1 || !strings.Contains(w[0], "/options") {
		t.Errorf("writes: %v", w)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(p.bodies["POST /api/v1/sites/a.example.com/options"]), &body)
	if body["php_version"] != "8.3" || body["php_memory"] != float64(256) {
		t.Errorf("options body must keep the live values of absent keys: %v", body)
	}
}

func TestExportWritesEveryKey(t *testing.T) {
	p := newFake(t)
	b := marshal(t, exported(t, p))
	var doc struct {
		Sites []map[string]json.RawMessage `json:"sites"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Sites {
		for _, k := range siteKeys {
			if v, ok := s[k]; !ok || string(v) == "null" {
				t.Errorf("%s: key %q missing or null in %s", s["domain"], k, b)
			}
		}
	}
	plan := planOf(t, string(b))
	if !plan.Empty() || len(plan.Untouched) != 0 {
		t.Errorf("round trip: %v untouched %v", stepOps(plan), plan.Untouched)
	}
}

func TestPresenceHostileFiles(t *testing.T) {
	for _, doc := range []string{
		`{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","access":null}]}`,
		`{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","aliases":null}]}`,
		`{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","access":{"password":"x"}}]}`,
		`{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","Tasks":null}]}`,
		`{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","tasks":[{"name":"x"}]}]}`,
		`{"josjis_iac":1,"sites":{"domain":"a.example.com"}}`,
	} {
		if _, err := Parse(strings.NewReader(doc)); err == nil {
			t.Errorf("accepted %s", doc)
		}
	}
	// Keys are matched without regard to case, as the decoder does, so "Access" still counts as written.
	f := parse(t, `{"josjis_iac":1,"sites":[{"domain":"a.example.com","kind":"static","ACCESS":{}}]}`)
	if !f.Sites[0].Present["access"] {
		t.Error("case-folded key not recorded")
	}
}
