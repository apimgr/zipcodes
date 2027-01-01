package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMirrorRecoveryAuditDetailsIncludeRequiredFields(t *testing.T) {
	mirror, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mirror.Close() })
	degradedSince := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := mirror.Exec(`CREATE TABLE mirror_control (id INTEGER PRIMARY KEY, replayed_count INTEGER NOT NULL, degraded_since TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.Exec(`INSERT INTO mirror_control(id,replayed_count,degraded_since) VALUES(1,3,?)`, degradedSince); err != nil {
		t.Fatal(err)
	}

	details, err := mirrorRecoveryAuditDetails(context.Background(), mirror, 2)
	if err != nil {
		t.Fatal(err)
	}
	if details["replayed"] != int64(3) || details["conflicts"] != int64(2) {
		t.Fatalf("mirror recovery audit counts = %#v, want replayed=3 and conflicts=2", details)
	}
	duration, ok := details["duration"].(string)
	if !ok || duration == "" || duration == "0s" {
		t.Fatalf("mirror recovery audit duration = %#v, want a non-zero duration string", details["duration"])
	}
}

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

func TestCacheWriteThroughFailureInvalidatesAffectedTable(t *testing.T) {
	for _, test := range []struct {
		name         string
		blockDelete  bool
		wantDirty    bool
		wantRows     int
		wantMetadata int
	}{
		{name: "invalidation succeeds", wantRows: 0, wantMetadata: 0},
		{name: "invalidation fails", blockDelete: true, wantDirty: true, wantRows: 1, wantMetadata: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			cache, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "cache.db"), false))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := cache.Close(); err != nil {
					t.Errorf("close cache database: %v", err)
				}
			}()
			cache.SetMaxOpenConns(1)
			for _, statement := range []string{
				`CREATE TABLE zipcodes (zip_code INTEGER PRIMARY KEY, city TEXT NOT NULL)`,
				`CREATE TABLE cache_meta (table_name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL, watermark TEXT NOT NULL DEFAULT '')`,
				`CREATE TABLE mirror_control (id INTEGER PRIMARY KEY, dirty INTEGER NOT NULL DEFAULT 0)`,
				`INSERT INTO mirror_control(id,dirty) VALUES(1,0)`,
				`CREATE TRIGGER fail_cache_update BEFORE UPDATE ON zipcodes BEGIN SELECT RAISE(ABORT, 'injected cache update failure'); END`,
				`INSERT INTO zipcodes(zip_code,city) VALUES(90210,'Cached City')`,
				`INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('zipcodes',1,'')`,
			} {
				if _, err := cache.Exec(statement); err != nil {
					t.Fatal(err)
				}
			}
			if test.blockDelete {
				if _, err := cache.Exec(`CREATE TRIGGER fail_cache_invalidation BEFORE DELETE ON zipcodes BEGIN SELECT RAISE(ABORT, 'injected cache invalidation failure'); END`); err != nil {
					t.Fatal(err)
				}
			}

			mirror := &instrumentedSQLDB{cacheDB: cache, cacheWriteDB: cache}
			mirror.applyCacheWrites(context.Background(), []cacheStatement{{query: `UPDATE zipcodes SET city=? WHERE zip_code=?`, args: []any{"Remote City", 90210}}})

			var rows, metadata int
			if err := cache.QueryRow(`SELECT COUNT(*) FROM zipcodes`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if err := cache.QueryRow(`SELECT COUNT(*) FROM cache_meta WHERE table_name='zipcodes'`).Scan(&metadata); err != nil {
				t.Fatal(err)
			}
			if rows != test.wantRows || metadata != test.wantMetadata {
				t.Fatalf("cache state rows=%d metadata=%d, want rows=%d metadata=%d", rows, metadata, test.wantRows, test.wantMetadata)
			}
			if mirror.cacheDirty != test.wantDirty {
				t.Fatalf("cache dirty=%v, want %v", mirror.cacheDirty, test.wantDirty)
			}
			var durableDirty int
			if err := cache.QueryRow(`SELECT dirty FROM mirror_control WHERE id=1`).Scan(&durableDirty); err != nil {
				t.Fatal(err)
			}
			if (durableDirty == 1) != test.wantDirty {
				t.Fatalf("durable cache dirty=%d, want %v", durableDirty, test.wantDirty)
			}
		})
	}
}

func TestSQLiteCacheTemplateResetRecreatesMirrorJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache", "cache.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	oldCache, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE server_state (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`INSERT INTO server_state(key,value,updated_at) VALUES('server.spec_version','202612310703','2026-12-31T07:03:00Z')`,
		`CREATE TABLE mirror_control (id INTEGER PRIMARY KEY CHECK (id = 1), degraded INTEGER NOT NULL DEFAULT 0, reconciling INTEGER NOT NULL DEFAULT 0, conflict_count INTEGER NOT NULL DEFAULT 0, replayed_count INTEGER NOT NULL DEFAULT 0, degraded_since TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO mirror_control(id,degraded) VALUES(1,1)`,
		`CREATE TABLE mirror_journal (seq INTEGER PRIMARY KEY AUTOINCREMENT, table_name TEXT NOT NULL, row_key TEXT NOT NULL, op TEXT NOT NULL, row_data TEXT, base_updated_at TEXT, base_row TEXT, written_at TEXT NOT NULL)`,
		`INSERT INTO mirror_journal(table_name,row_key,op,written_at) VALUES('zipcodes','10001','update','2026-12-31T00:00:00Z')`,
	} {
		if _, err := oldCache.Exec(statement); err != nil {
			_ = oldCache.Close()
			t.Fatalf("prepare old cache state: %v", err)
		}
	}
	if err := oldCache.Close(); err != nil {
		t.Fatal(err)
	}

	remoteDB, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remoteDB.Close() }()
	remoteDB.conn.remote = true
	if err := remoteDB.ConfigureSQLiteCache(path, time.Hour, time.Hour, make([]byte, 32), 4, 2, time.Minute, time.Second, true); err != nil {
		t.Fatalf("configure cache after specification reset: %v", err)
	}
	var degraded, dirty, pending int
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT degraded,dirty FROM mirror_control WHERE id=1`).Scan(&degraded, &dirty); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT COUNT(*) FROM mirror_journal`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if degraded != 0 || dirty != 0 || pending != 0 {
		t.Fatalf("reset mirror state = degraded:%d dirty:%d pending:%d, want all zero", degraded, dirty, pending)
	}
}

func TestCacheWriteThroughFailureKeepsDirtyStateAcrossRestart(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.db")
	dirtyMarkerPath := cachePath + ".dirty"
	cache, err := sql.Open("sqlite", sqliteDSN(cachePath, false))
	if err != nil {
		t.Fatal(err)
	}
	cache.SetMaxOpenConns(1)
	for _, statement := range []string{
		`CREATE TABLE zipcodes (zip_code INTEGER PRIMARY KEY, city TEXT NOT NULL)`,
		`CREATE TABLE cache_meta (table_name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL, watermark TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO zipcodes(zip_code,city) VALUES(90210,'Cached City')`,
		`INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('zipcodes',1,'')`,
	} {
		if _, err := cache.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	mirror := &instrumentedSQLDB{DB: cache, cacheDB: cache, cacheWriteDB: cache}
	mirror.cacheDirtyMarkerPath = dirtyMarkerPath
	if err := mirror.initializeMirrorJournal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Exec(`CREATE TRIGGER fail_cache_update BEFORE UPDATE ON zipcodes BEGIN SELECT RAISE(ABORT, 'injected cache update failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Exec(`CREATE TRIGGER fail_cache_invalidation BEFORE DELETE ON zipcodes BEGIN SELECT RAISE(ABORT, 'injected cache invalidation failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Exec(`CREATE TRIGGER fail_dirty_state BEFORE UPDATE OF dirty ON mirror_control WHEN NEW.dirty=1 BEGIN SELECT RAISE(ABORT, 'injected dirty state persistence failure'); END`); err != nil {
		t.Fatal(err)
	}
	mirror.applyCacheWrites(context.Background(), []cacheStatement{{query: `UPDATE zipcodes SET city=? WHERE zip_code=?`, args: []any{"Remote City", 90210}}})
	if !mirror.cacheDirty {
		t.Fatal("failed cache invalidation did not mark the mirror dirty")
	}
	if dirty, err := mirrorDirtyMarker(dirtyMarkerPath); err != nil || !dirty {
		t.Fatalf("durable dirty marker present=%v error=%v", dirty, err)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}

	restartedCache, err := sql.Open("sqlite", sqliteDSN(cachePath, false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := restartedCache.Close(); err != nil {
			t.Errorf("close restarted cache: %v", err)
		}
	}()
	restartedCache.SetMaxOpenConns(1)
	restarted := &instrumentedSQLDB{DB: restartedCache, cacheDB: restartedCache, cacheWriteDB: restartedCache}
	restarted.cacheDirtyMarkerPath = dirtyMarkerPath
	if err := restarted.initializeMirrorJournal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := restarted.loadMirrorState(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !restarted.cacheDirty {
		t.Fatal("restart did not restore the durable dirty state")
	}
	remote, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "remote.db"), false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := remote.Close(); err != nil {
			t.Errorf("close remote database: %v", err)
		}
	}()
	restarted.DB = remote
	restarted.cacheSyncedAt = time.Now().UTC()
	restarted.cacheMaxAge = time.Hour
	target, _, cached := restarted.cacheReadTarget(context.Background(), `SELECT city FROM zipcodes WHERE zip_code=?`)
	if cached || target != remote {
		t.Fatal("dirty mirror was selected for reads after restart")
	}
}

func TestCacheDirtyStatePersistenceFailureReportsRuntimeFailure(t *testing.T) {
	cache, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "cache.db"), false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cache.Close(); err != nil {
			t.Errorf("close cache database: %v", err)
		}
	}()
	cache.SetMaxOpenConns(1)
	mirror := &instrumentedSQLDB{DB: cache, cacheDB: cache, cacheWriteDB: cache}
	if err := mirror.initializeMirrorJournal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Exec(`CREATE TRIGGER fail_dirty_state BEFORE UPDATE OF dirty ON mirror_control WHEN NEW.dirty=1 BEGIN SELECT RAISE(ABORT, 'injected dirty state persistence failure'); END`); err != nil {
		t.Fatal(err)
	}
	markerDirectory := filepath.Join(t.TempDir(), "not-a-marker-file")
	if err := os.Mkdir(markerDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	mirror.cacheDirtyMarkerPath = markerDirectory
	runtimeFailure := false
	mirror.setRuntimeFailureNotifier(func(error) { runtimeFailure = true })
	mirror.markCacheDirty()
	if !mirror.cacheDirty {
		t.Fatal("cache did not remain dirty after both durable marker writes failed")
	}
	if !runtimeFailure {
		t.Fatal("durable dirty-state failure did not report a critical runtime failure")
	}
}

func TestCacheDirtyMarkerFailureDoesNotReportRuntimeFailureWhenSQLiteStatePersists(t *testing.T) {
	cache, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "cache.db"), false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cache.Close(); err != nil {
			t.Errorf("close cache database: %v", err)
		}
	}()
	cache.SetMaxOpenConns(1)
	mirror := &instrumentedSQLDB{DB: cache, cacheDB: cache, cacheWriteDB: cache}
	if err := mirror.initializeMirrorJournal(context.Background()); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(t.TempDir(), "not-a-marker-file")
	if err := os.Mkdir(markerPath, 0o700); err != nil {
		t.Fatal(err)
	}
	mirror.cacheDirtyMarkerPath = markerPath
	runtimeFailure := false
	mirror.setRuntimeFailureNotifier(func(error) { runtimeFailure = true })
	mirror.markCacheDirty()
	if !mirror.cacheDirty {
		t.Fatal("cache did not remain dirty after marker persistence failed")
	}
	var dirty int
	if err := cache.QueryRow(`SELECT dirty FROM mirror_control WHERE id=1`).Scan(&dirty); err != nil {
		t.Fatal(err)
	}
	if dirty != 1 {
		t.Fatalf("durable SQLite dirty state = %d, want 1", dirty)
	}
	if runtimeFailure {
		t.Fatal("runtime failure was reported even though SQLite persisted the dirty state")
	}
}

