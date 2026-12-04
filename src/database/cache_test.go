package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCacheTableSelectQueryNamesColumnsExplicitly(t *testing.T) {
	schema := cacheTableSchema{
		columns:    []string{"id", `odd"name`, "updated_at"},
		primaryKey: []string{"id"},
		hasUpdated: true,
	}
	query := cacheTableSelectQuery("srv_values", schema, "2026-01-01T00:00:00Z")
	want := `SELECT "id", "odd""name", "updated_at" FROM "srv_values" WHERE "updated_at" >= ?`
	if query != want {
		t.Fatalf("cache select query = %q, want %q", query, want)
	}
}

func TestRemoteSQLiteCacheReconcilesAndSupportsOfflineReads(t *testing.T) {
	remotePath := filepath.Join(t.TempDir(), "remote.db")
	remoteSQL, err := sql.Open("sqlite", sqliteDSN(remotePath, false))
	if err != nil {
		t.Fatal(err)
	}
	remoteSQL.SetMaxOpenConns(1)
	remoteDB := &DB{conn: &instrumentedSQLDB{DB: remoteSQL, writeDB: remoteSQL}}
	t.Cleanup(func() {
		if err := remoteDB.Close(); err != nil {
			t.Errorf("close remote cache test database: %v", err)
		}
	})
	if err := remoteDB.createSchema(); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteSQL.Exec(`INSERT INTO zipcodes(state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes) VALUES('CA', 'Old City', 'County', 90210, '34.09', '-118.41', 'California', 'America/Los_Angeles', '[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteSQL.Exec(`INSERT INTO security_reports(tracking_id,id_window,severity,component,body_enc,body_alg,token_hash,updated_at) VALUES('sec_cache_1',1,'high','API',x'01','aes-256-gcm','hash-1','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for _, table := range databaseTableNames {
		var exists int
		if err := remoteSQL.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists == 0 {
			continue
		}
		if _, err := remoteSQL.Exec(`ALTER TABLE "` + table + `" RENAME TO "srv_` + table + `"`); err != nil {
			t.Fatalf("prefix remote table %s: %v", table, err)
		}
	}
	remoteDB.conn.remote = true
	cachePath := filepath.Join(t.TempDir(), "cache", "cache.db")
	if err := remoteDB.ConfigureSQLiteCache(cachePath, time.Hour, time.Hour, true, 4, 2, 2*time.Minute, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if remoteDB.conn.cacheDB == remoteDB.conn.cacheWriteDB {
		t.Fatal("SQLite cache shares its read and write handles")
	}
	if got := remoteDB.conn.cacheDB.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("SQLite cache read pool max open = %d, want 4", got)
	}
	var queryOnly int
	if err := remoteDB.conn.cacheDB.QueryRow(`PRAGMA query_only`).Scan(&queryOnly); err != nil || queryOnly != 1 {
		t.Fatalf("SQLite cache reader query_only=%d error=%v, want 1", queryOnly, err)
	}
	var journal string
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("SQLite cache writer journal_mode=%q error=%v, want wal", journal, err)
	}
	if info, err := os.Stat(cachePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache file permissions = %v, error=%v", info, err)
	}
	if _, err := remoteDB.conn.cacheDB.ExecContext(context.Background(), `UPDATE cache_meta SET synced_at=0 WHERE table_name='zipcodes'`); err == nil {
		t.Fatal("SQLite cache reader accepted a write")
	}
	var syncedAt int64
	var watermark string
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT synced_at,watermark FROM cache_meta WHERE table_name='zipcodes'`).Scan(&syncedAt, &watermark); err != nil || syncedAt <= 0 {
		t.Fatalf("ZIP cache metadata synced_at=%d watermark=%q error=%v", syncedAt, watermark, err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT watermark FROM cache_meta WHERE table_name='security_reports'`).Scan(&watermark); err != nil || watermark != "2026-01-01T00:00:00Z" {
		t.Fatalf("security report cache watermark=%q error=%v", watermark, err)
	}
	var excludedRows int
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT COUNT(*) FROM cache_meta WHERE table_name IN ('app_secrets','audit_log','audit_outbox','rate_limits','ip_blocks','captcha_challenges','server_health_stats','server_health_request_hours')`).Scan(&excludedRows); err != nil || excludedRows != 0 {
		t.Fatalf("excluded cache metadata rows=%d error=%v", excludedRows, err)
	}
	got, err := remoteDB.SearchByZipCode(90210)
	if err != nil || got == nil || got.City != "Old City" {
		t.Fatalf("cached initial ZIP lookup = %#v, %v", got, err)
	}
	if _, err := remoteDB.conn.ExecContext(context.Background(), `UPDATE zipcodes SET city = ? WHERE zip_code = ?`, "New City", 90210); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.syncCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err = remoteDB.SearchByZipCode(90210)
	if err != nil || got == nil || got.City != "New City" {
		t.Fatalf("reconciled ZIP lookup = %#v, %v", got, err)
	}
	if _, err := remoteDB.conn.cacheWriteDB.Exec(`UPDATE cache_meta SET synced_at=? WHERE table_name='zipcodes'`, time.Now().Add(-2*time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	target, _, cached := remoteDB.conn.cacheReadTarget(context.Background(), `SELECT zip_code FROM zipcodes WHERE zip_code=?`)
	if cached || target != remoteSQL {
		t.Fatal("stale ZIP cache table was selected while the remote was available")
	}
	if err := remoteDB.conn.syncCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteSQL.Exec(`UPDATE srv_security_reports SET status='triaged',updated_at='2026-02-01T00:00:00Z' WHERE tracking_id='sec_cache_1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteSQL.Exec(`INSERT INTO srv_security_reports(tracking_id,id_window,severity,component,body_enc,body_alg,token_hash,updated_at) VALUES('sec_cache_2',1,'medium','API',x'02','aes-256-gcm','hash-2','2026-02-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.syncCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	var cachedStatus string
	var cachedReports int
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT status FROM security_reports WHERE tracking_id='sec_cache_1'`).Scan(&cachedStatus); err != nil || cachedStatus != "triaged" {
		t.Fatalf("incremental cached status=%q error=%v", cachedStatus, err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT COUNT(*) FROM security_reports`).Scan(&cachedReports); err != nil || cachedReports != 2 {
		t.Fatalf("incremental cached report count=%d error=%v", cachedReports, err)
	}
	if _, err := remoteSQL.Exec(`DELETE FROM srv_security_reports WHERE tracking_id='sec_cache_2'`); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.syncCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT COUNT(*) FROM security_reports`).Scan(&cachedReports); err != nil || cachedReports != 1 {
		t.Fatalf("reconciled cached report count=%d error=%v", cachedReports, err)
	}
	snapshotPath := filepath.Join(t.TempDir(), "cache-snapshot.db")
	if err := remoteDB.SnapshotCacheTo(context.Background(), snapshotPath); err != nil {
		t.Fatalf("snapshot local cache: %v", err)
	}
	snapshot, err := sql.Open("sqlite", "file:"+filepath.ToSlash(snapshotPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var cachedCity string
	queryErr := snapshot.QueryRow(`SELECT city FROM zipcodes WHERE zip_code=90210`).Scan(&cachedCity)
	closeErr := snapshot.Close()
	if queryErr != nil || closeErr != nil || cachedCity != "New City" {
		t.Fatalf("cache snapshot city=%q query error=%v close error=%v", cachedCity, queryErr, closeErr)
	}
	remoteDB.conn.cacheMu.Lock()
	remoteDB.conn.cacheSyncedAt = time.Now().Add(-2 * time.Hour)
	remoteDB.conn.cacheMu.Unlock()
	if err := remoteSQL.Close(); err != nil {
		t.Fatal(err)
	}
	got, err = remoteDB.SearchByZipCode(90210)
	if err != nil || got == nil || got.City != "New City" {
		t.Fatalf("offline cached ZIP lookup = %#v, %v", got, err)
	}
}

func TestCacheTableSyncedAtRespectsCallerContext(t *testing.T) {
	cacheDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	cacheDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := cacheDB.Close(); err != nil {
			t.Errorf("close cache metadata test database: %v", err)
		}
	})
	if _, err := cacheDB.Exec(`CREATE TABLE cache_meta (table_name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL, watermark TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := cacheDB.Exec(`INSERT INTO cache_meta(table_name, synced_at) VALUES('zipcodes', 1)`); err != nil {
		t.Fatal(err)
	}

	db := &instrumentedSQLDB{cacheDB: cacheDB}
	if _, ok := db.cacheTableSyncedAt(context.Background(), "zipcodes"); !ok {
		t.Fatal("cache metadata query failed with a live caller context")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := db.cacheTableSyncedAt(ctx, "zipcodes"); ok {
		t.Fatal("cache metadata query ignored caller cancellation")
	}
}

func TestCacheQueryTablesFindsAllReferencedTables(t *testing.T) {
	got := cacheQueryTables(`SELECT z.zip_code FROM zipcodes AS z JOIN owners AS o ON o.id=z.zip_code`)
	if len(got) != 2 || got[0] != "zipcodes" || got[1] != "owners" {
		t.Fatalf("cacheQueryTables() = %#v", got)
	}
}
