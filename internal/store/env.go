package store

import "context"

// EnvVar is one environment variable of a site. Value is sealed; the store
// never sees a plain value.
type EnvVar struct {
	Site    string
	Name    string
	Sealed  []byte
	Updated int64
}

func (d *DB) SetEnvVar(ctx context.Context, site, name string, sealed []byte) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO env_vars(site,name,value_enc,updated_at) VALUES (?,?,?,?)
		 ON CONFLICT(site,name) DO UPDATE SET value_enc = excluded.value_enc, updated_at = excluded.updated_at`,
		site, name, sealed, d.Now().Unix())
	return err
}

func (d *DB) DeleteEnvVar(ctx context.Context, site, name string) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM env_vars WHERE site = ? AND name = ?`, site, name)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (d *DB) EnvVars(ctx context.Context, site string) ([]EnvVar, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT site,name,value_enc,updated_at FROM env_vars WHERE site = ? ORDER BY name`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EnvVar
	for rows.Next() {
		var v EnvVar
		if err := rows.Scan(&v.Site, &v.Name, &v.Sealed, &v.Updated); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (d *DB) EnvVar(ctx context.Context, site, name string) (*EnvVar, error) {
	var v EnvVar
	err := d.sql.QueryRowContext(ctx, `SELECT site,name,value_enc,updated_at FROM env_vars WHERE site = ? AND name = ?`, site, name).
		Scan(&v.Site, &v.Name, &v.Sealed, &v.Updated)
	if err != nil {
		return nil, ErrNotFound
	}
	return &v, nil
}
