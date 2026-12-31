package database

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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
	if db.conn.postgres {
		return nil
	}
	ctx = withDatabaseQueryTimeout(ctx, initializedDatabaseIntegrityTimeout)
	if db.conn.mysql {
		return db.verifyMySQLIntegrity(ctx)
	}
	if db.conn.mssql {
		return db.verifyMSSQLIntegrity(ctx)
	}
	return db.verifySQLiteIntegrity(ctx)
}

func (db *DB) verifySQLiteIntegrity(ctx context.Context) error {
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

func (db *DB) verifyMySQLIntegrity(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE() AND LEFT(table_name, 4) = 'srv_' ORDER BY table_name`)
	if err != nil {
		return fmt.Errorf("list database tables for integrity check: %w", err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read database tables for integrity check: %w", err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read database tables for integrity check: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close database table list: %w", err)
	}
	if len(tables) == 0 {
		return fmt.Errorf("database integrity check found no application tables")
	}
	for _, table := range tables {
		query := "CHECK TABLE " + quoteMySQLIdentifier(table)
		checkRows, err := db.conn.QueryContext(ctx, query)
		if err != nil {
			return fmt.Errorf("check database table %q: %w", table, err)
		}
		for checkRows.Next() {
			var checkedTable, operation, messageType, message string
			if err := checkRows.Scan(&checkedTable, &operation, &messageType, &message); err != nil {
				_ = checkRows.Close()
				return fmt.Errorf("read integrity result for table %q: %w", table, err)
			}
			if !strings.EqualFold(messageType, "status") || !strings.EqualFold(message, "OK") {
				_ = checkRows.Close()
				return fmt.Errorf("database integrity check failed for table %q (%s): %s", checkedTable, operation, message)
			}
		}
		if err := checkRows.Err(); err != nil {
			_ = checkRows.Close()
			return fmt.Errorf("read integrity result for table %q: %w", table, err)
		}
		if err := checkRows.Close(); err != nil {
			return fmt.Errorf("close integrity result for table %q: %w", table, err)
		}
	}
	return nil
}

func (db *DB) verifyMSSQLIntegrity(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, "DBCC CHECKDB WITH NO_INFOMSGS, ALL_ERRORMSGS, TABLERESULTS")
	if err != nil {
		return fmt.Errorf("run SQL Server database integrity check: %w", err)
	}
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return fmt.Errorf("read SQL Server integrity result columns: %w", err)
	}
	values := make([]any, len(columns))
	destinations := make([]any, len(columns))
	for index := range values {
		destinations[index] = &values[index]
	}
	if rows.Next() {
		scanErr := rows.Scan(destinations...)
		closeErr := rows.Close()
		if scanErr != nil {
			return fmt.Errorf("read SQL Server integrity result: %w", scanErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close SQL Server integrity result: %w", closeErr)
		}
		return fmt.Errorf("SQL Server database integrity check reported an error")
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read SQL Server integrity result: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close SQL Server integrity result: %w", err)
	}
	return nil
}

func quoteMySQLIdentifier(identifier string) string {
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}
