package database

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"
	"time"
)

type mirrorJournalEntry struct {
	seq           int64
	table         string
	rowKey        string
	op            string
	rowData       sql.NullString
	baseUpdatedAt sql.NullString
	baseRow       sql.NullString
}

func (db *instrumentedSQLDB) replayMirrorJournal(ctx context.Context) error {
	for {
		entry, err := db.nextMirrorJournalEntry(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := db.replayMirrorJournalEntry(ctx, entry); err != nil {
			return fmt.Errorf("replay mirror journal sequence %d: %w", entry.seq, err)
		}
		localTx, err := db.cacheWriteDB.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin local replay accounting for sequence %d: %w", entry.seq, err)
		}
		if _, err := localTx.ExecContext(ctx, `DELETE FROM mirror_journal WHERE seq=?`, entry.seq); err != nil {
			_ = localTx.Rollback()
			return fmt.Errorf("remove committed mirror journal sequence %d: %w", entry.seq, err)
		}
		if _, err := localTx.ExecContext(ctx, `UPDATE mirror_control SET replayed_count=replayed_count+1 WHERE id=1`); err != nil {
			_ = localTx.Rollback()
			return fmt.Errorf("count replayed mirror sequence %d: %w", entry.seq, err)
		}
		if err := localTx.Commit(); err != nil {
			return fmt.Errorf("commit local replay accounting for sequence %d: %w", entry.seq, err)
		}
	}
}

func (db *instrumentedSQLDB) nextMirrorJournalEntry(ctx context.Context) (mirrorJournalEntry, error) {
	var entry mirrorJournalEntry
	err := db.cacheWriteDB.QueryRowContext(ctx, `SELECT seq,table_name,row_key,op,row_data,base_updated_at,base_row FROM mirror_journal ORDER BY seq LIMIT 1`).Scan(&entry.seq, &entry.table, &entry.rowKey, &entry.op, &entry.rowData, &entry.baseUpdatedAt, &entry.baseRow)
	return entry, err
}

func (db *instrumentedSQLDB) replayMirrorJournalEntry(ctx context.Context, entry mirrorJournalEntry) error {
	if !remoteCacheTableIncluded(entry.table) || !snapshotIdentifier.MatchString(entry.table) {
		return fmt.Errorf("journal references an unsupported table")
	}
	var keys []any
	if err := json.Unmarshal([]byte(entry.rowKey), &keys); err != nil {
		return fmt.Errorf("decode row key: %w", err)
	}
	cacheTx, err := db.cacheWriteDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	schema, err := readCacheTableSchema(ctx, cacheTx, entry.table)
	_ = cacheTx.Rollback()
	if err != nil {
		return err
	}
	if len(keys) != len(schema.primaryKey) || len(keys) == 0 {
		return fmt.Errorf("journal row key does not match table primary key")
	}
	base, err := decodeMirrorRow(entry.baseRow, schema.columns)
	if err != nil {
		return fmt.Errorf("decode base row: %w", err)
	}
	updated, err := decodeMirrorRow(entry.rowData, schema.columns)
	if err != nil {
		return fmt.Errorf("decode updated row: %w", err)
	}
	remoteTx, err := db.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = remoteTx.Rollback()
		}
	}()
	remoteTable := databaseObjectName(entry.table, true)
	current, exists, err := readMirrorRemoteRow(ctx, remoteTx, remoteTable, schema, keys, db.postgres)
	if err != nil {
		return err
	}
	if mirrorRowsEqual(current, exists, updated, entry.op == "delete") {
		if err := remoteTx.Commit(); err != nil {
			return err
		}
		committed = true
		return nil
	}
	baseMatches := false
	if entry.op == "insert" {
		baseMatches = !exists
	} else if schema.hasUpdated && entry.baseUpdatedAt.Valid {
		baseMatches = exists && fmt.Sprint(current["updated_at"]) == entry.baseUpdatedAt.String
	} else {
		baseMatches = mirrorRowsEqual(current, exists, base, !entry.baseRow.Valid)
	}
	if baseMatches {
		if err := applyMirrorJournalRow(ctx, remoteTx, remoteTable, schema, keys, entry.op, updated, db.postgres); err != nil {
			return err
		}
	}
	if err := remoteTx.Commit(); err != nil {
		return err
	}
	committed = true
	if !baseMatches {
		localUpdatedAt, remoteUpdatedAt := any(nil), any(nil)
		if updated != nil {
			localUpdatedAt = updated["updated_at"]
		}
		if current != nil {
			remoteUpdatedAt = current["updated_at"]
		}
		if db.mirrorConflictAudit == nil {
			log.Printf("WARN database mirror journal conflict seq=%d table=%s operation=%s", entry.seq, entry.table, entry.op)
		} else if err := db.mirrorConflictAudit(ctx, entry.table, entry.rowKey, localUpdatedAt, remoteUpdatedAt); err != nil {
			return fmt.Errorf("record mirror conflict audit event: %w", err)
		}
		if _, err := db.cacheWriteDB.ExecContext(ctx, `UPDATE mirror_control SET conflict_count=conflict_count+1 WHERE id=1`); err != nil {
			return fmt.Errorf("count mirror conflict: %w", err)
		}
	}
	return nil
}

