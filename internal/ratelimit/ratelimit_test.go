package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestBurstThenRefill(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(60, 3, 100) // one per second after a burst of three
	l.SetClock(func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if !l.Allow("a") {
			t.Fatalf("burst request %d refused", i)
		}
	}
	if l.Allow("a") {
		t.Fatal("request beyond the burst allowed")
	}
	now = now.Add(1 * time.Second)
	if !l.Allow("a") {
		t.Fatal("refill after one second missing")
	}
	if l.Allow("a") {
		t.Fatal("only one token should have refilled")
	}
}

func TestKeysAreIndependent(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(6, 1, 100)
	l.SetClock(func() time.Time { return now })
	if !l.Allow("a") || l.Allow("a") {
		t.Fatal("key a")
	}
	if !l.Allow("b") {
		t.Fatal("key b must have its own bucket")
	}
}

func TestMemoryStaysBounded(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(6, 1, 50)
	l.SetClock(func() time.Time { return now })
	for i := 0; i < 5000; i++ {
		now = now.Add(time.Millisecond)
		l.Allow(fmt.Sprintf("10.0.%d.%d", i/250, i%250))
		if l.Len() > 50 {
			t.Fatalf("tracked %d keys, cap is 50", l.Len())
		}
	}
}

func TestEvictionDoesNotLetAnAttackerResetTheirOwnLimit(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(6, 2, 20)
	l.SetClock(func() time.Time { return now })
	l.Allow("attacker")
	l.Allow("attacker")
	if l.Allow("attacker") {
		t.Fatal("setup: attacker should be limited")
	}
	// Flooding with other keys evicts the least recently used, not the busiest.
	for i := 0; i < 15; i++ {
		now = now.Add(time.Millisecond)
		l.Allow(fmt.Sprintf("other-%d", i))
	}
	now = now.Add(time.Millisecond)
	if l.Allow("attacker") {
		t.Fatal("the limited key must still be limited")
	}
}
