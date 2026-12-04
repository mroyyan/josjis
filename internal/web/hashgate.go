package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"josjis/internal/auth"
)

// A password check costs about 19 MiB of memory and a good part of a second of one core. Only a
// few run at once, so a flood of sign-in attempts from many addresses cannot exhaust the panel's
// memory; the rest wait a moment and then get a 503. A request that was turned away did not check
// anything and so is never counted as a failed attempt: a flood cannot be used to lock anyone out.
const (
	hashSlots   = 2
	hashMaxWait = 3 * time.Second
)

var errHashBusy = errors.New("too many password checks at once")

type hashGate struct {
	slots chan struct{}
	wait  time.Duration
}

func newHashGate() hashGate {
	return hashGate{slots: make(chan struct{}, hashSlots), wait: hashMaxWait}
}

// verifyPassword is auth.VerifyPassword behind the gate. It returns errHashBusy, without checking
// anything, when no slot became free in time.
func (s *Server) verifyPassword(ctx context.Context, password, hash string) (ok, rehash bool, err error) {
	t := time.NewTimer(s.hashes.wait)
	defer t.Stop()
	select {
	case s.hashes.slots <- struct{}{}:
		defer func() { <-s.hashes.slots }()
	case <-t.C:
		return false, false, errHashBusy
	case <-ctx.Done():
		return false, false, errHashBusy
	}
	return auth.VerifyPassword(password, hash)
}

// hashBusy answers a request that could not get a password-check slot.
func hashBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusServiceUnavailable, "the server is busy checking other sign-ins, try again in a moment")
}
