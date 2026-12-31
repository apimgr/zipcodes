package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/apimgr/zipcodes/src/server/metrics"
)

type instrumentedSQLDB struct {
	*sql.DB
	writeDB                  *sql.DB
	writeMu                  sync.Mutex
	remote                   bool
	postgres                 bool
	mysql                    bool
	mssql                    bool
	cacheDB                  *sql.DB
	cacheWriteDB             *sql.DB
	cachePath                string
	cacheDirtyMarkerPath     string
	cacheMaxAge              time.Duration
	cacheSyncInterval        time.Duration
	cacheMu                  sync.RWMutex
	cacheSyncMu              sync.Mutex
	cacheSyncedAt            time.Time
	cacheDirty               bool
	cacheDirtyGeneration     uint64
	cacheStop                chan struct{}
	cacheDone                chan struct{}
	cacheSyncRequest         chan struct{}
	degraded                 bool
	mirrorDegradedSince      time.Time
	mirrorDegradedCause      error
	mirrorConflictAudit      func(context.Context, string, string, any, any) error
	mirrorDegradedAudit      func(context.Context) error
	cacheEncryptionKey       []byte
	syncing                  bool
	mirrorRecoveredAudit     func(context.Context, int64) error
	mirrorRecoveredNotify    func(MirrorRecovery)
	mirrorRecoveryPending    *MirrorRecovery
	mirrorDegradedNotify     func(MirrorDegradation)
	mirrorDegradationPending *MirrorDegradation
	runtimeFailureMu         sync.RWMutex
	runtimeFailureNotify     func(error)
}

type MirrorRecovery struct {
	Since     time.Time
	Duration  time.Duration
	Replayed  int64
	Conflicts int64
}

type MirrorDegradation struct {
	Since time.Time
	Cause error
}

var ErrDatabaseSync = errors.New("database mirror is reconciling")

func (db *instrumentedSQLDB) isSyncing() bool {
	db.cacheMu.RLock()
	defer db.cacheMu.RUnlock()
	return db.syncing
}

func (db *instrumentedSQLDB) markDegraded() bool {
	return db.markDegradedWithCause(errors.New("remote database is unreachable"))
}

func (db *instrumentedSQLDB) markDegradedWithCause(cause error) bool {
	db.cacheMu.Lock()
	if db.cacheDB == nil || db.cacheDirty || db.cacheSyncedAt.IsZero() {
		db.cacheMu.Unlock()
		return false
	}
	wasDegraded := db.degraded
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := db.setMirrorDegraded(ctx, true); err != nil {
		cancel()
		db.cacheMu.Unlock()
		return false
	}
	db.degraded = true
	if !wasDegraded {
		db.mirrorDegradedSince = time.Now().UTC()
		db.mirrorDegradedCause = cause
	}
	if wasDegraded {
		cancel()
		db.cacheMu.Unlock()
		return false
	}
	if cause == nil {
		cause = errors.New("remote database is unreachable")
	}
	degradation := MirrorDegradation{Since: db.mirrorDegradedSince, Cause: cause}
	audit := db.mirrorDegradedAudit
	notify := db.mirrorDegradedNotify
	if notify == nil {
		db.mirrorDegradationPending = &degradation
	}
	db.cacheMu.Unlock()
	cancel()
	if audit != nil {
		auditCtx, auditCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := audit(auditCtx); err != nil {
			log.Printf("ERROR could not record database degraded audit event: %v", err)
		}
		auditCancel()
	}
	if notify != nil {
		notify(degradation)
	}
	return true
}

func (db *instrumentedSQLDB) isDegraded() bool {
	db.cacheMu.RLock()
	defer db.cacheMu.RUnlock()
	return db.degraded && db.cacheDB != nil && !db.cacheDirty && !db.cacheSyncedAt.IsZero()
}

func (db *instrumentedSQLDB) setRuntimeFailureNotifier(notify func(error)) {
	db.runtimeFailureMu.Lock()
	db.runtimeFailureNotify = notify
	db.runtimeFailureMu.Unlock()
}

func (db *instrumentedSQLDB) reportIntegrityFailure(err error) {
	if err == nil {
		return
	}
	db.runtimeFailureMu.RLock()
	notify := db.runtimeFailureNotify
	db.runtimeFailureMu.RUnlock()
	if notify != nil {
		notify(err)
	}
}

