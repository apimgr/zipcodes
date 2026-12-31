package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var snapshotIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// IsRemote reports whether the database connection uses a remote database driver.
func (db *DB) IsRemote() bool {
	return db != nil && db.conn != nil && db.conn.remote
}

// IsDegraded reports whether a remote database is currently represented by its synced local mirror.
func (db *DB) IsDegraded() bool {
	return db != nil && db.conn != nil && db.conn.isDegraded()
}

// IsSyncing reports whether the local mirror is in its final remote reconciliation phase.
func (db *DB) IsSyncing() bool {
	return db != nil && db.conn != nil && db.conn.isSyncing()
}

// SetMirrorRecoveredNotifier registers a callback for completed remote mirror recovery.
func (db *DB) SetMirrorRecoveredNotifier(notify func(MirrorRecovery)) {
	if db == nil || db.conn == nil {
		return
	}
	db.conn.cacheMu.Lock()
	db.conn.mirrorRecoveredNotify = notify
	pending := db.conn.mirrorRecoveryPending
	if pending != nil && notify != nil {
		db.conn.mirrorRecoveryPending = nil
	}
	db.conn.cacheMu.Unlock()
	if pending != nil && notify != nil {
		notify(*pending)
	}
}

// SetMirrorDegradedNotifier registers a callback for entering remote mirror fallback.
func (db *DB) SetMirrorDegradedNotifier(notify func(MirrorDegradation)) {
	if db == nil || db.conn == nil {
		return
	}
	db.conn.cacheMu.Lock()
	db.conn.mirrorDegradedNotify = notify
	pending := db.conn.mirrorDegradationPending
	if pending != nil && notify != nil {
		db.conn.mirrorDegradationPending = nil
	}
	db.conn.cacheMu.Unlock()
	if pending != nil && notify != nil {
		notify(*pending)
	}
}

// IsSQLiteFileEmpty checks the known application tables without creating or
// initializing a database. A missing database file is considered empty.
func IsSQLiteFileEmpty(path string) (bool, error) {
	if path == "" || path == ":memory:" {
		return false, errors.New("a persistent SQLite database path is required")
	}
	if parsed, err := url.Parse(path); err == nil && parsed.Scheme == "file" {
		if parsed.Host != "" && parsed.Host != "localhost" {
			return false, errors.New("SQLite file URL must not name a remote host")
		}
		path = parsed.Path
	}
	if info, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, fmt.Errorf("inspect SQLite database: %w", err)
	} else if !info.Mode().IsRegular() {
		return false, errors.New("SQLite database path is not a regular file")
	}
	conn, err := sql.Open("sqlite", sqliteDSN(path, true)+"&mode=ro")
	if err != nil {
		return false, fmt.Errorf("open SQLite database read-only: %w", err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.PingContext(ctx); err != nil {
		return false, fmt.Errorf("read SQLite database: %w", err)
	}
	for _, table := range databaseTableNames {
		if emptyDatabaseIgnoredTable(table) {
			continue
		}
		var exists int
		query := `SELECT EXISTS(SELECT 1 FROM ` + table + ` LIMIT 1)`
		if err := conn.QueryRowContext(ctx, query).Scan(&exists); err != nil {
			if isMissingSnapshotTable(err) {
				continue
			}
			return false, fmt.Errorf("check SQLite table %s: %w", table, err)
		}
		if exists != 0 {
			return false, nil
		}
	}
	return true, nil
}

// IsEmpty reports whether every application table has no rows.
func (db *DB) IsEmpty(ctx context.Context) (bool, error) {
	for _, table := range databaseTableNames {
		if emptyDatabaseIgnoredTable(table) {
			continue
		}
		var exists int
		if err := db.conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` LIMIT 1)`).Scan(&exists); err != nil {
			if isMissingSnapshotTable(err) {
				continue
			}
			return false, fmt.Errorf("check database table %s: %w", table, err)
		}
		if exists != 0 {
			return false, nil
		}
	}
	return true, nil
}

func emptyDatabaseIgnoredTable(table string) bool {
	switch table {
	case "app_secrets", "audit_log", "audit_outbox", "dataset_metadata", "server_state", "rate_limits", "rate_limit_counters", "rate_limit_identity_groups", "rate_limit_identity_evictions", "rate_limit_identity_state":
		return true
	default:
		return false
	}
}

