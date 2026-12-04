package web

import (
	"context"
	"net/http"
	"time"

	"josjis/internal/ratelimit"
	"josjis/internal/store"
)

const (
	lockAfter    = 5                // failures from one address before the account is locked for it
	aggLockAfter = 20               // failures from every address before it is locked for strangers
	maxLockTime  = 60 * time.Minute // upper limit of a lock
)

// lockDuration doubles from one minute with every failure past the threshold.
func lockDuration(failures int) time.Duration { return lockDurationAfter(failures, lockAfter) }

func lockDurationAfter(failures, after int) time.Duration {
	if failures < after {
		return 0
	}
	d := time.Minute
	for i := after; i < failures && d < maxLockTime; i++ {
		d *= 2
	}
	if d > maxLockTime {
		d = maxLockTime
	}
	return d
}

var lockPolicy = store.LockPolicy{
	BucketAfter: lockAfter,
	AggAfter:    aggLockAfter,
	Bucket:      func(n int) int64 { return int64(lockDurationAfter(n, lockAfter).Seconds()) },
	Agg:         func(n int) int64 { return int64(lockDurationAfter(n, aggLockAfter).Seconds()) },
}

// userKey is the rate limit key of a sign-in attempt for one account from one address bucket, so
// a stranger's attempts at a username do not spend the owner's budget.
func userKey(username, ip string) string { return username + "|" + ratelimit.Bucket(ip) }

// userAllowed spends one attempt of the per-account, per-source limit.
func (s *Server) userAllowed(username, ip string) bool {
	return s.userLimit.Allow(userKey(username, ip))
}

// accountLocked reports whether the account is locked for a visitor at ip. A database error counts
// as locked: a check that cannot be made is a denial.
func (s *Server) accountLocked(ctx context.Context, user *store.User, ip string) bool {
	locked, err := s.cfg.DB.LoginLocked(ctx, user.ID, ratelimit.Bucket(ip), s.cfg.DB.Now().Unix())
	if err != nil {
		s.cfg.Log.Error("lock check failed", "err", err)
		return true
	}
	return locked
}

// countFailure records one failed sign-in step (password, code, passkey, reauthentication) of the
// account from ip. It returns true when the visitor is locked out now (or the failure could not be
// recorded). A new lock is written to the audit log and sent as a notification.
func (s *Server) countFailure(ctx context.Context, user *store.User, ip string) bool {
	now := s.cfg.DB.Now().Unix()
	res, err := s.cfg.DB.RecordLoginFailure(ctx, user.ID, ratelimit.Bucket(ip), now, lockPolicy)
	if err != nil {
		s.cfg.Log.Error("recording a failed sign-in", "err", err)
		return true
	}
	if res.NewLock {
		s.audit(ctx, user.Username, "account.lock", "", ip, "denied", "too many failures")
		s.notifier.Notify("account.locked", user.Username, "Account "+user.Username+" was locked after repeated failed sign-ins (from "+ip+").")
	}
	return res.Locked
}

// recordSuccess clears the failures after a full sign-in and remembers the address.
func (s *Server) recordSuccess(ctx context.Context, user *store.User, ip string) {
	if err := s.cfg.DB.RecordLoginSuccess(ctx, user.ID, ratelimit.Bucket(ip), s.cfg.DB.Now().Unix()); err != nil {
		s.cfg.Log.Error("recording a sign-in", "err", err)
	}
}

func tooMany(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "30")
	writeError(w, http.StatusTooManyRequests, "too many attempts, wait a moment")
}