func decodeMirrorRow(raw sql.NullString, columns []string) (map[string]any, error) {
	if !raw.Valid {
		return nil, nil
	}
	var values map[string]any
	if err := json.Unmarshal([]byte(raw.String), &values); err != nil {
		return nil, err
	}
	for _, column := range columns {
		value, ok := values[column].(string)
		if ok && strings.HasPrefix(value, "hex:") {
			decoded, err := hex.DecodeString(strings.TrimPrefix(value, "hex:"))
			if err != nil {
				return nil, fmt.Errorf("decode binary column %s: %w", column, err)
			}
			values[column] = decoded
		}
	}
	return values, nil
}

func readMirrorRemoteRow(ctx context.Context, tx *sql.Tx, table string, schema cacheTableSchema, keys []any, postgres ...bool) (map[string]any, bool, error) {
	columns := make([]string, len(schema.columns))
	for index, column := range schema.columns {
		columns[index] = quoteSQLiteIdentifier(column)
	}
	conditions := make([]string, len(schema.primaryKey))
	args := make([]any, len(keys))
	for index, column := range schema.primaryKey {
		conditions[index] = quoteSQLiteIdentifier(column) + "=?"
		args[index] = keys[index]
	}
	query := `SELECT ` + strings.Join(columns, ",") + ` FROM ` + quoteSQLiteIdentifier(table) + ` WHERE ` + strings.Join(conditions, " AND ")
	if len(postgres) > 0 && postgres[0] {
		query = rewriteQuestionPlaceholders(query)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, false, errors.Join(err, rows.Close())
		}
		return nil, false, rows.Close()
	}
	values := make([]any, len(schema.columns))
	pointers := make([]any, len(values))
	for index := range values {
		pointers[index] = &values[index]
	}
	if err := rows.Scan(pointers...); err != nil {
		return nil, false, errors.Join(err, rows.Close())
	}
	result := make(map[string]any, len(values))
	for index, value := range values {
		if bytes, ok := value.([]byte); ok {
			result[schema.columns[index]] = append([]byte(nil), bytes...)
		} else {
			result[schema.columns[index]] = value
		}
	}
	return result, true, rows.Close()
}

func mirrorRowsEqual(left map[string]any, leftExists bool, right map[string]any, rightAbsent bool) bool {
	if rightAbsent {
		return !leftExists
	}
	if !leftExists || left == nil || right == nil || len(left) != len(right) {
		return false
	}
	for column, value := range right {
		if !reflect.DeepEqual(normalizeMirrorValue(left[column]), normalizeMirrorValue(value)) {
			return false
		}
	}
	return true
}

func normalizeMirrorValue(value any) any {
	switch typed := value.(type) {
	case []byte:
		return string(typed)
	case float64:
		if typed == float64(int64(typed)) {
			return int64(typed)
		}
		return typed
	case time.Time:
		return typed.UTC().Format(time.RFC3339Nano)
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 -0700 MST", "2006-01-02 15:04:05"} {
			if parsed, err := time.Parse(layout, typed); err == nil {
				return parsed.UTC().Format(time.RFC3339Nano)
			}
		}
		return typed
	default:
		return value
	}
}