func (db *instrumentedSQLDB) reportRuntimeFailure(err error) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrDatabaseSync) || errors.Is(err, sql.ErrNoRows) || isSQLiteBusy(err) {
		return
	}
	if !isDatabaseConnectionError(err) && !isCriticalLocalWriteError(err) {
		return
	}
	db.runtimeFailureMu.RLock()
	notify := db.runtimeFailureNotify
	db.runtimeFailureMu.RUnlock()
	if notify != nil {
		notify(err)
	}
}

func isCriticalLocalWriteError(err error) bool {
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"disk i/o error", "disk full", "database or disk is full", "readonly database", "read-only database", "permission denied", "database disk image is malformed", "sqlite_ioerr", "sqlite_full", "sqlite_readonly", "database mirror dirty state could not be persisted"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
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
	if err != nil && cached && !db.isDegraded() {
		rows, err = db.DB.QueryContext(queryCtx, query, args...)
	}
	if err != nil {
		db.noteRemoteFailure(err)
		if offlineDB, offlineQuery, ok := db.offlineCacheTarget(queryCtx, originalQuery); ok {
			rows, err = offlineDB.QueryContext(queryCtx, offlineQuery, args...)
		}
	}
	if err != nil {
		db.noteRemoteFailure(err)
		db.reportRuntimeFailure(err)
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
	var noteFailure func(error)
	if cached && !db.isDegraded() {
		fallback = func(dest ...any) error {
			remoteErr := db.DB.QueryRowContext(queryCtx, query, args...).Scan(dest...)
			if remoteErr == nil || errors.Is(remoteErr, sql.ErrNoRows) {
				return remoteErr
			}
			db.noteRemoteFailure(remoteErr)
			if offlineDB, offlineQuery, ok := db.offlineCacheTarget(queryCtx, originalQuery); ok {
				return offlineDB.QueryRowContext(queryCtx, offlineQuery, args...).Scan(dest...)
			}
			return remoteErr
		}
	} else if offlineDB, offlineQuery, ok := db.offlineCacheTarget(queryCtx, originalQuery); ok && !cached {
		noteFailure = db.noteRemoteFailure
		fallback = func(dest ...any) error {
			return offlineDB.QueryRowContext(queryCtx, offlineQuery, args...).Scan(dest...)
		}
	}
	return db.queryRow(queryCtx, query, cancel, func() *sql.Row { return target.QueryRowContext(queryCtx, targetQuery, args...) }, fallback, noteFailure, db.reportRuntimeFailure)
}

func (db *instrumentedSQLDB) queryRow(_ context.Context, query string, cancel context.CancelFunc, execute func() *sql.Row, fallback func(...any) error, noteFailure, reportFailure func(error)) *instrumentedRow {
	operation, table := sqlLabels(query)
	return &instrumentedRow{row: execute(), operation: operation, table: table, started: time.Now(), cancel: cancel, fallback: fallback, noteFailure: noteFailure, reportFailure: reportFailure}
}

func (db *instrumentedSQLDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*instrumentedTx, error) {
	timeout := 10 * time.Second
	if db.remote {
		timeout = 30 * time.Second
	}
	return db.beginTxWithTimeout(ctx, opts, timeout)
}

func (db *instrumentedSQLDB) beginTxWithTimeout(ctx context.Context, opts *sql.TxOptions, timeout time.Duration) (*instrumentedTx, error) {
	if db.isSyncing() {
		return nil, ErrDatabaseSync
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	txCtx, cancel := context.WithTimeout(ctx, timeout)
	started := time.Now()
	db.writeMu.Lock()
	if db.isSyncing() {
		db.writeMu.Unlock()
		cancel()
		return nil, ErrDatabaseSync
	}
	target, remote := db.writeDB, db.remote
	if db.isDegraded() && db.cacheWriteDB != nil {
		target, remote = db.cacheWriteDB, false
	}
	transaction, err := target.BeginTx(txCtx, opts)
	if err != nil {
		db.writeMu.Unlock()
		db.noteRemoteFailure(err)
		db.reportRuntimeFailure(err)
		cancel()
		recordSQL("transaction", "", time.Since(started), err)
		return nil, err
	}
	wrapped := &instrumentedTx{Tx: transaction, remote: remote, postgres: db.postgres && !db.isDegraded(), mysql: db.mysql && !db.isDegraded(), mssql: db.mssql && !db.isDegraded(), parent: db, started: started, cancel: cancel, ctx: txCtx, lockWriteMu: true}
	wrapped.stopContext = context.AfterFunc(txCtx, func() {
		_ = transaction.Rollback()
		wrapped.finish(txCtx.Err())
	})
	return wrapped, nil
}

// Transaction runs database-only work in a timed, instrumented write transaction.
func (db *instrumentedSQLDB) Transaction(ctx context.Context, timeout time.Duration, fn func(*instrumentedTx) error) error {
	if db.isSyncing() {
		return ErrDatabaseSync
	}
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
	var remoteAttempt bool
	var cacheWrites []cacheStatement
	var cacheWritePointer *[]cacheStatement
	if db.remote && db.cacheDB != nil && !db.isDegraded() {
		cacheWritePointer = &cacheWrites
	}
	for attempt := 0; attempt < 5; attempt++ {
		db.writeMu.Lock()
		if db.isSyncing() {
			db.writeMu.Unlock()
			return ErrDatabaseSync
		}
		beginStarted := time.Now()
		target, remote := db.writeDB, db.remote
		if db.isDegraded() && db.cacheWriteDB != nil {
			target, remote = db.cacheWriteDB, false
		}
		remoteAttempt = remote
		tx, beginErr := target.BeginTx(ctx, nil)
		waited += time.Since(beginStarted)
		err = beginErr
		if err == nil {
			wrapped := &instrumentedTx{Tx: tx, remote: remote, postgres: db.postgres && !db.isDegraded(), mysql: db.mysql && !db.isDegraded(), mssql: db.mssql && !db.isDegraded(), parent: db, cacheWrites: cacheWritePointer, started: beginStarted, ctx: ctx}
			if err = fn(wrapped); err == nil {
				err = wrapped.Commit()
				if err != nil && !remote {
					if rollbackErr := rollbackFailedSQLiteCommit(target); rollbackErr != nil {
						err = errors.Join(err, fmt.Errorf("rollback failed after commit error: %w", rollbackErr))
					}
				}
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
	db.noteRemoteFailure(err)
	if remoteAttempt && isDatabaseConnectionError(err) && db.isDegraded() {
		mirrorErr := db.runMirrorTransaction(ctx, fn)
		db.reportRuntimeFailure(mirrorErr)
		return mirrorErr
	}
	db.reportRuntimeFailure(err)
	return err
}

func rollbackFailedSQLiteCommit(target *sql.DB) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := target.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close sqlite rollback connection: %w", closeErr))
		}
	}()
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		message := strings.ToLower(err.Error())
		if strings.Contains(message, "no transaction") || strings.Contains(message, "no active transaction") {
			return nil
		}
		return err
	}
	return nil
}

func (db *instrumentedSQLDB) runMirrorTransaction(ctx context.Context, fn func(*instrumentedTx) error) error {
	if db.isSyncing() {
		return ErrDatabaseSync
	}
	if db.cacheWriteDB == nil || !db.isDegraded() {
		return errors.New("local SQLite mirror is unavailable for degraded writes")
	}
	transaction, err := db.cacheWriteDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	wrapped := &instrumentedTx{Tx: transaction, parent: db, started: time.Now(), ctx: ctx}
	if err := fn(wrapped); err != nil {
		_ = wrapped.Rollback()
		return err
	}
	return wrapped.Commit()
}

type instrumentedTx struct {
	*sql.Tx
	remote      bool
	postgres    bool
	mysql       bool
	mssql       bool
	parent      *instrumentedSQLDB
	cacheWrites *[]cacheStatement
	started     time.Time
	cancel      context.CancelFunc
	ctx         context.Context
	stopContext func() bool
	finishOnce  sync.Once
	lockWriteMu bool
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
		if tx.parent != nil {
			tx.parent.noteRemoteFailure(err)
			tx.parent.reportRuntimeFailure(err)
		}
		if tx.lockWriteMu && tx.parent != nil {
			tx.parent.writeMu.Unlock()
			tx.lockWriteMu = false
		}
		if tx.stopContext != nil {
			tx.stopContext()
			tx.stopContext = nil
		}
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
	query = rewriteDatabaseDialect(query, tx.remote, tx.postgres, tx.mysql, tx.mssql)
	queryCtx, cancel := tx.boundedContext(ctx, query)
	defer cancel()
	if tx.parent != nil && tx.parent.isDegraded() {
		if err := tx.parent.validateMirrorWrite(queryCtx, originalQuery); err != nil {
			return nil, err
		}
	}
	operation, table := sqlLabels(query)
	started := time.Now()
	result, err := tx.Tx.ExecContext(queryCtx, query, args...)
	if tx.parent != nil {
		tx.parent.noteRemoteFailure(err)
		tx.parent.reportRuntimeFailure(err)
	}
	recordSQL(operation, table, time.Since(started), err)
	if err == nil && tx.cacheWrites != nil {
		*tx.cacheWrites = append(*tx.cacheWrites, cacheStatement{query: originalQuery, args: cloneSQLArgs(args)})
	}
	return result, err
}

func (tx *instrumentedTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	query = rewriteDatabaseDialect(query, tx.remote, tx.postgres, tx.mysql, tx.mssql)
	queryCtx, cancel := tx.boundedContext(ctx, query)
	operation, table := sqlLabels(query)
	started := time.Now()
	rows, err := tx.Tx.QueryContext(queryCtx, query, args...)
	if err != nil {
		if tx.parent != nil {
			tx.parent.noteRemoteFailure(err)
			tx.parent.reportRuntimeFailure(err)
		}
		cancel()
	}
	recordSQL(operation, table, time.Since(started), err)
	return rows, err
}

func (tx *instrumentedTx) QueryRowContext(ctx context.Context, query string, args ...any) *instrumentedTxRow {
	query = rewriteDatabaseDialect(query, tx.remote, tx.postgres, tx.mysql, tx.mssql)
	queryCtx, cancel := tx.boundedContext(ctx, query)
	operation, table := sqlLabels(query)
	return &instrumentedTxRow{row: tx.Tx.QueryRowContext(queryCtx, query, args...), operation: operation, table: table, started: time.Now(), cancel: cancel, parent: tx.parent}
}

func (tx *instrumentedTx) boundedContext(ctx context.Context, query string) (context.Context, context.CancelFunc) {
	queryCtx, cancel := boundedQueryContext(ctx, query)
	if tx.ctx == nil {
		return queryCtx, cancel
	}
	stop := context.AfterFunc(tx.ctx, cancel)
	return queryCtx, func() {
		stop()
		cancel()
	}
}

func (tx *instrumentedTx) Prepare(query string) (*instrumentedTxStmt, error) {
	originalQuery := query
	query = rewriteDatabaseDialect(query, tx.remote, tx.postgres, tx.mysql, tx.mssql)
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
	parent    *instrumentedSQLDB
}

func (row *instrumentedTxRow) Scan(dest ...any) error {
	if row.cancel != nil {
		defer row.cancel()
	}
	err := row.row.Scan(dest...)
	if row.parent != nil {
		row.parent.noteRemoteFailure(err)
		row.parent.reportRuntimeFailure(err)
	}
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
	if db.isSyncing() {
		return nil, ErrDatabaseSync
	}
	originalQuery := query
	targetDB, usingMirror := db.writeDB, false
	if db.isDegraded() && db.cacheWriteDB != nil {
		targetDB, usingMirror = db.cacheWriteDB, true
		query = rewriteDatabaseSQL(query, false, false)
		if err := db.validateMirrorWrite(ctx, query); err != nil {
			return nil, err
		}
	} else {
		query = db.rewrite(query)
	}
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
		if db.isSyncing() {
			db.writeMu.Unlock()
			return nil, ErrDatabaseSync
		}
		beginStarted := time.Now()
		tx, beginErr := targetDB.BeginTx(ctx, nil)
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
	if db.mysql && !usingMirror && mysqlDuplicateIndex(err) && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "CREATE ") {
		err = nil
	}
	elapsed := time.Since(started)
	if waited > time.Second {
		log.Printf("WARN db.busy wait_ms=%d caller=%s", waited.Milliseconds(), operation)
	}
	metrics.DBWriteWait.Observe(waited.Seconds())
	recordSQL(operation, table, elapsed, err)
	db.noteRemoteFailure(err)
	if !usingMirror && db.remote && isDatabaseConnectionError(err) && db.isDegraded() {
		mirrorQuery := rewriteDatabaseSQL(originalQuery, false, false)
		if mirrorErr := db.validateMirrorWrite(ctx, mirrorQuery); mirrorErr != nil {
			combinedErr := errors.Join(err, mirrorErr)
			db.reportRuntimeFailure(combinedErr)
			return nil, combinedErr
		}
		mirrorResult, mirrorErr := db.execMirrorWrite(ctx, mirrorQuery, args...)
		if mirrorErr != nil {
			combinedErr := errors.Join(err, mirrorErr)
			db.reportRuntimeFailure(combinedErr)
			return nil, combinedErr
		}
		return mirrorResult, nil
	}
	if !usingMirror && db.remote && err == nil {
		db.applyCacheWrites(ctx, []cacheStatement{{query: originalQuery, args: cloneSQLArgs(args)}})
	}
	db.reportRuntimeFailure(err)
	return result, err
}

