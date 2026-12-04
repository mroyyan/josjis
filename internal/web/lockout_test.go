package web

import (
	"testing"
	"time"

	"josjis/internal/store"
)

func failLogins(f *fixture, ip, user string, n int) {
	for i := 0; i < n; i++ {
		b := f.browser()
		b.ip = ip
		b.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": "wrong-guess-" + itoa(i)})
	}
}

func TestStrangerCannotLockTheOwnerOut(t *testing.T) {
	f := setup(t, false)
	failLogins(f, "203.0.113.5:1", "owner", 12) // far past the per-address threshold
	// The stranger is locked, even with the right password.
	st := f.browser()
	st.ip = "203.0.113.5:9"
	if w := st.password("owner"); w.Code != 401 {
		t.Fatalf("the locked address got in: %d", w.Code)
	}
	// The owner, from his own address, is not.
	o := f.browser()
	o.ip = "198.51.100.7:1"
	o.signIn("owner")
	if w := o.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatalf("owner: %d", w.Code)
	}
}

func TestLockFromManyAddressesDoesNotApplyToKnownAddresses(t *testing.T) {
	f := setup(t, false)
	home := f.browser()
	home.ip = "198.51.100.7:1"
	home.signIn("owner")
	// A botnet: a few failures from each of many addresses reaches the account-wide threshold.
	for i := 0; i < aggLockAfter+2; i++ {
		failLogins(f, "192.0.2."+itoa(100+i)+":1", "owner", 1)
	}
	u, _ := f.db.UserByName(t.Context(), "owner")
	if u.LockedUntil <= f.now.Unix() {
		t.Fatal("the account-wide total did not lock")
	}
	// A new address is refused, even with the right password...
	n := f.browser()
	n.ip = "192.0.2.250:1"
	if w := n.password("owner"); w.Code != 401 {
		t.Fatalf("a new address got past the account-wide lock: %d", w.Code)
	}
	// ...the address the owner signed in from before is not.
	h2 := f.browser()
	h2.ip = "198.51.100.7:2"
	h2.signIn("owner")
	if w := h2.do("GET", "/api/v1/me", nil); w.Code != 200 {
		t.Fatalf("known address: %d", w.Code)
	}
	// The success cleared the account-wide lock too.
	if u, _ = f.db.UserByName(t.Context(), "owner"); u.LockedUntil != 0 || u.FailedCount != 0 {
		t.Fatalf("not cleared: %d %d", u.LockedUntil, u.FailedCount)
	}
	// A known address still needs the password: a wrong one is refused.
	h3 := f.browser()
	h3.ip = "198.51.100.7:3"
	if w := h3.do("POST", "/api/v1/auth/login", map[string]string{"username": "owner", "password": "nope-nope-nope"}); w.Code != 401 {
		t.Fatalf("%d", w.Code)
	}
}

func TestFailuresDecayAfterADay(t *testing.T) {
	f := setup(t, false)
	failLogins(f, "203.0.113.5:1", "owner", 6)
	st := f.browser()
	st.ip = "203.0.113.5:2"
	if w := st.password("owner"); w.Code != 401 {
		t.Fatal("not locked")
	}
	*f.now = f.now.Add(25 * time.Hour)
	if w := st.password("owner"); w.Code != 200 {
		t.Fatalf("still locked after 25 hours: %d", w.Code)
	}
	// A new wrong password starts counting from one again, not from six.
	failLogins(f, "203.0.113.6:1", "owner", 1)
	u, _ := f.db.UserByName(t.Context(), "owner")
	if u.FailedCount != 1 {
		t.Fatalf("account-wide count did not decay: %d", u.FailedCount)
	}
}

func TestIPv6AddressesOfOneSubscriberShareABucket(t *testing.T) {
	f := setup(t, false)
	for i := 0; i < 5; i++ {
		failLogins(f, "[2001:db8:1:2::"+itoa(i+1)+"]:1", "owner", 1)
	}
	// Another address in the same /64 is locked, one in another /64 is not.
	same := f.browser()
	same.ip = "[2001:db8:1:2:ffff::9]:1"
	if w := same.password("owner"); w.Code != 401 {
		t.Fatalf("same /64 got in: %d", w.Code)
	}
	other := f.browser()
	other.ip = "[2001:db8:1:3::1]:1"
	if w := other.password("owner"); w.Code != 200 {
		t.Fatalf("another /64 was locked: %d", w.Code)
	}
}

func TestLockWritesAnAuditRowEveryTime(t *testing.T) {
	f := setup(t, false)
	for _, ip := range []string{"203.0.113.5:1", "203.0.113.6:1"} {
		failLogins(f, ip, "owner", 5)
	}
	rows, _ := f.db.AuditList(t.Context(), 200)
	n := 0
	for _, r := range rows {
		if r.Action == "account.lock" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("lock audit rows: %d", n)
	}
}

func TestUnrecordableFailureIsADenial(t *testing.T) {
	f := setup(t, false)
	u, _ := f.db.UserByName(t.Context(), "owner")
	_ = f.db.Close()
	if !f.s.countFailure(t.Context(), u, "203.0.113.5") {
		t.Fatal("a failure that could not be recorded was not treated as a lock")
	}
	if !f.s.accountLocked(t.Context(), u, "203.0.113.5") {
		t.Fatal("a lock check that could not be made was not treated as a lock")
	}
}

func TestFailureRowsAreCapped(t *testing.T) {
	f := setup(t, false)
	u, _ := f.db.UserByName(t.Context(), "owner")
	for i := 0; i < store.MaxFailureRows+50; i++ {
		if _, err := f.db.RecordLoginFailure(t.Context(), u.ID, "b"+itoa(i), f.now.Unix(), lockPolicy); err != nil {
			t.Fatal(err)
		}
	}
	// the account-wide total still counted every one
	u, _ = f.db.UserByName(t.Context(), "owner")
	if u.FailedCount != store.MaxFailureRows+50 {
		t.Fatalf("total %d", u.FailedCount)
	}
	if c, _ := f.db.BucketFailures(t.Context(), u.ID, "b"+itoa(store.MaxFailureRows+10)); c != 0 {
		t.Fatal("rows past the cap were kept")
	}
}

// A sign-in from the owner's address must not end the lock of a guesser's address.
func TestSuccessElsewhereKeepsAGuessersLock(t *testing.T) {
	f := setup(t, false)
	failLogins(f, "203.0.113.5:1", "owner", 6)
	o := f.browser()
	o.ip = "198.51.100.7:1"
	o.signIn("owner")
	st := f.browser()
	st.ip = "203.0.113.5:9"
	if w := st.password("owner"); w.Code != 401 {
		t.Fatalf("the guesser's lock ended with the owner's sign-in: %d", w.Code)
	}
}
