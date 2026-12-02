package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
)

// Team access: a user or an API token may be limited to a list of sites.
// Limited reports whether a list applies at all; an empty list that applies
// means "no site". Names are stored sorted, comma separated; the caller
// validates them (a domain name never contains a comma).

func joinSites(sites []string) string {
	c := append([]string(nil), sites...)
	sort.Strings(c)
	return strings.Join(c, ",")
}

func splitSites(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// UserSites returns the sites a user is limited to; limited is false when the
// user is not limited.
func (d *DB) UserSites(ctx context.Context, userID int64) (sites []string, limited bool, err error) {
	var s string
	err = d.sql.QueryRowContext(ctx, `SELECT sites FROM user_sites WHERE user_id = ?`, userID).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return splitSites(s), true, nil
}

// SetUserSites limits a user to sites, or lifts the limit when limited is
// false. The database refuses to limit an administrator.
func (d *DB) SetUserSites(ctx context.Context, userID int64, sites []string, limited bool) error {
	if !limited {
		_, err := d.sql.ExecContext(ctx, `DELETE FROM user_sites WHERE user_id = ?`, userID)
		return err
	}
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO user_sites(user_id, sites) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET sites = excluded.sites`,
		userID, joinSites(sites))
	return err
}

// AllUserSites returns the limit of every limited user, by user id.
func (d *DB) AllUserSites(ctx context.Context) (map[int64][]string, error) {
	return d.siteMap(ctx, `SELECT user_id, sites FROM user_sites`)
}

// AllTokenSites returns the limit of every limited token, by token id.
func (d *DB) AllTokenSites(ctx context.Context) (map[int64][]string, error) {
	return d.siteMap(ctx, `SELECT token_id, sites FROM token_sites`)
}

func (d *DB) siteMap(ctx context.Context, q string) (map[int64][]string, error) {
	rows, err := d.sql.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var s string
		if err := rows.Scan(&id, &s); err != nil {
			return nil, err
		}
		out[id] = splitSites(s)
	}
	return out, rows.Err()
}

// TokenSites returns the sites a token is limited to; limited is false when
// it is not limited.
func (d *DB) TokenSites(ctx context.Context, tokenID int64) (sites []string, limited bool, err error) {
	var s string
	err = d.sql.QueryRowContext(ctx, `SELECT sites FROM token_sites WHERE token_id = ?`, tokenID).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return splitSites(s), true, nil
}

// CreateTokenForSites makes a token limited to sites in one transaction, so a
// token never exists, even for a moment, without its limit.
func (d *DB) CreateTokenForSites(ctx context.Context, userID int64, name, prefix, hash string, scopes []string, expiresAt int64, sites []string) (int64, error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO api_tokens(user_id,name,prefix,hash,scopes,created_at,last_used,expires_at,revoked) VALUES (?,?,?,?,?,?,0,?,0)`,
		userID, name, prefix, hash, strings.Join(scopes, ","), d.Now().Unix(), expiresAt)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO token_sites(token_id, sites) VALUES (?, ?)`, id, joinSites(sites)); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// AuditForSite returns up to limit entries about one site older than sequence
// number before (newest first; before 0 means from the newest). An entry is
// about the site when its target is the site's name, starts with the name
// and a slash (environment variables), is a backup of the site ("site/name")
// or is one of its backup files. domain must already be a valid name: it is
// used in a GLOB pattern, and a valid name has no pattern characters.
func (d *DB) AuditForSite(ctx context.Context, domain string, before int64, limit int) ([]AuditEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	if before <= 0 {
		before = math.MaxInt64
	}
	if domain == "" || strings.ContainsAny(domain, "*?[]\\,") {
		return nil, errors.New("store: invalid site name")
	}
	file := "site-" + domain + "-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9][0-9][0-9].tar.gz.jjbk"
	rows, err := d.sql.QueryContext(ctx,
		`SELECT seq, ts, actor, action, target, ip, result, detail, prev_hash, hash FROM audit
		 WHERE seq < ? AND (target = ? OR target GLOB ? OR target = ? OR target GLOB ?)
		 ORDER BY seq DESC LIMIT ?`,
		before, domain, domain+"/*", "site/"+domain, file, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.Seq, &e.TS, &e.Actor, &e.Action, &e.Target, &e.IP, &e.Result, &e.Detail, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
