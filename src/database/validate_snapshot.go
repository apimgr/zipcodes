package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ValidateSQLiteSnapshot checks a database image before restore without
// modifying the configured destination. The temporary root must be the
// project-scoped OS temp directory selected by the application.
func ValidateSQLiteSnapshot(ctx context.Context, contents []byte, temporaryRoot string) error {
	if len(contents) == 0 {
		return errors.New("SQLite snapshot is empty")
	}
	if temporaryRoot == "" || !filepath.IsAbs(temporaryRoot) {
		return errors.New("SQLite snapshot validation requires an absolute project temp directory")
	}
	rootInfo, err := os.Stat(temporaryRoot)
	if err != nil {
		return fmt.Errorf("inspect SQLite validation temp directory: %w", err)
	}
	if !rootInfo.IsDir() {
		return errors.New("SQLite validation temp path is not a directory")
	}
	directory, err := os.MkdirTemp(temporaryRoot, "zipcodes-restore-")
	if err != nil {
		return fmt.Errorf("create SQLite validation directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(directory) }()
	filename := filepath.Join(directory, "server.db")
	if err := os.WriteFile(filename, contents, 0o600); err != nil {
		return fmt.Errorf("write SQLite validation snapshot: %w", err)
	}
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		return fmt.Errorf("open SQLite validation snapshot: %w", err)
	}
	var result string
	checkErr := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result)
	closeErr := db.Close()
	if checkErr != nil {
		return fmt.Errorf("check SQLite snapshot integrity: %w", checkErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close SQLite validation snapshot: %w", closeErr)
	}
	if result != "ok" {
		return fmt.Errorf("SQLite snapshot integrity check failed: %s", result)
	}
	return nil
}
