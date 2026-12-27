package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync"
	"syscall"
	"testing"
	"time"
)

const timeoutProbeDriverName = "zipcodes_timeout_probe"

var (
	timeoutProbeDriverOnce sync.Once
	timeoutProbeDeadlines  chan time.Time
)

type timeoutProbeDriver struct{}

func (timeoutProbeDriver) Open(string) (driver.Conn, error) {
	return timeoutProbeConn{}, nil
}

type timeoutProbeConn struct{}

func (timeoutProbeConn) Prepare(string) (driver.Stmt, error) {
	return timeoutProbeStmt{}, nil
}

func (timeoutProbeConn) Close() error { return nil }

func (timeoutProbeConn) Begin() (driver.Tx, error) { return timeoutProbeTx{}, nil }

func (timeoutProbeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return timeoutProbeTx{}, nil
}

func (timeoutProbeConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	timeoutProbeDeadlines <- deadlineOf(ctx)
	return timeoutProbeRows{}, nil
}

func (timeoutProbeConn) ExecContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	timeoutProbeDeadlines <- deadlineOf(ctx)
	return driver.RowsAffected(1), nil
}

type timeoutProbeStmt struct{}

func (timeoutProbeStmt) Close() error  { return nil }
func (timeoutProbeStmt) NumInput() int { return -1 }

func (timeoutProbeStmt) Exec([]driver.Value) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (timeoutProbeStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("query not supported")
}

func (timeoutProbeStmt) ExecContext(ctx context.Context, _ []driver.NamedValue) (driver.Result, error) {
	timeoutProbeDeadlines <- deadlineOf(ctx)
	return driver.RowsAffected(1), nil
}

type timeoutProbeTx struct{}

func (timeoutProbeTx) Commit() error   { return nil }
func (timeoutProbeTx) Rollback() error { return nil }

type timeoutProbeRows struct{}

func (timeoutProbeRows) Columns() []string { return []string{"value"} }
func (timeoutProbeRows) Close() error      { return nil }
func (timeoutProbeRows) Next([]driver.Value) error {
	return io.EOF
}

func deadlineOf(ctx context.Context) time.Time {
	deadline, _ := ctx.Deadline()
	return deadline
}

func openTimeoutProbeDB(t *testing.T) (*instrumentedSQLDB, <-chan time.Time) {
	t.Helper()
	timeoutProbeDriverOnce.Do(func() {
		sql.Register(timeoutProbeDriverName, timeoutProbeDriver{})
	})
	timeoutProbeDeadlines = make(chan time.Time, 2)
	db, err := sql.Open(timeoutProbeDriverName, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &instrumentedSQLDB{DB: db, writeDB: db, remote: true}, timeoutProbeDeadlines
}

func assertDMLTimeout(t *testing.T, deadlines <-chan time.Time) {
	t.Helper()
	select {
	case deadline := <-deadlines:
		remaining := time.Until(deadline)
		if deadline.IsZero() || remaining <= 0 || remaining > writeQueryTimeout {
			t.Fatalf("SQL driver received deadline %s (%s remaining), want a positive deadline no longer than %s", deadline, remaining, writeQueryTimeout)
		}
	case <-time.After(time.Second):
		t.Fatal("SQL driver did not execute the expected statement")
	}
}

func TestQueryTimeoutClassifications(t *testing.T) {
	tests := []struct {
		query string
		want  time.Duration
	}{
		{query: `SELECT id FROM owners WHERE id = ?`, want: simpleQueryTimeout},
		{query: `SELECT z.zip FROM zipcodes z JOIN states s ON s.code = z.state`, want: complexQueryTimeout},
		{query: `SELECT status, COUNT(*) FROM security_reports GROUP BY status`, want: reportQueryTimeout},
		{query: `UPDATE owners SET last_seen_at = ? WHERE id = ?`, want: writeQueryTimeout},
	}
	for _, test := range tests {
		if got := queryTimeout(test.query); got != test.want {
			t.Errorf("queryTimeout(%q) = %s, want %s", test.query, got, test.want)
		}
	}
}

func TestDatabaseConnectionErrorClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "refused", err: syscall.ECONNREFUSED, want: true},
		{name: "closed database handle", err: errors.New("sql: database is closed"), want: true},
		{name: "connection reset text", err: errors.New("remote connection reset by peer"), want: true},
		{name: "query canceled", err: context.Canceled},
		{name: "query deadline", err: context.DeadlineExceeded},
		{name: "remote ping deadline", err: remoteConnectionFailure{cause: context.DeadlineExceeded, message: "remote ping deadline", connection: true}, want: true},
		{name: "remote authentication rejection", err: remoteConnectionFailure{cause: errors.New("unauthorized"), message: "unauthorized", connection: false}},
		{name: "missing row", err: sql.ErrNoRows},
		{name: "constraint", err: errors.New("constraint failed")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isDatabaseConnectionError(test.err); got != test.want {
				t.Fatalf("isDatabaseConnectionError(%v) = %v, want %v", test.err, got, test.want)
			}
		})
	}
}

func TestBoundedQueryContextPreservesEarlierCallerDeadline(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), time.Second)
	defer cancelParent()
	ctx, cancel := boundedQueryContext(parent, `SELECT z.zip FROM zipcodes z JOIN states s ON s.code = z.state`)
	defer cancel()
	parentDeadline, ok := parent.Deadline()
	if !ok {
		t.Fatal("caller context has no deadline")
	}
	queryDeadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("query context has no deadline")
	}
	if queryDeadline.After(parentDeadline) {
		t.Fatalf("query deadline %s extends caller deadline %s", queryDeadline, parentDeadline)
	}
}

