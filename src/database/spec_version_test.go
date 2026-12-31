package database

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestEmptySpecMigrationListDoesNotWriteVersion(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var before string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT updated_at FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := runSpecMigrations(context.Background(), db, nil); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT updated_at FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&after); err != nil || after != before {
		t.Fatalf("empty migration runner changed version timestamp from %q to %q: %v", before, after, err)
	}
}

func TestSpecMigrationFixtureRecordsOnlySuccessfulSteps(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE server_state SET value=? WHERE key=?`, "202612311000", specVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	fixtureFailure := errors.New("fixture migration failure")
	steps := []specMigration{
		{Version: "202612311100", Apply: func(ctx context.Context, db *DB) error {
			_, err := db.conn.ExecContext(ctx, `INSERT INTO owners(id) VALUES(?)`, "migration-fixture")
			return err
		}},
		{Version: "202612311200", Apply: func(context.Context, *DB) error { return fixtureFailure }},
	}
	if err := runSpecMigrations(context.Background(), db, steps); !errors.Is(err, fixtureFailure) {
		t.Fatalf("migration failure = %v, want fixture error", err)
	}
	var recorded string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded); err != nil || recorded != "202612311100" {
		t.Fatalf("version after failed second step = %q, error = %v", recorded, err)
	}
	if err := runSpecMigrations(context.Background(), db, steps[:1]); err != nil {
		t.Fatalf("repeat-safe completed step reran as a failure: %v", err)
	}
	var count int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners WHERE id=?`, "migration-fixture").Scan(&count); err != nil || count != 1 {
		t.Fatalf("completed fixture step count = %d, error = %v", count, err)
	}
}

func TestEnsureSpecVersionPreservesOutdatedDatabaseWithoutAppReset(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE server_state SET value=?,updated_at=? WHERE key=?`, "202601010000", time.Now().UTC().Format(time.RFC3339), specVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-before-reset"); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := db.EnsureSpecVersion("202612311212")
	if err != nil || reset || recorded != "202601010000" {
		t.Fatalf("specification check = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	var owners int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("owner rows after no-reset check = %d, error = %v", owners, err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded); err != nil || recorded != "202601010000" {
		t.Fatalf("stored specification version = %q, error = %v", recorded, err)
	}
	if _, err := db.ConsumeRateLimit("ip:192.0.2.1", "read", 120, time.Minute, time.Now()); err != nil {
		t.Fatalf("rate limiting after no-reset check: %v", err)
	}
}

func TestEnsureSpecVersionPreservesUnversionedDatabaseWithoutAppReset(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `DELETE FROM server_state WHERE key=?`, specVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-before-reset"); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := db.EnsureSpecVersion("202612311212")
	if err != nil || reset || recorded != "" {
		t.Fatalf("specification check = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	var owners int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("owner rows after no-reset check = %d, error = %v", owners, err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&recorded); err != sql.ErrNoRows {
		t.Fatalf("unexpected specification version after no-reset check = %q, error = %v", recorded, err)
	}
}

func TestEnsureSpecVersionKeepsCurrentDatabase(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE server_state SET value=?,updated_at=? WHERE key=?`, "202701010000", time.Now().UTC().Format(time.RFC3339), specVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-current"); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := db.EnsureSpecVersion("202612301451")
	if err != nil || reset || recorded != "202701010000" {
		t.Fatalf("template check = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	var owners int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("owner rows after current template check = %d, error = %v", owners, err)
	}
}

func TestInitializeDoesNotResetOutdatedDatabaseWithoutStartupOptIn(t *testing.T) {
	path := t.TempDir() + "/server.db"
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE server_state SET value=?,updated_at=? WHERE key=?`, "202601010000", time.Now().UTC().Format(time.RFC3339), specVersionMetadataKey); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-before-startup-opt-in"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	maintenanceDB, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = maintenanceDB.Close() }()
	var owners int
	if err := maintenanceDB.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("owner rows after non-startup open = %d, error = %v", owners, err)
	}
	var version string
	if err := maintenanceDB.conn.QueryRowContext(context.Background(), `SELECT value FROM server_state WHERE key=?`, specVersionMetadataKey).Scan(&version); err != nil || version != "202601010000" {
		t.Fatalf("version after non-startup open = %q, error = %v", version, err)
	}
}

func TestSpecResetStatePreservesPreSchemaDatabaseState(t *testing.T) {
	path := t.TempDir() + "/server.db"
	db, err := InitializeWithPool(path, 1, 1, 0, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	recorded, reset, existed := db.SpecResetState()
	if recorded != "" || reset || existed {
		t.Fatalf("new database reset state = (%q, %t, %t), want empty first-run state", recorded, reset, existed)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = InitializeWithPool(path, 1, 1, 0, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	recorded, reset, existed = db.SpecResetState()
	if recorded != "" || reset || !existed {
		t.Fatalf("current database reset state = (%q, %t, %t), want existing current store", recorded, reset, existed)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = InitializeWithPool(path, 1, 1, 0, 0, false)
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

	db, err = InitializeWithPool(path, 1, 1, 0, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	recorded, reset, existed = db.SpecResetState()
	if recorded != "202601010000" || !reset || !existed {
		t.Fatalf("stale database reset state = (%q, %t, %t), want recorded stale store reset", recorded, reset, existed)
	}
	if _, reset, err := db.EnsureSpecVersion("202612311212"); err != nil || !reset {
		t.Fatalf("EnsureSpecVersion() = reset %t, error %v; SpecResetState must not consume reset signal", reset, err)
	}
	recorded, reset, existed = db.SpecResetState()
	if recorded != "202601010000" || !reset || !existed {
		t.Fatalf("reset state after compatibility check = (%q, %t, %t), want durable reset history", recorded, reset, existed)
	}
}
