package database

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const templateVersionMetadataKey = "server.template_version"

func (db *DB) resetDatabaseForTemplateVersion(required string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var recorded string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM dataset_metadata WHERE key=?`, templateVersionMetadataKey).Scan(&recorded)
	if err == nil && validTemplateVersion(recorded) && recorded >= required {
		return nil
	}
	if err != nil && err != sql.ErrNoRows && !missingSchemaTable(err) {
		return fmt.Errorf("read database template version before schema initialization: %w", err)
	}
	existing := err == nil || err == sql.ErrNoRows || db.databaseExisted
	if missingSchemaTable(err) {
		for _, table := range databaseTableNames {
			if table == "dataset_metadata" {
				continue
			}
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
	if recorded == "" {
		recorded = "missing"
	}
	foreignKeysDisabled := false
	if !db.conn.remote {
		if _, err := db.conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			return fmt.Errorf("disable SQLite foreign keys for template reset: %w", err)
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
			return fmt.Errorf("restore SQLite foreign keys after template reset: %w", err)
		}
		foreignKeysDisabled = false
	}
	db.templateReset = true
	db.templateResetRecorded = recorded
	return nil
}

func validTemplateVersion(value string) bool {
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

func (db *DB) recordTemplateVersionIfMissing(required string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var recorded string
	err := db.conn.QueryRowContext(ctx, `SELECT value FROM dataset_metadata WHERE key=?`, templateVersionMetadataKey).Scan(&recorded)
	if err == nil {
		if validTemplateVersion(recorded) && recorded >= required {
			return nil
		}
		return fmt.Errorf("database template version %q changed during schema initialization", recorded)
	}
	if err != sql.ErrNoRows {
		return fmt.Errorf("read database template version after schema initialization: %w", err)
	}
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO dataset_metadata(key,value) VALUES(?,?)`, templateVersionMetadataKey, required); err != nil {
		return fmt.Errorf("record database template version: %w", err)
	}
	return nil
}

func (db *DB) EnsureTemplateVersion(required string, forceReset ...bool) (string, bool, error) {
	if len(required) != 12 {
		return "", false, fmt.Errorf("invalid required template version")
	}
	if _, err := strconv.ParseUint(required, 10, 64); err != nil {
		return "", false, fmt.Errorf("invalid required template version: %w", err)
	}
	if db.templateReset {
		recorded := db.templateResetRecorded
		db.templateReset = false
		return recorded, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	forced := len(forceReset) > 0 && forceReset[0]
	var recorded string
	reset := false
	err := db.conn.Transaction(ctx, 30*time.Second, func(tx *instrumentedTx) error {
		err := tx.QueryRowContext(ctx, `SELECT value FROM dataset_metadata WHERE key=?`, templateVersionMetadataKey).Scan(&recorded)
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("read database template version: %w", err)
		}
		if !forced && err == nil && len(recorded) == len(required) {
			if _, parseErr := strconv.ParseUint(recorded, 10, 64); parseErr == nil && recorded >= required {
				return nil
			}
		}
		reset = true
		for index := len(databaseTableNames) - 1; index >= 0; index-- {
			table := databaseTableNames[index]
			if table == "dataset_metadata" {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
				if isMissingSnapshotTable(err) {
					continue
				}
				return fmt.Errorf("reset database table %s: %w", table, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM dataset_metadata`); err != nil {
			return fmt.Errorf("reset database template metadata: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_identity_state(id, eviction_watermark, identity_count) VALUES(1, 0, 0) ON CONFLICT(id) DO NOTHING`); err != nil {
			return fmt.Errorf("restore rate-limit identity state after template reset: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO dataset_metadata(key,value) VALUES(?,?)`, templateVersionMetadataKey, required); err != nil {
			return fmt.Errorf("record database template version: %w", err)
		}
		return nil
	})
	if err != nil {
		return recorded, false, err
	}
	return recorded, reset, nil
}
