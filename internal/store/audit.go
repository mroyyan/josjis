package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
)

// AuditEntry is one row of the audit log.
type AuditEntry struct {
	Seq      int64
	TS       int64
	Actor    string
	Action   string
	Target   string
	IP       string
	Result   string
	Detail   string
	PrevHash string
	Hash     string
}

const auditGenesis = "0000000000000000000000000000000000000000000000000000000000000000"

// AuditHash computes the hash of an entry given the previous hash. Every field
// is length prefixed so that two different entries can never share an encoding.
func AuditHash(prev string, ts int64, actor, action, target, ip, result, detail string) string {
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	write("josjis/audit/v1")
	write(prev)
	var t [8]byte
	binary.BigEndian.PutUint64(t[:], uint64(ts))
	h.Write(t[:])
	for _, s := range []string{actor, action, target, ip, result, detail} {
		write(s)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AuditAppend adds an entry to the chain. The transaction takes the write lock
// first, so entries are strictly ordered and each links to the previous hash.
func (d *DB) AuditAppend(ctx context.Context, actor, action, target, ip, result, detail string) (int64, error) {
	if len(detail) > 2000 {
		detail = detail[:2000]
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	prev := auditGenesis
	err = tx.QueryRowContext(ctx, `SELECT hash FROM audit ORDER BY seq DESC LIMIT 1`).Scan(&prev)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	ts := d.Now().Unix()
	hash := AuditHash(prev, ts, actor, action, target, ip, result, detail)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO audit(ts, actor, action, target, ip, result, detail, prev_hash, hash) VALUES (?,?,?,?,?,?,?,?,?)`,
		ts, actor, action, target, ip, result, detail, prev, hash)
	if err != nil {
		return 0, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return seq, tx.Commit()
}

// AuditVerify walks the whole chain and returns an error naming the first
// entry that was changed, removed or inserted out of order.
func (d *DB) AuditVerify(ctx context.Context) (int64, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT seq, ts, actor, action, target, ip, result, detail, prev_hash, hash FROM audit ORDER BY seq ASC`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	prev := auditGenesis
	var n int64
	var lastSeq int64
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.Seq, &e.TS, &e.Actor, &e.Action, &e.Target, &e.IP, &e.Result, &e.Detail, &e.PrevHash, &e.Hash); err != nil {
			return n, err
		}
		if lastSeq != 0 && e.Seq != lastSeq+1 {
			return n, fmt.Errorf("audit: gap before entry %d (an entry was removed)", e.Seq)
		}
		if e.PrevHash != prev {
			return n, fmt.Errorf("audit: entry %d does not link to the previous entry", e.Seq)
		}
		if AuditHash(prev, e.TS, e.Actor, e.Action, e.Target, e.IP, e.Result, e.Detail) != e.Hash {
			return n, fmt.Errorf("audit: entry %d was modified", e.Seq)
		}
		prev = e.Hash
		lastSeq = e.Seq
		n++
	}
	return n, rows.Err()
}

// AuditList returns the most recent entries, newest first.
func (d *DB) AuditList(ctx context.Context, limit int) ([]AuditEntry, error) {
	return d.AuditBefore(ctx, 0, limit)
}

// AuditBefore returns up to limit entries older than sequence number before
// (newest first); before 0 means from the newest.
func (d *DB) AuditBefore(ctx context.Context, before int64, limit int) ([]AuditEntry, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	if before <= 0 {
		before = math.MaxInt64
	}
	rows, err := d.sql.QueryContext(ctx,
		`SELECT seq, ts, actor, action, target, ip, result, detail, prev_hash, hash FROM audit WHERE seq < ? ORDER BY seq DESC LIMIT ?`, before, limit)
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
