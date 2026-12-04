package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/server/metrics"
)

type instrumentedSQLDB struct {
	*sql.DB
	writeDB           *sql.DB
	writeMu           sync.Mutex
	remote            bool
	cacheDB           *sql.DB
	cacheWriteDB      *sql.DB
	cachePath         string
	cacheMaxAge       time.Duration
	cacheSyncInterval time.Duration
	cacheOfflineMode  bool
	cacheMu           sync.RWMutex
	cacheSyncMu       sync.Mutex
	cacheSyncedAt     time.Time
	cacheDirty        bool
	cacheStop         chan struct{}
	cacheDone         chan struct{}
	cacheSyncRequest  chan struct{}
}

const (
	simpleQueryTimeout                = 5 * time.Second
	complexQueryTimeout               = 15 * time.Second
	writeQueryTimeout                 = 10 * time.Second
	reportQueryTimeout                = 2 * time.Minute
	bulkDatabaseOperationTimeout      = 60 * time.Second
	migrationDatabaseOperationTimeout = 5 * time.Minute
)

type queryTimeoutContextKey struct{}

func withDatabaseQueryTimeout(ctx context.Context, timeout time.Duration) context.Context {
	if timeout <= 0 {
		return ctx
	}
	return context.WithValue(ctx, queryTimeoutContextKey{}, timeout)
}

func databaseQueryTimeout(ctx context.Context, query string) time.Duration {
	if timeout, ok := ctx.Value(queryTimeoutContextKey{}).(time.Duration); ok && timeout > 0 {
		return timeout
	}
	return queryTimeout(query)
}

func queryTimeout(query string) time.Duration {
	normalized := " " + strings.ToLower(strings.Join(strings.Fields(query), " ")) + " "
	fields := strings.Fields(normalized)
	if len(fields) > 0 {
		switch fields[0] {
		case "insert", "update", "delete":
			return writeQueryTimeout
		}
	}
	if strings.Contains(normalized, "security_reports") ||
		strings.Contains(normalized, " group by ") ||
		strings.Contains(normalized, " sum(") ||
		strings.Contains(normalized, " avg(") {
		return reportQueryTimeout
	}
	if strings.Contains(normalized, " join ") {
		return complexQueryTimeout
	}
	return simpleQueryTimeout
}

func boundedQueryContext(ctx context.Context, query string) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, databaseQueryTimeout(ctx, query))
}

func (db *instrumentedSQLDB) Exec(query string, args ...any) (sql.Result, error) {
	return db.ExecContext(context.Background(), query, args...)
}

func (db *instrumentedSQLDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return db.write(ctx, query, args...)
}

func (db *instrumentedSQLDB) Query(query string, args ...any) (*sql.Rows, error) {
	return db.QueryContext(context.Background(), query, args...)
}

func (db *instrumentedSQLDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	originalQuery := query
	query = db.rewrite(query)
	queryCtx, cancel := boundedQueryContext(ctx, query)
	operation, table := sqlLabels(query)
	started := time.Now()
	target, targetQuery, cached := db.cacheReadTarget(queryCtx, originalQuery)
	rows, err := target.QueryContext(queryCtx, targetQuery, args...)
	if err != nil && cached {
		rows, err = db.DB.QueryContext(queryCtx, query, args...)
	}
	if err != nil {
		if offlineDB, offlineQuery, ok := db.offlineCacheTarget(queryCtx, originalQuery); ok {
			rows, err = offlineDB.QueryContext(queryCtx, offlineQuery, args...)
		}
	}
	if err != nil {
		cancel()
	}
	recordSQL(operation, table, time.Since(started), err)
	return rows, err
}

func (db *instrumentedSQLDB) QueryRow(query string, args ...any) *instrumentedRow {
	return db.QueryRowContext(context.Background(), query, args...)
}

