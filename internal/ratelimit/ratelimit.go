// Package ratelimit provides a small in-memory token bucket limiter keyed by
// an arbitrary string, for example a client IP address.
package ratelimit

import (
	"net/netip"
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

// Limiter allows Burst events immediately and then Rate events per second.
type Limiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	maxKeys int
	m       map[string]*bucket
	now     func() time.Time
}

// New creates a limiter. perMinute is the sustained rate, burst the bucket
// size and maxKeys a hard cap on tracked keys so that memory stays bounded.
func New(perMinute float64, burst int, maxKeys int) *Limiter {
	return &Limiter{rate: perMinute / 60, burst: float64(burst), maxKeys: maxKeys, m: map[string]*bucket{}, now: time.Now}
}

// SetClock replaces the time source for tests.
func (l *Limiter) SetClock(f func() time.Time) { l.now = f }

// Allow reports whether one more event for key may proceed.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, ok := l.m[key]
	if !ok {
		if len(l.m) >= l.maxKeys {
			l.evict(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.m[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// evict drops buckets that have fully refilled, and if that is not enough the
// least recently used half, so the map can never grow without bound.
func (l *Limiter) evict(now time.Time) {
	for k, b := range l.m {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.m, k)
		}
	}
	if len(l.m) < l.maxKeys {
		return
	}
	type kv struct {
		k string
		t time.Time
	}
	list := make([]kv, 0, len(l.m))
	for k, b := range l.m {
		list = append(list, kv{k, b.last})
	}
	// Selection by age without importing sort for a tiny hot path.
	cutoff := oldestMedian(list, func(e kv) time.Time { return e.t })
	for _, e := range list {
		if !e.t.After(cutoff) {
			delete(l.m, e.k)
		}
	}
}

func oldestMedian[T any](list []T, at func(T) time.Time) time.Time {
	times := make([]time.Time, len(list))
	for i, e := range list {
		times[i] = at(e)
	}
	// insertion sort is fine: eviction is rare and the cap is small
	for i := 1; i < len(times); i++ {
		for j := i; j > 0 && times[j].Before(times[j-1]); j-- {
			times[j], times[j-1] = times[j-1], times[j]
		}
	}
	return times[len(times)/2]
}

// Len returns the number of tracked keys.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}

// Bucket is the key a client address is limited under: an IPv4 address as it is, an IPv6 address
// as its /64 (one subscriber, who can switch between 2^64 addresses at no cost). Anything that is
// not an address is returned unchanged.
func Bucket(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, err := a.Prefix(64)
		if err == nil {
			return p.String()
		}
	}
	return a.String()
}

// AllowAddr is Allow for a client address: see Bucket.
func (l *Limiter) AllowAddr(addr string) bool { return l.Allow(Bucket(addr)) }
