package database

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/security"
)

type cacheStatement struct {
	query string
	args  []any
}

var cacheQueryTablePattern = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+[\x22\x60\[]?(?:srv_)?([a-z_][a-z0-9_]*)`)

var cacheWriteTablePattern = regexp.MustCompile(`(?i)^\s*(?:INSERT\s+(?:OR\s+[A-Z]+\s+)?INTO|REPLACE\s+INTO|UPDATE|DELETE\s+FROM)\s+[\x22\x60\[]?(?:srv_)?([a-z_][a-z0-9_]*)`)

var uncachedRemoteTables = map[string]struct{}{
	"rate_limit_counters": {},
	"rate_limits":         {},
}

func cloneSQLArgs(args []any) []any {
	clone := make([]any, len(args))
	for index, argument := range args {
		if blob, ok := argument.([]byte); ok {
			clone[index] = append([]byte(nil), blob...)
		} else {
			clone[index] = argument
		}
	}
	return clone
}

func encryptMirrorSecret(key []byte, value string) (string, error) {
	if strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	ciphertext, err := security.EncryptAESGCM(key, []byte(value))
	if err != nil {
		return "", err
	}
	return "enc:v1:" + base64.StdEncoding.EncodeToString(ciphertext), nil
}

func decryptMirrorSecret(key []byte, value string) (string, error) {
	if !strings.HasPrefix(value, "enc:v1:") {
		return "", errors.New("mirrored application secret is not encrypted")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "enc:v1:"))
	if err != nil {
		return "", errors.New("mirrored application secret encoding is invalid")
	}
	plaintext, err := security.DecryptAESGCM(key, ciphertext)
	if err != nil {
		return "", errors.New("mirrored application secret could not be decrypted")
	}
	return string(plaintext), nil
}

func mirrorDirtyMarker(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return false, errors.New("database mirror dirty marker is not a private regular file")
	}
	return true, nil
}

func writeMirrorDirtyMarker(path string) error {
	if path == "" {
		return nil
	}
	if dirty, err := mirrorDirtyMarker(path); err != nil {
		return err
	} else if dirty {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if err := file.Chmod(0o600); err != nil {
			return errors.Join(err, file.Close())
		}
		if _, err := file.WriteString("dirty\n"); err != nil {
			return errors.Join(err, file.Close())
		}
		return errors.Join(file.Sync(), file.Close())
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString("dirty\n"); err != nil {
		return errors.Join(err, file.Close(), os.Remove(path))
	}
	return errors.Join(file.Sync(), file.Close())
}

func clearMirrorDirtyMarker(path string) error {
	if path == "" {
		return nil
	}
	if dirty, err := mirrorDirtyMarker(path); err != nil {
		return err
	} else if !dirty {
		return nil
	}
	return os.Remove(path)
}

// ConfigureSQLiteCache enables a separate local SQLite read replica for a remote database.
func (db *DB) ConfigureSQLiteCache(path string, syncInterval, maxAge time.Duration, encryptionKey []byte, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration, templateReset ...bool) error {
	if db == nil || db.conn == nil || !db.conn.remote {
		return errors.New("SQLite read cache requires a remote database")
	}
	if path == "" || !filepath.IsAbs(path) || syncInterval <= 0 || maxAge <= 0 || len(encryptionKey) != 32 {
		return errors.New("SQLite read cache requires an absolute path, positive durations and a 32-byte encryption key")
	}
	if err := validateDatabaseFilesystem(path); err != nil {
		return err
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create database cache directory: %w", err)
	}
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return fmt.Errorf("inspect database cache directory: %w", err)
	}
	if parentInfo.Mode().Perm()&0o077 != 0 {
		return errors.New("database cache directory must be accessible only to its owner")
	}
	previousInfo, statErr := os.Lstat(path)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("inspect database cache: %w", statErr)
	}
	if previousInfo != nil && !previousInfo.Mode().IsRegular() {
		return errors.New("database cache path must be a regular file, not a symlink or special file")
	}
	if maxOpen <= 0 {
		maxOpen = 25
	}
	if maxIdle < 0 || maxIdle > maxOpen {
		maxIdle = min(5, maxOpen)
	}
	cacheWriteDB, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		return fmt.Errorf("open SQLite database cache writer: %w", err)
	}
	cacheWriteDB.SetMaxOpenConns(1)
	cacheWriteDB.SetMaxIdleConns(1)
	cacheWriteDB.SetConnMaxLifetime(0)
	cacheDB, err := sql.Open("sqlite", sqliteDSN(path, true))
	if err != nil {
		_ = cacheWriteDB.Close()
		return fmt.Errorf("open SQLite database cache reader: %w", err)
	}
	cacheDB.SetMaxOpenConns(maxOpen)
	cacheDB.SetMaxIdleConns(maxIdle)
	cacheDB.SetConnMaxLifetime(maxLifetime)
	cacheDB.SetConnMaxIdleTime(maxIdleTime)
	closeCache := func() {
		_ = cacheDB.Close()
		_ = cacheWriteDB.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cacheDB.PingContext(ctx); err != nil {
		closeCache()
		return fmt.Errorf("connect to SQLite database cache reader: %w", err)
	}
	if err := cacheWriteDB.PingContext(ctx); err != nil {
		closeCache()
		return fmt.Errorf("connect to SQLite database cache writer: %w", err)
	}
	var journal string
	if err := cacheWriteDB.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil || !strings.EqualFold(journal, "wal") {
		closeCache()
		if err != nil {
			return fmt.Errorf("enable WAL for SQLite database cache: %w", err)
		}
		return fmt.Errorf("SQLite database cache %s refused WAL mode (got %q); local disk is required", path, journal)
	}
	if _, err := cacheWriteDB.ExecContext(ctx, "PRAGMA synchronous=NORMAL"); err != nil {
		closeCache()
		return fmt.Errorf("set SQLite database cache synchronous mode: %w", err)
	}
	cacheSchema := &DB{conn: &instrumentedSQLDB{DB: cacheDB, writeDB: cacheWriteDB}}
	if err := cacheSchema.createSchemaWithReset(resetRequested(templateReset)); err != nil {
		closeCache()
		return fmt.Errorf("initialize SQLite database cache schema: %w", err)
	}
	if cacheSchema.templateReset {
		for _, table := range []string{"mirror_journal", "mirror_control"} {
			if _, err := cacheWriteDB.ExecContext(ctx, `DROP TABLE IF EXISTS `+table); err != nil {
				closeCache()
				return fmt.Errorf("reset local mirror table %s: %w", table, err)
			}
		}
	}
	if _, err := cacheSchema.conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS cache_meta (table_name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL, watermark TEXT NOT NULL DEFAULT '')`); err != nil {
		closeCache()
		return fmt.Errorf("initialize SQLite cache metadata: %w", err)
	}
	cacheConnection := &instrumentedSQLDB{DB: cacheDB, writeDB: cacheWriteDB, cacheDB: cacheDB, cacheWriteDB: cacheWriteDB, cacheEncryptionKey: append([]byte(nil), encryptionKey...)}
	cacheConnection.mirrorConflictAudit = func(_ context.Context, table, rowKey string, localUpdatedAt, remoteUpdatedAt any) error {
		return appendMirrorAuditEvent("db.sync_conflict", "database_row", table+":"+rowKey, map[string]any{
			"table": table, "row_key": rowKey, "local_updated_at": localUpdatedAt, "remote_updated_at": remoteUpdatedAt,
		}, false)
	}
	cacheConnection.mirrorRecoveredAudit = func(auditCtx context.Context, conflicts int64) error {
		details, err := mirrorRecoveryAuditDetails(auditCtx, cacheWriteDB, conflicts)
		if err != nil {
			return err
		}
		return appendMirrorAuditEvent("db.recovered", "database", "remote", details, true)
	}
	cacheConnection.mirrorDegradedAudit = func(_ context.Context) error {
		return appendMirrorAuditEvent("db.degraded", "database", "remote", map[string]any{"mode": "sqlite_mirror"}, false)
	}
	if err := cacheConnection.initializeMirrorJournal(ctx); err != nil {
		closeCache()
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		closeCache()
		return fmt.Errorf("secure SQLite database cache: %w", err)
	}
	connection := db.conn
	connection.mirrorConflictAudit = cacheConnection.mirrorConflictAudit
	connection.mirrorRecoveredAudit = cacheConnection.mirrorRecoveredAudit
	connection.mirrorDegradedAudit = cacheConnection.mirrorDegradedAudit
	connection.cacheDB = cacheDB
	connection.cacheWriteDB = cacheWriteDB
	connection.cacheEncryptionKey = append([]byte(nil), encryptionKey...)
	connection.cachePath = path
	connection.cacheDirtyMarkerPath = path + ".dirty"
	connection.cacheMaxAge = maxAge
	connection.cacheSyncInterval = syncInterval
	var latest sql.NullInt64
	if err := cacheDB.QueryRowContext(ctx, `SELECT MAX(synced_at) FROM cache_meta`).Scan(&latest); err != nil {
		connection.cacheDB = nil
		connection.cacheWriteDB = nil
		connection.cachePath = ""
		closeCache()
		return fmt.Errorf("read SQLite cache metadata: %w", err)
	}
	if latest.Valid {
		connection.cacheSyncedAt = time.Unix(0, latest.Int64).UTC()
	}
	if err := connection.loadMirrorState(ctx); err != nil {
		connection.cacheDB = nil
		connection.cacheWriteDB = nil
		connection.cachePath = ""
		closeCache()
		return fmt.Errorf("read SQLite mirror state: %w", err)
	}
	initialCtx, initialCancel := context.WithTimeout(context.Background(), max(syncInterval, 30*time.Second))
	err = connection.syncCache(initialCtx)
	initialCancel()
	if err != nil && connection.cacheDirty {
		connection.cacheDB = nil
		connection.cacheWriteDB = nil
		connection.cachePath = ""
		connection.cacheSyncedAt = time.Time{}
		closeCache()
		return fmt.Errorf("initial remote database synchronization failed while the local mirror is dirty: %w", err)
	}
	if err != nil && connection.cacheSyncedAt.IsZero() {
		connection.cacheDB = nil
		connection.cacheWriteDB = nil
		connection.cachePath = ""
		connection.cacheSyncedAt = time.Time{}
		closeCache()
		return fmt.Errorf("initial remote database cache synchronization failed: %w", err)
	}
	if err != nil && !connection.degraded {
		if !isDatabaseConnectionError(err) {
			connection.cacheDB = nil
			connection.cacheWriteDB = nil
			connection.cachePath = ""
			closeCache()
			return fmt.Errorf("initial remote database cache synchronization failed: %w", err)
		}
		connection.markDegradedWithCause(err)
	}
	if connection.degraded {
		if _, synced := connection.cacheTableSyncedAt(context.Background(), "app_secrets"); !synced {
			connection.cacheDB = nil
			connection.cacheWriteDB = nil
			connection.cachePath = ""
			closeCache()
			return errors.New("degraded startup requires a previously synchronized encrypted app_secrets mirror")
		}
	}
	connection.cacheStop = make(chan struct{})
	connection.cacheDone = make(chan struct{})
	connection.cacheSyncRequest = make(chan struct{}, 1)
	go connection.runCacheSync()
	return nil
}