func (db *instrumentedSQLDB) QueryRowContext(ctx context.Context, query string, args ...any) *instrumentedRow {
	originalQuery := query
	query = db.rewrite(query)
	queryCtx, cancel := boundedQueryContext(ctx, query)
	target, targetQuery, cached := db.cacheReadTarget(queryCtx, originalQuery)
	var fallback func(...any) error
	if cached {
		fallback = func(dest ...any) error {
			remoteErr := db.DB.QueryRowContext(queryCtx, query, args...).Scan(dest...)
			if remoteErr == nil || errors.Is(remoteErr, sql.ErrNoRows) {
				return remoteErr
			}
			if offlineDB, offlineQuery, ok := db.offlineCacheTarget(queryCtx, originalQuery); ok {
				return offlineDB.QueryRowContext(queryCtx, offlineQuery, args...).Scan(dest...)
			}
			return remoteErr
		}
	} else if offlineDB, offlineQuery, ok := db.offlineCacheTarget(queryCtx, originalQuery); ok {
		fallback = func(dest ...any) error {
			return offlineDB.QueryRowContext(queryCtx, offlineQuery, args...).Scan(dest...)
		}
	}
	return db.queryRow(queryCtx, query, cancel, func() *sql.Row { return target.QueryRowContext(queryCtx, targetQuery, args...) }, fallback)
}

func (db *instrumentedSQLDB) queryRow(_ context.Context, query string, cancel context.CancelFunc, execute func() *sql.Row, fallback func(...any) error) *instrumentedRow {
	operation, table := sqlLabels(query)
	return &instrumentedRow{row: execute(), operation: operation, table: table, started: time.Now(), cancel: cancel, fallback: fallback}
}

func (db *instrumentedSQLDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*instrumentedTx, error) {
	timeout := 10 * time.Second
	if db.remote {
		timeout = 30 * time.Second
	}
	return db.beginTxWithTimeout(ctx, opts, timeout)
}

func (db *instrumentedSQLDB) beginTxWithTimeout(ctx context.Context, opts *sql.TxOptions, timeout time.Duration) (*instrumentedTx, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	txCtx, cancel := context.WithTimeout(ctx, timeout)
	started := time.Now()
	transaction, err := db.writeDB.BeginTx(txCtx, opts)
	if err != nil {
		cancel()
		recordSQL("transaction", "", time.Since(started), err)
		return nil, err
	}
	return &instrumentedTx{Tx: transaction, remote: db.remote, started: started, cancel: cancel}, nil
}

// Transaction runs database-only work in a timed, instrumented write transaction.
func (db *instrumentedSQLDB) Transaction(ctx context.Context, timeout time.Duration, fn func(*instrumentedTx) error) error {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if db.remote && timeout < 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var err error
	var waited time.Duration
	var cacheWrites []cacheStatement
	var cacheWritePointer *[]cacheStatement
	if db.remote && db.cacheDB != nil {
		cacheWritePointer = &cacheWrites
	}
	for attempt := 0; attempt < 5; attempt++ {
		db.writeMu.Lock()
		beginStarted := time.Now()
		tx, beginErr := db.writeDB.BeginTx(ctx, nil)
		waited += time.Since(beginStarted)
		err = beginErr
		if err == nil {
			wrapped := &instrumentedTx{Tx: tx, remote: db.remote, cacheWrites: cacheWritePointer, started: beginStarted}
			if err = fn(wrapped); err == nil {
				err = wrapped.Commit()
			} else {
				_ = wrapped.Rollback()
			}
		} else {
			recordSQL("transaction", "", time.Since(beginStarted), err)
		}
		db.writeMu.Unlock()
		if (db.remote || !isSQLiteBusy(err)) || attempt == 4 || ctx.Err() != nil {
			break
		}
		metrics.DBBusy.Inc()
		wait := time.Duration(25<<attempt)*time.Millisecond + time.Duration(rand.Intn(25))*time.Millisecond
		backoffStarted := time.Now()
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			err = ctx.Err()
		}
		waited += time.Since(backoffStarted)
	}
	if waited > time.Second {
		log.Printf("WARN db.busy wait_ms=%d caller=transaction", waited.Milliseconds())
	}
	metrics.DBWriteWait.Observe(waited.Seconds())
	if db.remote && err == nil && len(cacheWrites) > 0 {
		db.applyCacheWrites(ctx, cacheWrites)
	}
	return err
}

