package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitSchemaIndexesDefersIndexesUntilAfterTables(t *testing.T) {
	statements, indexes := splitSchemaIndexes(`
CREATE TABLE IF NOT EXISTS sample (id INTEGER PRIMARY KEY);
CREATE INDEX IF NOT EXISTS idx_sample_id ON sample(id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_sample_name ON sample(name);
`)
	if len(statements) != 1 || len(indexes) != 2 {
		t.Fatalf("schema phases contain %d table statements and %d indexes; want 1 and 2", len(statements), len(indexes))
	}
	if !strings.HasPrefix(strings.TrimSpace(statements[0]), "CREATE TABLE") {
		t.Fatalf("table schema statement changed: %#v", statements)
	}
	for _, statement := range indexes {
		upper := strings.ToUpper(strings.TrimSpace(statement))
		if !strings.HasPrefix(upper, "CREATE INDEX ") && !strings.HasPrefix(upper, "CREATE UNIQUE INDEX ") {
			t.Fatalf("non-index statement was deferred to the index phase: %q", statement)
		}
	}
}

func TestSchemaInitializationErrorNamesTableAndStatement(t *testing.T) {
	sentinel := errors.New("initialization failed")
	for _, test := range []struct {
		statement string
		table     string
	}{
		{statement: `CREATE TABLE IF NOT EXISTS "audit_log" (id INTEGER)`, table: "audit_log"},
		{statement: `CREATE INDEX IF NOT EXISTS idx_audit_time ON audit_log(timestamp)`, table: "audit_log"},
		{statement: `CREATE UNIQUE INDEX IF NOT EXISTS idx_token_public_id ON api_tokens(public_id)`, table: "api_tokens"},
		{statement: `INSERT INTO rate_limit_identity_state(id) VALUES(1)`, table: "rate_limit_identity_state"},
		{statement: `UPDATE scheduler_tasks SET enabled=1`, table: "scheduler_tasks"},
	} {
		t.Run(test.table, func(t *testing.T) {
			err := schemaInitializationError(test.statement, sentinel)
			if !errors.Is(err, sentinel) {
				t.Fatalf("schema error does not wrap cause: %v", err)
			}
			want := fmt.Sprintf("table %s, statement %q", test.table, test.statement)
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("schema error %q does not contain %q", err, want)
			}
		})
	}
}

func TestFinalSchemaStatementEmbedsDialectGeneratedColumns(t *testing.T) {
	apiTokens := `CREATE TABLE IF NOT EXISTS api_tokens (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, kind TEXT NOT NULL, name TEXT, revoked_at INTEGER)`
	mysqlTokens := finalSchemaStatement(apiTokens, true, false)
	for _, column := range []string{"primary_owner_id", "linked_owner_id", "linked_name"} {
		if !strings.Contains(mysqlTokens, column+" VARCHAR(255) GENERATED ALWAYS AS") {
			t.Errorf("MySQL API token schema omits generated column %q: %s", column, mysqlTokens)
		}
	}
	zipcodes := `CREATE TABLE IF NOT EXISTS zipcodes (zip_code INTEGER PRIMARY KEY, latitude TEXT, longitude TEXT)`
	mysqlZipcodes := finalSchemaStatement(zipcodes, true, false)
	mssqlZipcodes := finalSchemaStatement(zipcodes, false, true)
	for _, column := range []string{"latitude_numeric", "longitude_numeric"} {
		if !strings.Contains(mysqlZipcodes, column+" DECIMAL(20,8) GENERATED ALWAYS AS") {
			t.Errorf("MySQL ZIP schema omits generated column %q: %s", column, mysqlZipcodes)
		}
		if !strings.Contains(mssqlZipcodes, column+" AS (TRY_CONVERT(DECIMAL(20,8),") {
			t.Errorf("SQL Server ZIP schema omits computed column %q: %s", column, mssqlZipcodes)
		}
	}
	if strings.Contains(finalSchemaStatement(zipcodes, false, false), "latitude_numeric") {
		t.Fatal("SQLite/PostgreSQL schema received a dialect-specific generated column")
	}
}