func appendMirrorAuditEvent(event, targetType, targetID string, details map[string]any, success bool) error {
	_, err := logging.AuditWithID(logging.AuditEvent{
		Event: event, Category: "database", ActorType: "system", TargetType: targetType,
		TargetID: targetID, Details: details, Source: "database", Success: success,
	})
	if errors.Is(err, logging.ErrAuditFiltered) {
		return nil
	}
	return err
}

func mirrorRecoveryAuditDetails(ctx context.Context, mirror *sql.DB, conflicts int64) (map[string]any, error) {
	var replayed int64
	var degradedSince string
	if err := mirror.QueryRowContext(ctx, `SELECT replayed_count,degraded_since FROM mirror_control WHERE id=1`).Scan(&replayed, &degradedSince); err != nil {
		return nil, fmt.Errorf("read mirror recovery audit details: %w", err)
	}
	duration := time.Duration(0)
	if since, err := time.Parse(time.RFC3339Nano, degradedSince); err == nil && !since.IsZero() {
		duration = time.Since(since)
	}
	return map[string]any{
		"duration":  duration.Round(time.Second).String(),
		"replayed":  replayed,
		"conflicts": conflicts,
	}, nil
}

func (db *instrumentedSQLDB) runCacheSync() {
	defer close(db.cacheDone)
	ticker := time.NewTicker(db.cacheSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-db.cacheStop:
			return
		case <-ticker.C:
		case <-db.cacheSyncRequest:
		}
		ctx, cancel := context.WithTimeout(context.Background(), max(db.cacheSyncInterval, 30*time.Second))
		err := db.syncCache(ctx)
		cancel()
		if err != nil {
			log.Print("WARN database cache synchronization failed; cached reads are bypassed until synchronization succeeds")
		}
	}
}

func (db *instrumentedSQLDB) requestCacheSync() {
	if db.cacheSyncRequest == nil {
		return
	}
	select {
	case db.cacheSyncRequest <- struct{}{}:
	default:
	}
}

