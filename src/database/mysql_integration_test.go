package database

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestInitializeMySQLSchemaAndQuery(t *testing.T) {
	databaseURL := os.Getenv("MYSQL_TEST_URL")
	if databaseURL == "" {
		t.Skip("MYSQL_TEST_URL is not configured")
	}
	db, err := InitializeMySQLWithTLS(databaseURL, 4, 2, time.Minute, time.Minute, RemoteTLSOptions{Mode: "require"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close MySQL database: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var count int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM zipcodes`).Scan(&count); err != nil {
		t.Fatalf("query initialized MySQL ZIP table: %v", err)
	}
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO dataset_metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "mysql-integration", "first"); err != nil {
		t.Fatalf("insert MySQL metadata: %v", err)
	}
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO dataset_metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "mysql-integration", "second"); err != nil {
		t.Fatalf("upsert MySQL metadata: %v", err)
	}
	var value string
	if err := db.conn.QueryRowContext(ctx, `SELECT value FROM dataset_metadata WHERE key=?`, "mysql-integration").Scan(&value); err != nil || value != "second" {
		t.Fatalf("MySQL upsert value = %q, %v", value, err)
	}
	second, err := InitializeMySQL(databaseURL, 4, 2, time.Minute, time.Minute)
	if err != nil {
		t.Fatalf("repeat MySQL initialization: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close second MySQL connection: %v", err)
	}
}
