package ratelimit

import (
	"strconv"
	"testing"
	"time"
)

func TestBucketGroupsIPv6ByPrefix64(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9":               "203.0.113.9",
		"::ffff:203.0.113.9":        "203.0.113.9",
		"2001:db8:1:2::1":           "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:ffff::9": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":           "2001:db8:1:3::/64",
		"fe80::1%eth0":              "fe80::/64",
		"proxied-unknown:127.0.0.1": "proxied-unknown:127.0.0.1",
		"not an address":            "not an address",
		"":                          "",
	} {
		if got := Bucket(in); got != want {
			t.Errorf("Bucket(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAllowAddrSharesTheBudgetOfOneSubscriber(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(1, 2, 100)
	l.SetClock(func() time.Time { return now })
	// A client rotating through addresses of its /64 spends one budget, not 2^64.
	ok := 0
	for i := 0; i < 50; i++ {
		if l.AllowAddr("2001:db8:5:5::" + strconv.FormatInt(int64(i+1), 16)) {
			ok++
		}
	}
	if ok != 2 {
		t.Fatalf("allowed %d requests from one /64", ok)
	}
	if !l.AllowAddr("2001:db8:5:6::1") {
		t.Fatal("another /64 was limited")
	}
}

// Eviction must stay cheap when an attacker fills the table with distinct keys: the cost of a
// halving is n log n once per n/2 new keys, not n squared.
func TestEvictionStaysFastAndBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(60, 5, 50000)
	l.SetClock(func() time.Time { return now })
	start := time.Now()
	for i := 0; i < 300000; i++ {
		now = now.Add(time.Microsecond)
		l.Allow("k" + strconv.Itoa(i))
		if l.Len() > 50000 {
			t.Fatalf("table grew to %d", l.Len())
		}
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("300000 new keys took %v", d)
	}
}

func TestEvictionKeepsTheRecentlyUsed(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(1, 1, 10)
	l.SetClock(func() time.Time { return now })
	for i := 0; i < 10; i++ {
		now = now.Add(time.Millisecond)
		l.Allow("old" + strconv.Itoa(i))
	}
	now = now.Add(time.Millisecond)
	l.Allow("fresh") // table is full: the older half goes
	now = now.Add(time.Millisecond)
	if l.Allow("fresh") {
		t.Fatal("the freshly added key lost its state")
	}
	if l.Len() > 10 {
		t.Fatalf("len %d", l.Len())
	}
}