func (db *instrumentedSQLDB) markCacheDirty() {
	if db.cacheDB == nil {
		return
	}
	db.cacheMu.Lock()
	db.cacheDirty = true
	db.cacheDirtyGeneration++
	markerErr := writeMirrorDirtyMarker(db.cacheDirtyMarkerPath)
	cacheWriteDB := db.cacheWriteDB
	db.cacheMu.Unlock()
	var dirtyStateErr error
	if cacheWriteDB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := cacheWriteDB.ExecContext(ctx, `UPDATE mirror_control SET dirty=1 WHERE id=1`)
		cancel()
		if err != nil {
			dirtyStateErr = fmt.Errorf("persist database mirror dirty state: %w", err)
		}
	}
	if markerErr != nil {
		log.Print("ERROR could not persist database mirror dirty marker; cached reads remain disabled until synchronization succeeds")
	}
	if dirtyStateErr != nil {
		log.Print("ERROR could not persist database mirror dirty state; cached reads remain disabled until synchronization succeeds")
	}
	if markerErr != nil && dirtyStateErr != nil {
		db.reportRuntimeFailure(errors.Join(
			errors.New("database mirror dirty state could not be persisted to either durable marker"),
			fmt.Errorf("persist database mirror dirty marker: %w", markerErr),
			dirtyStateErr,
		))
	}
	db.requestCacheSync()
}

func (db *instrumentedSQLDB) syncCache(ctx context.Context) error {
	if db.cacheDB == nil || db.cacheWriteDB == nil {
		return nil
	}
	db.cacheSyncMu.Lock()
	defer db.cacheSyncMu.Unlock()
	db.cacheMu.RLock()
	forceFullSync := db.cacheDirty
	dirtyGeneration := db.cacheDirtyGeneration
	db.cacheMu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	degraded, pending, err := db.mirrorControl(ctx)
	if err != nil {
		return err
	}
	if pending > 0 {
		if !degraded {
			return fmt.Errorf("local mirror has %d pending journal entries; synchronization is paused until replay", pending)
		}
		if err := db.PingContext(ctx); err != nil {
			return fmt.Errorf("remote database is not ready for mirror journal replay: %w", err)
		}
		if err := db.replayMirrorJournal(ctx); err != nil {
			return err
		}
		_, pending, err = db.mirrorControl(ctx)
		if err != nil {
			return err
		}
		if pending > 0 {
			return fmt.Errorf("local mirror has %d pending journal entries after replay", pending)
		}
	}
	if !degraded {
		if err := db.PingContext(ctx); err != nil {
			return remoteConnectionFailure{cause: err, message: "remote database mirror sync ping failed", connection: isDatabaseConnectionError(err) || errors.Is(err, context.DeadlineExceeded)}
		}
	}
	if degraded {
		return db.reconcileDegradedMirror(ctx)
	}
	cacheSchema := &DB{conn: &instrumentedSQLDB{DB: db.cacheDB, writeDB: db.cacheWriteDB}}
	if err := cacheSchema.createSchema(); err != nil {
		return err
	}
	syncCtx, syncCancel := context.WithTimeout(ctx, bulkDatabaseOperationTimeout)
	defer syncCancel()
	tables, err := db.ensureRemoteCacheSchema(syncCtx)
	if err != nil {
		return err
	}
	txCtx, cancel := context.WithTimeout(syncCtx, bulkDatabaseOperationTimeout)
	defer cancel()
	transaction, err := db.cacheWriteDB.BeginTx(txCtx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = transaction.Rollback()
		}
	}()
	if err := ensureMirrorJournalTriggers(txCtx, transaction, tables); err != nil {
		return err
	}
	for _, table := range tables {
		var previousWatermark sql.NullString
		metadataErr := transaction.QueryRowContext(txCtx, `SELECT watermark FROM cache_meta WHERE table_name=?`, table).Scan(&previousWatermark)
		if metadataErr != nil && !errors.Is(metadataErr, sql.ErrNoRows) {
			return fmt.Errorf("read cache watermark for %s: %w", table, metadataErr)
		}
		watermarkForSync := previousWatermark.String
		if forceFullSync {
			watermarkForSync = ""
		}
		if err := db.syncCacheTable(txCtx, transaction, table, watermarkForSync); err != nil {
			return fmt.Errorf("synchronize cache table %s: %w", table, err)
		}
		watermark, err := cacheTableWatermark(txCtx, transaction, table)
		if err != nil {
			return fmt.Errorf("read cache watermark for %s: %w", table, err)
		}
		if _, err := transaction.ExecContext(txCtx, `INSERT INTO cache_meta(table_name, synced_at, watermark) VALUES(?, ?, ?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at, watermark=excluded.watermark`, table, time.Now().UTC().UnixNano(), watermark); err != nil {
			return fmt.Errorf("write cache metadata for %s: %w", table, err)
		}
	}
	if _, err := transaction.ExecContext(txCtx, `UPDATE mirror_control SET dirty=0 WHERE id=1`); err != nil {
		return fmt.Errorf("clear database mirror dirty state: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return err
	}
	committed = true
	db.cacheMu.Lock()
	if db.cacheDirtyGeneration != dirtyGeneration {
		db.cacheDirty = true
		db.cacheMu.Unlock()
		_, dirtyErr := db.cacheWriteDB.ExecContext(ctx, `UPDATE mirror_control SET dirty=1 WHERE id=1`)
		if dirtyErr != nil {
			log.Print("ERROR could not persist database mirror dirty state after a concurrent write; cached reads remain disabled until synchronization succeeds")
			db.reportRuntimeFailure(dirtyErr)
		}
		db.requestCacheSync()
		return ErrDatabaseSync
	}
	if err := clearMirrorDirtyMarker(db.cacheDirtyMarkerPath); err != nil {
		db.cacheDirty = true
		db.cacheMu.Unlock()
		return fmt.Errorf("clear database mirror dirty marker after synchronization: %w", err)
	}
	db.cacheDirty = false
	db.cacheSyncedAt = time.Now()
	db.cacheMu.Unlock()
	return nil
}