// SeedRemoteDatabaseFromSQLite copies an authenticated SQLite snapshot into an empty remote database.
func (db *DB) SeedRemoteDatabaseFromSQLite(ctx context.Context, snapshotPath string) error {
	if !db.IsRemote() {
		return errors.New("remote database seeding requires a remote database connection")
	}
	snapshot, err := sql.Open("sqlite", "file:"+filepath.ToSlash(snapshotPath)+"?mode=ro")
	if err != nil {
		return fmt.Errorf("open SQLite restore snapshot: %w", err)
	}
	defer func() { _ = snapshot.Close() }()

	sourceTables := make(map[string]struct{})
	rows, err := snapshot.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return fmt.Errorf("read SQLite snapshot schema: %w", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return err
		}
		sourceTables[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	return db.conn.Transaction(ctx, 5*time.Minute, func(tx *instrumentedTx) error {
		for _, table := range databaseTableNames {
			if table == "app_secrets" || table == "dataset_metadata" || table == "server_state" {
				continue
			}
			var exists int
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` LIMIT 1)`).Scan(&exists); err != nil {
				if isMissingSnapshotTable(err) {
					continue
				}
				return fmt.Errorf("check remote table %s before seeding: %w", table, err)
			}
			if exists != 0 {
				return errors.New("remote database is not empty; restore seeding was not applied")
			}
		}
		for _, table := range databaseTableNames {
			if table == "app_secrets" || table == "dataset_metadata" || table == "server_state" || table == "security_pgp_key_metadata" {
				continue
			}
			if _, ok := sourceTables[table]; !ok {
				continue
			}
			schema, err := sqliteSnapshotTableSQL(ctx, snapshot, table)
			if err != nil {
				return err
			}
			if schema != "" {
				schema = strings.Replace(schema, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ", 1)
				if _, err := tx.ExecContext(ctx, schema); err != nil {
					return fmt.Errorf("prepare remote seed table %s: %w", table, err)
				}
			}
			columns, err := sqliteSnapshotColumns(ctx, snapshot, table)
			if err != nil {
				return err
			}
			if len(columns) == 0 {
				continue
			}
			quotedColumns := make([]string, len(columns))
			placeholders := make([]string, len(columns))
			for index, column := range columns {
				if !snapshotIdentifier.MatchString(column) {
					return fmt.Errorf("SQLite snapshot contains invalid column name %q", column)
				}
				quotedColumns[index] = `"` + column + `"`
				placeholders[index] = "?"
			}
			selectSQL := `SELECT ` + strings.Join(quotedColumns, ",") + ` FROM "` + table + `"`
			insertSQL := `INSERT INTO "` + table + `" (` + strings.Join(quotedColumns, ",") + `) VALUES (` + strings.Join(placeholders, ",") + `)`
			sourceRows, err := snapshot.QueryContext(ctx, selectSQL)
			if err != nil {
				return fmt.Errorf("read SQLite snapshot table %s: %w", table, err)
			}
			statement, err := tx.Prepare(insertSQL)
			if err != nil {
				_ = sourceRows.Close()
				return fmt.Errorf("prepare remote seed for %s: %w", table, err)
			}
			for sourceRows.Next() {
				values := make([]any, len(columns))
				destinations := make([]any, len(columns))
				for index := range values {
					destinations[index] = &values[index]
				}
				if err := sourceRows.Scan(destinations...); err != nil {
					_ = sourceRows.Close()
					_ = statement.Close()
					return fmt.Errorf("scan SQLite snapshot table %s: %w", table, err)
				}
				if _, err := statement.Exec(values...); err != nil {
					_ = sourceRows.Close()
					_ = statement.Close()
					return fmt.Errorf("seed remote table %s: %w", table, err)
				}
			}
			rowsErr := sourceRows.Err()
			closeErr := sourceRows.Close()
			statementErr := statement.Close()
			if rowsErr != nil || closeErr != nil || statementErr != nil {
				return errors.Join(rowsErr, closeErr, statementErr)
			}
		}
		return nil
	})
}

func sqliteSnapshotTableSQL(ctx context.Context, snapshot *sql.DB, table string) (string, error) {
	if !snapshotIdentifier.MatchString(table) {
		return "", fmt.Errorf("SQLite snapshot contains invalid table name %q", table)
	}
	var schema sql.NullString
	if err := snapshot.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&schema); err != nil {
		return "", fmt.Errorf("read SQLite snapshot table definition %s: %w", table, err)
	}
	return schema.String, nil
}

func isMissingSnapshotTable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func sqliteSnapshotColumns(ctx context.Context, snapshot *sql.DB, table string) ([]string, error) {
	if !snapshotIdentifier.MatchString(table) {
		return nil, fmt.Errorf("SQLite snapshot contains invalid table name %q", table)
	}
	rows, err := snapshot.QueryContext(ctx, `PRAGMA table_info("`+table+`")`)
	if err != nil {
		return nil, fmt.Errorf("inspect SQLite snapshot table %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	var columns []string
	for rows.Next() {
		var ordinal, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&ordinal, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}
