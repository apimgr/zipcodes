package database

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSeedRemoteDatabaseFromSQLiteCopiesRowsOnlyIntoEmptyRemote(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	source, err := Initialize(filepath.Join(root, "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	if _, err := source.conn.ExecContext(ctx, `INSERT INTO owners(id) VALUES(?)`, "owner-from-backup"); err != nil {
		t.Fatal(err)
	}
	if err := source.SetAppSecret("installation_secret", "separate-secret-snapshot"); err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().UTC().Truncate(time.Second)
	if err := source.SavePGPKeyMetadata(ctx, PGPKeyMetadata{Fingerprint: strings.Repeat("A", 40), CreatedAt: createdAt, ExpiresAt: createdAt.Add(2 * 365 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	snapshotPath := filepath.Join(root, "snapshot.db")
	if err := source.SnapshotTo(ctx, snapshotPath); err != nil {
		t.Fatal(err)
	}

	remoteSQL, err := sql.Open("sqlite", filepath.Join(root, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = remoteSQL.Close() }()
	remote := &DB{conn: &instrumentedSQLDB{DB: remoteSQL, writeDB: remoteSQL, remote: true}}
	if err := createPrefixedSnapshotSchema(ctx, remoteSQL, snapshotPath); err != nil {
		t.Fatal(err)
	}
	if err := remote.SeedRemoteDatabaseFromSQLite(ctx, snapshotPath); err != nil {
		t.Fatalf("seed an empty remote database: %v", err)
	}
	if _, found, err := remote.GetPGPKeyMetadata(ctx); err != nil || found {
		t.Fatalf("SQLite PGP metadata was copied into the remote database: found=%v err=%v", found, err)
	}
	var ownerCount int
	if err := remote.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM owners WHERE id=?`, "owner-from-backup").Scan(&ownerCount); err != nil || ownerCount != 1 {
		t.Fatalf("seeded owner count = %d, %v", ownerCount, err)
	}
	var secretCount int
	if err := remote.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_secrets`).Scan(&secretCount); err != nil || secretCount != 0 {
		t.Fatalf("app secrets were copied through the database snapshot: count=%d err=%v", secretCount, err)
	}
	if err := remote.SeedRemoteDatabaseFromSQLite(ctx, snapshotPath); err == nil {
		t.Fatal("seeding a populated remote database succeeded")
	}
}

func TestIsSQLiteFileEmptyDoesNotCreateOrModifyDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	empty, err := IsSQLiteFileEmpty(missing)
	if err != nil || !empty {
		t.Fatalf("missing database empty=%t err=%v", empty, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("read-only check created missing database: %v", err)
	}

	path := filepath.Join(t.TempDir(), "empty.db")
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	empty, err = IsSQLiteFileEmpty(path)
	if err != nil || !empty {
		t.Fatalf("initialized empty database empty=%t err=%v", empty, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("read-only database check changed the database file")
	}

	db, err = Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`INSERT INTO owners(id) VALUES('setup-owner')`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	empty, err = IsSQLiteFileEmpty(path)
	if err != nil || empty {
		t.Fatalf("populated database empty=%t err=%v", empty, err)
	}
}

func createPrefixedSnapshotSchema(ctx context.Context, destination *sql.DB, snapshotPath string) error {
	source, err := sql.Open("sqlite", "file:"+filepath.ToSlash(snapshotPath)+"?mode=ro")
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	rows, err := source.QueryContext(ctx, `SELECT name,sql FROM sqlite_master WHERE type='table' AND sql IS NOT NULL`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		var schema string
		if err := rows.Scan(&name, &schema); err != nil {
			return err
		}
		known := false
		for _, table := range databaseTableNames {
			if table == name {
				known = true
				break
			}
		}
		if !known {
			continue
		}
		schema = strings.Replace(schema, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ", 1)
		schema = rewriteLibSQLTables(schema, true)
		if _, err := destination.ExecContext(ctx, schema); err != nil {
			return err
		}
	}
	return rows.Err()
}