type instrumentedTx struct {
	*sql.Tx
	remote      bool
	cacheWrites *[]cacheStatement
	started     time.Time
	cancel      context.CancelFunc
	finishOnce  sync.Once
}

func (tx *instrumentedTx) Commit() error {
	err := tx.Tx.Commit()
	tx.finish(err)
	return err
}

func (tx *instrumentedTx) Rollback() error {
	err := tx.Tx.Rollback()
	tx.finish(err)
	return err
}

func (tx *instrumentedTx) finish(err error) {
	tx.finishOnce.Do(func() {
		if tx.cancel != nil {
			tx.cancel()
			tx.cancel = nil
		}
		if !tx.started.IsZero() {
			recordSQL("transaction", "", time.Since(tx.started), err)
		}
	})
}

func (tx *instrumentedTx) Exec(query string, args ...any) (sql.Result, error) {
	return tx.ExecContext(context.Background(), query, args...)
}

func (tx *instrumentedTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	originalQuery := query
	query = rewriteLibSQLTables(query, tx.remote)
	queryCtx, cancel := boundedQueryContext(ctx, query)
	defer cancel()
	operation, table := sqlLabels(query)
	started := time.Now()
	result, err := tx.Tx.ExecContext(queryCtx, query, args...)
	recordSQL(operation, table, time.Since(started), err)
	if err == nil && tx.cacheWrites != nil {
		*tx.cacheWrites = append(*tx.cacheWrites, cacheStatement{query: originalQuery, args: cloneSQLArgs(args)})
	}
	return result, err
}

func (tx *instrumentedTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	query = rewriteLibSQLTables(query, tx.remote)
	queryCtx, cancel := boundedQueryContext(ctx, query)
	operation, table := sqlLabels(query)
	started := time.Now()
	rows, err := tx.Tx.QueryContext(queryCtx, query, args...)
	if err != nil {
		cancel()
	}
	recordSQL(operation, table, time.Since(started), err)
	return rows, err
}

func (tx *instrumentedTx) QueryRowContext(ctx context.Context, query string, args ...any) *instrumentedTxRow {
	query = rewriteLibSQLTables(query, tx.remote)
	queryCtx, cancel := boundedQueryContext(ctx, query)
	operation, table := sqlLabels(query)
	return &instrumentedTxRow{row: tx.Tx.QueryRowContext(queryCtx, query, args...), operation: operation, table: table, started: time.Now(), cancel: cancel}
}

func (tx *instrumentedTx) Prepare(query string) (*instrumentedTxStmt, error) {
	originalQuery := query
	query = rewriteLibSQLTables(query, tx.remote)
	stmt, err := tx.Tx.Prepare(query)
	if err != nil {
		operation, table := sqlLabels(query)
		recordSQL(operation, table, 0, err)
		return nil, err
	}
	return &instrumentedTxStmt{Stmt: stmt, operation: query, cacheQuery: originalQuery, cacheWrites: tx.cacheWrites}, nil
}

type instrumentedTxRow struct {
	row       *sql.Row
	operation string
	table     string
	started   time.Time
	cancel    context.CancelFunc
}

func (row *instrumentedTxRow) Scan(dest ...any) error {
	if row.cancel != nil {
		defer row.cancel()
	}
	err := row.row.Scan(dest...)
	recordSQL(row.operation, row.table, time.Since(row.started), err)
	return err
}

type instrumentedTxStmt struct {
	*sql.Stmt
	operation   string
	cacheQuery  string
	cacheWrites *[]cacheStatement
}

