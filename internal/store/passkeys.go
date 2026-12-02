package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
)

// MaxPasskeys is how many passkeys one account may hold.
const MaxPasskeys = 5

var (
	// ErrPasskeyLimit means the account already holds MaxPasskeys.
	ErrPasskeyLimit = errors.New("store: too many passkeys")
	// ErrNoPasskey means the action needs at least one registered passkey.
	ErrNoPasskey = errors.New("store: no passkey registered")
)

// Passkey is a registered WebAuthn credential. Only the public key is kept.
type Passkey struct {
	ID         int64
	UserID     int64
	CredID     []byte
	PublicKey  []byte // PKIX DER
	Alg        int
	SignCount  uint32
	Name       string
	RPID       string
	Transports string // comma separated
	Synced     bool   // backup eligible: may live on several devices
	CreatedAt  int64
	LastUsed   int64
}

const passkeyCols = `id, user_id, cred_id, public_key, alg, sign_count, name, rp_id, transports, synced, created_at, last_used`

func scanPasskey(row interface{ Scan(...any) error }) (*Passkey, error) {
	var p Passkey
	var count int64
	var synced int
	if err := row.Scan(&p.ID, &p.UserID, &p.CredID, &p.PublicKey, &p.Alg, &count, &p.Name, &p.RPID, &p.Transports, &synced, &p.CreatedAt, &p.LastUsed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.SignCount = uint32(count)
	p.Synced = synced == 1
	return &p, nil
}

// AddPasskey stores a new credential. It returns ErrPasskeyLimit when the user
// already has MaxPasskeys and ErrExists when the credential id is taken (by
// anyone: ids are unique across the panel).
func (d *DB) AddPasskey(ctx context.Context, p Passkey) (int64, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM passkeys WHERE user_id = ?`, p.UserID).Scan(&n); err != nil {
		return 0, err
	}
	if n >= MaxPasskeys {
		return 0, ErrPasskeyLimit
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO passkeys(user_id, cred_id, public_key, alg, sign_count, name, rp_id, transports, synced, created_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		p.UserID, p.CredID, p.PublicKey, p.Alg, int64(p.SignCount), p.Name, p.RPID, p.Transports, boolInt(p.Synced), d.Now().Unix())
	if err != nil {
		if isUnique(err) {
			return 0, ErrExists
		}
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ListPasskeys returns the passkeys of a user, oldest first.
func (d *DB) ListPasskeys(ctx context.Context, userID int64) ([]Passkey, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Passkey
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// PasskeyByCredID finds a credential by the id an authenticator reports.
func (d *DB) PasskeyByCredID(ctx context.Context, credID []byte) (*Passkey, error) {
	return scanPasskey(d.sql.QueryRowContext(ctx, `SELECT `+passkeyCols+` FROM passkeys WHERE cred_id = ?`, credID))
}

// DeletePasskey removes one passkey of a user. Passwordless sign-in is turned
// off when the last one goes. It reports whether a passkey was removed.
func (d *DB) DeletePasskey(ctx context.Context, userID, id int64) (bool, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET passkey_login = 0 WHERE id = ? AND NOT EXISTS (SELECT 1 FROM passkeys WHERE user_id = ?)`, userID, userID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// UsePasskey records a successful sign-in and the new sign counter. It only
// succeeds if the stored counter is still oldCount, so two requests carrying
// the same assertion cannot both be accepted.
func (d *DB) UsePasskey(ctx context.Context, id int64, oldCount, newCount uint32) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE passkeys SET sign_count = ?, last_used = ? WHERE id = ? AND sign_count = ?`,
		int64(newCount), d.Now().Unix(), id, int64(oldCount))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetPasskeyLogin turns passwordless sign-in on or off. Turning it on needs a
// registered passkey.
func (d *DB) SetPasskeyLogin(ctx context.Context, userID int64, on bool) error {
	if !on {
		_, err := d.sql.ExecContext(ctx, `UPDATE users SET passkey_login = 0 WHERE id = ?`, userID)
		return err
	}
	res, err := d.sql.ExecContext(ctx,
		`UPDATE users SET passkey_login = 1 WHERE id = ? AND EXISTS (SELECT 1 FROM passkeys WHERE user_id = ?)`, userID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoPasskey
	}
	return nil
}

// PasskeyHandle returns the opaque user handle given to authenticators,
// creating it on first use. It is random and says nothing about the user.
func (d *DB) PasskeyHandle(ctx context.Context, userID int64) ([]byte, error) {
	h := make([]byte, 32)
	if _, err := rand.Read(h); err != nil {
		return nil, err
	}
	if _, err := d.sql.ExecContext(ctx, `UPDATE users SET passkey_handle = ? WHERE id = ? AND passkey_handle IS NULL`, h, userID); err != nil {
		return nil, err
	}
	var out []byte
	if err := d.sql.QueryRowContext(ctx, `SELECT passkey_handle FROM users WHERE id = ?`, userID).Scan(&out); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return out, nil
}
