package store

import (
	"context"
	"database/sql"
	"errors"
)

// Server is another machine managed through its relay.
type Server struct {
	Name        string
	Addr        string
	Fingerprint string
	CreatedAt   int64
}

func (d *DB) AddServer(ctx context.Context, s Server) error {
	_, err := d.sql.ExecContext(ctx, `INSERT INTO servers(name, addr, fingerprint, created_at) VALUES (?,?,?,?)`,
		s.Name, s.Addr, s.Fingerprint, d.Now().Unix())
	if isUnique(err) {
		return ErrExists
	}
	return err
}

func (d *DB) GetServer(ctx context.Context, name string) (*Server, error) {
	var s Server
	err := d.sql.QueryRowContext(ctx, `SELECT name, addr, fingerprint, created_at FROM servers WHERE name = ?`, name).
		Scan(&s.Name, &s.Addr, &s.Fingerprint, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *DB) ListServers(ctx context.Context) ([]Server, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT name, addr, fingerprint, created_at FROM servers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Server
	for rows.Next() {
		var s Server
		if err := rows.Scan(&s.Name, &s.Addr, &s.Fingerprint, &s.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) DeleteServer(ctx context.Context, name string) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM servers WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