func applyMirrorJournalRow(ctx context.Context, tx *sql.Tx, table string, schema cacheTableSchema, keys []any, operation string, values map[string]any, postgres ...bool) error {
	conditions := make([]string, len(schema.primaryKey))
	for index, column := range schema.primaryKey {
		conditions[index] = quoteSQLiteIdentifier(column) + "=?"
	}
	if operation == "delete" {
		query := `DELETE FROM ` + quoteSQLiteIdentifier(table) + ` WHERE ` + strings.Join(conditions, " AND ")
		if len(postgres) > 0 && postgres[0] {
			query = rewriteQuestionPlaceholders(query)
		}
		_, err := tx.ExecContext(ctx, query, keys...)
		return err
	}
	if values == nil || (operation != "insert" && operation != "update") {
		return errors.New("journal operation has no row image")
	}
	columns := make([]string, 0, len(schema.columns))
	args := make([]any, 0, len(schema.columns))
	for _, column := range schema.columns {
		value, ok := values[column]
		if !ok {
			return fmt.Errorf("journal row is missing column %s", column)
		}
		columns = append(columns, quoteSQLiteIdentifier(column))
		args = append(args, value)
	}
	if operation == "insert" {
		placeholders := make([]string, len(columns))
		for index := range placeholders {
			placeholders[index] = "?"
		}
		query := `INSERT INTO ` + quoteSQLiteIdentifier(table) + ` (` + strings.Join(columns, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ")"
		if len(postgres) > 0 && postgres[0] {
			query = rewriteQuestionPlaceholders(query)
		}
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}
	sets := make([]string, 0, len(columns)-len(schema.primaryKey))
	updateArgs := make([]any, 0, len(args))
	for index, column := range schema.columns {
		if slices.Contains(schema.primaryKey, column) {
			continue
		}
		sets = append(sets, quoteSQLiteIdentifier(column)+"=?")
		updateArgs = append(updateArgs, args[index])
	}
	if len(sets) == 0 {
		return nil
	}
	updateArgs = append(updateArgs, keys...)
	query := `UPDATE ` + quoteSQLiteIdentifier(table) + ` SET ` + strings.Join(sets, ",") + ` WHERE ` + strings.Join(conditions, " AND ")
	if len(postgres) > 0 && postgres[0] {
		query = rewriteQuestionPlaceholders(query)
	}
	_, err := tx.ExecContext(ctx, query, updateArgs...)
	return err
}

func (db *instrumentedSQLDB) initializeMirrorJournal(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS mirror_control (id INTEGER PRIMARY KEY CHECK (id = 1), degraded INTEGER NOT NULL DEFAULT 0 CHECK (degraded IN (0, 1)), dirty INTEGER NOT NULL DEFAULT 0 CHECK (dirty IN (0, 1)), reconciling INTEGER NOT NULL DEFAULT 0 CHECK (reconciling IN (0, 1)), conflict_count INTEGER NOT NULL DEFAULT 0, replayed_count INTEGER NOT NULL DEFAULT 0, degraded_since TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO mirror_control(id, degraded) VALUES(1, 0) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS mirror_journal (seq INTEGER PRIMARY KEY AUTOINCREMENT, table_name TEXT NOT NULL, row_key TEXT NOT NULL, op TEXT NOT NULL CHECK (op IN ('insert', 'update', 'delete')), row_data TEXT, base_updated_at TEXT, base_row TEXT, written_at TEXT NOT NULL)`,
	}
	for _, statement := range statements {
		if _, err := db.cacheWriteDB.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize local mirror journal: %w", err)
		}
	}
	for _, column := range []struct{ name, ddl string }{
		{"dirty", `ALTER TABLE mirror_control ADD COLUMN dirty INTEGER NOT NULL DEFAULT 0 CHECK (dirty IN (0, 1))`},
		{"reconciling", `ALTER TABLE mirror_control ADD COLUMN reconciling INTEGER NOT NULL DEFAULT 0 CHECK (reconciling IN (0, 1))`},
		{"conflict_count", `ALTER TABLE mirror_control ADD COLUMN conflict_count INTEGER NOT NULL DEFAULT 0`},
		{"replayed_count", `ALTER TABLE mirror_control ADD COLUMN replayed_count INTEGER NOT NULL DEFAULT 0`},
		{"degraded_since", `ALTER TABLE mirror_control ADD COLUMN degraded_since TEXT NOT NULL DEFAULT ''`},
	} {
		rows, err := db.cacheWriteDB.QueryContext(ctx, `PRAGMA table_info(mirror_control)`)
		if err != nil {
			return fmt.Errorf("inspect local mirror control schema: %w", err)
		}
		exists := false
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, dataType string
			var defaultValue any
			if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
				_ = rows.Close()
				return err
			}
			if name == column.name {
				exists = true
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return fmt.Errorf("read local mirror control schema: %w", err)
		}
		if !exists {
			if _, err := db.cacheWriteDB.ExecContext(ctx, column.ddl); err != nil {
				return fmt.Errorf("upgrade local mirror control schema: %w", err)
			}
		}
	}
	if _, err := db.cacheWriteDB.ExecContext(ctx, `UPDATE mirror_control SET reconciling=0 WHERE id=1`); err != nil {
		return fmt.Errorf("recover interrupted mirror reconciliation: %w", err)
	}
	return nil
}

func (db *instrumentedSQLDB) mirrorControl(ctx context.Context) (degraded bool, pending int64, err error) {
	if err := db.cacheWriteDB.QueryRowContext(ctx, `SELECT degraded FROM mirror_control WHERE id=1`).Scan(&degraded); err != nil {
		return false, 0, fmt.Errorf("read mirror state: %w", err)
	}
	if err := db.cacheWriteDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&pending); err != nil {
		return false, 0, fmt.Errorf("read mirror journal: %w", err)
	}
	return degraded, pending, nil
}

func (db *instrumentedSQLDB) loadMirrorState(ctx context.Context) error {
	var degraded, dirty int
	var since string
	if err := db.cacheWriteDB.QueryRowContext(ctx, `SELECT degraded,dirty,degraded_since FROM mirror_control WHERE id=1`).Scan(&degraded, &dirty, &since); err != nil {
		return fmt.Errorf("read mirror state: %w", err)
	}
	markerDirty, err := mirrorDirtyMarker(db.cacheDirtyMarkerPath)
	if err != nil {
		return fmt.Errorf("read database mirror dirty marker: %w", err)
	}
	degradedSince, _ := time.Parse(time.RFC3339Nano, since)
	db.cacheMu.Lock()
	db.degraded = degraded == 1
	db.cacheDirty = dirty == 1 || markerDirty
	if db.cacheDirty {
		db.cacheDirtyGeneration++
	}
	if db.degraded {
		db.mirrorDegradedSince = degradedSince
		db.mirrorDegradationPending = &MirrorDegradation{Since: degradedSince, Cause: errors.New("remote database is unreachable")}
	}
	db.cacheMu.Unlock()
	return nil
}

func (db *instrumentedSQLDB) setMirrorDegraded(ctx context.Context, degraded bool) error {
	if degraded {
		if _, err := db.cacheWriteDB.ExecContext(ctx, `UPDATE mirror_control SET degraded=1, degraded_since=CASE WHEN degraded_since='' THEN ? ELSE degraded_since END WHERE id=1`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("update mirror state: %w", err)
		}
		return nil
	}
	if _, err := db.cacheWriteDB.ExecContext(ctx, `UPDATE mirror_control SET degraded=0 WHERE id=1`); err != nil {
		return fmt.Errorf("update mirror state: %w", err)
	}
	return nil
}

func mirrorWriteTable(query string) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(query))
	if len(fields) == 0 {
		return "", false
	}
	switch strings.ToUpper(fields[0]) {
	case "INSERT", "UPDATE", "DELETE", "REPLACE":
	default:
		return "", false
	}
	_, table := sqlLabels(query)
	if columnList := strings.IndexByte(table, '('); columnList >= 0 {
		table = table[:columnList]
	}
	table = cleanSQLIdentifier(table)
	table = strings.TrimPrefix(table, "srv_")
	return table, true
}

func (db *instrumentedSQLDB) validateMirrorWrite(ctx context.Context, query string) error {
	table, dml := mirrorWriteTable(query)
	if !dml {
		return errors.New("degraded mirror accepts only journaled row writes")
	}
	if !remoteCacheTableIncluded(table) {
		return fmt.Errorf("degraded mirror has no synchronized journal for table %s", table)
	}
	if table == "app_secrets" {
		return errors.New("degraded mirror application-secret writes are disabled to protect encrypted values")
	}
	if _, synced := db.cacheTableSyncedAt(ctx, table); !synced {
		return fmt.Errorf("degraded mirror has no completed sync for table %s", table)
	}
	return nil
}

func ensureMirrorJournalTriggers(ctx context.Context, transaction *sql.Tx, tables []string) error {
	for _, table := range tables {
		if !snapshotIdentifier.MatchString(table) {
			return errors.New("mirror journal found an unsafe table name")
		}
		schema, err := readCacheTableSchema(ctx, transaction, table)
		if err != nil {
			return fmt.Errorf("read mirror journal schema for %s: %w", table, err)
		}
		if len(schema.primaryKey) == 0 {
			return fmt.Errorf("mirror journal table %s has no primary key", table)
		}
		if err := replaceMirrorJournalTriggers(ctx, transaction, table, schema); err != nil {
			return err
		}
	}
	return nil
}

func replaceMirrorJournalTriggers(ctx context.Context, transaction *sql.Tx, table string, schema cacheTableSchema) error {
	quotedTable := quoteSQLiteIdentifier(table)
	quotedTriggerBase := quoteSQLiteIdentifier("mirror_journal_" + table)
	for _, event := range []string{"insert", "update", "delete"} {
		trigger := strings.Trim(quotedTriggerBase, `"`) + "_" + event
		if _, err := transaction.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+quoteSQLiteIdentifier(trigger)); err != nil {
			return fmt.Errorf("replace mirror journal trigger for %s: %w", table, err)
		}
		oldPrefix, newPrefix := "OLD.", "NEW."
		rowKeyPrefix := newPrefix
		baseRow, rowData := "NULL", "NULL"
		baseUpdatedAt := "NULL"
		switch event {
		case "insert":
			rowData = mirrorJSON(schema.columns, newPrefix)
		case "update":
			baseRow = mirrorJSON(schema.columns, oldPrefix)
			rowData = mirrorJSON(schema.columns, newPrefix)
			rowKeyPrefix = oldPrefix
			baseUpdatedAt = mirrorUpdatedAt(schema, oldPrefix)
		case "delete":
			baseRow = mirrorJSON(schema.columns, oldPrefix)
			rowKeyPrefix = oldPrefix
			baseUpdatedAt = mirrorUpdatedAt(schema, oldPrefix)
		}
		keys := mirrorJSONArray(schema.primaryKey, rowKeyPrefix)
		statement := `CREATE TRIGGER ` + quoteSQLiteIdentifier(trigger) + ` AFTER ` + strings.ToUpper(event) + ` ON ` + quotedTable + ` BEGIN INSERT INTO mirror_journal(table_name,row_key,op,row_data,base_updated_at,base_row,written_at) SELECT ` + quoteSQLiteString(table) + `,` + keys + `,` + quoteSQLiteString(event) + `,` + rowData + `,` + baseUpdatedAt + `,` + baseRow + `,strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE (SELECT degraded FROM mirror_control WHERE id=1)=1 AND (SELECT reconciling FROM mirror_control WHERE id=1)=0; END`
		if _, err := transaction.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create mirror journal trigger for %s: %w", table, err)
		}
	}
	return nil
}

