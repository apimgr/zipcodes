package database

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Probe checks both configured database handles with independent deadlines.
func (db *DB) Probe(ctx context.Context) error {
	if db == nil || db.conn == nil || db.conn.DB == nil || db.conn.writeDB == nil {
		return fmt.Errorf("database handles are unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var value int
	writeCtx, cancelWrite := context.WithTimeout(ctx, 2*time.Second)
	err := db.conn.writeDB.QueryRowContext(writeCtx, `SELECT 1`).Scan(&value)
	cancelWrite()
	var probeErrors []error
	if err != nil {
		probeErrors = append(probeErrors, fmt.Errorf("write connection probe: %w", err))
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
	err = db.conn.DB.QueryRowContext(readCtx, `SELECT 1`).Scan(&value)
	cancelRead()
	if err != nil {
		probeErrors = append(probeErrors, fmt.Errorf("read connection probe: %w", err))
	}
	if len(probeErrors) > 0 {
		db.conn.markDegradedWithCause(errors.Join(probeErrors...))
	}
	return errors.Join(probeErrors...)
}
