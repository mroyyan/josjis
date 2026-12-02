package store

import (
	"context"
	"database/sql"
	"time"
)

// Metric is one sample of server health. Percentages are in tenths of a
// percent (CPU load against the number of cores can pass 100%), the load in
// hundredths, and network speeds in bytes per second; a speed is -1 when it
// is not known (the first sample after a start, or after a counter reset).
type Metric struct {
	TS   int64 `json:"t"`
	CPU  int64 `json:"cpu"`
	Mem  int64 `json:"mem"`
	Disk int64 `json:"disk"`
	RX   int64 `json:"rx"`
	TX   int64 `json:"tx"`
	Load int64 `json:"load"`
}

// MetricsRetention is how long samples are kept.
const MetricsRetention = 14 * 24 * time.Hour

func nullable(v int64) sql.NullInt64 {
	if v < 0 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: v, Valid: true}
}

// AddMetric stores one sample; a second sample for the same second replaces the first.
func (d *DB) AddMetric(ctx context.Context, m Metric) error {
	_, err := d.sql.ExecContext(ctx,
		`INSERT INTO metrics(ts, cpu, mem, disk, rx, tx, load) VALUES (?,?,?,?,?,?,?)
		 ON CONFLICT(ts) DO UPDATE SET cpu = excluded.cpu, mem = excluded.mem, disk = excluded.disk, rx = excluded.rx, tx = excluded.tx, load = excluded.load`,
		m.TS, m.CPU, m.Mem, m.Disk, nullable(m.RX), nullable(m.TX), m.Load)
	return err
}

// MetricsSince returns the samples from (and including) from, oldest first.
func (d *DB) MetricsSince(ctx context.Context, from int64) ([]Metric, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT ts, cpu, mem, disk, rx, tx, load FROM metrics WHERE ts >= ? ORDER BY ts`, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Metric{}
	for rows.Next() {
		var m Metric
		var rx, tx sql.NullInt64
		if err := rows.Scan(&m.TS, &m.CPU, &m.Mem, &m.Disk, &rx, &tx, &m.Load); err != nil {
			return nil, err
		}
		m.RX, m.TX = -1, -1
		if rx.Valid {
			m.RX = rx.Int64
		}
		if tx.Valid {
			m.TX = tx.Int64
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PruneMetrics removes samples older than the retention period and reports how many.
func (d *DB) PruneMetrics(ctx context.Context) (int64, error) {
	res, err := d.sql.ExecContext(ctx, `DELETE FROM metrics WHERE ts < ?`, d.Now().Add(-MetricsRetention).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