func (db *instrumentedSQLDB) reconcileDegradedMirror(ctx context.Context) error {
	db.cacheMu.Lock()
	if db.syncing {
		db.cacheMu.Unlock()
		return ErrDatabaseSync
	}
	db.syncing = true
	dirtyGeneration := db.cacheDirtyGeneration
	db.cacheMu.Unlock()
	defer func() {
		db.cacheMu.Lock()
		db.syncing = false
		db.cacheMu.Unlock()
	}()
	db.writeMu.Lock()
	defer db.writeMu.Unlock()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("remote database is not ready for full mirror reconciliation: %w", err)
	}
	degraded, pending, err := db.mirrorControl(ctx)
	if err != nil {
		return err
	}
	if !degraded {
		return nil
	}
	if pending > 0 {
		if err := db.replayMirrorJournal(ctx); err != nil {
			return fmt.Errorf("replay mirror journal before full reconciliation: %w", err)
		}
		_, pending, err = db.mirrorControl(ctx)
		if err != nil {
			return err
		}
		if pending > 0 {
			return fmt.Errorf("database remains degraded: mirror journal still has %d entries", pending)
		}
	}
	cacheSchema := &DB{conn: &instrumentedSQLDB{DB: db.cacheDB, writeDB: db.cacheWriteDB}}
	if err := cacheSchema.createSchema(); err != nil {
		return fmt.Errorf("initialize local schema before full reconciliation: %w", err)
	}
	syncCtx, cancel := context.WithTimeout(ctx, bulkDatabaseOperationTimeout)
	defer cancel()
	tables, err := db.ensureRemoteCacheSchema(syncCtx)
	if err != nil {
		return fmt.Errorf("read remote schema for full reconciliation: %w", err)
	}
	if _, err := db.cacheWriteDB.ExecContext(syncCtx, `UPDATE mirror_control SET reconciling=1 WHERE id=1`); err != nil {
		return fmt.Errorf("start full mirror reconciliation: %w", err)
	}
	reconciliationCommitted := false
	defer func() {
		if !reconciliationCommitted {
			_, _ = db.cacheWriteDB.ExecContext(context.Background(), `UPDATE mirror_control SET reconciling=0 WHERE id=1`)
		}
	}()
	for _, table := range tables {
		txCtx, txCancel := context.WithTimeout(syncCtx, bulkDatabaseOperationTimeout)
		transaction, err := db.cacheWriteDB.BeginTx(txCtx, nil)
		if err != nil {
			txCancel()
			return fmt.Errorf("begin full reconciliation for %s: %w", table, err)
		}
		if err := ensureMirrorJournalTriggers(txCtx, transaction, []string{table}); err != nil {
			_ = transaction.Rollback()
			txCancel()
			return fmt.Errorf("prepare mirror journal for %s: %w", table, err)
		}
		if err := db.syncCacheTable(txCtx, transaction, table, ""); err != nil {
			_ = transaction.Rollback()
			txCancel()
			return fmt.Errorf("full reconciliation failed for %s: %w", table, err)
		}
		watermark, err := cacheTableWatermark(txCtx, transaction, table)
		if err != nil {
			_ = transaction.Rollback()
			txCancel()
			return fmt.Errorf("read full reconciliation watermark for %s: %w", table, err)
		}
		if _, err := transaction.ExecContext(txCtx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES(?,?,?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at,watermark=excluded.watermark`, table, time.Now().UTC().UnixNano(), watermark); err != nil {
			_ = transaction.Rollback()
			txCancel()
			return fmt.Errorf("update full reconciliation metadata for %s: %w", table, err)
		}
		if err := transaction.Commit(); err != nil {
			txCancel()
			return fmt.Errorf("commit full reconciliation for %s: %w", table, err)
		}
		txCancel()
	}
	var conflictCount int64
	var replayedCount int64
	var degradedSince string
	if err := db.cacheWriteDB.QueryRowContext(syncCtx, `SELECT conflict_count,replayed_count,degraded_since FROM mirror_control WHERE id=1`).Scan(&conflictCount, &replayedCount, &degradedSince); err != nil {
		return fmt.Errorf("read mirror conflict count: %w", err)
	}
	if err := db.PingContext(syncCtx); err != nil {
		return fmt.Errorf("database remains degraded because the remote probe failed after full reconciliation: %w", err)
	}
	if db.mirrorRecoveredAudit != nil {
		if err := db.mirrorRecoveredAudit(syncCtx, conflictCount); err != nil {
			return fmt.Errorf("database remains degraded because recovery audit failed: %w", err)
		}
	}
	_, pending, err = db.mirrorControl(syncCtx)
	if err != nil {
		return err
	}
	if pending != 0 {
		return fmt.Errorf("database remains degraded because %d journal entries appeared during reconciliation", pending)
	}
	db.cacheMu.Lock()
	if db.cacheDirtyGeneration != dirtyGeneration {
		db.cacheMu.Unlock()
		return ErrDatabaseSync
	}
	if err := clearMirrorDirtyMarker(db.cacheDirtyMarkerPath); err != nil {
		db.cacheMu.Unlock()
		return fmt.Errorf("clear database mirror dirty marker after reconciliation: %w", err)
	}
	if _, err := db.cacheWriteDB.ExecContext(syncCtx, `UPDATE mirror_control SET degraded=0,dirty=0,reconciling=0,conflict_count=0,replayed_count=0,degraded_since='' WHERE id=1`); err != nil {
		db.cacheMu.Unlock()
		return fmt.Errorf("clear degraded state after full reconciliation: %w", err)
	}
	reconciliationCommitted = true
	db.degraded = false
	db.cacheDirty = false
	db.cacheSyncedAt = time.Now().UTC()
	since := db.mirrorDegradedSince
	if parsed, parseErr := time.Parse(time.RFC3339Nano, degradedSince); parseErr == nil {
		since = parsed
	}
	notify := db.mirrorRecoveredNotify
	db.mirrorDegradedSince = time.Time{}
	recovery := MirrorRecovery{Since: since, Duration: time.Since(since), Replayed: replayedCount, Conflicts: conflictCount}
	if notify == nil && !since.IsZero() {
		db.mirrorRecoveryPending = &recovery
	}
	db.cacheMu.Unlock()
	if !since.IsZero() && notify != nil {
		notify(recovery)
	}
	log.Print("INFO Database connection recovered, mirror synced")
	return nil
}

func (db *instrumentedSQLDB) ensureRemoteCacheSchema(ctx context.Context) ([]string, error) {
	if db.postgres {
		return db.ensurePostgresRemoteCacheSchema(ctx)
	}
	if db.mysql {
		return db.ensureMySQLRemoteCacheSchema(ctx)
	}
	if db.mssql {
		return db.ensureMSSQLRemoteCacheSchema(ctx)
	}
	rows, err := db.DB.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_master WHERE type IN ('table','index') AND name LIKE 'srv_%' AND sql IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	type schemaObject struct {
		kind  string
		name  string
		table string
		sql   string
	}
	var tables, indexes []schemaObject
	var tableNames []string
	for rows.Next() {
		var object schemaObject
		if err := rows.Scan(&object.kind, &object.name, &object.table, &object.sql); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if object.kind == "table" {
			table := strings.TrimPrefix(object.name, "srv_")
			if !snapshotIdentifier.MatchString(table) {
				_ = rows.Close()
				return nil, fmt.Errorf("remote database cache found an unsafe table name")
			}
			if !remoteCacheTableIncluded(table) {
				continue
			}
			tableNames = append(tableNames, table)
			tables = append(tables, object)
		} else {
			if remoteCacheTableIncluded(strings.TrimPrefix(object.table, "srv_")) {
				indexes = append(indexes, object)
			}
		}
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if err := errors.Join(rowsErr, closeErr); err != nil {
		return nil, err
	}
	for _, object := range append(tables, indexes...) {
		statement := localizeRemoteSchema(object.sql)
		upperStatement := strings.ToUpper(strings.TrimSpace(statement))
		if strings.HasPrefix(upperStatement, "CREATE TABLE ") && !strings.HasPrefix(upperStatement, "CREATE TABLE IF NOT EXISTS ") {
			statement = strings.Replace(statement, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ", 1)
		} else if strings.HasPrefix(upperStatement, "CREATE INDEX ") && !strings.HasPrefix(upperStatement, "CREATE INDEX IF NOT EXISTS ") {
			statement = strings.Replace(statement, "CREATE INDEX ", "CREATE INDEX IF NOT EXISTS ", 1)
		}
		if _, err := db.cacheWriteDB.ExecContext(ctx, statement); err != nil {
			return nil, fmt.Errorf("initialize local cache schema: %w", err)
		}
	}
	known := make(map[string]bool, len(tableNames))
	for _, table := range tableNames {
		known[table] = true
	}
	ordered := make([]string, 0, len(tableNames))
	for _, table := range databaseTableNames {
		if known[table] {
			ordered = append(ordered, table)
			delete(known, table)
		}
	}
	return ordered, nil
}

func (db *instrumentedSQLDB) ensureMSSQLRemoteCacheSchema(ctx context.Context) ([]string, error) {
	rows, err := db.DB.QueryContext(ctx, `SELECT c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE, c.ORDINAL_POSITION, COALESCE(k.ORDINAL_POSITION, 0) FROM INFORMATION_SCHEMA.COLUMNS c LEFT JOIN INFORMATION_SCHEMA.KEY_COLUMN_USAGE k ON k.TABLE_CATALOG=c.TABLE_CATALOG AND k.TABLE_SCHEMA=c.TABLE_SCHEMA AND k.TABLE_NAME=c.TABLE_NAME AND k.COLUMN_NAME=c.COLUMN_NAME AND EXISTS (SELECT 1 FROM INFORMATION_SCHEMA.TABLE_CONSTRAINTS tc WHERE tc.CONSTRAINT_CATALOG=k.CONSTRAINT_CATALOG AND tc.CONSTRAINT_SCHEMA=k.CONSTRAINT_SCHEMA AND tc.CONSTRAINT_NAME=k.CONSTRAINT_NAME AND tc.CONSTRAINT_TYPE='PRIMARY KEY') WHERE c.TABLE_SCHEMA='dbo' AND c.TABLE_NAME LIKE 'srv[_]%' ORDER BY c.TABLE_NAME, c.ORDINAL_POSITION`)
	if err != nil {
		return nil, err
	}
	type column struct {
		name, dataType string
		primaryOrder   int
	}
	tables := make(map[string][]column)
	seen := make(map[string]bool)
	for rows.Next() {
		var remoteName, name, dataType string
		var position, primaryOrder int
		if err := rows.Scan(&remoteName, &name, &dataType, &position, &primaryOrder); err != nil {
			_ = rows.Close()
			return nil, err
		}
		table := strings.TrimPrefix(remoteName, "srv_")
		if !snapshotIdentifier.MatchString(table) || !remoteCacheTableIncluded(table) {
			continue
		}
		seen[table] = true
		tables[table] = append(tables[table], column{name: name, dataType: dataType, primaryOrder: primaryOrder})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var ordered []string
	for _, table := range databaseTableNames {
		if !seen[table] {
			continue
		}
		columns := tables[table]
		definitions := make([]string, 0, len(columns)+1)
		primary := make([]column, 0)
		for _, value := range columns {
			definitions = append(definitions, `"`+strings.ReplaceAll(value.name, `"`, `""`)+`" `+mssqlCacheSQLiteType(value.dataType))
			if value.primaryOrder > 0 {
				primary = append(primary, value)
			}
		}
		sort.Slice(primary, func(left, right int) bool { return primary[left].primaryOrder < primary[right].primaryOrder })
		if len(primary) > 0 {
			keys := make([]string, len(primary))
			for index, value := range primary {
				keys[index] = `"` + strings.ReplaceAll(value.name, `"`, `""`) + `"`
			}
			definitions = append(definitions, `PRIMARY KEY (`+strings.Join(keys, ",")+`)`)
		}
		statement := `CREATE TABLE IF NOT EXISTS "` + table + `" (` + strings.Join(definitions, ",") + `)`
		if _, err := db.cacheWriteDB.ExecContext(ctx, statement); err != nil {
			return nil, fmt.Errorf("initialize local cache schema for %s: %w", table, err)
		}
		ordered = append(ordered, table)
	}
	return ordered, nil
}