func TestMirrorStartupClearsInterruptedReconciliationState(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.db")
	openMirror := func() (*sql.DB, *instrumentedSQLDB) {
		sqlDB, err := sql.Open("sqlite", sqliteDSN(cachePath, false))
		if err != nil {
			t.Fatal(err)
		}
		sqlDB.SetMaxOpenConns(1)
		return sqlDB, &instrumentedSQLDB{DB: sqlDB, writeDB: sqlDB, cacheWriteDB: sqlDB}
	}
	firstDB, firstMirror := openMirror()
	if err := firstMirror.initializeMirrorJournal(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := firstDB.Exec(`CREATE TABLE zipcodes(id INTEGER PRIMARY KEY,value TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := firstDB.Exec(`INSERT INTO zipcodes(id,value) VALUES(1,'before')`); err != nil {
		t.Fatal(err)
	}
	triggerTx, err := firstDB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureMirrorJournalTriggers(context.Background(), triggerTx, []string{"zipcodes"}); err != nil {
		_ = triggerTx.Rollback()
		t.Fatal(err)
	}
	if err := triggerTx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := firstDB.Exec(`UPDATE mirror_control SET degraded=1,reconciling=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := firstDB.Close(); err != nil {
		t.Fatal(err)
	}

	restartedDB, restartedMirror := openMirror()
	defer func() {
		if err := restartedDB.Close(); err != nil {
			t.Errorf("close restarted mirror database: %v", err)
		}
	}()
	if err := restartedMirror.initializeMirrorJournal(context.Background()); err != nil {
		t.Fatal(err)
	}
	var degraded, reconciling int
	if err := restartedDB.QueryRow(`SELECT degraded,reconciling FROM mirror_control WHERE id=1`).Scan(&degraded, &reconciling); err != nil {
		t.Fatal(err)
	}
	if degraded != 1 || reconciling != 0 {
		t.Fatalf("mirror state after interrupted-reconciliation recovery = degraded:%d reconciling:%d, want degraded:1 reconciling:0", degraded, reconciling)
	}
	if _, err := restartedDB.Exec(`UPDATE zipcodes SET value='after' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	var journalCount int
	if err := restartedDB.QueryRow(`SELECT COUNT(*) FROM mirror_journal WHERE table_name='zipcodes' AND op='update'`).Scan(&journalCount); err != nil {
		t.Fatal(err)
	}
	if journalCount != 1 {
		t.Fatalf("post-restart degraded write journal entries = %d, want 1", journalCount)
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
	secretValue := strings.Repeat("A", 43) + "="
	for _, name := range generatedSecretNames {
		if _, err := remoteSQL.Exec(`INSERT INTO app_secrets(name,value,updated_at) VALUES(?,?,?)`, name, secretValue, time.Now().UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := remoteSQL.Exec(`INSERT INTO zipcodes(state, city, county, zip_code, latitude, longitude, state_full, timezone, area_codes) VALUES('CA', 'Old City', 'County', 90210, '34.09', '-118.41', 'California', 'America/Los_Angeles', '[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteSQL.Exec(`INSERT INTO security_reports(tracking_id,id_window,severity,component,body_enc,body_alg,token_hash,updated_at) VALUES('sec_cache_1',1,'high','API',x'01','aes-256-gcm','hash-1','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	remoteTables := make(map[string]bool, len(databaseTableNames))
	for _, table := range databaseTableNames {
		var exists int
		if err := remoteSQL.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists == 0 {
			continue
		}
		remoteTables[table] = true
		if _, err := remoteSQL.Exec(`ALTER TABLE "` + table + `" RENAME TO "srv_` + table + `"`); err != nil {
			t.Fatalf("prefix remote table %s: %v", table, err)
		}
	}
	for _, table := range []string{"rate_limits", "rate_limit_counters"} {
		if remoteCacheTableIncluded(table) {
			t.Fatalf("rate-limit table %s must not be included in the remote mirror", table)
		}
	}
	remoteDB.conn.remote = true
	cachePath := filepath.Join(t.TempDir(), "cache", "cache.db")
	encryptionKey := make([]byte, 32)
	for index := range encryptionKey {
		encryptionKey[index] = byte(index + 1)
	}
	if err := remoteDB.ConfigureSQLiteCache(cachePath, time.Hour, time.Hour, encryptionKey, 4, 2, 2*time.Minute, 30*time.Second); err != nil {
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
	for _, table := range databaseTableNames {
		var present int
		if err := remoteDB.conn.cacheDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM cache_meta WHERE table_name=?)`, table).Scan(&present); err != nil {
			t.Fatal(err)
		}
		_, excluded := uncachedRemoteTables[table]
		if excluded && present != 0 || !excluded && remoteTables[table] && present == 0 {
			t.Fatalf("cache metadata for %s present=%v, excluded=%v", table, present != 0, excluded)
		}
	}
	var mirroredSecret string
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT value FROM app_secrets WHERE name='installation_secret'`).Scan(&mirroredSecret); err != nil || !strings.HasPrefix(mirroredSecret, "enc:v1:") {
		t.Fatalf("mirrored app secret is not encrypted: encrypted=%v error=%v", strings.HasPrefix(mirroredSecret, "enc:v1:"), err)
	}
	if decrypted, err := decryptMirrorSecret(encryptionKey, mirroredSecret); err != nil || decrypted != secretValue {
		t.Fatalf("mirrored app secret decrypt result=%q error=%v", decrypted, err)
	}
	updatedSecret := strings.Repeat("B", 43) + "="
	if err := remoteDB.SetAppSecret(generatedSecretNames[0], updatedSecret); err != nil {
		t.Fatalf("update remote application secret: %v", err)
	}
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT value FROM app_secrets WHERE name=?`, generatedSecretNames[0]).Scan(&mirroredSecret); err != nil {
		t.Fatalf("read updated mirrored application secret: %v", err)
	}
	if !strings.HasPrefix(mirroredSecret, "enc:v1:") {
		t.Fatalf("updated mirrored application secret is plaintext: %q", mirroredSecret)
	}
	if decrypted, err := decryptMirrorSecret(encryptionKey, mirroredSecret); err != nil || decrypted != updatedSecret {
		t.Fatalf("updated mirrored application secret decrypt result=%q error=%v", decrypted, err)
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
	if _, err := remoteSQL.Exec(`UPDATE srv_security_reports SET status='closed',updated_at='2026-01-15T00:00:00Z' WHERE tracking_id='sec_cache_1'`); err != nil {
		t.Fatal(err)
	}
	remoteDB.conn.cacheMu.Lock()
	remoteDB.conn.cacheDirty = true
	remoteDB.conn.cacheDirtyGeneration++
	if err := writeMirrorDirtyMarker(remoteDB.conn.cacheDirtyMarkerPath); err != nil {
		remoteDB.conn.cacheMu.Unlock()
		t.Fatal(err)
	}
	remoteDB.conn.cacheMu.Unlock()
	if _, err := remoteDB.conn.cacheWriteDB.Exec(`UPDATE mirror_control SET dirty=1 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.syncCache(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT COUNT(*) FROM security_reports`).Scan(&cachedReports); err != nil || cachedReports != 1 {
		t.Fatalf("reconciled cached report count=%d error=%v", cachedReports, err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT status FROM security_reports WHERE tracking_id='sec_cache_1'`).Scan(&cachedStatus); err != nil || cachedStatus != "closed" {
		t.Fatalf("dirty full sync cached status=%q error=%v, want remote value closed below the prior watermark", cachedStatus, err)
	}
	if dirty, err := mirrorDirtyMarker(remoteDB.conn.cacheDirtyMarkerPath); err != nil || dirty {
		t.Fatalf("dirty marker after committed full sync present=%v error=%v", dirty, err)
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
	if _, err := remoteDB.conn.cacheWriteDB.Exec(`UPDATE cache_meta SET synced_at=? WHERE table_name='zipcodes'`, time.Now().Add(-2*time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	if err := remoteSQL.Close(); err != nil {
		t.Fatal(err)
	}
	degradedAuditCalls := 0
	degradedNotificationCalls := 0
	remoteDB.conn.mirrorDegradedAudit = func(context.Context) error {
		degradedAuditCalls++
		return nil
	}
	remoteDB.SetMirrorDegradedNotifier(func(degradation MirrorDegradation) {
		degradedNotificationCalls++
		if degradation.Since.IsZero() || degradation.Cause == nil {
			t.Errorf("degradation notification details = %+v", degradation)
		}
	})
	if _, err := remoteDB.conn.ExecContext(context.Background(), `UPDATE zipcodes SET city='Offline City' WHERE zip_code=90210`); err != nil {
		t.Fatalf("remote write did not fall back to the mirror: %v", err)
	}
	if !remoteDB.IsDegraded() {
		t.Fatal("remote SQL connection failure did not mark the usable mirror degraded")
	}
	if degradedAuditCalls != 1 || degradedNotificationCalls != 1 {
		t.Fatalf("degraded transition audit calls=%d notification calls=%d, want one each", degradedAuditCalls, degradedNotificationCalls)
	}
	if err := remoteDB.RotateAppSecret(context.Background(), "installation_secret", secretValue, secretValue, time.Now().UTC().Add(time.Hour).Format(time.RFC3339)); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("secret rotation while degraded returned %v, want refusal", err)
	}
	if remoteDB.conn.markDegraded() {
		t.Fatal("already degraded mirror reported a second state transition")
	}
	if degradedAuditCalls != 1 || degradedNotificationCalls != 1 {
		t.Fatalf("repeated degraded state emitted duplicate events: audit=%d notification=%d", degradedAuditCalls, degradedNotificationCalls)
	}
	got, err = remoteDB.SearchByZipCode(90210)
	if err != nil || got == nil || got.City != "Offline City" {
		t.Fatalf("offline cached ZIP lookup = %#v, %v", got, err)
	}
	if value, found, err := remoteDB.GetAppSecret("installation_secret"); err != nil || !found || value != updatedSecret {
		t.Fatalf("offline app secret = %q found=%v error=%v", value, found, err)
	}
	projectSecrets, err := remoteDB.InitializeProjectSecrets()
	if err != nil || len(projectSecrets) != len(generatedSecretNames) {
		t.Fatalf("initialize secrets from encrypted offline mirror: loaded=%d error=%v", len(projectSecrets), err)
	}
	for name, value := range projectSecrets {
		if len(value) != 32 {
			t.Errorf("offline project secret %s has %d bytes, want 32", name, len(value))
		}
	}
	rollbackErr := errors.New("rollback mirror transaction")
	if err := remoteDB.Transaction(context.Background(), time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(context.Background(), `UPDATE zipcodes SET city='Rolled Back' WHERE zip_code=90210`); err != nil {
			return err
		}
		return rollbackErr
	}); !errors.Is(err, rollbackErr) {
		t.Fatalf("mirror transaction error = %v, want rollback error", err)
	}
	var journalCount int
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil || journalCount != 1 {
		t.Fatalf("rolled back mirror write journal count=%d error=%v, want 1 retained entry", journalCount, err)
	}
	var sequence int64
	var tableName, rowKey, operation, rowData, baseRow, writtenAt string
	var baseUpdatedAt sql.NullString
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT seq,table_name,row_key,op,row_data,base_updated_at,base_row,written_at FROM mirror_journal`).Scan(&sequence, &tableName, &rowKey, &operation, &rowData, &baseUpdatedAt, &baseRow, &writtenAt); err != nil {
		t.Fatal(err)
	}
	if sequence < 1 || tableName != "zipcodes" || rowKey != `[1]` || operation != "update" || !strings.Contains(rowData, `"city":"Offline City"`) || !strings.Contains(baseRow, `"city":"New City"`) || baseUpdatedAt.Valid || writtenAt == "" {
		t.Fatalf("mirror journal row seq=%d table=%q key=%q op=%q data=%q base_updated_at=%v base_row=%q written_at=%q", sequence, tableName, rowKey, operation, rowData, baseUpdatedAt, baseRow, writtenAt)
	}
	if _, err := remoteDB.conn.ExecContext(context.Background(), `INSERT INTO zipcodes(state,city,county,zip_code,latitude,longitude,state_full,timezone,area_codes) VALUES('NY','Journal City','County',11111,'40','-73','New York','America/New_York','[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteDB.conn.ExecContext(context.Background(), `DELETE FROM zipcodes WHERE zip_code=11111`); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteDB.conn.ExecContext(context.Background(), `UPDATE security_reports SET status='triaged' WHERE tracking_id='sec_cache_1'`); err != nil {
		t.Fatal(err)
	}
	var insertData, deleteBase string
	var insertBase, deleteData sql.NullString
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT row_data,base_row FROM mirror_journal WHERE seq=?`, sequence+1).Scan(&insertData, &insertBase); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT row_data,base_row FROM mirror_journal WHERE seq=?`, sequence+2).Scan(&deleteData, &deleteBase); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(insertData, `"city":"Journal City"`) || insertBase.Valid || deleteData.Valid || !strings.Contains(deleteBase, `"city":"Journal City"`) {
		t.Fatalf("insert journal data/base=%q/%v, delete journal data/base=%v/%q", insertData, insertBase, deleteData, deleteBase)
	}
	var blobData string
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT row_data FROM mirror_journal WHERE seq=?`, sequence+3).Scan(&blobData); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(blobData, `"body_enc":"hex:01"`) {
		t.Fatalf("journal JSON did not encode the encrypted report BLOB safely: %s", blobData)
	}
	if err := remoteDB.conn.syncCache(context.Background()); err == nil || !strings.Contains(err.Error(), "not ready for mirror journal replay") {
		t.Fatalf("sync with a pending journal and unavailable remote returned %v, want remote readiness error", err)
	}
	reconnected, err := sql.Open("sqlite", sqliteDSN(remotePath, false))
	if err != nil {
		t.Fatal(err)
	}
	reconnected.SetMaxOpenConns(1)
	remoteDB.conn.DB = reconnected
	remoteDB.conn.writeDB = reconnected
	entry, err := remoteDB.conn.nextMirrorJournalEntry(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cacheTx, err := remoteDB.conn.cacheWriteDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := readCacheTableSchema(context.Background(), cacheTx, entry.table)
	_ = cacheTx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	base, err := decodeMirrorRow(entry.baseRow, schema.columns)
	if err != nil {
		t.Fatal(err)
	}
	remoteTx, err := reconnected.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var journalKeys []any
	if err := json.Unmarshal([]byte(entry.rowKey), &journalKeys); err != nil {
		t.Fatal(err)
	}
	current, exists, err := readMirrorRemoteRow(context.Background(), remoteTx, "srv_"+entry.table, schema, journalKeys)
	_ = remoteTx.Rollback()
	if err != nil || !mirrorRowsEqual(current, exists, base, false) {
		t.Fatalf("journal base row does not match remote before replay: exists=%v equal=%v err=%v", exists, mirrorRowsEqual(current, exists, base, false), err)
	}
	recoveredAuditCalls := 0
	recoveredConflictCount := int64(-1)
	var recoveredNotification MirrorRecovery
	remoteDB.SetMirrorRecoveredNotifier(func(recovery MirrorRecovery) {
		recoveredNotification = recovery
	})
	remoteDB.conn.mirrorRecoveredAudit = func(_ context.Context, conflicts int64) error {
		recoveredAuditCalls++
		recoveredConflictCount = conflicts
		return nil
	}
	if _, err := reconnected.Exec(`INSERT INTO srv_zipcodes(state,city,county,zip_code,latitude,longitude,state_full,timezone,area_codes) VALUES('WA','Remote Only','County',22222,'47','-122','Washington','America/Los_Angeles','[]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := reconnected.Exec(`DELETE FROM srv_zipcodes WHERE zip_code=90001`); err != nil {
		t.Fatal(err)
	}
	if err := remoteDB.conn.syncCache(context.Background()); err != nil {
		t.Fatalf("full mirror reconciliation failed: %v", err)
	}
	if remoteDB.IsDegraded() || remoteDB.IsSyncing() {
		t.Fatalf("mirror state after reconciliation: degraded=%v syncing=%v", remoteDB.IsDegraded(), remoteDB.IsSyncing())
	}
	if recoveredAuditCalls != 1 {
		t.Fatalf("recovery audit calls=%d, want 1", recoveredAuditCalls)
	}
	if recoveredConflictCount <= 0 {
		t.Fatalf("recovery conflict count=%d, want conflicts from journal replay", recoveredConflictCount)
	}
	if recoveredNotification.Since.IsZero() || recoveredNotification.Replayed != 2 || recoveredNotification.Conflicts != recoveredConflictCount || recoveredNotification.Duration < 0 {
		t.Fatalf("recovery notification details=%+v, want outage time, two applied writes, conflict count, and duration", recoveredNotification)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT city FROM zipcodes WHERE zip_code=22222`).Scan(&cachedCity); err != nil || cachedCity != "Remote Only" {
		t.Fatalf("full reconciliation did not pull remote-only row: city=%q error=%v", cachedCity, err)
	}
	if err := remoteDB.conn.cacheDB.QueryRow(`SELECT COUNT(*) FROM zipcodes WHERE zip_code=90001`).Scan(&journalCount); err != nil || journalCount != 0 {
		t.Fatalf("full reconciliation retained remotely deleted ZIP row: count=%d error=%v", journalCount, err)
	}
	if err := reconnected.QueryRow(`SELECT city FROM srv_zipcodes WHERE zip_code=90210`).Scan(&cachedCity); err != nil || cachedCity != "Offline City" {
		t.Fatalf("replayed remote ZIP city=%q error=%v", cachedCity, err)
	}
	if err := reconnected.QueryRow(`SELECT COUNT(*) FROM srv_zipcodes WHERE zip_code=11111`).Scan(&cachedReports); err != nil || cachedReports != 0 {
		t.Fatalf("replayed insert/delete left ZIP rows=%d error=%v", cachedReports, err)
	}
	if err := reconnected.QueryRow(`SELECT status FROM srv_security_reports WHERE tracking_id='sec_cache_1'`).Scan(&cachedStatus); err != nil || cachedStatus != "triaged" {
		t.Fatalf("replayed report status=%q error=%v", cachedStatus, err)
	}
	if err := remoteDB.conn.cacheWriteDB.QueryRow(`SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil || journalCount != 0 {
		t.Fatalf("replayed journal entries=%d error=%v, want 0", journalCount, err)
	}
}

func TestMirrorRecoveryNotifierReceivesRecoveryCompletedDuringStartup(t *testing.T) {
	since := time.Now().UTC().Add(-time.Minute)
	db := &DB{conn: &instrumentedSQLDB{mirrorRecoveryPending: &MirrorRecovery{
		Since: since, Duration: time.Minute, Replayed: 3, Conflicts: 1,
	}}}
	called := false
	db.SetMirrorRecoveredNotifier(func(recovery MirrorRecovery) {
		called = true
		if !recovery.Since.Equal(since) || recovery.Duration != time.Minute || recovery.Replayed != 3 || recovery.Conflicts != 1 {
			t.Errorf("startup recovery notification = %+v", recovery)
		}
	})
	if !called {
		t.Fatal("startup recovery notifier did not deliver the pending recovery")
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
