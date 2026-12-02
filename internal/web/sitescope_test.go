package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"josjis/internal/store"
)

// Team access tests: users and tokens limited to some sites. They are hostile
// on purpose: every route of the real route table is tried, with names of other
// sites and with tricks on the name of an allowed one.

const scopeDenied = "you have access to some sites only"

const siteListReply = `{"sites":[{"domain":"a.example","kind":"php"},{"domain":"b.example","kind":"static"},{"domain":"a.example.evil","kind":"static"}],"webserver":"nginx","secret_extra":"x"}`

type apiRoute struct {
	method, pattern, wrap, scope string
	role                         store.Role
}

// allAPIRoutes reads every route registered in this package: server.go and
// every feature file that adds routes in init(), so a route added tomorrow is
// covered without anyone listing it.
func allAPIRoutes(t *testing.T) []apiRoute {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`mux\.Handle\("([A-Z]+) (/api/[^"]*)", s\.(authed|api|public)\((?:store\.Role(\w+))?(?:, "([a-z:]+)")?`)
	var out []apiRoute
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			out = append(out, apiRoute{method: m[1], pattern: m[2], wrap: m[3], role: store.Role(strings.ToLower(m[4])), scope: m[5]})
		}
	}
	if len(out) < 100 {
		t.Fatalf("only %d routes found; the pattern no longer matches the route table", len(out))
	}
	return out
}

// fill puts a site name (raw, as it appears in the URL) and harmless values
// into a route pattern.
func fill(pattern, domain string) string {
	p := strings.ReplaceAll(pattern, "{domain}", domain)
	return regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(p, "x1")
}

func (f *fixture) limit(user string, sites ...string) {
	f.t.Helper()
	u, err := f.db.UserByName(context.Background(), user)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.db.SetUserSites(context.Background(), u.ID, sites, true); err != nil {
		f.t.Fatal(err)
	}
}

func scopeSetup(t *testing.T) *fixture {
	f := setup(t, false)
	f.agent.replies = map[string]string{"site.list": siteListReply}
	f.addUser("siteop", store.RoleOperator)
	f.addUser("siteview", store.RoleViewer)
	f.limit("siteop", "a.example")
	f.limit("siteview", "a.example")
	return f
}

