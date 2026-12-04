// Package store wraps the SQLite database used by the panel. Every query is
// parameterised. The database file is created with mode 0600.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure Go SQLite driver, no cgo.
)

// DB is the panel database.
type DB struct {
	sql   *sql.DB
	clock func() time.Time
	path  string
}

// Clock lets tests control time.
func (d *DB) Now() time.Time { return d.clock() }

// SetClock replaces the time source. Only tests should call it.
func (d *DB) SetClock(f func() time.Time) { d.clock = f }

// SQL exposes the underlying handle for tests that must tamper with data.
func (d *DB) SQL() *sql.DB { return d.sql }

// ErrNewer means the database was written by a newer program.
var ErrNewer = errors.New("store: the database is newer than this program")

// Path returns the file the database lives in.
func (d *DB) Path() string { return d.path }

// SnapshotSuffix names the copy taken before an update.
const SnapshotSuffix = ".pre-update"

// Snapshot writes a consistent copy of the database next to it, replacing an
// older copy. It is taken before an update so that going back is possible even
// if the newer program changed the schema.
func (d *DB) Snapshot(ctx context.Context) error {
	dest := d.path + SnapshotSuffix
	for _, f := range []string{dest, dest + "-wal", dest + "-shm"} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if _, err := d.sql.ExecContext(ctx, `VACUUM INTO ?`, dest); err != nil {
		return err
	}
	// The copy holds every secret the database holds.
	return os.Chmod(dest, 0o600)
}

// RestoreSnapshot puts the pre-update copy back after a rollback: the newer
// database is kept aside as path+".newer". It reports whether anything changed.
func RestoreSnapshot(path string) (bool, error) {
	snap := path + SnapshotSuffix
	if _, err := os.Stat(snap); err != nil {
		return false, nil
	}
	aside := path + ".newer"
	for _, f := range []string{aside, aside + "-wal", aside + "-shm"} {
		_ = os.Remove(f)
	}
	for _, suf := range []string{"", "-wal", "-shm"} {
		if err := os.Rename(path+suf, aside+suf); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	}
	if err := os.Rename(snap, path); err != nil {
		return false, err
	}
	return true, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.sql.Close() }

// Open opens or creates the database at path and applies migrations.
func Open(path string) (*DB, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Create the file ourselves so its mode is 0600 from the first byte.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("store: %s must not be accessible by group or others", path)
	}

	dsn := "file:" + path +
		"?_pragma=foreign_keys(1)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(FULL)" +
		"&_pragma=trusted_schema(0)" +
		"&_txlock=immediate"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(4)
	sdb.SetConnMaxLifetime(0)
	d := &DB{sql: sdb, clock: time.Now, path: path}
	if err := d.migrate(context.Background()); err != nil {
		_ = sdb.Close()
		return nil, err
	}
	return d, nil
}

