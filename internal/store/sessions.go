package store

import (
	"context"
	"database/sql"
	"errors"
)

type SessionRow struct {
	ID        string
	UserID    int64
	Kind      string
	CSRF      string
	CreatedAt int64
	LastSeen  int64
	ExpiresAt int64
	IP        string
	UAHash    string
	ReauthAt  int64
}

func (d *DB) InsertSession(ctx context.Context, s SessionRow) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO sessions(id,user_id,kind,csrf,created_at,last_seen,expires_at,ip,ua_hash) VALUES (?,?,?,?,?,?,?,?,?)`,
		s.ID, s.UserID, s.Kind, s.CSRF, s.CreatedAt, s.LastSeen, s.ExpiresAt, s.IP, s.UAHash)
	return err
}

func (d *DB) SessionByID(ctx context.Context, id string) (*SessionRow, error) {
	var s SessionRow
	err := d.sql.QueryRowContext(ctx,
		`SELECT id,user_id,kind,csrf,created_at,last_seen,expires_at,ip,ua_hash,reauth_at FROM sessions WHERE id = ?`, id).
		Scan(&s.ID, &s.UserID, &s.Kind, &s.CSRF, &s.CreatedAt, &s.LastSeen, &s.ExpiresAt, &s.IP, &s.UAHash, &s.ReauthAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *DB) TouchSession(ctx context.Context, id string, now int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET last_seen = ? WHERE id = ?`, now, id)
	return err
}

func (d *DB) DeleteSession(ctx context.Context, id string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return err
}

func (d *DB) DeleteUserSessions(ctx context.Context, userID int64) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

func (d *DB) DeleteExpiredSessions(ctx context.Context, now int64) (int64, error) {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) CountSessions(ctx context.Context) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&n)
	return n, err
}

// SetReauth records that the session's user just confirmed a second factor.
func (d *DB) SetReauth(ctx context.Context, id string, at int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE sessions SET reauth_at = ? WHERE id = ?`, at, id)
	return err
}

// ListSessions returns the full sessions of a user, newest first.
func (d *DB) ListSessions(ctx context.Context, userID, now int64) ([]SessionRow, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT id,user_id,kind,csrf,created_at,last_seen,expires_at,ip,ua_hash,reauth_at FROM sessions
		 WHERE user_id = ? AND kind = 'full' AND expires_at > ? ORDER BY last_seen DESC`, userID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRow
	for rows.Next() {
		var s SessionRow
		if err := rows.Scan(&s.ID, &s.UserID, &s.Kind, &s.CSRF, &s.CreatedAt, &s.LastSeen, &s.ExpiresAt, &s.IP, &s.UAHash, &s.ReauthAt); err != nil {
			return nil, err
		}
		s.CSRF = ""
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteSessionOf removes one session, but only if it belongs to the user.
func (d *DB) DeleteSessionOf(ctx context.Context, userID int64, id string) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM sessions WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteOtherSessions removes every session of the user except one.
func (d *DB) DeleteOtherSessions(ctx context.Context, userID int64, keep string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id <> ?`, userID, keep)
	return err
}
