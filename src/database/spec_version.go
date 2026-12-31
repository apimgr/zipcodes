package database

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type specMigration struct {
	Version string
	Apply   func(context.Context, *DB) error
}

var specMigrations = []specMigration{}

func runSpecMigrations(ctx context.Context, db *DB, steps []specMigration) error {
	if len(steps) == 0 {
		return nil
	}
	var recorded string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("read specification version before migrations: %w", err)
	}
	for _, step := range steps {
		if !validSpecVersion(step.Version) || step.Apply == nil {
			return fmt.Errorf("invalid specification migration step")
		}
		if validSpecVersion(recorded) && step.Version <= recorded {
			continue
		}
		if err := step.Apply(ctx, db); err != nil {
			return fmt.Errorf("apply specification migration %s: %w", step.Version, err)
		}
		result, err := db.conn.ExecContext(ctx, `UPDATE server_state SET value=?,updated_at=? WHERE key=?`, step.Version, time.Now().UTC().Format(time.RFC3339), specVersionMetadataKey)
		if err != nil {
			return fmt.Errorf("record specification migration %s: %w", step.Version, err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("verify specification migration record %s: %w", step.Version, err)
		}
		if rows == 0 {
			if _, err := db.conn.ExecContext(ctx, `INSERT INTO server_state(key,value,updated_at) VALUES(?,?,?)`, specVersionMetadataKey, step.Version, time.Now().UTC().Format(time.RFC3339)); err != nil {
				return fmt.Errorf("record specification migration %s: %w", step.Version, err)
			}
		}
		recorded = step.Version
	}
	return nil
}

const specVersionMetadataKey = "server.spec_version"

func (db *DB) resetDatabaseForSpecVersion(required string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var recorded string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded)
	if err == nil && validSpecVersion(recorded) && recorded >= required {
		db.templateStoreExisted = true
		return nil
	}
	if err != nil && err != sql.ErrNoRows && !missingSchemaTable(err) {
		return fmt.Errorf("read database specification version before schema initialization: %w", err)
	}
	existing := err == nil || err == sql.ErrNoRows || db.databaseExisted
	if missingSchemaTable(err) {
		for _, table := range databaseTableNames {
			var tableRows int
			probeErr := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&tableRows)
			if probeErr == nil {
				existing = true
				break
			}
			if !missingSchemaTable(probeErr) {
				return fmt.Errorf("inspect database table %s before schema initialization: %w", table, probeErr)
			}
		}
	}
	if !existing {
		return nil
	}
	db.templateStoreExisted = true
	if recorded == "" {
		recorded = "missing"
	}
	foreignKeysDisabled := false
	if !db.conn.remote {
		if _, err := db.conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			return fmt.Errorf("disable SQLite foreign keys for specification reset: %w", err)
		}
		foreignKeysDisabled = true
	}
	defer func() {
		if foreignKeysDisabled {
			_, _ = db.conn.ExecContext(context.Background(), `PRAGMA foreign_keys=ON`)
		}
	}()
	for index := len(databaseTableNames) - 1; index >= 0; index-- {
		table := databaseTableNames[index]
		if _, dropErr := db.conn.ExecContext(ctx, `DROP TABLE IF EXISTS `+table); dropErr != nil {
			return fmt.Errorf("reset outdated database table %s: %w", table, dropErr)
		}
	}
	if foreignKeysDisabled {
		if _, err := db.conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
			return fmt.Errorf("restore SQLite foreign keys after specification reset: %w", err)
		}
		foreignKeysDisabled = false
	}
	db.templateReset = true
	db.templateResetDone = true
	db.templateResetRecorded = recorded
	return nil
}

// SpecResetState reports the pre-schema store state without consuming it.
func (db *DB) SpecResetState() (recorded string, reset, storeExisted bool) {
	if db == nil {
		return "", false, false
	}
	return db.templateResetRecorded, db.templateResetDone, db.templateStoreExisted
}

func validSpecVersion(value string) bool {
	if len(value) != 12 {
		return false
	}
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}

func missingSchemaTable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "no such table") || strings.Contains(message, "does not exist") || strings.Contains(message, "doesn't exist") || strings.Contains(message, "invalid object name")
}

func (db *DB) recordSpecVersionIfMissing(required string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var recorded string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded)
	if err == nil {
		if validSpecVersion(recorded) && recorded >= required {
			return nil
		}
		if !db.templateReset {
			return nil
		}
		return fmt.Errorf("database specification version %q changed during schema initialization", recorded)
	}
	if err != sql.ErrNoRows {
		return fmt.Errorf("read database specification version after schema initialization: %w", err)
	}
	if db.databaseExisted && !db.templateReset {
		return nil
	}
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO server_state(key,value,updated_at) VALUES(?,?,?)`, specVersionMetadataKey, required, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("record database specification version: %w", err)
	}
	return nil
}

func (db *DB) EnsureSpecVersion(required string) (string, bool, error) {
	if len(required) != 12 {
		return "", false, fmt.Errorf("invalid required specification version")
	}
	if _, err := strconv.ParseUint(required, 10, 64); err != nil {
		return "", false, fmt.Errorf("invalid required specification version: %w", err)
	}
	if db.templateReset {
		recorded := db.templateResetRecorded
		db.templateReset = false
		return recorded, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var recorded string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded)
	if err != nil && err != sql.ErrNoRows && !missingSchemaTable(err) {
		return recorded, false, err
	}
	return recorded, false, nil
}
