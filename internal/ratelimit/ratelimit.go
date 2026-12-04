// Package ratelimit provides a small in-memory token bucket limiter keyed by
// an arbitrary string, for example a client IP address.
package ratelimit

import (
	"net/netip"
	"slices"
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
	// The median of the last-use times, found by sorting a copy of the times (n log n, once per
	// halving): everything at or before it goes, so a full table frees about half its slots and
	// the next many new keys cost nothing.
	times := make([]int64, 0, len(l.m))
	for _, b := range l.m {
		times = append(times, b.last.UnixNano())
	}
	slices.Sort(times)
	cutoff := times[len(times)/2]
	for k, b := range l.m {
		if b.last.UnixNano() <= cutoff {
			delete(l.m, k)
		}
	}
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