func TestRuntimeFailureNotifierReportsCriticalSQLiteWriteErrorsOnly(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "runtime-failure.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	called := make(chan error, 1)
	db.SetRuntimeFailureNotifier(func(err error) { called <- err })
	_, err = db.conn.ExecContext(context.Background(), "INSERT INTO missing_runtime_table (id) VALUES (1)")
	if err == nil {
		t.Fatal("write to a missing table unexpectedly succeeded")
	}
	select {
	case notified := <-called:
		t.Fatalf("recoverable SQL error triggered runtime maintenance: %v", notified)
	default:
	}
	db.conn.reportRuntimeFailure(errors.New("disk I/O error"))
	select {
	case notified := <-called:
		if notified == nil || !strings.Contains(strings.ToLower(notified.Error()), "disk i/o") {
			t.Fatalf("runtime failure notification = %v, want critical SQLite write error", notified)
		}
	case <-time.After(time.Second):
		t.Fatal("critical SQLite write failure did not notify runtime maintenance")
	}
	degradedMirror := &instrumentedSQLDB{remote: true, degraded: true, cacheDB: &sql.DB{}, cacheWriteDB: &sql.DB{}}
	mirrorFailure := make(chan error, 1)
	degradedMirror.setRuntimeFailureNotifier(func(err error) { mirrorFailure <- err })
	degradedMirror.reportRuntimeFailure(errors.New("database or disk is full"))
	select {
	case notified := <-mirrorFailure:
		if notified == nil || !strings.Contains(strings.ToLower(notified.Error()), "disk is full") {
			t.Fatalf("degraded mirror failure notification = %v, want critical SQLite write error", notified)
		}
	case <-time.After(time.Second):
		t.Fatal("critical local mirror failure did not notify runtime maintenance")
	}
	db.conn.reportRuntimeFailure(remoteConnectionFailure{cause: errors.New("connection refused"), message: "connection refused", connection: true})
	select {
	case notified := <-called:
		if notified == nil || !strings.Contains(strings.ToLower(notified.Error()), "connection refused") {
			t.Fatalf("remote read failure notification = %v, want connection failure", notified)
		}
	case <-time.After(time.Second):
		t.Fatal("remote database connection failure did not notify runtime maintenance")
	}
}

func TestProbeWritePersistsRecoverySentinel(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "runtime-probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.ProbeWrite(context.Background()); err != nil {
		t.Fatalf("first recovery probe failed: %v", err)
	}
	var first string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM dataset_metadata WHERE key = 'maintenance_probe'`).Scan(&first); err != nil {
		t.Fatalf("read first recovery probe: %v", err)
	}
	time.Sleep(time.Millisecond)
	if err := db.ProbeWrite(context.Background()); err != nil {
		t.Fatalf("second recovery probe failed: %v", err)
	}
	var second string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM dataset_metadata WHERE key = 'maintenance_probe'`).Scan(&second); err != nil {
		t.Fatalf("read second recovery probe: %v", err)
	}
	if first == "" || second == "" || first == second {
		t.Fatalf("recovery probe values = %q then %q, want a persisted update", first, second)
	}
}