var migrations = []string{
	// 1: core tables
	`CREATE TABLE users (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		username      TEXT NOT NULL UNIQUE COLLATE NOCASE,
		pass_hash     TEXT NOT NULL,
		role          TEXT NOT NULL CHECK (role IN ('admin','operator','viewer')),
		totp_secret   BLOB,
		totp_enabled  INTEGER NOT NULL DEFAULT 0,
		totp_last_step INTEGER NOT NULL DEFAULT 0,
		failed_count  INTEGER NOT NULL DEFAULT 0,
		locked_until  INTEGER NOT NULL DEFAULT 0,
		disabled      INTEGER NOT NULL DEFAULT 0,
		created_at    INTEGER NOT NULL
	);
	CREATE TABLE recovery_codes (
		user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		hash    TEXT NOT NULL,
		used_at INTEGER,
		PRIMARY KEY (user_id, hash)
	);
	CREATE TABLE sessions (
		id         TEXT PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		kind       TEXT NOT NULL CHECK (kind IN ('pending','full')),
		csrf       TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_seen  INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		ip         TEXT NOT NULL,
		ua_hash    TEXT NOT NULL
	);
	CREATE INDEX sessions_user ON sessions(user_id);
	CREATE INDEX sessions_expiry ON sessions(expires_at);`,
	// 2: tamper evident audit log. Rows can be added but never changed or removed.
	`CREATE TABLE audit (
		seq       INTEGER PRIMARY KEY AUTOINCREMENT,
		ts        INTEGER NOT NULL,
		actor     TEXT NOT NULL,
		action    TEXT NOT NULL,
		target    TEXT NOT NULL,
		ip        TEXT NOT NULL,
		result    TEXT NOT NULL,
		detail    TEXT NOT NULL,
		prev_hash TEXT NOT NULL,
		hash      TEXT NOT NULL
	);
	CREATE TRIGGER audit_no_update BEFORE UPDATE ON audit
		BEGIN SELECT RAISE(ABORT, 'audit log is append only'); END;
	CREATE TRIGGER audit_no_delete BEFORE DELETE ON audit
		BEGIN SELECT RAISE(ABORT, 'audit log is append only'); END;`,
	// 3: time of the last second factor confirmation, for sensitive actions.
	`ALTER TABLE sessions ADD COLUMN reauth_at INTEGER NOT NULL DEFAULT 0;`,
	// 4: API tokens. Only a hash of the secret is stored.
	`CREATE TABLE api_tokens (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name       TEXT NOT NULL,
		prefix     TEXT NOT NULL,
		hash       TEXT NOT NULL UNIQUE,
		scopes     TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_used  INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		revoked    INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX api_tokens_user ON api_tokens(user_id);`,
	// 5: environment variables per site. Values are sealed by the panel.
	`CREATE TABLE env_vars (
		site       TEXT NOT NULL,
		name       TEXT NOT NULL,
		value_enc  BLOB NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (site, name)
	);`,
	// 6: accounts created by an administrator must pick their own password.
	`ALTER TABLE users ADD COLUMN must_change INTEGER NOT NULL DEFAULT 0;`,
	// 7: small panel settings; secret values are sealed by the caller.
	`CREATE TABLE settings (
		key        TEXT PRIMARY KEY,
		value      BLOB NOT NULL,
		updated_at INTEGER NOT NULL
	);`,
	// 8: other servers this panel manages, pinned by certificate fingerprint.
	`CREATE TABLE servers (
		name        TEXT PRIMARY KEY,
		addr        TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		created_at  INTEGER NOT NULL
	);`,
	// 9: team access. A user or a token may be limited to a list of sites (a
	// row here; no row means not limited). An administrator is never limited,
	// and a token's list is fixed when it is made and can never change.
	`CREATE TABLE user_sites (
		user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		sites   TEXT NOT NULL
	);
	CREATE TRIGGER user_sites_not_admin_ins BEFORE INSERT ON user_sites
		WHEN (SELECT role FROM users WHERE id = NEW.user_id) = 'admin'
		BEGIN SELECT RAISE(ABORT, 'an administrator cannot be limited to sites'); END;
	CREATE TRIGGER user_sites_not_admin_upd BEFORE UPDATE ON user_sites
		WHEN (SELECT role FROM users WHERE id = NEW.user_id) = 'admin'
		BEGIN SELECT RAISE(ABORT, 'an administrator cannot be limited to sites'); END;
	CREATE TRIGGER users_scoped_not_admin BEFORE UPDATE OF role ON users
		WHEN NEW.role = 'admin' AND EXISTS (SELECT 1 FROM user_sites WHERE user_id = NEW.id)
		BEGIN SELECT RAISE(ABORT, 'an administrator cannot be limited to sites'); END;
	CREATE TABLE token_sites (
		token_id INTEGER PRIMARY KEY REFERENCES api_tokens(id) ON DELETE CASCADE,
		sites    TEXT NOT NULL
	);
	CREATE TRIGGER token_sites_no_update BEFORE UPDATE ON token_sites
		BEGIN SELECT RAISE(ABORT, 'the sites of a token never change'); END;
	CREATE TRIGGER token_sites_no_delete BEFORE DELETE ON token_sites
		WHEN EXISTS (SELECT 1 FROM api_tokens WHERE id = OLD.token_id)
		BEGIN SELECT RAISE(ABORT, 'the sites of a token never change'); END;
	CREATE TRIGGER token_sites_only_new BEFORE INSERT ON token_sites
		WHEN (SELECT last_used FROM api_tokens WHERE id = NEW.token_id) <> 0
		BEGIN SELECT RAISE(ABORT, 'the sites of a token are set when it is made'); END;
	CREATE INDEX audit_target ON audit(target);`,
	// 10: one row a minute of server health, kept for 14 days (see metrics.go).
	// IF NOT EXISTS so the step stays harmless if migrations are renumbered.
	`CREATE TABLE IF NOT EXISTS metrics (
		ts   INTEGER PRIMARY KEY,
		cpu  INTEGER NOT NULL,
		mem  INTEGER NOT NULL,
		disk INTEGER NOT NULL,
		rx   INTEGER,
		tx   INTEGER,
		load INTEGER NOT NULL
	) WITHOUT ROWID;`,
	// 11: passkeys (WebAuthn). Only public keys are stored. passkey_login lets
	// a user sign in with a discoverable passkey alone; passkey_handle is the
	// random, opaque user id given to authenticators.
	`ALTER TABLE users ADD COLUMN passkey_login INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE users ADD COLUMN passkey_handle BLOB;
	CREATE TABLE passkeys (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		cred_id     BLOB NOT NULL UNIQUE,
		public_key  BLOB NOT NULL,
		alg         INTEGER NOT NULL,
		sign_count  INTEGER NOT NULL DEFAULT 0,
		name        TEXT NOT NULL,
		rp_id       TEXT NOT NULL,
		transports  TEXT NOT NULL DEFAULT '',
		synced      INTEGER NOT NULL DEFAULT 0,
		created_at  INTEGER NOT NULL,
		last_used   INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX passkeys_user ON passkeys(user_id);`,
	// 12: artifact keys (docs/artifact-deploy-design.md). One key is for one
	// site and can only offer a build to it. Only a hash of the secret is stored.
	`CREATE TABLE artifact_keys (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		domain     TEXT NOT NULL,
		name       TEXT NOT NULL,
		prefix     TEXT NOT NULL,
		hash       TEXT NOT NULL UNIQUE,
		created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_used  INTEGER NOT NULL DEFAULT 0,
		expires_at INTEGER NOT NULL,
		revoked    INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX artifact_keys_domain ON artifact_keys(domain);`,
	// 13: sign-in failures are counted per (account, source address bucket), so strangers cannot
	// lock an account out for its owner. users.failed_count / locked_until stay as the
	// account-wide total (a much higher threshold, not applied to addresses that signed in
	// before); failed_at lets the total decay.
	`ALTER TABLE users ADD COLUMN failed_at INTEGER NOT NULL DEFAULT 0;
	CREATE TABLE login_failures (
		user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		bucket       TEXT NOT NULL,
		failed_count INTEGER NOT NULL DEFAULT 0,
		locked_until INTEGER NOT NULL DEFAULT 0,
		last_failure INTEGER NOT NULL DEFAULT 0,
		last_success INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (user_id, bucket)
	) WITHOUT ROWID;`,
	// 14: an artifact key may be pinned, when it is made, to the one branch it may auto-activate
	// (auto_branch) and to a list of source addresses it may be used from (allow_cidrs, comma separated).
	`ALTER TABLE artifact_keys ADD COLUMN auto_branch TEXT NOT NULL DEFAULT '';
	ALTER TABLE artifact_keys ADD COLUMN allow_cidrs TEXT NOT NULL DEFAULT '';`,
}

func (d *DB) migrate(ctx context.Context) error {
	if _, err := d.sql.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (v INTEGER NOT NULL)`); err != nil {
		return err
	}
	var cur int
	err := d.sql.QueryRowContext(ctx, `SELECT v FROM schema_version`).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := d.sql.ExecContext(ctx, `INSERT INTO schema_version(v) VALUES (0)`); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("%w (%d, this program knows %d)", ErrNewer, cur, len(migrations))
	}
	for i := cur; i < len(migrations); i++ {
		tx, err := d.sql.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET v = ?`, i+1); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