func (stmt *instrumentedTxStmt) Exec(args ...any) (sql.Result, error) {
	return stmt.ExecContext(context.Background(), args...)
}

func (stmt *instrumentedTxStmt) ExecContext(ctx context.Context, args ...any) (sql.Result, error) {
	queryCtx, cancel := boundedQueryContext(ctx, stmt.operation)
	defer cancel()
	operation, table := sqlLabels(stmt.operation)
	started := time.Now()
	result, err := stmt.Stmt.ExecContext(queryCtx, args...)
	recordSQL(operation, table, time.Since(started), err)
	if err == nil && stmt.cacheWrites != nil {
		*stmt.cacheWrites = append(*stmt.cacheWrites, cacheStatement{query: stmt.cacheQuery, args: cloneSQLArgs(args)})
	}
	return result, err
}

func (stmt *instrumentedTxStmt) Close() error {
	return stmt.Stmt.Close()
}

func (db *instrumentedSQLDB) Close() error {
	if db.cacheStop != nil {
		close(db.cacheStop)
		<-db.cacheDone
	}
	if db.remote {
		var cacheErr error
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if db.cacheWriteDB != nil {
			if _, err := db.cacheWriteDB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
				cacheErr = errors.Join(cacheErr, fmt.Errorf("checkpoint SQLite database cache WAL: %w", err))
			}
		}
		if db.cacheDB != nil {
			cacheErr = errors.Join(cacheErr, db.cacheDB.Close())
		}
		if db.cacheWriteDB != nil {
			cacheErr = errors.Join(cacheErr, db.cacheWriteDB.Close())
		}
		return errors.Join(db.DB.Close(), cacheErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var checkpointErr error
	if _, err := db.writeDB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		checkpointErr = fmt.Errorf("checkpoint SQLite WAL: %w", err)
	}
	if db.DB == db.writeDB {
		return errors.Join(checkpointErr, db.DB.Close())
	}
	return errors.Join(checkpointErr, db.DB.Close(), db.writeDB.Close())
}

func (db *instrumentedSQLDB) write(ctx context.Context, query string, args ...any) (sql.Result, error) {
	originalQuery := query
	query = db.rewrite(query)
	ctx, cancel := context.WithTimeout(ctx, databaseQueryTimeout(ctx, query))
	defer cancel()
	operation, table := sqlLabels(query)
	started := time.Now()
	if !db.remote && (strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "VACUUM") || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "PRAGMA WAL_CHECKPOINT")) {
		result, err := db.writeDB.ExecContext(ctx, query, args...)
		recordSQL(operation, table, time.Since(started), err)
		return result, err
	}
	var result sql.Result
	var err error
	var waited time.Duration
	for attempt := 0; attempt < 5; attempt++ {
		db.writeMu.Lock()
		beginStarted := time.Now()
		tx, beginErr := db.writeDB.BeginTx(ctx, nil)
		waited += time.Since(beginStarted)
		err = beginErr
		if err == nil {
			result, err = tx.ExecContext(ctx, query, args...)
			if err == nil {
				err = tx.Commit()
			} else {
				_ = tx.Rollback()
			}
		}
		db.writeMu.Unlock()
		if !isSQLiteBusy(err) || attempt == 4 || ctx.Err() != nil {
			break
		}
		metrics.DBBusy.Inc()
		wait := time.Duration(25<<attempt)*time.Millisecond + time.Duration(rand.Intn(25))*time.Millisecond
		backoffStarted := time.Now()
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			err = ctx.Err()
		}
		waited += time.Since(backoffStarted)
	}
	elapsed := time.Since(started)
	if waited > time.Second {
		log.Printf("WARN db.busy wait_ms=%d caller=%s", waited.Milliseconds(), operation)
	}
	metrics.DBWriteWait.Observe(waited.Seconds())
	recordSQL(operation, table, elapsed, err)
	if db.remote && err == nil {
		db.applyCacheWrites(ctx, []cacheStatement{{query: originalQuery, args: cloneSQLArgs(args)}})
	}
	return result, err
}

