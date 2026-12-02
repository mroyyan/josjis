package webauthn

import (
	"testing"
	"time"
)

// Anyone can ask for a sign-in challenge. A flood of them must only push out other such challenges,
// never a registration or a sign-in that is already under way.
func TestDiscoverableFloodDoesNotEvictOtherCeremonies(t *testing.T) {
	now := time.Unix(1000, 0)
	c := NewCeremonies(func() time.Time { return now })
	mine, err := c.Issue(Ceremony{Kind: "register", UserID: 7, SessionID: "s1", RPID: "a", Origin: "https://a"})
	if err != nil {
		t.Fatal(err)
	}
	login, _ := c.Issue(Ceremony{Kind: "login", UserID: 7, SessionID: "s1", RPID: "a", Origin: "https://a"})
	for i := 0; i < maxCeremonies*2; i++ {
		now = now.Add(time.Millisecond)
		if _, err := c.Issue(Ceremony{Kind: "discoverable", RPID: "a", Origin: "https://a"}); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	disc := 0
	for _, v := range c.m {
		if v.Kind == "discoverable" {
			disc++
		}
	}
	c.mu.Unlock()
	if disc > maxDiscoverable {
		t.Fatalf("%d discoverable challenges are held, want at most %d", disc, maxDiscoverable)
	}
	if _, ok := c.Take(mine); !ok {
		t.Error("a flood of sign-in challenges pushed out a registration")
	}
	if _, ok := c.Take(login); !ok {
		t.Error("a flood of sign-in challenges pushed out a sign-in under way")
	}
}
