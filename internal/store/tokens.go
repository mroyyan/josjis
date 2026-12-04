package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// APIToken is a stored credential for the API. Only the hash of the secret is
// kept; the secret itself is shown once when the token is created.
type APIToken struct {
	ID        int64
	UserID    int64
	Owner     string
	Name      string
	Prefix    string // first characters of the token, to recognise it
	Scopes    []string
	CreatedAt int64
	LastUsed  int64
	ExpiresAt int64
	Revoked   bool
}

const tokenCols = `t.id, t.user_id, u.username, t.name, t.prefix, t.scopes, t.created_at, t.last_used, t.expires_at, t.revoked`

func scanToken(row interface{ Scan(...any) error }) (*APIToken, error) {
	var t APIToken
	var scopes string
	var revoked int
	if err := row.Scan(&t.ID, &t.UserID, &t.Owner, &t.Name, &t.Prefix, &scopes, &t.CreatedAt, &t.LastUsed, &t.ExpiresAt, &revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if scopes != "" {
		t.Scopes = strings.Split(scopes, ",")
	}
	t.Revoked = revoked == 1
	return &t, nil
}

func (d *DB) CreateToken(ctx context.Context, userID int64, name, prefix, hash string, scopes []string, expiresAt int64) (int64, error) {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO api_tokens(user_id,name,prefix,hash,scopes,created_at,last_used,expires_at,revoked) VALUES (?,?,?,?,?,?,0,?,0)`,
		userID, name, prefix, hash, strings.Join(scopes, ","), d.Now().Unix(), expiresAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) TokenByHash(ctx context.Context, hash string) (*APIToken, error) {
	return scanToken(d.sql.QueryRowContext(ctx,
		`SELECT `+tokenCols+` FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.hash = ?`, hash))
}

// ListTokens returns every token, newest first.
func (d *DB) ListTokens(ctx context.Context) ([]APIToken, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT `+tokenCols+` FROM api_tokens t JOIN users u ON u.id = t.user_id ORDER BY t.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// CountActiveTokens counts a user's tokens that are neither revoked nor expired.
func (d *DB) CountActiveTokens(ctx context.Context, userID int64) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM api_tokens WHERE user_id = ? AND revoked = 0 AND (expires_at = 0 OR expires_at > ?)`,
		userID, d.Now().Unix()).Scan(&n)
	return n, err
}

func (d *DB) RevokeToken(ctx context.Context, id int64) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE api_tokens SET revoked = 1 WHERE id = ? AND revoked = 0`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (d *DB) TouchToken(ctx context.Context, id, now int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE api_tokens SET last_used = ? WHERE id = ?`, now, id)
	return err
}

// RevokeUserTokens revokes every API token of a user (after a password change or reset, or when
// the account is under a distributed guessing attack) and returns how many were still active.
func (d *DB) RevokeUserTokens(ctx context.Context, userID int64) (int64, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE api_tokens SET revoked = 1 WHERE user_id = ? AND revoked = 0`, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