func mirrorJSON(columns []string, prefix string) string {
	fields := make([]string, 0, len(columns)*2)
	for _, column := range columns {
		value := prefix + quoteSQLiteIdentifier(column)
		fields = append(fields, quoteSQLiteString(column), mirrorJSONValue(value))
	}
	return `json_object(` + strings.Join(fields, ",") + `)`
}

func mirrorJSONArray(columns []string, prefix string) string {
	fields := make([]string, len(columns))
	for index, column := range columns {
		fields[index] = mirrorJSONValue(prefix + quoteSQLiteIdentifier(column))
	}
	return `json_array(` + strings.Join(fields, ",") + `)`
}

func mirrorJSONValue(value string) string {
	return `CASE WHEN typeof(` + value + `)='blob' THEN 'hex:'||hex(` + value + `) ELSE ` + value + ` END`
}

func mirrorUpdatedAt(schema cacheTableSchema, prefix string) string {
	if !schema.hasUpdated {
		return "NULL"
	}
	for _, column := range schema.columns {
		if strings.EqualFold(column, "updated_at") {
			return prefix + quoteSQLiteIdentifier(column)
		}
	}
	return "NULL"
}

func quoteSQLiteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func quoteSQLiteString(value string) string {
	return `'` + strings.ReplaceAll(value, `'`, `''`) + `'`
}