func (db *instrumentedSQLDB) execMirrorWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if db.isSyncing() {
		return nil, ErrDatabaseSync
	}
	if db.cacheWriteDB == nil || !db.isDegraded() {
		return nil, errors.New("local SQLite mirror is unavailable for degraded writes")
	}
	if err := db.validateMirrorWrite(ctx, query); err != nil {
		return nil, err
	}
	transaction, err := db.cacheWriteDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	result, err := transaction.ExecContext(ctx, query, args...)
	if err != nil {
		_ = transaction.Rollback()
		return nil, err
	}
	if err := transaction.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func (db *instrumentedSQLDB) rewrite(query string) string {
	return rewriteDatabaseDialect(query, db.remote, db.postgres && !db.isDegraded(), db.mysql && !db.isDegraded(), db.mssql && !db.isDegraded())
}

func rewriteDatabaseSQL(query string, remote, postgres bool) string {
	return rewriteDatabaseDialect(query, remote, postgres, false, false)
}

func rewriteDatabaseDialect(query string, remote, postgres, mysql bool, sqlserver ...bool) string {
	if !remote {
		return query
	}
	if postgres {
		query = rewritePostgresSQL(query)
	} else if mysql {
		query = rewriteMySQLSQL(query)
	} else if len(sqlserver) > 0 && sqlserver[0] {
		query = rewriteMSSQLSQL(query)
	}
	return rewriteLibSQLTables(query, true)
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
	"dataset_metadata", "rate_limits", "rate_limit_counters", "rate_limit_identity_groups", "rate_limit_identity_evictions", "rate_limit_identity_state", "ip_blocks", "audit_log", "audit_outbox", "scheduler_tasks", "scheduler_history", "update_check_state", "backups", "app_secrets", "owners", "api_tokens", "security_reports", "security_pgp_key_metadata", "security_thanks", "captcha_challenges", "zipcodes", "server_health_stats", "server_health_request_hours", "current_dataset_zipcodes",
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "sqlite_busy") || strings.Contains(message, "sqlite_locked") || strings.Contains(message, "database is locked")
}