func TestOutdatedSchedulerSchemaResetsWithoutLegacyConversion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler-outdated.db")
	legacy, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE scheduler_tasks(task_name TEXT PRIMARY KEY, interval_seconds INTEGER NOT NULL, next_run INTEGER NOT NULL)`,
		`INSERT INTO scheduler_tasks(task_name,interval_seconds,next_run) VALUES('legacy-task',300,1900000000)`,
		`CREATE TABLE scheduler_history(id TEXT PRIMARY KEY, name TEXT NOT NULL, ran_at INTEGER NOT NULL, status TEXT NOT NULL)`,
		`INSERT INTO scheduler_history(id,name,ran_at,status) VALUES('legacy-history','legacy-task',1700000000,'success')`,
	}
	for _, statement := range statements {
		if _, err := legacy.Exec(statement); err != nil {
			_ = legacy.Close()
			t.Fatal(err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := InitializeWithPool(path, 25, 5, 5*time.Minute, time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, exists, err := db.GetScheduledTask("legacy-task"); err != nil || exists {
		t.Fatalf("legacy scheduled task survived specification reset: exists=%t error=%v", exists, err)
	}
	var taskRows, historyRows int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM scheduler_tasks`).Scan(&taskRows); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM scheduler_history`).Scan(&historyRows); err != nil {
		t.Fatal(err)
	}
	if taskRows != 0 || historyRows != 0 {
		t.Fatalf("rows after outdated schema reset: tasks=%d history=%d", taskRows, historyRows)
	}
}

func TestScheduledTaskRunRecoveryAndRetryState(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", now.Add(-time.Minute), true); err != nil {
		t.Fatal(err)
	}
	acquired, err := db.BeginScheduledTaskRun("task", "node-a", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin scheduled task acquired=%t, err=%v", acquired, err)
	}
	interrupted, err := db.RecoverInterruptedScheduledTasks(now.Add(time.Minute), "node-b", func(string) time.Duration { return 2 * time.Hour }, nil)
	if err != nil || len(interrupted) != 0 {
		t.Fatalf("recovery interrupted a live node lease: %v, err=%v", interrupted, err)
	}
	if err := db.CompleteScheduledTaskRun("task", "node-b", now.Add(time.Minute), now.Add(time.Minute+time.Second), nil); err != nil {
		t.Fatal(err)
	}
	state, exists, err := db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "running" {
		t.Fatalf("non-owner completion changed run state: %#v, exists=%t, err=%v", state, exists, err)
	}
	interrupted, err = db.RecoverInterruptedScheduledTasks(now.Add(2*time.Hour), "node-b", func(string) time.Duration { return time.Hour }, nil)
	if err != nil || len(interrupted) != 1 || !interrupted["task"].Equal(now.Add(-time.Minute)) {
		t.Fatalf("recovered tasks = %v, err=%v", interrupted, err)
	}
	state, exists, err = db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "interrupted" || !state.NextRun.Equal(now.Add(-time.Minute)) || state.FailCount != 0 || state.LastError != "" {
		t.Fatalf("interrupted state = %#v, exists=%t, err=%v", state, exists, err)
	}
	acquired, err = db.BeginScheduledTaskRun("task", "node-b", now.Add(2*time.Hour+time.Minute), time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin scheduled task after recovery acquired=%t, err=%v", acquired, err)
	}
	if err := db.CompleteScheduledTaskRun("task", "node-b", now.Add(2*time.Hour+time.Minute), now.Add(2*time.Hour+time.Minute+time.Second), errors.New("transient")); err != nil {
		t.Fatal(err)
	}
	if count, err := db.ConsecutiveScheduledTaskFailures("task", 3); err != nil || count != 1 {
		t.Fatalf("failure streak = %d, err=%v", count, err)
	}
	acquired, err = db.BeginScheduledTaskRun("task", "node-b", now.Add(2*time.Hour+2*time.Minute), time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin scheduled task for success acquired=%t, err=%v", acquired, err)
	}
	if err := db.RecordScheduledTaskRun("task", now.Add(2*time.Hour+2*time.Minute), now.Add(2*time.Hour+2*time.Minute+time.Second), nil); err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteScheduledTaskRun("task", "node-b", now.Add(2*time.Hour+2*time.Minute), now.Add(2*time.Hour+2*time.Minute+time.Second), nil); err != nil {
		t.Fatal(err)
	}
	if count, err := db.ConsecutiveScheduledTaskFailures("task", 3); err != nil || count != 0 {
		t.Fatalf("failure streak after success = %d, err=%v", count, err)
	}
	var historyCount int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM scheduler_history WHERE task_id='task'`).Scan(&historyCount); err != nil || historyCount != 3 {
		t.Fatalf("history rows = %d, err=%v; want interrupted, failed, success", historyCount, err)
	}
}

