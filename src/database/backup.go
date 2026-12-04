package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SnapshotTo writes a transactionally consistent SQLite snapshot to a new file.
// The destination must be absolute and must not already exist.
func (db *DB) SnapshotTo(ctx context.Context, destination string) error {
	if db == nil || db.conn == nil {
		return errors.New("database is not initialized")
	}
	if db.conn.remote {
		return errors.New("remote libSQL databases are backed up by their provider and are not included in local snapshots")
	}
	return snapshotSQLiteDatabase(ctx, db.conn.writeDB, destination)
}

func snapshotSQLiteDatabase(ctx context.Context, source *sql.DB, destination string) error {
	if source == nil {
		return errors.New("SQLite database handle is required for a snapshot")
	}
	if destination == "" || !filepath.IsAbs(destination) || filepath.Clean(destination) != destination {
		return errors.New("database snapshot destination must be a clean absolute path")
	}
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("database snapshot destination already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect database snapshot destination: %w", err)
	}
	parent := filepath.Dir(destination)
	info, err := os.Stat(parent)
	if err != nil {
		return fmt.Errorf("inspect database snapshot directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("database snapshot parent is not a directory")
	}
	quoted := strings.ReplaceAll(destination, "'", "''")
	if _, err := source.ExecContext(ctx, "VACUUM INTO '"+quoted+"'"); err != nil {
		return fmt.Errorf("create SQLite snapshot: %w", err)
	}
	if err := os.Chmod(destination, 0o600); err != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("secure SQLite snapshot: %w", err)
	}
	snapshot, err := sql.Open("sqlite", destination)
	if err != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("open SQLite snapshot for integrity check: %w", err)
	}
	var integrity string
	checkErr := snapshot.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity)
	closeErr := snapshot.Close()
	if checkErr != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("check SQLite snapshot integrity: %w", checkErr)
	}
	if closeErr != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("close SQLite snapshot: %w", closeErr)
	}
	if integrity != "ok" {
		_ = os.Remove(destination)
		return fmt.Errorf("SQLite snapshot integrity check failed: %s", integrity)
	}
	return nil
}
