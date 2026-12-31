package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadSpecVersionDoesNotCreateOrMutateSQLiteStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	recorded, exists, err := ReadSpecVersion(context.Background(), SpecVersionProbe{Driver: "sqlite", SQLitePath: path})
	if err != nil || recorded != "" || exists {
		t.Fatalf("missing database probe = (%q, %t, %v), want fresh store", recorded, exists, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("probe created missing database: stat error = %v", err)
	}

	db, err := InitializeWithPool(path, 1, 1, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE server_state SET value=? WHERE key=?`, "202601010000", specVersionMetadataKey); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	recorded, exists, err = ReadSpecVersion(context.Background(), SpecVersionProbe{Driver: "sqlite", SQLitePath: path})
	if err != nil || recorded != "202601010000" || !exists {
		t.Fatalf("stale database probe = (%q, %t, %v)", recorded, exists, err)
	}
	readDB, err := InitializeWithPool(path, 1, 1, time.Minute, time.Minute, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readDB.Close() }()
	var persisted string
	if err := readDB.conn.QueryRowContext(context.Background(), `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&persisted); err != nil || persisted != recorded {
		t.Fatalf("probe changed stored specification version to %q: %v", persisted, err)
	}
}

func TestReadSpecVersionDetectsUnversionedApplicationTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	db, err := InitializeWithPool(path, 1, 1, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `DELETE FROM server_state WHERE key=?`, specVersionMetadataKey); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	recorded, exists, err := ReadSpecVersion(context.Background(), SpecVersionProbe{Driver: "sqlite", SQLitePath: path})
	if err != nil || recorded != "" || !exists {
		t.Fatalf("unversioned existing database probe = (%q, %t, %v), want existing store without record", recorded, exists, err)
	}
}

func TestResetApplicationTablesDropsOnlyOwnedTablesInSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	db, err := InitializeWithPool(path, 1, 1, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `CREATE TABLE operator_owned (id INTEGER PRIMARY KEY)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ResetApplicationTables(context.Background(), SpecVersionProbe{Driver: "sqlite", SQLitePath: path}); err != nil {
		t.Fatal(err)
	}
	check, err := sql.Open("sqlite", sqliteDSN(path, true)+"&mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = check.Close() }()
	for _, table := range []string{"server_state", "zipcodes"} {
		var count int
		if err := check.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("application table %q remains after reset", table)
		}
	}
	var unmanaged int
	if err := check.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='operator_owned'`).Scan(&unmanaged); err != nil {
		t.Fatal(err)
	}
	if unmanaged != 1 {
		t.Fatal("reset removed a table not owned by the application")
	}
}