func mssqlCacheSQLiteType(dataType string) string {
	switch strings.ToLower(dataType) {
	case "tinyint", "smallint", "int", "bigint", "bit":
		return "INTEGER"
	case "float", "real", "decimal", "numeric", "money", "smallmoney":
		return "REAL"
	case "binary", "varbinary", "image":
		return "BLOB"
	default:
		return "TEXT"
	}
}

func (db *instrumentedSQLDB) ensureMySQLRemoteCacheSchema(ctx context.Context) ([]string, error) {
	rows, err := db.DB.QueryContext(ctx, `SELECT c.table_name, c.column_name, c.data_type, c.ordinal_position, c.column_key = 'PRI', COALESCE((SELECT kcu.ordinal_position FROM information_schema.key_column_usage kcu WHERE kcu.table_schema=c.table_schema AND kcu.table_name=c.table_name AND kcu.column_name=c.column_name AND kcu.constraint_name='PRIMARY'), 0) FROM information_schema.columns c WHERE c.table_schema=DATABASE() AND c.table_name LIKE 'srv_%' AND c.extra NOT LIKE '%GENERATED%' ORDER BY c.table_name, c.ordinal_position`)
	if err != nil {
		return nil, err
	}
	type column struct {
		name, dataType string
		primaryOrder   int
		primary        bool
	}
	tables := make(map[string][]column)
	var order []string
	seen := make(map[string]bool)
	for rows.Next() {
		var remoteName, name, dataType string
		var position, primaryOrder int
		var primary bool
		if err := rows.Scan(&remoteName, &name, &dataType, &position, &primary, &primaryOrder); err != nil {
			_ = rows.Close()
			return nil, err
		}
		table := strings.TrimPrefix(remoteName, "srv_")
		if !snapshotIdentifier.MatchString(table) || !remoteCacheTableIncluded(table) {
			continue
		}
		if !seen[table] {
			seen[table] = true
			order = append(order, table)
		}
		tables[table] = append(tables[table], column{name: name, dataType: dataType, primary: primary, primaryOrder: primaryOrder})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	ordered := make([]string, 0, len(order))
	for _, table := range databaseTableNames {
		if seen[table] {
			ordered = append(ordered, table)
		}
	}
	for _, table := range ordered {
		columns := tables[table]
		definitions := make([]string, 0, len(columns)+1)
		primary := make([]column, 0)
		for _, value := range columns {
			definitions = append(definitions, `"`+strings.ReplaceAll(value.name, `"`, `""`)+`" `+mysqlCacheSQLiteType(value.dataType))
			if value.primary {
				primary = append(primary, value)
			}
		}
		sort.Slice(primary, func(left, right int) bool { return primary[left].primaryOrder < primary[right].primaryOrder })
		if len(primary) > 0 {
			keys := make([]string, len(primary))
			for index, value := range primary {
				keys[index] = `"` + strings.ReplaceAll(value.name, `"`, `""`) + `"`
			}
			definitions = append(definitions, `PRIMARY KEY (`+strings.Join(keys, ",")+`)`)
		}
		statement := `CREATE TABLE IF NOT EXISTS "` + table + `" (` + strings.Join(definitions, ",") + `)`
		if _, err := db.cacheWriteDB.ExecContext(ctx, statement); err != nil {
			return nil, fmt.Errorf("initialize local cache schema for %s: %w", table, err)
		}
	}
	return ordered, nil
}

func mysqlCacheSQLiteType(dataType string) string {
	switch strings.ToLower(dataType) {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint", "bit", "boolean":
		return "INTEGER"
	case "float", "double", "real", "decimal", "numeric":
		return "REAL"
	case "binary", "varbinary", "blob", "tinyblob", "mediumblob", "longblob":
		return "BLOB"
	default:
		return "TEXT"
	}
}

func (db *instrumentedSQLDB) ensurePostgresRemoteCacheSchema(ctx context.Context) ([]string, error) {
	rows, err := db.DB.QueryContext(ctx, `SELECT c.table_name, c.column_name, c.data_type, c.ordinal_position, EXISTS (SELECT 1 FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON kcu.constraint_catalog=tc.constraint_catalog AND kcu.constraint_schema=tc.constraint_schema AND kcu.constraint_name=tc.constraint_name WHERE tc.constraint_type='PRIMARY KEY' AND tc.table_schema=c.table_schema AND tc.table_name=c.table_name AND kcu.column_name=c.column_name), COALESCE((SELECT kcu.ordinal_position FROM information_schema.table_constraints tc JOIN information_schema.key_column_usage kcu ON kcu.constraint_catalog=tc.constraint_catalog AND kcu.constraint_schema=tc.constraint_schema AND kcu.constraint_name=tc.constraint_name WHERE tc.constraint_type='PRIMARY KEY' AND tc.table_schema=c.table_schema AND tc.table_name=c.table_name AND kcu.column_name=c.column_name), 0) FROM information_schema.columns c WHERE c.table_schema=current_schema() AND c.table_name LIKE 'srv_%' ORDER BY c.table_name, c.ordinal_position`)
	if err != nil {
		return nil, err
	}
	type column struct {
		name, dataType string
		primaryOrder   int
		primary        bool
	}
	tables := make(map[string][]column)
	var order []string
	seen := make(map[string]bool)
	for rows.Next() {
		var remoteName, name, dataType string
		var position, primaryOrder int
		var primary bool
		if err := rows.Scan(&remoteName, &name, &dataType, &position, &primary, &primaryOrder); err != nil {
			_ = rows.Close()
			return nil, err
		}
		table := strings.TrimPrefix(remoteName, "srv_")
		if !snapshotIdentifier.MatchString(table) || !remoteCacheTableIncluded(table) {
			continue
		}
		if !seen[table] {
			seen[table] = true
			order = append(order, table)
		}
		tables[table] = append(tables[table], column{name: name, dataType: dataType, primary: primary, primaryOrder: primaryOrder})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	ordered := make([]string, 0, len(order))
	for _, table := range databaseTableNames {
		if seen[table] {
			ordered = append(ordered, table)
		}
	}
	for _, table := range ordered {
		columns := tables[table]
		definitions := make([]string, 0, len(columns)+1)
		primary := make([]column, 0)
		for _, value := range columns {
			definitions = append(definitions, `"`+strings.ReplaceAll(value.name, `"`, `""`)+`" `+postgresCacheSQLiteType(value.dataType))
			if value.primary {
				primary = append(primary, value)
			}
		}
		sort.Slice(primary, func(left, right int) bool { return primary[left].primaryOrder < primary[right].primaryOrder })
		if len(primary) > 0 {
			keys := make([]string, len(primary))
			for index, value := range primary {
				keys[index] = `"` + strings.ReplaceAll(value.name, `"`, `""`) + `"`
			}
			definitions = append(definitions, `PRIMARY KEY (`+strings.Join(keys, ",")+`)`)
		}
		statement := `CREATE TABLE IF NOT EXISTS "` + table + `" (` + strings.Join(definitions, ",") + `)`
		if _, err := db.cacheWriteDB.ExecContext(ctx, statement); err != nil {
			return nil, fmt.Errorf("initialize local cache schema for %s: %w", table, err)
		}
	}
	return ordered, nil
}

func postgresCacheSQLiteType(dataType string) string {
	switch strings.ToLower(dataType) {
	case "smallint", "integer", "bigint", "boolean":
		return "INTEGER"
	case "real", "double precision", "numeric", "decimal":
		return "REAL"
	case "bytea":
		return "BLOB"
	default:
		return "TEXT"
	}
}

func remoteCacheTableIncluded(table string) bool {
	if _, excluded := uncachedRemoteTables[table]; excluded {
		return false
	}
	for _, standard := range databaseTableNames {
		if standard == table {
			return true
		}
	}
	return false
}

func cacheTableWatermark(ctx context.Context, transaction *sql.Tx, table string) (string, error) {
	rows, err := transaction.QueryContext(ctx, `PRAGMA table_info("`+table+`")`)
	if err != nil {
		return "", err
	}
	hasUpdatedAt := false
	for rows.Next() {
		var cid int
		var name, dataType string
		var notNull, primaryKey int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return "", err
		}
		if strings.EqualFold(name, "updated_at") {
			hasUpdatedAt = true
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "", err
	}
	if !hasUpdatedAt {
		return "", nil
	}
	var watermark sql.NullString
	if err := transaction.QueryRowContext(ctx, `SELECT MAX(updated_at) FROM "`+table+`"`).Scan(&watermark); err != nil {
		return "", err
	}
	if !watermark.Valid {
		return "", nil
	}
	return watermark.String, nil
}

func cacheQueryTables(query string) []string {
	matches := cacheQueryTablePattern.FindAllStringSubmatch(query, -1)
	seen := make(map[string]bool, len(matches))
	tables := make([]string, 0, len(matches))
	for _, match := range matches {
		name := strings.ToLower(match[1])
		if !seen[name] {
			seen[name] = true
			tables = append(tables, name)
		}
	}
	return tables
}

func (db *instrumentedSQLDB) cacheTableSyncedAt(ctx context.Context, table string) (time.Time, bool) {
	if !remoteCacheTableIncluded(table) || db.cacheDB == nil {
		return time.Time{}, false
	}
	var syncedAt int64
	err := db.cacheDB.QueryRowContext(ctx, `SELECT synced_at FROM cache_meta WHERE table_name=?`, table).Scan(&syncedAt)
	if err != nil || syncedAt <= 0 {
		return time.Time{}, false
	}
	return time.Unix(0, syncedAt).UTC(), true
}

func localizeRemoteSchema(statement string) string {
	return regexp.MustCompile(`\bsrv_([A-Za-z_][A-Za-z0-9_]*)\b`).ReplaceAllString(statement, "$1")
}

func (db *instrumentedSQLDB) applyCacheWrites(ctx context.Context, statements []cacheStatement) {
	if len(statements) == 0 {
		return
	}
	for _, statement := range statements {
		match := cacheWriteTablePattern.FindStringSubmatch(statement.query)
		if len(match) == 2 && strings.EqualFold(strings.TrimPrefix(match[1], "srv_"), "app_secrets") {
			if err := db.syncCache(ctx); err == nil {
				return
			} else {
				_ = db.invalidateCacheWriteTables(ctx, statements)
				db.markCacheDirty()
				db.noteRemoteFailure(err)
				db.reportRuntimeFailure(err)
				log.Print("WARN database cache write-through failed; cached reads are bypassed until synchronization succeeds")
				return
			}
		}
	}
	db.cacheMu.RLock()
	cacheDB, cacheWriteDB, dirty := db.cacheDB, db.cacheWriteDB, db.cacheDirty
	db.cacheMu.RUnlock()
	if cacheDB == nil || cacheWriteDB == nil {
		return
	}
	if dirty {
		db.requestCacheSync()
		return
	}
	txCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	transaction, err := cacheWriteDB.BeginTx(txCtx, nil)
	if err == nil {
		for _, statement := range statements {
			operation := strings.ToUpper(strings.TrimSpace(statement.query))
			if !strings.HasPrefix(operation, "INSERT") && !strings.HasPrefix(operation, "UPDATE") && !strings.HasPrefix(operation, "DELETE") && !strings.HasPrefix(operation, "REPLACE") {
				err = errors.New("write-through query is not a cacheable DML statement")
				break
			}
			if _, err = transaction.ExecContext(txCtx, rewriteLibSQLTables(statement.query, false), statement.args...); err != nil {
				break
			}
		}
		if err == nil {
			err = transaction.Commit()
		} else {
			_ = transaction.Rollback()
		}
	}
	if err != nil {
		if transaction != nil {
			_ = transaction.Rollback()
		}
		if invalidateErr := db.invalidateCacheWriteTables(ctx, statements); invalidateErr != nil {
			db.markCacheDirty()
		}
		log.Print("WARN database cache write-through failed; cached reads are bypassed until synchronization succeeds")
	}
}

func (db *instrumentedSQLDB) invalidateCacheWriteTables(ctx context.Context, statements []cacheStatement) error {
	tables := make(map[string]struct{}, len(statements))
	for _, statement := range statements {
		match := cacheWriteTablePattern.FindStringSubmatch(statement.query)
		if len(match) != 2 {
			return errors.New("could not identify a table for cache write invalidation")
		}
		table := strings.TrimPrefix(strings.ToLower(match[1]), "srv_")
		if !remoteCacheTableIncluded(table) {
			continue
		}
		tables[table] = struct{}{}
	}
	if len(tables) == 0 {
		return errors.New("cache write invalidation found no mirrored tables")
	}

	db.cacheSyncMu.Lock()
	defer db.cacheSyncMu.Unlock()
	if db.isDegraded() {
		return errors.New("cannot invalidate the mirror while it is serving degraded writes")
	}
	transaction, err := db.cacheWriteDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin cache invalidation: %w", err)
	}
	for table := range tables {
		if _, err := transaction.ExecContext(ctx, `DELETE FROM `+quoteSQLiteIdentifier(table)); err != nil {
			_ = transaction.Rollback()
			return fmt.Errorf("invalidate cached table %s: %w", table, err)
		}
		if _, err := transaction.ExecContext(ctx, `DELETE FROM cache_meta WHERE table_name=?`, table); err != nil {
			_ = transaction.Rollback()
			return fmt.Errorf("invalidate cache metadata for %s: %w", table, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit cache invalidation: %w", err)
	}
	return nil
}

type cacheTableSchema struct {
	columns    []string
	primaryKey []string
	hasUpdated bool
}

func readCacheTableSchema(ctx context.Context, transaction *sql.Tx, table string) (cacheTableSchema, error) {
	rows, err := transaction.QueryContext(ctx, `PRAGMA table_info("`+table+`")`)
	if err != nil {
		return cacheTableSchema{}, err
	}
	type columnInfo struct {
		name            string
		primaryKeyOrder int
	}
	var columns []columnInfo
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return cacheTableSchema{}, err
		}
		columns = append(columns, columnInfo{name: name, primaryKeyOrder: primaryKey})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return cacheTableSchema{}, err
	}
	if len(columns) == 0 {
		return cacheTableSchema{}, fmt.Errorf("cache table has no columns")
	}
	schema := cacheTableSchema{columns: make([]string, 0, len(columns))}
	primaryKeys := make(map[int]string)
	for _, column := range columns {
		schema.columns = append(schema.columns, column.name)
		if strings.EqualFold(column.name, "updated_at") {
			schema.hasUpdated = true
		}
		if column.primaryKeyOrder > 0 {
			primaryKeys[column.primaryKeyOrder] = column.name
		}
	}
	for order := 1; order <= len(primaryKeys); order++ {
		if name, ok := primaryKeys[order]; ok {
			schema.primaryKey = append(schema.primaryKey, name)
		}
	}
	return schema, nil
}

func (db *instrumentedSQLDB) syncCacheTable(ctx context.Context, transaction *sql.Tx, table, previousWatermark string) error {
	schema, err := readCacheTableSchema(ctx, transaction, table)
	if err != nil {
		return err
	}
	if previousWatermark == "" {
		if _, err := transaction.ExecContext(ctx, `DELETE FROM "`+table+`"`); err != nil {
			return fmt.Errorf("clear cache table before full sync: %w", err)
		}
	}
	if table == "app_secrets" {
		previousWatermark = ""
	}
	query := cacheTableSelectQuery(table, schema, previousWatermark)
	queryArgs := []any(nil)
	if schema.hasUpdated && len(schema.primaryKey) > 0 && previousWatermark != "" {
		queryArgs = append(queryArgs, previousWatermark)
	}
	rows, err := db.DB.QueryContext(ctx, db.rewrite(query), queryArgs...)
	if err != nil {
		return err
	}
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return err
	}
	if len(columns) == 0 {
		_ = rows.Close()
		return fmt.Errorf("remote table has no columns")
	}
	quotedColumns := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for index, column := range columns {
		quotedColumns[index] = `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
		placeholders[index] = "?"
	}
	insert := `INSERT INTO "` + table + `" (` + strings.Join(quotedColumns, ",") + `) VALUES (` + strings.Join(placeholders, ",") + `)`
	if len(schema.primaryKey) > 0 {
		quotedPrimaryKey := make([]string, len(schema.primaryKey))
		for index, column := range schema.primaryKey {
			quotedPrimaryKey[index] = `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
		}
		updates := make([]string, 0, len(columns))
		for _, column := range columns {
			if slices.Contains(schema.primaryKey, column) {
				continue
			}
			quoted := `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
			updates = append(updates, quoted+`=excluded.`+quoted)
		}
		insert += ` ON CONFLICT (` + strings.Join(quotedPrimaryKey, ",") + `) `
		if len(updates) == 0 {
			insert += `DO NOTHING`
		} else {
			insert += `DO UPDATE SET ` + strings.Join(updates, ",")
		}
	}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			_ = rows.Close()
			return err
		}
		for index, value := range values {
			if blob, ok := value.([]byte); ok {
				values[index] = append([]byte(nil), blob...)
			}
			if table == "app_secrets" && strings.EqualFold(columns[index], "value") {
				var secret string
				switch value := value.(type) {
				case string:
					secret = value
				case []byte:
					secret = string(value)
				default:
					_ = rows.Close()
					return errors.New("remote application secret value is not text")
				}
				values[index], err = encryptMirrorSecret(db.cacheEncryptionKey, secret)
				if err != nil {
					_ = rows.Close()
					return fmt.Errorf("encrypt mirrored application secret: %w", err)
				}
			}
		}
		if _, err := transaction.ExecContext(ctx, insert, values...); err != nil {
			_ = rows.Close()
			return err
		}
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if err := errors.Join(rowsErr, closeErr); err != nil {
		return err
	}
	if len(schema.primaryKey) == 0 {
		return nil
	}
	return db.deleteMissingCacheRows(ctx, transaction, table, schema.primaryKey)
}

func cacheTableSelectQuery(table string, schema cacheTableSchema, previousWatermark string) string {
	columns := make([]string, len(schema.columns))
	for index, column := range schema.columns {
		columns[index] = `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
	}
	quotedTable := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
	query := "SELECT " + strings.Join(columns, ", ") + " FROM " + quotedTable
	if schema.hasUpdated && len(schema.primaryKey) > 0 && previousWatermark != "" {
		query += ` WHERE "updated_at" >= ?`
	}
	return query
}