func (f *fixture) auditCount(action string) int {
	f.t.Helper()
	var n int
	if err := f.db.SQL().QueryRow(`SELECT COUNT(*) FROM audit WHERE action = ?`, action).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// The matrix: role (viewer, operator) x limited x every API route, with the
// route on another site, on the allowed site and on tricked names of it.
func TestLimitedUserMatrixOverEveryRoute(t *testing.T) {
	f := scopeSetup(t)
	op, view := f.browser(), f.browser()
	op.signIn("siteop")
	view.signIn("siteview")
	routes := allAPIRoutes(t)
	tricks := []string{"A.example", "a.example.", "a.EXAMPLE", "a.example%2e", "a.example%2F..%2Fb.example", "..%2Fb.example", "b.example", "a.example.evil", "xa.example", "a.example%00", "%2e%2e", "a.example%20", "*"}
	for _, who := range []*browser{op, view} {
		for _, r := range routes {
			if r.wrap == "public" || r.pattern == "/api/v1/auth/logout" {
				continue
			}
			if strings.Contains(r.pattern, "{domain}") {
				for _, d := range tricks {
					w := who.do(r.method, fill(r.pattern, d), nil)
					if w.Code != 403 && w.Code != 404 && w.Code != 405 && w.Code != 301 && w.Code != 307 {
						t.Errorf("%s %s with %q: %d %s", r.method, r.pattern, d, w.Code, body(w))
					}
					if w.Code == 200 || w.Code == 202 {
						t.Errorf("%s %s with %q was let through", r.method, r.pattern, d)
					}
				}
				// The allowed site: never refused for the site, only maybe for the role.
				w := who.do(r.method, fill(r.pattern, "a.example"), nil)
				if strings.Contains(body(w), scopeDenied) {
					t.Errorf("%s %s on its own site was refused: %s", r.method, r.pattern, body(w))
				}
				continue
			}
			w := who.do(r.method, fill(r.pattern, "a.example"), nil)
			allowed := limitedAllowed[r.method+" "+r.pattern] || r.pattern == "/api/v1/sites" && r.method == "GET" || strings.HasPrefix(r.pattern, "/api/v1/jobs/")
			if !allowed && w.Code != 403 {
				t.Errorf("server-wide %s %s: %d %s", r.method, r.pattern, w.Code, body(w))
			}
		}
	}
	if f.auditCount("scope.denied") < 100 {
		t.Errorf("denied attempts are not in the audit log: %d", f.auditCount("scope.denied"))
	}
}

// %61.example is a.example once unescaped: the same site, so it is allowed.
func TestEscapedNameOfTheAllowedSiteIsTheSameSite(t *testing.T) {
	f := scopeSetup(t)
	op := f.browser()
	op.signIn("siteop")
	if w := op.do("GET", "/api/v1/sites/%61.example/stats", nil); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
}

// An unlimited user sees exactly what they saw before: no route answers with
// the team access refusal, and the site list is passed on byte for byte.
func TestUnlimitedUsersSeeNoChange(t *testing.T) {
	f := scopeSetup(t)
	for _, name := range []string{"owner", "ops", "reader"} {
		b := f.browser()
		b.signIn(name)
		for _, r := range allAPIRoutes(t) {
			if r.wrap == "public" || r.pattern == "/api/v1/auth/logout" {
				continue
			}
			for _, d := range []string{"a.example", "b.example"} {
				if w := b.do(r.method, fill(r.pattern, d), nil); strings.Contains(body(w), scopeDenied) {
					t.Errorf("%s: %s %s refused by team access", name, r.method, r.pattern)
				}
			}
		}
		w := b.do("GET", "/api/v1/sites", nil)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != siteListReply {
			t.Errorf("%s: site list changed: %s", name, body(w))
		}
		var me map[string]any
		_ = json.Unmarshal(b.do("GET", "/api/v1/me", nil).Body.Bytes(), &me)
		if _, has := me["sites"]; has {
			t.Errorf("%s: /me has a site list", name)
		}
	}
	if f.auditCount("scope.denied") != 0 {
		t.Fatal("an unlimited user was refused")
	}
}

func TestLimitedSiteListAndMe(t *testing.T) {
	f := scopeSetup(t)
	op := f.browser()
	op.signIn("siteop")
	w := op.do("GET", "/api/v1/sites", nil)
	if w.Code != 200 || body(w) != `{"sites":[{"domain":"a.example","kind":"php"}],"webserver":"nginx"}` {
		t.Fatalf("filtered list: %d %s", w.Code, body(w))
	}
	var me struct{ Sites []string }
	_ = json.Unmarshal(op.do("GET", "/api/v1/me", nil).Body.Bytes(), &me)
	if len(me.Sites) != 1 || me.Sites[0] != "a.example" {
		t.Fatalf("me: %v", me.Sites)
	}
	// An answer that cannot be read is not passed on.
	f.agent.replies["site.list"] = `{"sites":"a.example"}`
	if w := op.do("GET", "/api/v1/sites", nil); w.Code != 502 || strings.Contains(body(w), "a.example") {
		t.Fatalf("odd answer: %d %s", w.Code, body(w))
	}
	// Limited to no site at all: an empty list, and every site route refused.
	f.limit("siteop")
	f.agent.replies["site.list"] = siteListReply
	if w := op.do("GET", "/api/v1/sites", nil); body(w) != `{"sites":[],"webserver":"nginx"}` {
		t.Fatalf("no sites: %s", body(w))
	}
	if w := op.do("GET", "/api/v1/sites/a.example/stats", nil); w.Code != 403 {
		t.Fatalf("no sites, own route: %d", w.Code)
	}
}

// Background tasks: a limited user follows a site task of its own site,
// whoever started it, and no other task; the event stream likewise.
func TestLimitedUserJobs(t *testing.T) {
	f := scopeSetup(t)
	op := f.browser()
	op.signIn("siteop")
	mine, _ := f.s.jobs.begin("wordpress.verify", "a.example", f.db.Now())
	f.s.jobs.finish(mine.ID, f.db.Now(), "")
	other, _ := f.s.jobs.begin("wordpress.verify", "b.example", f.db.Now())
	f.s.jobs.finish(other.ID, f.db.Now(), "")
	server, _ := f.s.jobs.begin("component.install", "a.example", f.db.Now())
	f.s.jobs.finish(server.ID, f.db.Now(), "")
	backup, _ := f.s.jobs.begin("backup.create", "site/a.example", f.db.Now())
	f.s.jobs.finish(backup.ID, f.db.Now(), "")
	for _, suffix := range []string{"", "/events"} {
		if w := op.do("GET", "/api/v1/jobs/"+mine.ID+suffix, nil); w.Code != 200 {
			t.Errorf("own task%s: %d %s", suffix, w.Code, body(w))
		}
		for _, id := range []string{other.ID, server.ID, backup.ID} {
			if w := op.do("GET", "/api/v1/jobs/"+id+suffix, nil); w.Code != 403 {
				t.Errorf("task %s%s: %d %s", id, suffix, w.Code, body(w))
			}
		}
	}
	// The unlimited operator still sees all of them.
	ops := f.browser()
	ops.signIn("ops")
	for _, id := range []string{mine.ID, other.ID, server.ID, backup.ID} {
		if w := ops.do("GET", "/api/v1/jobs/"+id, nil); w.Code != 200 {
			t.Errorf("unlimited task %s: %d", id, w.Code)
		}
	}
}

// The server cookie is the user's to set: a limited user cannot reach a site
// of the same name on another server through it.
func TestLimitedUserCannotSwitchServer(t *testing.T) {
	f := scopeSetup(t)
	op := f.browser()
	op.signIn("siteop")
	op.cookies[f.s.serverCookieName()] = &http.Cookie{Name: f.s.serverCookieName(), Value: "other"}
	for _, p := range []string{"/api/v1/sites/a.example/stats", "/api/v1/sites", "/api/v1/sites/a.example/activity"} {
		if w := op.do("GET", p, nil); w.Code != 403 {
			t.Errorf("%s with another server: %d %s", p, w.Code, body(w))
		}
	}
	if w := op.do("POST", "/api/v1/servers/select", map[string]string{"name": "other"}); w.Code != 403 {
		t.Errorf("select: %d", w.Code)
	}
}

func TestAdministratorIsNeverLimited(t *testing.T) {
	f := scopeSetup(t)
	ctx := context.Background()
	owner, _ := f.db.UserByName(ctx, "owner")
	if err := f.db.SetUserSites(ctx, owner.ID, []string{"a.example"}, true); err == nil {
		t.Fatal("the database limited an administrator")
	}
	op, _ := f.db.UserByName(ctx, "siteop")
	if err := f.db.UpdateUser(ctx, op.ID, store.RoleAdmin, false); err == nil {
		t.Fatal("a limited user was made administrator")
	}
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	if w := admin.do("PUT", "/api/v1/users/owner/sites", map[string]any{"sites": []string{"a.example"}}); w.Code != 409 {
		t.Fatalf("limit self: %d", w.Code)
	}
	f.addUser("boss2", store.RoleAdmin)
	if w := admin.do("PUT", "/api/v1/users/boss2/sites", map[string]any{"sites": []string{"a.example"}}); w.Code != 409 {
		t.Fatalf("limit an admin: %d", w.Code)
	}
	if w := admin.do("POST", "/api/v1/users/siteop", map[string]any{"role": "admin", "disabled": false}); w.Code == 200 {
		t.Fatal("promoted a limited user to admin")
	}
	// Fail closed: a limit found on an administrator (written behind the
	// panel's back) refuses everything instead of being ignored.
	if _, err := f.db.SQL().Exec(`DROP TRIGGER user_sites_not_admin_ins`); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetUserSites(ctx, owner.ID, []string{"a.example"}, true); err != nil {
		t.Fatal(err)
	}
	if w := admin.do("GET", "/api/v1/sites/a.example/stats", nil); w.Code != 403 {
		t.Fatalf("limited admin: %d", w.Code)
	}
}

func TestUserSitesAPI(t *testing.T) {
	f := scopeSetup(t)
	admin := f.browser()
	admin.signIn("owner")
	if w := admin.do("PUT", "/api/v1/users/ops/sites", map[string]any{"sites": []string{"a.example"}}); w.Code != 403 || !strings.Contains(body(w), "reauth") {
		t.Fatalf("no second factor: %d %s", w.Code, body(w))
	}
	admin.reauth("owner")
	bad := []string{`{}`, `{"sites":"a.example"}`, `{"sites":["A.example"]}`, `{"sites":["a.example."]}`, `{"sites":["a.example,b.example"]}`, `{"sites":["*"]}`, `{"sites":[""]}`, `{"sites":[1]}`, `{"sites":["a.example"],"role":"admin"}`, `{"sites":["a.example"]} {}`}
	for _, b := range bad {
		if w := admin.do("PUT", "/api/v1/users/ops/sites", b); w.Code != 400 {
			t.Errorf("%s: %d %s", b, w.Code, body(w))
		}
	}
	if w := admin.do("PUT", "/api/v1/users/nobody/sites", `{"sites":[]}`); w.Code != 404 {
		t.Errorf("unknown user: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/users/ops/sites", `{"sites":["b.example","a.example","a.example"]}`); w.Code != 200 {
		t.Fatalf("set: %d %s", w.Code, body(w))
	}
	w := admin.do("GET", "/api/v1/user-sites", nil)
	if !strings.Contains(body(w), `"ops":["a.example","b.example"]`) || !strings.Contains(body(w), `"siteop":["a.example"]`) {
		t.Fatalf("list: %s", body(w))
	}
	ops := f.browser()
	ops.signIn("ops")
	if w := ops.do("GET", "/api/v1/system", nil); w.Code != 403 {
		t.Fatalf("now limited: %d", w.Code)
	}
	if w := admin.do("PUT", "/api/v1/users/ops/sites", `{"sites":null}`); w.Code != 200 {
		t.Fatalf("lift: %d", w.Code)
	}
	if w := ops.do("GET", "/api/v1/system", nil); w.Code != 200 {
		t.Fatalf("lifted: %d", w.Code)
	}
	if f.auditCount("user.sites") != 2 {
		t.Fatal("changes not audited")
	}
	// Only administrators.
	if w := ops.do("GET", "/api/v1/user-sites", nil); w.Code != 403 {
		t.Fatalf("operator reads limits: %d", w.Code)
	}
}

func TestPagesOfALimitedUser(t *testing.T) {
	f := scopeSetup(t)
	op, ops := f.browser(), f.browser()
	op.signIn("siteop")
	ops.signIn("ops")
	for p, want := range map[string]int{
		"/": 303, "/settings": 303, "/tokens": 303, "/databases": 303, "/backups": 303, "/docker": 303, "/servers": 303,
		"/security": 303, "/logs": 303, "/components": 303, "/sites/b.example": 303, "/sites/b.example/activity": 303,
		"/sites/A.example": 303, "/sites/new": 303, "/sites/a.example%2F..%2Fb.example": 303,
		"/sites": 200, "/account": 200, "/sites/a.example": 200, "/sites/a.example/env": 200, "/sites/%61.example/tasks": 200,
	} {
		w := op.do("GET", p, nil)
		if w.Code != want {
			t.Errorf("limited %s: %d, want %d", p, w.Code, want)
		}
		if want == 303 && w.Header().Get("Location") != "/sites" {
			t.Errorf("limited %s goes to %q", p, w.Header().Get("Location"))
		}
		if w := ops.do("GET", p, nil); w.Code == 303 && p != "/sites/new" {
			t.Errorf("unlimited %s was redirected", p)
		}
	}
}

func TestSiteLimitedTokens(t *testing.T) {
	f := scopeSetup(t)
	admin := f.browser()
	admin.signIn("owner")
	admin.reauth("owner")
	for _, b := range []map[string]any{
		{"name": "t", "scopes": []string{"sites:read"}, "sites": []string{}},
		{"name": "t", "scopes": []string{"sites:read"}, "sites": []string{"A.example"}},
		{"name": "t", "scopes": []string{"sites:read"}, "sites": "a.example"},
		{"name": "t", "scopes": []string{"sites:read"}, "sites": []string{"a.example", "*"}},
	} {
		if w := admin.do("POST", "/api/v1/tokens", b); w.Code != 400 {
			t.Errorf("%v: %d %s", b["sites"], w.Code, body(w))
		}
	}
	w := admin.do("POST", "/api/v1/tokens", map[string]any{"name": "ci", "scopes": []string{"sites:read", "deployments:read", "system:read"}, "sites": []string{"a.example"}})
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, body(w))
	}
	var out struct {
		ID    int64
		Token string
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	tok := out.Token
	free := admin.makeToken("free", []string{"sites:read", "system:read"}, 30)

	cases := []struct {
		path      string
		limited   int
		unlimited int
	}{
		{"/api/v1/sites/a.example/stats", 200, 200},
		{"/api/v1/sites/a.example/activity", 200, 200},
		{"/api/v1/sites/a.example/deployments", 200, 403},
		{"/api/v1/sites/b.example/stats", 403, 200},
		{"/api/v1/sites/b.example/activity", 403, 200},
		{"/api/v1/sites/A.example/stats", 403, -1},
		{"/api/v1/sites/a.example./stats", 403, -1},
		{"/api/v1/sites/a.example%2F..%2Fb.example/stats", 403, -1},
		{"/api/v1/system", 403, 200},
		{"/api/v1/traffic", 403, 200},
	}
	for _, c := range cases {
		if w := f.bearer("GET", c.path, tok, ""); w.Code != c.limited {
			t.Errorf("limited token %s: %d %s", c.path, w.Code, body(w))
		}
		if w := f.bearer("GET", c.path, free, ""); c.unlimited > 0 && w.Code != c.unlimited {
			t.Errorf("unlimited token %s: %d %s", c.path, w.Code, body(w))
		}
	}
	if w := f.bearer("GET", "/api/v1/sites", tok, ""); body(w) != `{"sites":[{"domain":"a.example","kind":"php"}],"webserver":"nginx"}` {
		t.Fatalf("token site list: %s", body(w))
	}
	if w := f.bearer("GET", "/api/v1/sites", free, ""); strings.TrimSpace(w.Body.String()) != siteListReply {
		t.Fatalf("free token site list changed: %s", body(w))
	}
	// The listing shows the limit; an unlimited token has none.
	var list struct {
		Tokens []struct {
			Name  string
			Sites []string
		}
	}
	_ = json.Unmarshal(admin.do("GET", "/api/v1/tokens", nil).Body.Bytes(), &list)
	got := map[string]string{}
	for _, t := range list.Tokens {
		got[t.Name] = strings.Join(t.Sites, ",")
		if t.Name == "free" && t.Sites != nil {
			got[t.Name] = "not null"
		}
	}
	if got["ci"] != "a.example" || got["free"] != "" {
		t.Fatalf("listing: %v", got)
	}
	// The limit can never be widened or removed, not even in the database.
	ctx := context.Background()
	for _, q := range []string{`UPDATE token_sites SET sites = 'a.example,b.example' WHERE token_id = ?`, `DELETE FROM token_sites WHERE token_id = ?`} {
		if _, err := f.db.SQL().ExecContext(ctx, q, out.ID); err == nil {
			t.Errorf("%s worked", q)
		}
	}
	// No way through the API either: no route changes a token.
	for _, r := range allAPIRoutes(t) {
		if strings.HasPrefix(r.pattern, "/api/v1/tokens/") && r.method != "DELETE" {
			t.Errorf("a route changes tokens: %s %s", r.method, r.pattern)
		}
	}
	// The owner's own limit narrows a token further.
	f.addUser("opmaker", store.RoleOperator)
	u, _ := f.db.UserByName(ctx, "opmaker")
	id, err := f.db.CreateTokenForSites(ctx, u.ID, "op", "jj_abcd", hashToken("jj_test-token-value-0000000000000000000000000000"), []string{"sites:read"}, f.db.Now().Add(time.Hour).Unix(), []string{"a.example", "b.example"})
	if err != nil {
		t.Fatal(err)
	}
	_ = id
	f.limit("opmaker", "b.example")
	if w := f.bearer("GET", "/api/v1/sites/a.example/stats", "jj_test-token-value-0000000000000000000000000000", ""); w.Code != 403 {
		t.Fatalf("owner limit ignored: %d", w.Code)
	}
	if w := f.bearer("GET", "/api/v1/sites/b.example/stats", "jj_test-token-value-0000000000000000000000000000", ""); w.Code != 200 {
		t.Fatalf("both allow b: %d %s", w.Code, body(w))
	}
	if f.auditCount("scope.denied") == 0 {
		t.Fatal("token refusals not audited")
	}
}

func TestActivityOfASite(t *testing.T) {
	f := scopeSetup(t)
	ctx := context.Background()
	targets := []string{"a.example", "a.example/STRIPE_KEY", "site/a.example", "site-a.example-20260101-000000.tar.gz.jjbk",
		"a.example.evil", "xa.example", "site-a.example-evil.com-20260101-000000.tar.gz.jjbk", "b.example", "POST /api/v1/sites/a.example/x",
		"site/a.example.evil", "a.examplex", "other/a.example", "A.example", "a.example%"}
	for _, tg := range targets {
		if _, err := f.db.AuditAppend(ctx, "owner", "deploy.run", tg, "198.51.100.7", "ok", "secret detail"); err != nil {
			t.Fatal(err)
		}
	}
	op := f.browser()
	op.signIn("siteop")
	w := op.do("GET", "/api/v1/sites/a.example/activity", nil)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, body(w))
	}
	for _, leak := range []string{"198.51.100.7", "secret detail", "STRIPE", "target", "\"ip\"", "detail"} {
		if strings.Contains(body(w), leak) {
			t.Errorf("the answer shows %q: %s", leak, body(w))
		}
	}
	var out struct {
		Entries []struct {
			Seq    int64
			Action string
			Text   string
			Result string
			Actor  string
		}
		Next int64
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Entries) != 4 {
		t.Fatalf("want the 4 entries of the site, got %d: %s", len(out.Entries), body(w))
	}
	if !sort.SliceIsSorted(out.Entries, func(i, j int) bool { return out.Entries[i].Seq > out.Entries[j].Seq }) {
		t.Fatal("not newest first")
	}
	if out.Entries[0].Text != "Deployed a new release" || out.Entries[0].Actor != "owner" {
		t.Fatalf("entry: %+v", out.Entries[0])
	}
	// Pages.
	w = op.do("GET", "/api/v1/sites/a.example/activity?limit=3", nil)
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Entries) != 3 || out.Next == 0 {
		t.Fatalf("page 1: %s", body(w))
	}
	w = op.do("GET", "/api/v1/sites/a.example/activity?limit=3&before="+itoa(int(out.Next)), nil)
	out.Next = 0
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Entries) != 1 || out.Next != 0 {
		t.Fatalf("page 2: %s", body(w))
	}
	for _, q := range []string{"limit=0", "limit=-1", "limit=201", "limit=abc", "limit=1e3", "limit=", "limit=1&limit=2", "limit=+5", "limit=0x10",
		"before=0", "before=-5", "before=99999999999999999999999", "before=1x", "before=%00", "before=1&before=2", "before=%201", "limit=%2B1"} {
		if w := op.do("GET", "/api/v1/sites/a.example/activity?"+q, nil); w.Code != 400 {
			t.Errorf("?%s: %d %s", q, w.Code, body(w))
		}
	}
	for _, q := range []string{"limit=200", "before=4611686018427387904", "before=1", "unknown=1"} {
		if w := op.do("GET", "/api/v1/sites/a.example/activity?"+q, nil); w.Code != 200 {
			t.Errorf("?%s: %d %s", q, w.Code, body(w))
		}
	}
	// Viewers do not read activity; another site's activity is refused.
	view := f.browser()
	view.signIn("siteview")
	if w := view.do("GET", "/api/v1/sites/a.example/activity", nil); w.Code != 403 {
		t.Errorf("viewer: %d", w.Code)
	}
	if w := op.do("GET", "/api/v1/sites/b.example/activity", nil); w.Code != 403 {
		t.Errorf("other site: %d", w.Code)
	}
}

