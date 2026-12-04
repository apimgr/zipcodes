package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type cacheStatement struct {
	query string
	args  []any
}

var cacheQueryTablePattern = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+[\x22\x60\[]?(?:srv_)?([a-z_][a-z0-9_]*)`)

var uncachedRemoteTables = map[string]struct{}{
	"app_secrets": {}, "audit_log": {}, "audit_outbox": {}, "rate_limits": {}, "rate_limit_counters": {}, "ip_blocks": {},
	"captcha_challenges": {}, "server_health_stats": {}, "server_health_request_hours": {}, "update_check_state": {},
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

// ConfigureSQLiteCache enables a separate local SQLite read replica for a remote database.
func (db *DB) ConfigureSQLiteCache(path string, syncInterval, maxAge time.Duration, offlineMode bool, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) error {
	if db == nil || db.conn == nil || !db.conn.remote {
		return errors.New("SQLite read cache requires a remote database")
	}
	if path == "" || !filepath.IsAbs(path) || syncInterval <= 0 || maxAge <= 0 {
		return errors.New("SQLite read cache requires an absolute path and positive durations")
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
	if err := cacheSchema.createSchema(); err != nil {
		closeCache()
		return fmt.Errorf("initialize SQLite database cache schema: %w", err)
	}
	if _, err := cacheSchema.conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS cache_meta (table_name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL, watermark TEXT NOT NULL DEFAULT '')`); err != nil {
		closeCache()
		return fmt.Errorf("initialize SQLite cache metadata: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		closeCache()
		return fmt.Errorf("secure SQLite database cache: %w", err)
	}
	connection := db.conn
	connection.cacheDB = cacheDB
	connection.cacheWriteDB = cacheWriteDB
	connection.cachePath = path
	connection.cacheMaxAge = maxAge
	connection.cacheSyncInterval = syncInterval
	connection.cacheOfflineMode = offlineMode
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
	initialCtx, initialCancel := context.WithTimeout(context.Background(), max(syncInterval, 30*time.Second))
	err = connection.syncCache(initialCtx)
	initialCancel()
	if err != nil && !offlineMode {
		connection.cacheDB = nil
		connection.cacheWriteDB = nil
		connection.cachePath = ""
		connection.cacheSyncedAt = time.Time{}
		closeCache()
		return errors.New("initial remote database cache synchronization failed")
	}
	connection.cacheStop = make(chan struct{})
	connection.cacheDone = make(chan struct{})
	connection.cacheSyncRequest = make(chan struct{}, 1)
	go connection.runCacheSync()
	return nil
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
	db.cacheMu.Unlock()
	db.requestCacheSync()
}

func (db *instrumentedSQLDB) syncCache(ctx context.Context) error {
	if db.cacheDB == nil || db.cacheWriteDB == nil {
		return nil
	}
	db.cacheSyncMu.Lock()
	defer db.cacheSyncMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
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
	for _, table := range tables {
		var previousWatermark sql.NullString
		metadataErr := transaction.QueryRowContext(txCtx, `SELECT watermark FROM cache_meta WHERE table_name=?`, table).Scan(&previousWatermark)
		if metadataErr != nil && !errors.Is(metadataErr, sql.ErrNoRows) {
			return fmt.Errorf("read cache watermark for %s: %w", table, metadataErr)
		}
		if err := db.syncCacheTable(txCtx, transaction, table, previousWatermark.String); err != nil {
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
	if err := transaction.Commit(); err != nil {
		return err
	}
	committed = true
	db.cacheMu.Lock()
	db.cacheDirty = false
	db.cacheSyncedAt = time.Now()
	db.cacheMu.Unlock()
	return nil
}

func (db *instrumentedSQLDB) ensureRemoteCacheSchema(ctx context.Context) ([]string, error) {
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
		db.markCacheDirty()
		log.Print("WARN database cache write-through failed; cached reads are bypassed until synchronization succeeds")
	}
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
	} else if _, err := transaction.ExecContext(ctx, `DELETE FROM "`+table+`"`); err != nil {
		_ = rows.Close()
		return err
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
	if !db.cacheDirty && !db.cacheSyncedAt.IsZero() && len(tables) > 0 && cacheTablesFresh(ctx, db, tables, time.Now().UTC()) {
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
	if db.cacheDB != nil && db.cacheOfflineMode && !db.cacheDirty && !db.cacheSyncedAt.IsZero() && len(tables) > 0 && cacheTablesSynced(ctx, db, tables) {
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
	cacheWriteDB, path, offlineMode := db.conn.cacheWriteDB, db.conn.cachePath, db.conn.cacheOfflineMode
	db.conn.cacheMu.RUnlock()
	if cacheWriteDB == nil || path == "" {
		return errors.New("remote database cache is not enabled")
	}
	if err := db.conn.syncCache(ctx); err != nil && !offlineMode {
		return errors.New("remote database cache synchronization failed before backup")
	}
	return snapshotSQLiteDatabase(ctx, cacheWriteDB, destination)
}
