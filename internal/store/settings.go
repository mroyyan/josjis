package store

import (
	"context"
	"database/sql"
	"errors"
)

// GetSetting returns a stored value, or ErrNotFound.
func (d *DB) GetSetting(ctx context.Context, key string) ([]byte, error) {
	var v []byte
	err := d.sql.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

// SetSetting stores or replaces a value.
func (d *DB) SetSetting(ctx context.Context, key string, value []byte) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO settings(key, value, updated_at) VALUES (?,?,?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, d.Now().Unix())
	return err
}

// DeleteSetting removes a value; removing a missing one is not an error.
func (d *DB) DeleteSetting(ctx context.Context, key string) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
	return err
}
