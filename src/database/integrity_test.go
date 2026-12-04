package database

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseIntegrityChecks(t *testing.T) {
	db, err := InitializeWithPool(filepath.Join(t.TempDir(), "server.db"), 4, 2, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := db.VerifyIntegrity(context.Background()); err != nil {
		t.Fatalf("clean database integrity check failed: %v", err)
	}
}

func TestDatabaseIntegrityCheckRejectsForeignKeyViolations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	db, err := InitializeWithPool(path, 4, 2, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	for _, statement := range []string{
		"CREATE TABLE integrity_parent (id INTEGER PRIMARY KEY)",
		"CREATE TABLE integrity_child (parent_id INTEGER REFERENCES integrity_parent(id))",
		"PRAGMA foreign_keys=OFF",
		"INSERT INTO integrity_child(parent_id) VALUES (1)",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err := db.conn.writeDB.Exec(statement); err != nil {
			t.Fatalf("execute %q: %v", statement, err)
		}
	}
	if err := db.VerifyIntegrity(context.Background()); err == nil || !strings.Contains(err.Error(), "foreign-key check failed") {
		t.Fatalf("foreign-key violation was not detected: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := InitializeWithPool(path, 4, 2, time.Minute, time.Minute); err == nil || !strings.Contains(err.Error(), "foreign-key check failed") {
		t.Fatalf("startup accepted a database with foreign-key violations: %v", err)
	}
}