// A change made on a site is recorded under the site and shows in its activity.
func TestSiteChangesAreRecorded(t *testing.T) {
	f := scopeSetup(t)
	op := f.browser()
	op.signIn("siteop")
	if w := op.do("POST", "/api/v1/sites/a.example/app/restart", nil); w.Code != 200 {
		t.Fatalf("restart: %d %s", w.Code, body(w))
	}
	// A refused attempt (role) changes nothing and is not recorded as a change.
	if w := op.do("POST", "/api/v1/sites/a.example/wpcron", map[string]bool{"enabled": true}); w.Code != 403 {
		t.Fatalf("operator wpcron: %d", w.Code)
	}
	// The agent failing is recorded as failed.
	f.agent.err = context.DeadlineExceeded
	_ = op.do("POST", "/api/v1/sites/a.example/app/restart", nil)
	f.agent.err = nil
	w := op.do("GET", "/api/v1/sites/a.example/activity", nil)
	var out struct {
		Entries []struct{ Action, Text, Result, Actor string }
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Entries) != 2 || out.Entries[1].Text != "Restarted the app" || out.Entries[1].Result != "ok" || out.Entries[0].Result != "failed" || out.Entries[1].Actor != "siteop" {
		t.Fatalf("activity: %s", body(w))
	}
}

func TestActivityText(t *testing.T) {
	for a, want := range map[string]string{
		"deploy.run":            "Deployed a new release",
		"site.POST:app/restart": "Restarted the app",
		"site.POST:new/thing":   "Changed new thing",
		"site.DELETE:x/{id}":    "Removed x {id}",
		"something.else":        "something.else",
	} {
		if got := activityText(a); got != want {
			t.Errorf("%s: %q", a, got)
		}
	}
}
