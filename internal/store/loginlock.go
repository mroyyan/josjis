package store

import (
	"context"
	"database/sql"
	"errors"
)

func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }

// Sign-in failures are counted per (account, source address bucket) and, additionally, over the
// whole account. A stranger who knows a username can lock the account for their own address only;
// the account-wide total has a higher threshold, and it does not apply to an address that already
// signed in successfully as this user. Counts decay after FailureDecay without a new failure.
const (
	// AggBucket is the bucket name of the account-wide total in login_failures-style results.
	AggBucket = "*"
	// FailureDecay is how long a count stays after its last failure.
	FailureDecay = 24 * 3600
	// MaxFailureRows caps the per-address rows kept for one account, so a flood from many
	// addresses cannot grow the table without bound; past it only the account-wide total counts.
	MaxFailureRows = 2000
	knownKeep      = 90 * 24 * 3600
)

// FailureResult describes the state after one recorded failure.
type FailureResult struct {
	BucketCount int  // failures of this address
	AggCount    int  // failures of the account from every address
	Locked      bool // the visitor is locked out now
	NewLock     bool // this failure reached a threshold
	AggNewLock  bool // ... the account-wide one (many addresses are guessing)
}

// LockPolicy sets the thresholds and how long a count at or past its threshold locks, in seconds.
type LockPolicy struct {
	BucketAfter int
	AggAfter    int
	Bucket      func(failures int) int64
	Agg         func(failures int) int64
}

// RecordLoginFailure counts one failed sign-in of the account from the address bucket.
func (d *DB) RecordLoginFailure(ctx context.Context, userID int64, bucket string, now int64, p LockPolicy) (FailureResult, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return FailureResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	// the account-wide total, in users
	var aggN int
	var aggLock, aggAt int64
	if err := tx.QueryRowContext(ctx, `SELECT failed_count, locked_until, failed_at FROM users WHERE id = ?`, userID).Scan(&aggN, &aggLock, &aggAt); err != nil {
		return FailureResult{}, err
	}
	if aggAt < now-FailureDecay {
		aggN = 0
	}
	aggN++
	if s := p.Agg(aggN); s > 0 && now+s > aggLock {
		aggLock = now + s
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET failed_count = ?, locked_until = ?, failed_at = ? WHERE id = ?`, aggN, aggLock, now, userID); err != nil {
		return FailureResult{}, err
	}

	// forget old rows, then count this address unless the table for this account is full
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_failures WHERE user_id = ? AND last_failure < ? AND (last_success = 0 OR last_success < ?)`,
		userID, now-FailureDecay, now-knownKeep); err != nil {
		return FailureResult{}, err
	}
	res := FailureResult{AggCount: aggN}
	var bN int
	var bLock, bSucc, bLast int64
	err = tx.QueryRowContext(ctx, `SELECT failed_count, locked_until, last_success, last_failure FROM login_failures WHERE user_id = ? AND bucket = ?`, userID, bucket).Scan(&bN, &bLock, &bSucc, &bLast)
	exists := err == nil
	if err != nil && !isNoRows(err) {
		return FailureResult{}, err
	}
	if !exists {
		var rows int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_failures WHERE user_id = ?`, userID).Scan(&rows); err != nil {
			return FailureResult{}, err
		}
		if rows >= MaxFailureRows {
			res.Locked = aggLock > now
			res.NewLock = aggN == p.AggAfter
			res.AggNewLock = res.NewLock
			return res, tx.Commit()
		}
	}
	if exists && bLast < now-FailureDecay {
		bN = 0
	}
	bN++
	if s := p.Bucket(bN); s > 0 && now+s > bLock {
		bLock = now + s
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO login_failures(user_id, bucket, failed_count, locked_until, last_failure, last_success) VALUES (?,?,?,?,?,0)
		ON CONFLICT(user_id, bucket) DO UPDATE SET failed_count = excluded.failed_count, locked_until = excluded.locked_until, last_failure = excluded.last_failure`,
		userID, bucket, bN, bLock, now); err != nil {
		return FailureResult{}, err
	}
	res.BucketCount = bN
	res.Locked = bLock > now || (aggLock > now && bSucc == 0)
	res.NewLock = bN == p.BucketAfter || aggN == p.AggAfter
	res.AggNewLock = aggN == p.AggAfter
	return res, tx.Commit()
}

// LoginLocked reports whether the account is locked for a visitor of this address bucket: the
// address's own lock always counts; the account-wide lock counts unless the address signed in
// successfully as this user before.
func (d *DB) LoginLocked(ctx context.Context, userID int64, bucket string, now int64) (bool, error) {
	var aggLock int64
	if err := d.sql.QueryRowContext(ctx, `SELECT locked_until FROM users WHERE id = ?`, userID).Scan(&aggLock); err != nil {
		return true, err
	}
	var bLock, bSucc int64
	err := d.sql.QueryRowContext(ctx, `SELECT locked_until, last_success FROM login_failures WHERE user_id = ? AND bucket = ?`, userID, bucket).Scan(&bLock, &bSucc)
	if err != nil && !isNoRows(err) {
		return true, err
	}
	if bLock > now {
		return true, nil
	}
	return aggLock > now && bSucc == 0, nil
}

// RecordLoginSuccess clears the account-wide count and lock and the failures of this address, and
// remembers the address as one the owner signs in from. The failures and locks of other addresses
// stay: a guesser's lock must not end because the owner signed in from somewhere else (found on a
// real server: a sign-in from one address cleared another address's lock after 40 of its 60 seconds).
func (d *DB) RecordLoginSuccess(ctx context.Context, userID int64, bucket string, now int64) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET failed_count = 0, locked_until = 0, failed_at = 0 WHERE id = ?`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO login_failures(user_id, bucket, failed_count, locked_until, last_failure, last_success) VALUES (?,?,0,0,0,?)
		ON CONFLICT(user_id, bucket) DO UPDATE SET failed_count = 0, locked_until = 0, last_success = excluded.last_success`, userID, bucket, now); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetFailures clears every count and lock of the account (the break-glass command, a password
// reset). Addresses that signed in before stay known.
func (d *DB) ResetFailures(ctx context.Context, id int64) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET failed_count = 0, locked_until = 0, failed_at = 0 WHERE id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE login_failures SET failed_count = 0, locked_until = 0 WHERE user_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_failures WHERE user_id = ? AND last_success = 0`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetLock sets the account-wide lock (tests, operators).
func (d *DB) SetLock(ctx context.Context, id int64, until int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET locked_until = ? WHERE id = ?`, until, id)
	return err
}

// BucketFailures returns the failure count and lock of one address of an account (tests, status).
func (d *DB) BucketFailures(ctx context.Context, userID int64, bucket string) (count int, lockedUntil int64) {
	_ = d.sql.QueryRowContext(ctx, `SELECT failed_count, locked_until FROM login_failures WHERE user_id = ? AND bucket = ?`, userID, bucket).Scan(&count, &lockedUntil)
	return
}

// SetBucketLock sets the lock of one address of an account (tests).
func (d *DB) SetBucketLock(ctx context.Context, userID int64, bucket string, until int64) error {
	_, err := d.sql.ExecContext(ctx, `INSERT INTO login_failures(user_id, bucket, locked_until) VALUES (?,?,?)
		ON CONFLICT(user_id, bucket) DO UPDATE SET locked_until = excluded.locked_until`, userID, bucket, until)
	return err
}