func (db *instrumentedSQLDB) noteRemoteFailure(err error) {
	if !db.remote || !isDatabaseConnectionError(err) {
		return
	}
	db.markDegradedWithCause(err)
}

func isDatabaseConnectionError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, sql.ErrNoRows) {
		return false
	}
	var remoteErr remoteConnectionFailure
	if errors.As(err, &remoteErr) {
		return remoteErr.connection
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, sql.ErrConnDone) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	for _, networkErr := range []error{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE, syscall.ETIMEDOUT, syscall.EHOSTUNREACH, syscall.ENETUNREACH} {
		if errors.Is(err, networkErr) {
			return true
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"connection refused", "connection reset", "connection closed", "broken pipe", "dial tcp", "i/o timeout", "unexpected eof", "server closed the connection", "database is closed"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

type instrumentedRow struct {
	row           *sql.Row
	operation     string
	table         string
	started       time.Time
	cancel        context.CancelFunc
	fallback      func(...any) error
	noteFailure   func(error)
	reportFailure func(error)
}

func (row *instrumentedRow) Scan(dest ...any) error {
	defer row.cancel()
	err := row.row.Scan(dest...)
	if err != nil && row.noteFailure != nil {
		row.noteFailure(err)
	}
	if err != nil && row.fallback != nil {
		fallbackErr := row.fallback(dest...)
		if fallbackErr == nil {
			err = nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			err = errors.Join(err, fallbackErr)
		}
	}
	if err != nil {
		if row.reportFailure != nil {
			row.reportFailure(err)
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
	case "REPLACE":
		operation, marker = "replace", "INTO"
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