func TestRecoveryQueuesPersistedInterruptedTaskRegardlessOfAge(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	scheduled := now.Add(-30 * 24 * time.Hour)
	if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", scheduled, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`UPDATE scheduler_tasks SET last_status='interrupted',last_error='preserve this',fail_count=2 WHERE id='task'`); err != nil {
		t.Fatal(err)
	}

	queued, err := db.RecoverInterruptedScheduledTasks(now, "node-a", nil, nil)
	if err != nil || len(queued) != 1 || !queued["task"].Equal(scheduled) {
		t.Fatalf("recovered persisted interruption = %v, err=%v; want original schedule %s", queued, err, scheduled)
	}
	state, exists, err := db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "interrupted" || !state.NextRun.Equal(scheduled) || state.FailCount != 2 || state.LastError != "preserve this" {
		t.Fatalf("persisted interrupted task = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestSkippedScheduledOccurrenceIsRecordedWithoutCompletingActiveRun(t *testing.T) {
	db := testDB(t)
	scheduled := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("overlap", "@every 1m", scheduled, true); err != nil {
		t.Fatal(err)
	}
	acquired, err := db.BeginScheduledTaskRun("overlap", "node-a", scheduled, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin scheduled task acquired=%t, err=%v", acquired, err)
	}
	if err := db.RecordSkippedScheduledTaskOccurrenceContext(context.Background(), "overlap", scheduled.Add(time.Minute)); err != nil {
		t.Fatalf("record skipped occurrence: %v", err)
	}
	if err := db.RecordSkippedScheduledTaskOccurrenceContext(context.Background(), "overlap", scheduled.Add(time.Minute)); err != nil {
		t.Fatalf("repeat skipped occurrence callback: %v", err)
	}
	state, exists, err := db.GetScheduledTask("overlap")
	if err != nil || !exists || state.LastStatus != "running" || state.RunCount != 0 || state.FailCount != 0 {
		t.Fatalf("skipped occurrence changed active task state: %#v, exists=%t, err=%v", state, exists, err)
	}
	history, err := db.ListScheduledTaskHistory("overlap", 10)
	if err != nil || len(history) != 2 {
		t.Fatalf("history = %#v, err=%v; want running and skipped rows", history, err)
	}
	if history[0].Status != "skipped" || !history[0].StartedAt.Equal(scheduled.Add(time.Minute)) || !history[0].FinishedAt.Equal(scheduled.Add(time.Minute)) {
		t.Fatalf("latest history row = %#v, want the skipped scheduled occurrence", history[0])
	}
}

func TestRecoveryNormalizesUnknownHistoricalTaskStatusWithoutCountingFailure(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	for _, name := range []string{"legacy_unlocked", "legacy_live"} {
		if err := db.SaveScheduledTaskWithSchedule(name, "@every 1h", now.Add(-time.Minute), true); err != nil {
			t.Fatal(err)
		}
		if _, err := db.conn.Exec(`UPDATE scheduler_tasks SET last_status='legacy-state',last_error='preserve this',fail_count=4 WHERE id=?`, name); err != nil {
			t.Fatal(err)
		}
	}
	acquired, err := db.BeginScheduledTaskRun("legacy_live", "node-a", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin live task acquired=%t, err=%v", acquired, err)
	}
	if _, err := db.conn.Exec(`UPDATE scheduler_tasks SET last_status='legacy-state',last_error='preserve this',fail_count=4 WHERE id='legacy_live'`); err != nil {
		t.Fatal(err)
	}

	interrupted, err := db.RecoverInterruptedScheduledTasks(now.Add(time.Minute), "node-b", func(string) time.Duration { return 2 * time.Hour }, func(int) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(interrupted) != 1 || !interrupted["legacy_unlocked"].Equal(now.Add(-time.Minute)) {
		t.Fatalf("normalized tasks = %v; want only the unlocked legacy row", interrupted)
	}
	state, exists, err := db.GetScheduledTask("legacy_unlocked")
	if err != nil || !exists || state.LastStatus != "interrupted" || state.FailCount != 4 || state.LastError != "preserve this" {
		t.Fatalf("normalized legacy state = %#v, exists=%t, err=%v", state, exists, err)
	}
	state, exists, err = db.GetScheduledTask("legacy_live")
	if err != nil || !exists || state.LastStatus != "legacy-state" || state.FailCount != 4 || state.LastError != "preserve this" {
		t.Fatalf("live legacy state changed = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestInterruptScheduledTaskRunsReleasesOnlyOwnedLocks(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", now, true); err != nil {
		t.Fatal(err)
	}
	acquired, err := db.BeginScheduledTaskRun("task", "node-a", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("begin scheduled task acquired=%t, err=%v", acquired, err)
	}
	if err := db.InterruptScheduledTaskRuns("node-b", []string{"task"}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	state, exists, err := db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "running" {
		t.Fatalf("non-owner interruption changed run state: %#v, exists=%t, err=%v", state, exists, err)
	}
	if err := db.InterruptScheduledTaskRuns("node-a", []string{"task"}, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordScheduledTaskRun("task", now, now.Add(3*time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	state, exists, err = db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "interrupted" || state.FailCount != 0 || state.LastError != "" {
		t.Fatalf("interrupted state = %#v, exists=%t, err=%v", state, exists, err)
	}
	var holder sql.NullString
	var lockedAt sql.NullInt64
	if err := db.conn.QueryRow(`SELECT locked_by,locked_at FROM scheduler_tasks WHERE id='task'`).Scan(&holder, &lockedAt); err != nil || holder.Valid || lockedAt.Valid {
		t.Fatalf("interrupted task lock holder=%v timestamp=%v err=%v", holder, lockedAt, err)
	}
}

func TestInterruptedRunPreservesEarlierFailureCountersAndError(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", now, true); err != nil {
		t.Fatal(err)
	}
	started := now.Add(-2 * time.Hour)
	acquired, err := db.BeginScheduledTaskRun("task", "node-a", started, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("initial run acquired=%t, err=%v", acquired, err)
	}
	if err := db.CompleteScheduledTaskRun("task", "node-a", started, started.Add(time.Second), errors.New("previous failure")); err != nil {
		t.Fatal(err)
	}
	started = now.Add(-time.Minute)
	acquired, err = db.BeginScheduledTaskRun("task", "node-a", started, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("second run acquired=%t, err=%v", acquired, err)
	}
	interrupted, err := db.RecoverInterruptedScheduledTasks(now, "node-a", nil, nil)
	if err != nil || len(interrupted) != 1 {
		t.Fatalf("own-node recovery = %v, err=%v", interrupted, err)
	}
	state, exists, err := db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "interrupted" || state.FailCount != 1 || state.LastError != "previous failure" {
		t.Fatalf("recovered state = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestScheduledTaskLockIsAtomicAndRecoveryChecksCLIPID(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", now, true); err != nil {
		t.Fatal(err)
	}
	acquired, err := db.BeginScheduledTaskRun("task", "cli:4242", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("initial lock acquired=%t, err=%v", acquired, err)
	}
	acquired, err = db.BeginScheduledTaskRun("task", "node-b", now.Add(time.Minute), time.Hour)
	if err != nil || acquired {
		t.Fatalf("competing live lease acquired=%t, err=%v", acquired, err)
	}
	interrupted, err := db.RecoverInterruptedScheduledTasks(now.Add(time.Minute), "node-b", func(string) time.Duration { return 2 * time.Hour }, func(pid int) bool { return pid == 4242 })
	if err != nil || len(interrupted) != 0 {
		t.Fatalf("live CLI lock recovery = %v, err=%v", interrupted, err)
	}
	interrupted, err = db.RecoverInterruptedScheduledTasks(now.Add(2*time.Minute), "node-b", func(string) time.Duration { return 2 * time.Hour }, func(int) bool { return false })
	if err != nil || len(interrupted) != 1 {
		t.Fatalf("dead CLI lock recovery = %v, err=%v", interrupted, err)
	}
	state, exists, err := db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "interrupted" || state.FailCount != 0 || state.LastError != "" {
		t.Fatalf("recovered CLI task = %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestRecoveryChecksSameHostNodePIDWithoutInterruptingOtherHosts(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		name      string
		holder    string
		alive     bool
		wantStale bool
	}{
		{name: "live same-host node", holder: "node:host-a:4242", alive: true},
		{name: "dead same-host node", holder: "node:host-a:4242", wantStale: true},
		{name: "different-host node", holder: "node:host-b:4242", wantStale: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := testDB(t)
			if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", now, true); err != nil {
				t.Fatal(err)
			}
			acquired, err := db.BeginScheduledTaskRun("task", test.holder, now, time.Hour)
			if err != nil || !acquired {
				t.Fatalf("begin scheduled task acquired=%t, err=%v", acquired, err)
			}
			interrupted, err := db.RecoverInterruptedScheduledTasks(now.Add(time.Minute), "node:host-a:9999", func(string) time.Duration { return 2 * time.Hour }, func(int) bool { return test.alive })
			if err != nil || (len(interrupted) == 1) != test.wantStale {
				t.Fatalf("recovered tasks=%v, err=%v, want stale=%t", interrupted, err, test.wantStale)
			}
		})
	}
}

func TestStaleScheduledTaskLockCanBeTakenOverAndInterrupted(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.SaveScheduledTaskWithSchedule("task", "@every 1h", now, true); err != nil {
		t.Fatal(err)
	}
	acquired, err := db.BeginScheduledTaskRun("task", "node-a", now, 10*time.Minute)
	if err != nil || !acquired {
		t.Fatalf("initial lock acquired=%t, err=%v", acquired, err)
	}
	acquired, err = db.BeginScheduledTaskRun("task", "node-b", now.Add(11*time.Minute), 10*time.Minute)
	if err != nil || !acquired {
		t.Fatalf("stale lock takeover acquired=%t, err=%v", acquired, err)
	}
	var statuses []string
	rows, err := db.conn.Query(`SELECT status FROM scheduler_history WHERE task_id='task' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		statuses = append(statuses, status)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 2 || statuses[0] != "interrupted" || statuses[1] != "running" {
		t.Fatalf("run history after takeover = %v", statuses)
	}
	if err := db.CompleteScheduledTaskRun("task", "node-a", now, now.Add(12*time.Minute), errors.New("late completion")); err != nil {
		t.Fatal(err)
	}
	state, exists, err := db.GetScheduledTask("task")
	if err != nil || !exists || state.LastStatus != "running" || state.FailCount != 0 {
		t.Fatalf("former owner completion changed new run: %#v, exists=%t, err=%v", state, exists, err)
	}
}

func TestSQLiteReadPoolIsQueryOnly(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "pool.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if db.conn.DB == db.conn.writeDB {
		t.Fatal("read and write pools share a handle")
	}
	if _, err := db.conn.DB.ExecContext(context.Background(), `CREATE TABLE read_pool_write (id INTEGER)`); err == nil {
		t.Fatal("read pool accepted DDL")
	}
	var journal string
	if err := db.conn.writeDB.QueryRowContext(context.Background(), `PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" {
		t.Fatalf("journal mode = %q, want wal", journal)
	}
}

func TestSQLiteReadPoolAllowsZeroIdleConnections(t *testing.T) {
	db, err := InitializeWithPool(filepath.Join(t.TempDir(), "zero-idle.db"), 2, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.conn.QueryContext(context.Background(), `SELECT 1`)
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if idle := db.conn.DB.Stats().Idle; idle != 0 {
		t.Fatalf("read pool retained %d idle connections with max_idle=0", idle)
	}
}

func TestLibSQLTableAndIndexPrefix(t *testing.T) {
	statement := `CREATE INDEX IF NOT EXISTS idx_rate_limits_expiry ON rate_limits(expires_at)`
	if got := rewriteLibSQLTables(statement, false); got != statement {
		t.Fatalf("SQLite statement changed: %q", got)
	}
	want := `CREATE INDEX IF NOT EXISTS srv_idx_rate_limits_expiry ON srv_rate_limits(expires_at)`
	if got := rewriteLibSQLTables(statement, true); got != want {
		t.Fatalf("remote statement = %q, want %q", got, want)
	}
	query := `SELECT id FROM owners WHERE id IN (SELECT owner_id FROM api_tokens)`
	if got, expected := rewriteLibSQLTables(query, true), `SELECT id FROM srv_owners WHERE id IN (SELECT owner_id FROM srv_api_tokens)`; got != expected {
		t.Fatalf("remote query = %q, want %q", got, expected)
	}
	if got, expected := rewriteLibSQLTables(`INSERT INTO audit_outbox(id,event_json) VALUES(?,?)`, true), `INSERT INTO srv_audit_outbox(id,event_json) VALUES(?,?)`; got != expected {
		t.Fatalf("remote audit outbox query = %q, want %q", got, expected)
	}
}

func TestRedactRemoteCredential(t *testing.T) {
	parsed, err := url.Parse("libsql://user:password@db.example.test?authToken=query-secret&region=us")
	if err != nil {
		t.Fatal(err)
	}
	message := redactRemoteCredential("connect failed user password query-secret separate-secret", parsed, "separate-secret")
	for _, secret := range []string{"user", "password", "query-secret", "separate-secret"} {
		if strings.Contains(message, secret) {
			t.Errorf("redacted error still contains %q: %s", secret, message)
		}
	}
}

func TestSQLiteConcurrentReadersAndWriters(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "concurrent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `CREATE TABLE concurrency_probe (value INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	errCh := make(chan error, 40)
	for index := 0; index < 20; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				if _, err := db.conn.ExecContext(ctx, `INSERT INTO concurrency_probe(value) VALUES(1)`); err != nil {
					if ctx.Err() == nil {
						errCh <- err
					}
					return
				}
			}
		}()
		workers.Add(1)
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				var count int
				if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM concurrency_probe`).Scan(&count); err != nil {
					if ctx.Err() == nil {
						errCh <- err
					}
					return
				}
			}
		}()
	}
	workers.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent database operation: %v", err)
	}
}

func TestSQLiteTransactionFailuresLeaveWriterUsable(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "transaction-failure.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, statement := range []string{
		`CREATE TABLE transaction_parents (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE transaction_children (parent_id INTEGER REFERENCES transaction_parents(id) DEFERRABLE INITIALLY DEFERRED)`,
	} {
		if _, err := db.conn.writeDB.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("create transaction failure fixture: %v", err)
		}
	}

	callbackFailure := errors.New("injected callback failure")
	err = db.Transaction(context.Background(), time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(context.Background(), `INSERT INTO transaction_parents(id) VALUES(10)`); err != nil {
			return err
		}
		return callbackFailure
	})
	if !errors.Is(err, callbackFailure) {
		t.Fatalf("callback failure = %v, want wrapped sentinel", err)
	}
	if err := db.Transaction(context.Background(), time.Second, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO transaction_parents(id) VALUES(1)`)
		return err
	}); err != nil {
		t.Fatalf("writer after callback rollback: %v", err)
	}
	var rolledBack int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM transaction_parents WHERE id = 10`).Scan(&rolledBack); err != nil || rolledBack != 0 {
		t.Fatalf("callback transaction rows = %d, err=%v; want rollback", rolledBack, err)
	}

	err = db.Transaction(context.Background(), time.Second, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO transaction_children(parent_id) VALUES(2)`)
		return err
	})
	if err == nil {
		t.Fatal("deferred foreign-key violation unexpectedly committed")
	}
	if err := db.Transaction(context.Background(), time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(context.Background(), `INSERT INTO transaction_parents(id) VALUES(2)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(context.Background(), `INSERT INTO transaction_children(parent_id) VALUES(2)`)
		return err
	}); err != nil {
		t.Fatalf("writer after failed commit: %v", err)
	}
}

func TestSQLiteFileURLAndAbsolutePathShareFile(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shared-path.db")
	fileURL := "file://" + filepath.ToSlash(dbPath)
	db, err := Initialize(fileURL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.Transaction(ctx, time.Second, func(tx *instrumentedTx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO dataset_metadata(key, value) VALUES(?, ?)`, "path_contract", "same-file")
		return err
	}); err != nil {
		_ = db.Close()
		t.Fatalf("write through file URL: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Initialize(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var value string
	if err := db.conn.QueryRowContext(ctx, `SELECT value FROM dataset_metadata WHERE key = ?`, "path_contract").Scan(&value); err != nil || value != "same-file" {
		t.Fatalf("absolute-path read = %q, err=%v; want data from file URL", value, err)
	}
}

func testDB(t *testing.T) *DB {
	t.Helper()
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func TestInMemoryDatabasesAreIsolated(t *testing.T) {
	first, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if _, err := first.conn.ExecContext(context.Background(), `INSERT INTO dataset_metadata(key,value) VALUES('isolation-test','first')`); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := second.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM dataset_metadata WHERE key='isolation-test'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("second in-memory database sees %d rows from the first", count)
	}
}

func TestZipcodeDatabaseQueries(t *testing.T) {
	db := testDB(t)
	if err := db.LoadFromJSON([]byte("{")); err == nil {
		t.Fatal("LoadFromJSON accepted malformed JSON")
	}
	data := []byte(`[
		{"state":"CA","city":"Beverly Hills","county":"Los Angeles","zip_code":90210,"latitude":34.0901,"longitude":-118.4065},
		{"state":"CA","city":"Los Angeles","county":"Los Angeles","zip_code":90001,"latitude":"33.9731","longitude":"-118.2479"},
		{"state":"NY","city":"New York","county":"New York","zip_code":10001,"latitude":40.7506,"longitude":-73.9972}
	]`)
	if err := db.LoadFromJSON(data); err != nil {
		t.Fatal(err)
	}
	if err := db.LoadFromJSON(data); err != nil {
		t.Fatalf("repeat load should skip unchanged data: %v", err)
	}

	zip, err := db.SearchByZipCode(90210)
	if err != nil || zip == nil || zip.City != "Beverly Hills" || zip.GetLatitudeString() != "34.090100" || zip.GetLongitudeString() != "-118.406500" {
		t.Fatalf("SearchByZipCode = %#v, %v", zip, err)
	}
	if zip, err := db.SearchByZipCode(12345); err != nil || zip != nil {
		t.Fatalf("missing zip = %#v, %v", zip, err)
	}
	if zip, err := db.SearchByCity("los angeles"); err != nil || len(zip) != 1 {
		t.Fatalf("SearchByCity = %#v, %v", zip, err)
	}
	if zip, err := db.SearchByState("ca"); err != nil || len(zip) != 2 {
		t.Fatalf("SearchByState = %#v, %v", zip, err)
	}
	if zip, err := db.SearchByStateAndCity("ca", "LOS ANGELES"); err != nil || len(zip) != 1 {
		t.Fatalf("SearchByStateAndCity = %#v, %v", zip, err)
	}
	if zip, err := db.SearchByPrefix("90"); err != nil || len(zip) != 2 {
		t.Fatalf("SearchByPrefix = %#v, %v", zip, err)
	}
	if suggestions, err := db.AutoComplete(" ", 0); err != nil || len(suggestions) != 0 {
		t.Fatalf("empty autocomplete = %#v, %v", suggestions, err)
	}
	if suggestions, err := db.AutoComplete("los", 0); err != nil || len(suggestions) != 1 || suggestions[0] != "Los Angeles, CA" {
		t.Fatalf("city autocomplete = %#v, %v", suggestions, err)
	}
	if suggestions, err := db.AutoComplete("NY", 10); err != nil || len(suggestions) != 1 || suggestions[0] != "New York, NY" {
		t.Fatalf("state autocomplete = %#v, %v", suggestions, err)
	}
	stats, err := db.GetStats()
	if err != nil || stats["total_zipcodes"] != 3 || stats["total_states"] != 2 || stats["total_cities"] != 3 {
		t.Fatalf("stats = %#v, %v", stats, err)
	}
	if zip, err := db.GetRandom(); err != nil || zip == nil {
		t.Fatalf("random zip = %#v, %v", zip, err)
	}
}

func TestZipcodeInsertRollbackAndCoordinates(t *testing.T) {
	db := testDB(t)
	duplicate := []byte(`[{"state":"CA","city":"A","zip_code":90210},{"state":"CA","city":"B","zip_code":90210}]`)
	if err := db.LoadFromJSON(duplicate); err == nil || !strings.Contains(err.Error(), "index 1") {
		t.Fatalf("duplicate insert error = %v", err)
	}
	stats, err := db.GetStats()
	if err != nil || stats["total_zipcodes"] != 0 {
		t.Fatalf("failed load was not rolled back: %#v, %v", stats, err)
	}

	if got := (&Zipcode{}).GetLatitudeString(); got != "" {
		t.Fatalf("nil latitude = %q", got)
	}
	if got := (&Zipcode{Latitude: "raw"}).GetLatitudeString(); got != "raw" {
		t.Fatalf("string latitude = %q", got)
	}
	if got := (&Zipcode{Latitude: 12.5}).GetLatitudeString(); got != "12.500000" {
		t.Fatalf("float latitude = %q", got)
	}
	if got := (&Zipcode{Latitude: 7}).GetLatitudeString(); got != "7" {
		t.Fatalf("integer latitude = %q", got)
	}
	if got := (&Zipcode{}).GetLongitudeString(); got != "" {
		t.Fatalf("nil longitude = %q", got)
	}
	if got := (&Zipcode{Longitude: "raw"}).GetLongitudeString(); got != "raw" {
		t.Fatalf("string longitude = %q", got)
	}
	if got := (&Zipcode{Longitude: 12.5}).GetLongitudeString(); got != "12.500000" {
		t.Fatalf("float longitude = %q", got)
	}
	if got := (&Zipcode{Longitude: 7}).GetLongitudeString(); got != "7" {
		t.Fatalf("integer longitude = %q", got)
	}
}

func TestSearchWithinRadiusValidatesAndSortsResults(t *testing.T) {
	db := testDB(t)
	data := []byte(`[{
		"state":"CA","city":"Beverly Hills","zip_code":90210,"latitude":34.0901,"longitude":-118.4065
	},{
		"state":"CA","city":"Los Angeles","zip_code":90001,"latitude":33.9731,"longitude":-118.2479
	},{
		"state":"AK","city":"West Point","zip_code":99501,"latitude":0,"longitude":179.9
	},{
		"state":"AK","city":"East Point","zip_code":99502,"latitude":0,"longitude":-179.9
	}]`)
	if err := db.LoadFromJSON(data); err != nil {
		t.Fatal(err)
	}
	results, err := db.SearchWithinRadius(34.09, -118.40, 10)
	if err != nil || len(results) != 1 || results[0].Zipcode.ZipCode != 90210 {
		t.Fatalf("nearby ZIP results = %#v, %v", results, err)
	}
	wrapped, err := db.SearchWithinRadius(0, 179.9, 20)
	if err != nil || len(wrapped) != 2 {
		t.Fatalf("dateline results = %#v, %v", wrapped, err)
	}
	for _, tc := range []struct{ lat, lon, radius float64 }{
		{91, 0, 1}, {0, 181, 1}, {0, 0, 0}, {math.NaN(), 0, 1}, {0, math.Inf(1), 1}, {0, 0, math.Inf(1)}, {0, 0, 101},
	} {
		if _, err := db.SearchWithinRadius(tc.lat, tc.lon, tc.radius); err == nil {
			t.Errorf("SearchWithinRadius(%v, %v, %v) accepted invalid input", tc.lat, tc.lon, tc.radius)
		}
	}
}