func (db *instrumentedSQLDB) rewrite(query string) string {
	return rewriteLibSQLTables(query, db.remote)
}

func rewriteLibSQLTables(query string, remote bool) string {
	if !remote {
		return query
	}
	for _, table := range databaseTableNames {
		query = regexp.MustCompile(`\b`+table+`\b`).ReplaceAllString(query, databaseObjectName(table, remote))
	}
	return regexp.MustCompile(`\b(idx_[A-Za-z0-9_]+)\b`).ReplaceAllStringFunc(query, func(name string) string { return databaseObjectName(name, remote) })
}

func databaseObjectName(name string, remote bool) string {
	if remote {
		return "srv_" + name
	}
	return name
}

var databaseTableNames = []string{
	"dataset_metadata", "rate_limits", "rate_limit_counters", "ip_blocks", "audit_log", "audit_outbox", "scheduler_tasks", "scheduler_history", "update_check_state", "backups", "app_secrets", "owners", "api_tokens", "security_reports", "security_thanks", "captcha_challenges", "zipcodes", "server_health_stats", "server_health_request_hours", "current_dataset_zipcodes",
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "sqlite_busy") || strings.Contains(message, "sqlite_locked") || strings.Contains(message, "database is locked")
}

type instrumentedRow struct {
	row       *sql.Row
	operation string
	table     string
	started   time.Time
	cancel    context.CancelFunc
	fallback  func(...any) error
}

func (row *instrumentedRow) Scan(dest ...any) error {
	defer row.cancel()
	err := row.row.Scan(dest...)
	if err != nil && row.fallback != nil {
		fallbackErr := row.fallback(dest...)
		if fallbackErr == nil {
			err = nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			err = errors.Join(err, fallbackErr)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		metrics.DBQueries.WithLabelValues(row.operation, row.table).Inc()
		metrics.DBQueryDuration.WithLabelValues(row.operation, row.table).Observe(time.Since(row.started).Seconds())
		return err
	}
	recordSQL(row.operation, row.table, time.Since(row.started), err)
	return err
}

func recordSQL(operation, table string, elapsed time.Duration, err error) {
	metrics.DBQueries.WithLabelValues(operation, table).Inc()
	metrics.DBQueryDuration.WithLabelValues(operation, table).Observe(elapsed.Seconds())
	if err == nil {
		return
	}
	errorType := "other"
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "connection"):
		errorType = "connection"
	case strings.Contains(message, "timeout"):
		errorType = "timeout"
	case strings.Contains(message, "constraint"):
		errorType = "constraint"
	case strings.Contains(message, "duplicate"):
		errorType = "duplicate"
	}
	metrics.DBErrors.WithLabelValues(operation, errorType).Inc()
}

func sqlLabels(query string) (string, string) {
	fields := strings.Fields(strings.ToUpper(strings.TrimSpace(query)))
	if len(fields) == 0 {
		return "other", "unknown"
	}
	operation := strings.ToLower(fields[0])
	marker := "FROM"
	switch fields[0] {
	case "INSERT":
		operation, marker = "insert", "INTO"
	case "UPDATE":
		if len(fields) > 1 {
			return "update", cleanSQLIdentifier(fields[1])
		}
	case "DELETE", "SELECT":
	default:
		return "other", "unknown"
	}
	for i, field := range fields {
		if field == marker && i+1 < len(fields) {
			return operation, cleanSQLIdentifier(fields[i+1])
		}
	}
	return operation, "unknown"
}

func cleanSQLIdentifier(value string) string {
	value = strings.Trim(value, "`\"[];,()")
	if dot := strings.LastIndexByte(value, '.'); dot >= 0 {
		value = value[dot+1:]
	}
	return strings.ToLower(value)
}
