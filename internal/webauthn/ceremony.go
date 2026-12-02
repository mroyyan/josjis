package webauthn

import (
	"crypto/rand"
	"crypto/subtle"
	"sync"
	"time"
)

// Ceremony lifetime. A person has this long to touch the key.
const CeremonyTTL = 2 * time.Minute

const maxCeremonies = 4096

// maxDiscoverable limits the challenges that need no session. Anyone can ask for one, so a flood
// may only push out other such challenges, never a registration or a sign-in that is under way.
const maxDiscoverable = 1024

// Ceremony is one outstanding challenge and what it is bound to.
type Ceremony struct {
	Kind      string // "register", "login" (after the password) or "discoverable"
	UserID    int64  // 0 for "discoverable"
	SessionID string // the session the ceremony belongs to; empty for "discoverable"
	Name      string // label chosen for a new passkey
	RPID      string
	Origin    string
	expires   time.Time
}

// Ceremonies holds challenges in memory. A challenge can be taken exactly once
// (Take removes it whether or not the answer turns out to be valid), and it
// expires after CeremonyTTL. A restart forgets them all, which only means a
// person starts the ceremony again.
type Ceremonies struct {
	mu  sync.Mutex
	m   map[string]Ceremony
	now func() time.Time
}

// NewCeremonies makes an empty table. now is the clock (tests control it).
func NewCeremonies(now func() time.Time) *Ceremonies {
	if now == nil {
		now = time.Now
	}
	return &Ceremonies{m: map[string]Ceremony{}, now: now}
}

// Issue creates a challenge (32 random bytes) for c and remembers it.
func (t *Ceremonies) Issue(c Ceremony) ([]byte, error) {
	ch := make([]byte, 32)
	if _, err := rand.Read(ch); err != nil {
		return nil, err
	}
	now := t.now()
	c.expires = now.Add(CeremonyTTL)
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.Kind == "discoverable" {
		n := 0
		var oldest string
		var at time.Time
		for k, v := range t.m {
			if v.Kind != "discoverable" {
				continue
			}
			if !now.Before(v.expires) {
				delete(t.m, k)
				continue
			}
			n++
			if oldest == "" || v.expires.Before(at) {
				oldest, at = k, v.expires
			}
		}
		if n >= maxDiscoverable {
			delete(t.m, oldest)
		}
	}
	if len(t.m) >= maxCeremonies {
		for k, v := range t.m {
			if !now.Before(v.expires) {
				delete(t.m, k)
			}
		}
		if len(t.m) >= maxCeremonies {
			// Still full of live challenges: drop the one closest to expiry, one that needs no session first.
			victim := ""
			for _, onlyDiscoverable := range []bool{true, false} {
				var at time.Time
				for k, v := range t.m {
					if onlyDiscoverable && v.Kind != "discoverable" {
						continue
					}
					if victim == "" || v.expires.Before(at) {
						victim, at = k, v.expires
					}
				}
				if victim != "" {
					break
				}
			}
			delete(t.m, victim)
		}
	}
	t.m[string(ch)] = c
	return ch, nil
}

// Take removes the ceremony for a challenge and returns it. It reports false
// for an unknown, already used or expired challenge.
func (t *Ceremonies) Take(challenge []byte) (Ceremony, bool) {
	t.mu.Lock()
	c, ok := t.m[string(challenge)]
	delete(t.m, string(challenge))
	t.mu.Unlock()
	if !ok || !t.now().Before(c.expires) {
		return Ceremony{}, false
	}
	return c, true
}

// Bound reports whether the ceremony belongs to this kind, user and session.
func (c Ceremony) Bound(kind string, userID int64, sessionID string) bool {
	return c.Kind == kind && c.UserID == userID &&
		subtle.ConstantTimeCompare([]byte(c.SessionID), []byte(sessionID)) == 1
}
