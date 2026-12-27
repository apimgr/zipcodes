package database

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestInitializeMSSQLSchemaAndQuery(t *testing.T) {
	databaseURL := os.Getenv("MSSQL_TEST_URL")
	if databaseURL == "" {
		t.Skip("MSSQL_TEST_URL is not configured")
	}
	db, err := InitializeMSSQLWithTLS(databaseURL, 4, 2, time.Minute, time.Minute, RemoteTLSOptions{Mode: "require"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close SQL Server database: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, value := range []string{"first", "second"} {
		query := `INSERT INTO dataset_metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`
		if _, err := db.conn.ExecContext(ctx, query, "mssql-integration", value); err != nil {
			t.Fatalf("SQL Server upsert failed for rewritten statement %q: %v", db.conn.rewrite(query), err)
		}
	}
	var value string
	if err := db.conn.QueryRowContext(ctx, `SELECT value FROM dataset_metadata WHERE key=?`, "mssql-integration").Scan(&value); err != nil || value != "second" {
		t.Fatalf("SQL Server upsert result = %q, %v", value, err)
	}
	second, err := InitializeMSSQLWithTLS(databaseURL, 4, 2, time.Minute, time.Minute, RemoteTLSOptions{Mode: "require"})
	if err != nil {
		t.Fatalf("second SQL Server initialization: %v", err)
	}
	_ = second.Close()
}