func TestBoundedQueryContextAddsDefaultDeadline(t *testing.T) {
	ctx, cancel := boundedQueryContext(context.Background(), `SELECT id FROM owners WHERE id = ?`)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("query context has no deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > simpleQueryTimeout {
		t.Fatalf("simple query timeout remaining = %s, want a positive duration no greater than %s", remaining, simpleQueryTimeout)
	}
}

func TestQueryAddsDefaultDeadline(t *testing.T) {
	db, deadlines := openTimeoutProbeDB(t)
	rows, err := db.Query(`SELECT value FROM timeout_probe`)
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case deadline := <-deadlines:
		remaining := time.Until(deadline)
		if deadline.IsZero() || remaining <= 0 || remaining > simpleQueryTimeout {
			t.Fatalf("direct Query deadline = %s (%s remaining), want a positive deadline no longer than %s", deadline, remaining, simpleQueryTimeout)
		}
	case <-time.After(time.Second):
		t.Fatal("direct Query did not use the instrumented query path")
	}
}

func TestBoundedQueryContextRetainsCallerCancellation(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancelParent()
	ctx, cancel := boundedQueryContext(parent, `SELECT id FROM owners WHERE id = ?`)
	defer cancel()
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("query context error = %v, want caller deadline", ctx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("query context did not inherit caller cancellation")
	}
}

func TestBoundedQueryContextUsesOperationTimeoutOverride(t *testing.T) {
	ctx := withDatabaseQueryTimeout(context.Background(), migrationDatabaseOperationTimeout)
	queryCtx, cancel := boundedQueryContext(ctx, `UPDATE owners SET last_seen_at = ? WHERE id = ?`)
	defer cancel()
	deadline, ok := queryCtx.Deadline()
	if !ok {
		t.Fatal("migration query context has no deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 4*time.Minute || remaining > migrationDatabaseOperationTimeout {
		t.Fatalf("migration query timeout remaining = %s, want a duration close to %s", remaining, migrationDatabaseOperationTimeout)
	}
}

func TestBoundedQueryContextOverridePreservesEarlierCallerDeadline(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), time.Second)
	defer cancelParent()
	ctx := withDatabaseQueryTimeout(parent, migrationDatabaseOperationTimeout)
	queryCtx, cancel := boundedQueryContext(ctx, `SELECT id FROM owners WHERE id = ?`)
	defer cancel()
	parentDeadline, ok := parent.Deadline()
	if !ok {
		t.Fatal("caller context has no deadline")
	}
	queryDeadline, ok := queryCtx.Deadline()
	if !ok {
		t.Fatal("migration query context has no deadline")
	}
	if queryDeadline.After(parentDeadline) {
		t.Fatalf("query deadline %s extends caller deadline %s", queryDeadline, parentDeadline)
	}
}

func TestBeginTxTimeoutCoversCommitSpan(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `CREATE TABLE tx_timeout_probe(value TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.conn.beginTxWithTimeout(context.Background(), nil, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	_, statementErr := tx.ExecContext(context.Background(), `INSERT INTO tx_timeout_probe(value) VALUES(?)`, "late")
	if !errors.Is(statementErr, context.DeadlineExceeded) && !errors.Is(statementErr, sql.ErrTxDone) {
		t.Fatalf("transaction statement error = %v, want the timed-out transaction to be closed", statementErr)
	}
	if err := tx.Commit(); !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("expired transaction commit error = %v, want a timeout or completed-transaction error", err)
	}
	var count int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM tx_timeout_probe`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("timed-out transaction committed %d rows", count)
	}
}

func TestDatabaseWritesAreRejectedDuringMirrorReconciliation(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `CREATE TABLE sync_guard_probe(value TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	db.conn.cacheMu.Lock()
	db.conn.syncing = true
	db.conn.cacheMu.Unlock()
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO sync_guard_probe(value) VALUES(?)`, "blocked"); !errors.Is(err, ErrDatabaseSync) {
		t.Fatalf("direct write during reconciliation error=%v, want ErrDatabaseSync", err)
	}
	if err := db.Transaction(context.Background(), time.Second, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO sync_guard_probe(value) VALUES(?)`, "blocked")
		return err
	}); !errors.Is(err, ErrDatabaseSync) {
		t.Fatalf("transaction during reconciliation error=%v, want ErrDatabaseSync", err)
	}
	if _, err := db.conn.BeginTx(context.Background(), nil); !errors.Is(err, ErrDatabaseSync) {
		t.Fatalf("BeginTx during reconciliation error=%v, want ErrDatabaseSync", err)
	}
}

func TestBeginTxCommitCancelsTransactionContext(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `CREATE TABLE tx_cancel_probe(value TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.conn.beginTxWithTimeout(context.Background(), nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(context.Background(), `INSERT INTO tx_cancel_probe(value) VALUES(?)`, "committed"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if tx.cancel != nil {
		t.Fatal("committed transaction retained its timeout context")
	}
	var count int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM tx_cancel_probe`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("committed transaction wrote %d rows, want 1", count)
	}
}

func TestTransactionExecAppliesStatementTimeout(t *testing.T) {
	db, deadlines := openTimeoutProbeDB(t)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(context.Background(), `UPDATE owners SET last_seen_at=? WHERE id=?`, time.Now().Unix(), "owner"); err != nil {
		t.Fatal(err)
	}
	assertDMLTimeout(t, deadlines)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedTransactionExecAppliesStatementTimeout(t *testing.T) {
	db, deadlines := openTimeoutProbeDB(t)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`UPDATE owners SET last_seen_at=? WHERE id=?`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stmt.Exec(time.Now().Unix(), "owner"); err != nil {
		t.Fatal(err)
	}
	assertDMLTimeout(t, deadlines)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
