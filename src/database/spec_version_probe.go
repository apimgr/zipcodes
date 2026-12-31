package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// SpecVersionProbe describes a read-only check of an existing application store.
type SpecVersionProbe struct {
	Driver     string
	URL        string
	SQLitePath string
	Token      string
	TLS        RemoteTLSOptions
}

// ReadSpecVersion opens a database without creating schema or changing data.
func ReadSpecVersion(ctx context.Context, probe SpecVersionProbe) (recorded string, storeExists bool, err error) {
	driver := strings.ToLower(strings.TrimSpace(probe.Driver))
	if driver == "" {
		driver = "sqlite"
	}
	var conn *instrumentedSQLDB
	var closeDB func() error
	if driver == "sqlite" {
		path := strings.TrimSpace(probe.URL)
		if path == "" {
			path = strings.TrimSpace(probe.SQLitePath)
		}
		if path == "" || path == ":memory:" {
			return "", false, nil
		}
		if parsed, parseErr := url.Parse(path); parseErr == nil && parsed.Scheme == "file" {
			if parsed.Host != "" && parsed.Host != "localhost" {
				return "", false, fmt.Errorf("SQLite file URL must not name a remote host")
			}
			path = parsed.Path
		}
		info, statErr := os.Stat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			return "", false, nil
		}
		if statErr != nil {
			return "", false, fmt.Errorf("inspect SQLite database for specification reset: %w", statErr)
		}
		if !info.Mode().IsRegular() {
			return "", false, fmt.Errorf("SQLite database path is not a regular file")
		}
		raw, openErr := sql.Open("sqlite", sqliteDSN(path, true)+"&mode=ro")
		if openErr != nil {
			return "", false, fmt.Errorf("open SQLite database read-only for specification reset: %w", openErr)
		}
		conn = &instrumentedSQLDB{DB: raw, writeDB: raw}
		closeDB = raw.Close
	} else {
		var candidate *DB
		var openErr error
		switch driver {
		case "libsql":
			candidate, openErr = OpenRemoteMirrorCandidate(probe.URL, probe.Token, 1, 0, time.Minute, time.Minute)
		case "postgres", "postgresql":
			candidate, openErr = OpenPostgresMirrorCandidateWithTLS(probe.URL, 1, 0, time.Minute, time.Minute, probe.TLS)
		case "mysql", "mariadb":
			candidate, openErr = OpenMySQLMirrorCandidateWithTLS(probe.URL, 1, 0, time.Minute, time.Minute, probe.TLS)
		case "mssql", "sqlserver":
			candidate, openErr = OpenMSSQLMirrorCandidateWithTLS(probe.URL, 1, 0, time.Minute, time.Minute, probe.TLS)
		default:
			return "", false, fmt.Errorf("unsupported database driver %q for specification reset preflight", driver)
		}
		if openErr != nil {
			return "", false, openErr
		}
		conn = candidate.conn
		closeDB = candidate.Close
	}
	defer func() {
		if closeErr := closeDB(); closeErr != nil && err == nil {
			err = fmt.Errorf("close specification reset preflight database: %w", closeErr)
		}
	}()
	if err := conn.PingContext(ctx); err != nil {
		return "", false, fmt.Errorf("connect to database for specification reset preflight: %w", err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded); err == nil {
		return recorded, true, nil
	} else if err != sql.ErrNoRows && !missingSchemaTable(err) {
		return "", false, fmt.Errorf("read database specification version: %w", err)
	} else if err == sql.ErrNoRows {
		return "", true, nil
	}
	for _, table := range databaseTableNames {
		var value int
		probeErr := conn.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE 1=0`).Scan(&value)
		if probeErr == nil || probeErr == sql.ErrNoRows {
			return "", true, nil
		}
		if missingSchemaTable(probeErr) {
			continue
		}
		return "", false, fmt.Errorf("inspect application table %s for specification reset: %w", table, probeErr)
	}
	return "", false, nil
}

// ResetApplicationTables drops only this application's tables, in reverse
// dependency order, without creating replacement schema.
func ResetApplicationTables(ctx context.Context, probe SpecVersionProbe) (err error) {
	driver := strings.ToLower(strings.TrimSpace(probe.Driver))
	if driver == "" {
		driver = "sqlite"
	}
	var conn *instrumentedSQLDB
	var closeDB func() error
	if driver == "sqlite" {
		path := strings.TrimSpace(probe.URL)
		if path == "" {
			path = strings.TrimSpace(probe.SQLitePath)
		}
		if path == "" || path == ":memory:" {
			return nil
		}
		if parsed, parseErr := url.Parse(path); parseErr == nil && parsed.Scheme == "file" {
			if parsed.Host != "" && parsed.Host != "localhost" {
				return fmt.Errorf("SQLite file URL must not name a remote host")
			}
			path = parsed.Path
		}
		info, statErr := os.Stat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		if statErr != nil {
			return fmt.Errorf("inspect SQLite database for reset: %w", statErr)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("SQLite database path is not a regular file")
		}
		raw, openErr := sql.Open("sqlite", sqliteDSN(path, false))
		if openErr != nil {
			return fmt.Errorf("open SQLite database for reset: %w", openErr)
		}
		raw.SetMaxOpenConns(1)
		conn = &instrumentedSQLDB{DB: raw, writeDB: raw}
		closeDB = raw.Close
	} else {
		var candidate *DB
		var openErr error
		switch driver {
		case "libsql":
			candidate, openErr = OpenRemoteMirrorCandidate(probe.URL, probe.Token, 1, 0, time.Minute, time.Minute)
		case "postgres", "postgresql":
			candidate, openErr = OpenPostgresMirrorCandidateWithTLS(probe.URL, 1, 0, time.Minute, time.Minute, probe.TLS)
		case "mysql", "mariadb":
			candidate, openErr = OpenMySQLMirrorCandidateWithTLS(probe.URL, 1, 0, time.Minute, time.Minute, probe.TLS)
		case "mssql", "sqlserver":
			candidate, openErr = OpenMSSQLMirrorCandidateWithTLS(probe.URL, 1, 0, time.Minute, time.Minute, probe.TLS)
		default:
			return fmt.Errorf("unsupported database driver %q for reset", driver)
		}
		if openErr != nil {
			return openErr
		}
		conn = candidate.conn
		closeDB = candidate.Close
	}
	defer func() {
		if closeErr := closeDB(); closeErr != nil && err == nil {
			err = fmt.Errorf("close database after reset: %w", closeErr)
		}
	}()
	if err := conn.PingContext(ctx); err != nil {
		return fmt.Errorf("connect to database for reset: %w", err)
	}
	foreignKeysDisabled := false
	if driver == "sqlite" {
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			return fmt.Errorf("disable SQLite foreign keys for reset: %w", err)
		}
		foreignKeysDisabled = true
		defer func() {
			if foreignKeysDisabled {
				_, _ = conn.ExecContext(context.Background(), `PRAGMA foreign_keys=ON`)
			}
		}()
	}
	for index := len(databaseTableNames) - 1; index >= 0; index-- {
		table := databaseTableNames[index]
		if _, dropErr := conn.ExecContext(ctx, `DROP TABLE IF EXISTS `+table); dropErr != nil {
			return fmt.Errorf("reset application database table %s: %w", table, dropErr)
		}
	}
	if foreignKeysDisabled {
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
			return fmt.Errorf("restore SQLite foreign keys after reset: %w", err)
		}
		foreignKeysDisabled = false
	}
	return nil
}
