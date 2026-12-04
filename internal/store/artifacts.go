package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ArtifactKey is a per-site credential that allows exactly one thing: offering
// a build to that site. Only the hash of the secret is kept; the secret is shown
// once when the key is made.
type ArtifactKey struct {
	ID        int64
	Domain    string
	Name      string
	Prefix    string
	CreatedBy string
	CreatedAt int64
	LastUsed  int64
	ExpiresAt int64
	Revoked   bool
	// AutoBranch, when set, is the only branch this key may auto-activate; it is fixed when the key is made.
	AutoBranch string
	// AllowCIDRs, when not empty, are the source addresses the key may be used from.
	AllowCIDRs []string
}

const artifactKeyCols = `id, domain, name, prefix, created_by, created_at, last_used, expires_at, revoked, auto_branch, allow_cidrs`

func scanArtifactKey(row interface{ Scan(...any) error }) (*ArtifactKey, error) {
	var k ArtifactKey
	var revoked int
	var cidrs string
	if err := row.Scan(&k.ID, &k.Domain, &k.Name, &k.Prefix, &k.CreatedBy, &k.CreatedAt, &k.LastUsed, &k.ExpiresAt, &revoked, &k.AutoBranch, &cidrs); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	k.Revoked = revoked == 1
	if cidrs != "" {
		k.AllowCIDRs = strings.Split(cidrs, ",")
	}
	return &k, nil
}

func (d *DB) CreateArtifactKey(ctx context.Context, domain, name, prefix, hash, createdBy string, expiresAt int64) (int64, error) {
	return d.CreateArtifactKeyWith(ctx, domain, name, prefix, hash, createdBy, expiresAt, "", nil)
}

// CreateArtifactKeyWith also fixes the branch the key may auto-activate and the addresses it may
// be used from (both optional).
func (d *DB) CreateArtifactKeyWith(ctx context.Context, domain, name, prefix, hash, createdBy string, expiresAt int64, autoBranch string, cidrs []string) (int64, error) {
	res, err := d.sql.ExecContext(ctx,
		`INSERT INTO artifact_keys(domain,name,prefix,hash,created_by,created_at,last_used,expires_at,revoked,auto_branch,allow_cidrs) VALUES (?,?,?,?,?,?,0,?,0,?,?)`,
		domain, name, prefix, hash, createdBy, d.Now().Unix(), expiresAt, autoBranch, strings.Join(cidrs, ","))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) ArtifactKeyByHash(ctx context.Context, hash string) (*ArtifactKey, error) {
	return scanArtifactKey(d.sql.QueryRowContext(ctx, `SELECT `+artifactKeyCols+` FROM artifact_keys WHERE hash = ?`, hash))
}

// ListArtifactKeys returns a site's keys, newest first.
func (d *DB) ListArtifactKeys(ctx context.Context, domain string) ([]ArtifactKey, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT `+artifactKeyCols+` FROM artifact_keys WHERE domain = ? ORDER BY id DESC`, domain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArtifactKey
	for rows.Next() {
		k, err := scanArtifactKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// CountActiveArtifactKeys counts a site's keys that are neither revoked nor expired.
func (d *DB) CountActiveArtifactKeys(ctx context.Context, domain string) (int, error) {
	var n int
	err := d.sql.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM artifact_keys WHERE domain = ? AND revoked = 0 AND expires_at > ?`, domain, d.Now().Unix()).Scan(&n)
	return n, err
}

// RevokeArtifactKey revokes one key of a site; the site is part of the match so
// a key id from another site's page cannot be revoked by mistake.
func (d *DB) RevokeArtifactKey(ctx context.Context, domain string, id int64) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE artifact_keys SET revoked = 1 WHERE id = ? AND domain = ? AND revoked = 0`, id, domain)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// RevokeArtifactKeysOf revokes every key of a site (the site was removed).
func (d *DB) RevokeArtifactKeysOf(ctx context.Context, domain string) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE artifact_keys SET revoked = 1 WHERE domain = ? AND revoked = 0`, domain)
	return err
}

func (d *DB) TouchArtifactKey(ctx context.Context, id, now int64) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE artifact_keys SET last_used = ? WHERE id = ?`, now, id)
	return err
}
