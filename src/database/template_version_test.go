package database

import (
	"context"
	"testing"
	"time"
)

func TestEnsureTemplateVersionResetsOutdatedDatabaseAndRecordsVersion(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE dataset_metadata SET value=? WHERE key=?`, "202601010000", templateVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-before-reset"); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := db.EnsureTemplateVersion("202612301451")
	if err != nil || !reset || recorded != "202601010000" {
		t.Fatalf("template check = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	var owners int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 0 {
		t.Fatalf("owner rows after reset = %d, error = %v", owners, err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM dataset_metadata WHERE key=?`, templateVersionMetadataKey).Scan(&recorded); err != nil || recorded != "202612301451" {
		t.Fatalf("stored template version = %q, error = %v", recorded, err)
	}
	if _, err := db.ConsumeRateLimit("ip:192.0.2.1", "read", 120, time.Minute, time.Now()); err != nil {
		t.Fatalf("rate limiting after template reset: %v", err)
	}
}

func TestEnsureTemplateVersionResetsDatabaseWithMissingVersion(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `DELETE FROM dataset_metadata WHERE key=?`, templateVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-before-reset"); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := db.EnsureTemplateVersion("202612301451")
	if err != nil || !reset || recorded != "" {
		t.Fatalf("template check = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	var owners int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 0 {
		t.Fatalf("owner rows after missing-version reset = %d, error = %v", owners, err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT value FROM dataset_metadata WHERE key=?`, templateVersionMetadataKey).Scan(&recorded); err != nil || recorded != "202612301451" {
		t.Fatalf("stored template version = %q, error = %v", recorded, err)
	}
}

func TestEnsureTemplateVersionKeepsCurrentDatabase(t *testing.T) {
	db, err := InitializeWithPool(":memory:", 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE dataset_metadata SET value=? WHERE key=?`, "202701010000", templateVersionMetadataKey); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO owners(id) VALUES(?)`, "owner-current"); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := db.EnsureTemplateVersion("202612301451")
	if err != nil || reset || recorded != "202701010000" {
		t.Fatalf("template check = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	var owners int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("owner rows after current template check = %d, error = %v", owners, err)
	}
}
