package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type Role string

const (
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
	RoleViewer   Role = "viewer"
)

// Rank orders roles so that checks read as "at least operator".
func (r Role) Rank() int {
	switch r {
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

func (r Role) AtLeast(min Role) bool { return r.Rank() >= min.Rank() && r.Rank() > 0 }

var (
	ErrNotFound = errors.New("store: not found")
	ErrExists   = errors.New("store: already exists")
)

type User struct {
	ID           int64
	Username     string
	PassHash     string
	Role         Role
	TOTPSecret   []byte // sealed
	TOTPEnabled  bool
	TOTPLastStep int64
	FailedCount  int
	LockedUntil  int64
	Disabled     bool
	CreatedAt    int64
	MustChange   bool
	// PasskeyLogin lets the user sign in with a discoverable passkey alone.
	PasskeyLogin bool
}

const userCols = `id, username, pass_hash, role, totp_secret, totp_enabled, totp_last_step, failed_count, locked_until, disabled, created_at, must_change, passkey_login`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var role string
	var enabled, disabled, must, pkLogin int
	if err := row.Scan(&u.ID, &u.Username, &u.PassHash, &role, &u.TOTPSecret, &enabled, &u.TOTPLastStep,
		&u.FailedCount, &u.LockedUntil, &disabled, &u.CreatedAt, &must, &pkLogin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Role = Role(role)
	u.TOTPEnabled = enabled == 1
	u.Disabled = disabled == 1
	u.MustChange = must == 1
	u.PasskeyLogin = pkLogin == 1
	return &u, nil
}

// CreateUser inserts an account. The password hash must already be computed.
func (d *DB) CreateUser(ctx context.Context, username, passHash string, role Role, sealedTOTP []byte, recoveryHashes []string) (int64, error) {
	if role.Rank() == 0 {
		return 0, fmt.Errorf("store: unknown role %q", role)
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users(username, pass_hash, role, totp_secret, totp_enabled, created_at) VALUES (?,?,?,?,?,?)`,
		username, passHash, string(role), sealedTOTP, boolInt(sealedTOTP != nil), d.Now().Unix())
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
	for _, h := range recoveryHashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes(user_id, hash) VALUES (?,?)`, id, h); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (d *DB) UserByName(ctx context.Context, username string) (*User, error) {
	return scanUser(d.sql.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, username))
}

func (d *DB) UserByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(d.sql.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (d *DB) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// RecordFailure increments the failure counter and returns the new count.
func (d *DB) RecordFailure(ctx context.Context, id int64, lockUntil int64) (int, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE users SET failed_count = failed_count + 1, locked_until = MAX(locked_until, ?) WHERE id = ?`, lockUntil, id); err != nil {
		return 0, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT failed_count FROM users WHERE id = ?`, id).Scan(&n); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

func (d *DB) SetTOTPSecret(ctx context.Context, id int64, sealed []byte) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET totp_secret = ?, totp_enabled = 1 WHERE id = ?`, sealed, id)
	return err
}

func (d *DB) ResetFailures(ctx context.Context, id int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET failed_count = 0, locked_until = 0 WHERE id = ?`, id)
	return err
}

func (d *DB) SetLock(ctx context.Context, id int64, until int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET locked_until = ? WHERE id = ?`, until, id)
	return err
}

func (d *DB) SetPassHash(ctx context.Context, id int64, hash string) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET pass_hash = ? WHERE id = ?`, hash, id)
	return err
}

// AdvanceTOTPStep records the last accepted TOTP step, but only if it moves
// forward. It returns false when another request already used this step.
func (d *DB) AdvanceTOTPStep(ctx context.Context, id int64, step int64) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, id, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// UseRecoveryCode marks a recovery code as used. It returns false if the code
// does not exist or was already used.
func (d *DB) UseRecoveryCode(ctx context.Context, id int64, hash string) (bool, error) {
	res, err := d.sql.ExecContext(ctx,
		`UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND hash = ? AND used_at IS NULL`,
		d.Now().Unix(), id, hash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (d *DB) RecoveryCodesLeft(ctx context.Context, id int64) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, id).Scan(&n)
	return n, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isUnique(err error) bool {
	return err != nil && (contains(err.Error(), "UNIQUE constraint failed") || contains(err.Error(), "constraint failed: UNIQUE"))
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// ListUsers returns every account ordered by id. Secrets are not included.
func (d *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		u.PassHash, u.TOTPSecret = "", nil
		out = append(out, *u)
	}
	return out, rows.Err()
}

// ErrLastAdmin is returned when a change would leave no active administrator.
var ErrLastAdmin = errors.New("store: the last active administrator cannot be changed")

// SetPassword stores a new hash. mustChange forces the user to pick another
// password at the next sign-in.
func (d *DB) SetPassword(ctx context.Context, id int64, hash string, mustChange bool) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET pass_hash = ?, must_change = ?, failed_count = 0, locked_until = 0 WHERE id = ?`,
		hash, boolInt(mustChange), id)
	return err
}

// ReplaceRecoveryCodes discards every recovery code of a user and stores new ones.
func (d *DB) ReplaceRecoveryCodes(ctx context.Context, id int64, hashes []string) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, id); err != nil {
		return err
	}
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes(user_id, hash) VALUES (?,?)`, id, h); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetCredentials replaces password, authenticator secret and recovery codes
// in one step and ends every session of the user.
func (d *DB) ResetCredentials(ctx context.Context, id int64, hash string, sealedTOTP []byte, recovery []string) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET pass_hash = ?, totp_secret = ?, totp_enabled = 1, totp_last_step = 0, must_change = 1, failed_count = 0, locked_until = 0 WHERE id = ?`,
		hash, sealedTOTP, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, id); err != nil {
		return err
	}
	for _, h := range recovery {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes(user_id, hash) VALUES (?,?)`, id, h); err != nil {
			return err
		}
	}
	// A lost device is the usual reason for a reset: its passkeys go too.
	if _, err := tx.ExecContext(ctx, `DELETE FROM passkeys WHERE user_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET passkey_login = 0 WHERE id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked = 1 WHERE user_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetMustChange flags an account for a password change.
func (d *DB) SetMustChange(ctx context.Context, id int64, v bool) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE users SET must_change = ? WHERE id = ?`, boolInt(v), id)
	return err
}

// UpdateUser changes the role and the disabled flag. Doing so never leaves the
// panel without an active administrator. Sessions of a disabled or demoted
// user are removed.
func (d *DB) UpdateUser(ctx context.Context, id int64, role Role, disabled bool) error {
	if role.Rank() == 0 {
		return fmt.Errorf("store: unknown role %q", role)
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var cur string
	var curDisabled int
	if err := tx.QueryRowContext(ctx, `SELECT role, disabled FROM users WHERE id = ?`, id).Scan(&cur, &curDisabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if Role(cur) == RoleAdmin && curDisabled == 0 && (role != RoleAdmin || disabled) {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = ? AND disabled = 0 AND id <> ?`, string(RoleAdmin), id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrLastAdmin
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET role = ?, disabled = ? WHERE id = ?`, string(role), boolInt(disabled), id); err != nil {
		return err
	}
	if Role(cur) != role || disabled {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
