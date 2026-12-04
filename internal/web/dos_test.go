package web

import (
	"strings"
	"testing"
	"time"
)

func auditRows(t *testing.T, f *fixture, action string) []string {
	t.Helper()
	list, err := f.db.AuditList(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		if e.Action == action {
			out = append(out, e.Actor+"|"+e.IP+"|"+e.Result+"|"+e.Detail)
		}
	}
	return out
}

func TestAnonymousFailedLoginsAreAggregatedPerSourceAndMinute(t *testing.T) {
	f := setup(t, false)
	post := func(ip, user string) {
		b := f.browser()
		b.ip = ip
		b.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": "wrong password here"})
	}
	// 200 attempts at made-up users from one source: one row.
	for i := 0; i < 200; i++ {
		post("203.0.113.9:1", "ghost"+itoa(i))
	}
	if rows := auditRows(t, f, "login"); len(rows) != 1 {
		t.Fatalf("%d rows for 200 anonymous failures: %v", len(rows), rows)
	}
	// Another source has its own row.
	post("203.0.113.10:1", "ghost")
	if rows := auditRows(t, f, "login"); len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	// A minute later the next failure is listed again and says how many were left out.
	*f.now = f.now.Add(61 * time.Second)
	post("203.0.113.9:1", "ghost")
	rows := auditRows(t, f, "login")
	if len(rows) != 3 || !strings.Contains(rows[0], "199 more") {
		t.Fatalf("%v", rows)
	}
	// Wrong passwords for a real account (below the lock) are aggregated too...
	for i := 0; i < 3; i++ {
		post("203.0.113.20:1", "owner")
	}
	if rows := auditRows(t, f, "login"); len(rows) != 4 {
		t.Fatalf("%d rows", len(rows))
	}
	// ...but the lock gets a row of its own, and so does a success.
	for i := 0; i < 3; i++ {
		post("203.0.113.20:1", "owner")
	}
	if rows := auditRows(t, f, "account.lock"); len(rows) != 1 {
		t.Fatalf("lock rows: %v", rows)
	}
	b := f.browser()
	b.ip = "198.51.100.1:1"
	b.signIn("owner")
	ok := 0
	for _, r := range auditRows(t, f, "login") {
		if strings.Contains(r, "|ok|") {
			ok++
		}
	}
	if ok != 2 { // the password step and the second factor
		t.Fatalf("success rows: %d", ok)
	}
}

func TestPasswordCheckGateTurnsAwayWithoutCountingAFailure(t *testing.T) {
	f := setup(t, false)
	// Both slots are taken and the wait is short.
	for i := 0; i < hashSlots; i++ {
		f.s.hashes.slots <- struct{}{}
	}
	f.s.hashes.wait = 20 * time.Millisecond
	for i := 0; i < 30; i++ { // far past the lock threshold if these counted
		b := f.browser()
		b.ip = "203.0.113.50:1"
		w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "wrong password here"})
		if w.Code != 503 || w.Header().Get("Retry-After") == "" {
			t.Fatalf("%d %v", w.Code, w.Header())
		}
	}
	u, _ := f.db.UserByName(t.Context(), "owner")
	if u.FailedCount != 0 {
		t.Fatalf("turned-away requests were counted as failures: %d", u.FailedCount)
	}
	if c, _ := f.db.BucketFailures(t.Context(), u.ID, "203.0.113.50"); c != 0 {
		t.Fatalf("counted for the address: %d", c)
	}
	// An unknown name takes the same path (it hashes a dummy), so it is turned away too.
	b := f.browser()
	if w := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "ghost", "password": "wrong password here"}); w.Code != 503 {
		t.Fatalf("unknown user while busy: %d", w.Code)
	}
	// With the slots free again the owner signs in.
	for i := 0; i < hashSlots; i++ {
		<-f.s.hashes.slots
	}
	o := f.browser()
	o.ip = "198.51.100.1:1"
	o.signIn("owner")
}

func TestOnlyTwoPasswordChecksRunAtOnce(t *testing.T) {
	f := setup(t, false)
	g := f.s.hashes
	if cap(g.slots) != 2 {
		t.Fatalf("slots: %d", cap(g.slots))
	}
}

func TestOldWaitingBuildsLeaveTheirSlot(t *testing.T) {
	f, admin := artFixture(t)
	key := admin.makeArtifactKey("example.com", "ci", 0)
	for i := 0; i < maxWaitingPerSite; i++ {
		b := buildArtifact(t, artEnt{name: "index.html", body: "build " + itoa(i)})
		if w := f.upload("example.com", sum256(b), key, b, ""); w.Code != 201 {
			t.Fatalf("upload %d: %d %s", i, w.Code, body(w))
		}
	}
	extra := buildArtifact(t, artEnt{name: "index.html", body: "one more"})
	if w := f.upload("example.com", sum256(extra), key, extra, ""); w.Code != 409 {
		t.Fatalf("full: %d", w.Code)
	}
	*f.now = f.now.Add(8 * 24 * time.Hour)
	if w := f.upload("example.com", sum256(extra), key, extra, ""); w.Code != 201 {
		t.Fatalf("after a week the slots were still held: %d %s", w.Code, body(w))
	}
	if n := len(f.s.waitingArtifacts(f.s.artifactDir("example.com"))); n != 1 {
		t.Fatalf("%d builds waiting", n)
	}
}
