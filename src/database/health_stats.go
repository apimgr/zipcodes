package database

import (
	"context"
	"time"
)

// InitializeHealthStats creates the durable HTTP request aggregate tables.
func (db *DB) InitializeHealthStats() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS server_health_stats (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			requests_total INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO server_health_stats(id, requests_total) VALUES(1, 0)
			ON CONFLICT(id) DO NOTHING`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS server_health_request_hours (
			hour INTEGER PRIMARY KEY,
			request_count INTEGER NOT NULL
		)`)
		return err
	})
}

// GetHealthRequestStats returns the durable lifetime and rolling 24-hour totals.
func (db *DB) GetHealthRequestStats(now time.Time) (int64, map[int64]uint64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var total int64
	if err := db.conn.QueryRowContext(ctx, `SELECT requests_total FROM server_health_stats WHERE id = 1`).Scan(&total); err != nil {
		return 0, nil, err
	}
	currentHour := now.Unix() / 3600
	rows, err := db.conn.QueryContext(ctx, `SELECT hour, request_count FROM server_health_request_hours WHERE hour >= ? AND hour <= ? ORDER BY hour`, currentHour-23, currentHour)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = rows.Close() }()
	hours := make(map[int64]uint64)
	for rows.Next() {
		var hour, count int64
		if err := rows.Scan(&hour, &count); err != nil {
			return 0, nil, err
		}
		if count > 0 {
			hours[hour] = uint64(count)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	return total, hours, nil
}

// FlushHealthRequestCounts persists a batch without writing per request.
func (db *DB) FlushHealthRequestCounts(total uint64, hourly map[int64]uint64, currentHour int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		if total > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE server_health_stats SET requests_total = requests_total + ? WHERE id = 1`, total); err != nil {
				return err
			}
		}
		for hour, count := range hourly {
			if count == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO server_health_request_hours(hour, request_count) VALUES(?, ?) ON CONFLICT(hour) DO UPDATE SET request_count = request_count + excluded.request_count`, hour, count); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM server_health_request_hours WHERE hour < ?`, currentHour-23)
		return err
	})
}