func (db *instrumentedSQLDB) deleteMissingCacheRows(ctx context.Context, transaction *sql.Tx, table string, primaryKey []string) error {
	quotedKeys := make([]string, len(primaryKey))
	for index, column := range primaryKey {
		quotedKeys[index] = `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
	}
	remoteRows, err := db.DB.QueryContext(ctx, db.rewrite(`SELECT `+strings.Join(quotedKeys, ",")+` FROM `+table))
	if err != nil {
		return err
	}
	remoteKeys := make(map[string]struct{})
	for remoteRows.Next() {
		values := make([]any, len(primaryKey))
		pointers := make([]any, len(values))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := remoteRows.Scan(pointers...); err != nil {
			_ = remoteRows.Close()
			return err
		}
		key, err := cacheKey(values)
		if err != nil {
			_ = remoteRows.Close()
			return err
		}
		remoteKeys[key] = struct{}{}
	}
	if err := errors.Join(remoteRows.Err(), remoteRows.Close()); err != nil {
		return err
	}
	localRows, err := transaction.QueryContext(ctx, `SELECT `+strings.Join(quotedKeys, ",")+` FROM "`+table+`"`)
	if err != nil {
		return err
	}
	var deleteValues [][]any
	for localRows.Next() {
		values := make([]any, len(primaryKey))
		pointers := make([]any, len(values))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := localRows.Scan(pointers...); err != nil {
			_ = localRows.Close()
			return err
		}
		key, err := cacheKey(values)
		if err != nil {
			_ = localRows.Close()
			return err
		}
		if _, exists := remoteKeys[key]; !exists {
			deleteValues = append(deleteValues, values)
		}
	}
	if err := errors.Join(localRows.Err(), localRows.Close()); err != nil {
		return err
	}
	where := make([]string, len(quotedKeys))
	for index, column := range quotedKeys {
		where[index] = column + "=?"
	}
	statement := `DELETE FROM "` + table + `" WHERE ` + strings.Join(where, " AND ")
	for _, values := range deleteValues {
		if _, err := transaction.ExecContext(ctx, statement, values...); err != nil {
			return err
		}
	}
	return nil
}

func cacheKey(values []any) (string, error) {
	key, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode cache primary key: %w", err)
	}
	return string(key), nil
}

func (db *instrumentedSQLDB) cacheReadTarget(ctx context.Context, query string) (*sql.DB, string, bool) {
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "SELECT") {
		return db.DB, db.rewrite(query), false
	}
	db.cacheMu.RLock()
	defer db.cacheMu.RUnlock()
	if db.cacheDB == nil {
		return db.DB, db.rewrite(query), false
	}
	tables := cacheQueryTables(query)
	if !db.cacheDirty && !db.cacheSyncedAt.IsZero() && len(tables) > 0 && (db.degraded && cacheTablesSynced(ctx, db, tables) || !db.degraded && cacheTablesFresh(ctx, db, tables, time.Now().UTC())) {
		return db.cacheDB, rewriteLibSQLTables(query, false), true
	}
	return db.DB, db.rewrite(query), false
}

func (db *instrumentedSQLDB) offlineCacheTarget(ctx context.Context, query string) (*sql.DB, string, bool) {
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "SELECT") {
		return nil, "", false
	}
	db.cacheMu.RLock()
	defer db.cacheMu.RUnlock()
	tables := cacheQueryTables(query)
	if db.cacheDB != nil && !db.cacheDirty && !db.cacheSyncedAt.IsZero() && len(tables) > 0 && cacheTablesSynced(ctx, db, tables) {
		return db.cacheDB, rewriteLibSQLTables(query, false), true
	}
	return nil, "", false
}

func cacheTablesFresh(ctx context.Context, db *instrumentedSQLDB, tables []string, now time.Time) bool {
	for _, table := range tables {
		syncedAt, ok := db.cacheTableSyncedAt(ctx, table)
		if !ok || now.Sub(syncedAt) > db.cacheMaxAge {
			return false
		}
	}
	return true
}

func cacheTablesSynced(ctx context.Context, db *instrumentedSQLDB, tables []string) bool {
	for _, table := range tables {
		if _, ok := db.cacheTableSyncedAt(ctx, table); !ok {
			return false
		}
	}
	return true
}

func (db *DB) CachePath() string {
	if db == nil || db.conn == nil {
		return ""
	}
	db.conn.cacheMu.RLock()
	defer db.conn.cacheMu.RUnlock()
	return db.conn.cachePath
}

func (db *DB) SnapshotCacheTo(ctx context.Context, destination string) error {
	if db == nil || db.conn == nil || !db.conn.remote {
		return errors.New("database cache snapshot requires a remote database")
	}
	db.conn.cacheMu.RLock()
	cacheWriteDB, path := db.conn.cacheWriteDB, db.conn.cachePath
	db.conn.cacheMu.RUnlock()
	if cacheWriteDB == nil || path == "" {
		return errors.New("remote database cache is not enabled")
	}
	if err := db.conn.syncCache(ctx); err != nil {
		return errors.New("remote database cache synchronization failed before backup")
	}
	return snapshotSQLiteDatabase(ctx, cacheWriteDB, destination)
}
