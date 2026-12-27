package database

import (
	"context"
	"database/sql"
	"fmt"
)

const initializedDatabaseIntegrityTimeout = migrationDatabaseOperationTimeout

func verifyInitializedDatabase(db *DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), initializedDatabaseIntegrityTimeout)
	defer cancel()
	if err := db.VerifyIntegrity(ctx); err != nil {
		return fmt.Errorf("verify database integrity: %w", err)
	}
	return nil
}

// VerifyIntegrity checks the active database's structural and foreign-key integrity.
func (db *DB) VerifyIntegrity(ctx context.Context) error {
	if db == nil || db.conn == nil {
		return fmt.Errorf("database is unavailable")
	}
	if db.conn.postgres || db.conn.mysql || db.conn.mssql {
		return nil
	}
	ctx = withDatabaseQueryTimeout(ctx, initializedDatabaseIntegrityTimeout)
	rows, err := db.conn.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("run database integrity check: %w", err)
	}
	checks := 0
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read database integrity check: %w", err)
		}
		checks++
		if result != "ok" {
			_ = rows.Close()
			return fmt.Errorf("database integrity check failed: %s", result)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read database integrity check: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close database integrity check: %w", err)
	}
	if checks == 0 {
		return fmt.Errorf("database integrity check returned no result")
	}

	rows, err = db.conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("run database foreign-key check: %w", err)
	}
	if rows.Next() {
		var table, parent string
		var rowID sql.NullInt64
		var constraint int64
		scanErr := rows.Scan(&table, &rowID, &parent, &constraint)
		closeErr := rows.Close()
		if scanErr != nil {
			return fmt.Errorf("read database foreign-key check: %w", scanErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close database foreign-key check: %w", closeErr)
		}
		return fmt.Errorf("database foreign-key check failed for table %q, parent %q, constraint %d", table, parent, constraint)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read database foreign-key check: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("read database foreign-key check: %w", err)
	}
	return nil
}
