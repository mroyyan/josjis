package web

import (
	"context"
	"net/http"
	"strings"
	"sync"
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
	if res.AggNewLock {
		// Many addresses are guessing at this account: bearer tokens are not behind its lock, so they end too.
		if n, err := s.cfg.DB.RevokeUserTokens(ctx, user.ID); err == nil && n > 0 {
			s.audit(ctx, user.Username, "token.revoke.all", "", ip, "ok", "account-wide lock: "+itoa(int(n))+" API tokens revoked")
		}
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

// anonAudit keeps the audit log from filling up with one row per failed anonymous sign-in: a
// flood of wrong passwords or unknown usernames writes one row a minute per source bucket, with
// the number of attempts it stands for. The first lock of an account (countFailure) and every
// success are always written as rows of their own.
type anonAudit struct {
	mu sync.Mutex
	m  map[string]*anonRow
}

type anonRow struct {
	last    time.Time
	skipped int
}

const (
	anonAuditEvery = time.Minute
	anonAuditKeys  = 10000
)

// auditAnon writes a denied sign-in to the audit log unless the same source bucket already has a
// row of the same kind within the last minute, in which case it is only counted.
func (s *Server) auditAnon(ctx context.Context, actor, action, target, ip, detail string) {
	now := s.cfg.DB.Now()
	key := ratelimit.Bucket(ip) + "|" + action + "|" + target
	a := &s.anon
	a.mu.Lock()
	if a.m == nil {
		a.m = map[string]*anonRow{}
	}
	row := a.m[key]
	if row != nil && now.Sub(row.last) < anonAuditEvery {
		row.skipped++
		a.mu.Unlock()
		return
	}
	skipped := 0
	if row != nil {
		skipped = row.skipped
	}
	if len(a.m) >= anonAuditKeys && row == nil {
		for k, v := range a.m {
			if now.Sub(v.last) >= anonAuditEvery {
				delete(a.m, k)
			}
		}
		if len(a.m) >= anonAuditKeys {
			a.m = map[string]*anonRow{}
		}
	}
	a.m[key] = &anonRow{last: now}
	a.mu.Unlock()
	if skipped > 0 {
		detail = strings.TrimSpace(detail + " (" + itoa(skipped) + " more from this source in the last minute, not listed)")
	}
	s.audit(ctx, actor, action, target, ip, "denied", detail)
}
