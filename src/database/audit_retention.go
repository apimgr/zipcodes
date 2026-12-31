package database

import (
	"context"
	"fmt"
	"time"
)

// CleanupAuditLogMirror removes queryable audit rows older than the retention cutoff.
// The authoritative audit.log file is never changed by this method.
func (db *DB) CleanupAuditLogMirror(ctx context.Context, cutoff time.Time) (int64, error) {
	if cutoff.IsZero() {
		return 0, fmt.Errorf("audit mirror retention cutoff is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var deleted int64
	err := db.Write(ctx, func(tx *instrumentedTx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM audit_log WHERE timestamp < ?`, cutoff.UTC().Unix())
		if err != nil {
			return err
		}
		deleted, err = result.RowsAffected()
		return err
	})
	return deleted, err
}
