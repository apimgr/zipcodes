package database

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestPostgresSchemaAndQueryLifecycle(t *testing.T) {
	databaseURL := os.Getenv("ZIPCODES_TEST_POSTGRES_URL")
	if databaseURL == "" {
		t.Skip("ZIPCODES_TEST_POSTGRES_URL is not set")
	}

	db, err := InitializePostgres(databaseURL, 4, 2, time.Minute, time.Minute)
	if err != nil {
		t.Fatalf("initialize PostgreSQL database: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close PostgreSQL database: %v", err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const table = "pgx_integration_probe"
	if _, err := db.conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (id TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		t.Fatalf("create PostgreSQL probe table: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.conn.ExecContext(context.Background(), `DROP TABLE IF EXISTS `+table); err != nil {
			t.Errorf("drop PostgreSQL probe table: %v", err)
		}
	})
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO `+table+`(id,value) VALUES(?,?)`, "one", "value with ? mark"); err != nil {
		t.Fatalf("insert PostgreSQL probe row: %v", err)
	}
	if _, err := db.conn.ExecContext(ctx, `INSERT OR IGNORE INTO `+table+`(id,value) VALUES(?,?)`, "one", "ignored value"); err != nil {
		t.Fatalf("ignore duplicate PostgreSQL probe row: %v", err)
	}
	var got string
	if err := db.conn.QueryRowContext(ctx, `SELECT value FROM `+table+` WHERE id=?`, "one").Scan(&got); err != nil {
		t.Fatalf("read PostgreSQL probe row: %v", err)
	}
	if got != "value with ? mark" {
		t.Fatalf("PostgreSQL probe value = %q, want %q", got, "value with ? mark")
	}

	blockedAt := time.Now().UTC().Truncate(time.Second)
	firstExpiry := blockedAt.Add(time.Hour)
	secondExpiry := blockedAt.Add(2 * time.Hour)
	if created, err := db.AddTemporaryIPBlock("198.51.100.17", "integration test", blockedAt, firstExpiry); err != nil || !created {
		t.Fatalf("create PostgreSQL temporary block = %v, %v", created, err)
	}
	if created, err := db.AddTemporaryIPBlock("198.51.100.17", "repeated test", blockedAt, secondExpiry); err != nil || created {
		t.Fatalf("extend PostgreSQL temporary block = %v, %v", created, err)
	}
	var offenseCount int
	var expiryUnix int64
	if err := db.conn.QueryRowContext(ctx, `SELECT offense_count,expires_at FROM ip_blocks WHERE ip=?`, "198.51.100.17").Scan(&offenseCount, &expiryUnix); err != nil {
		t.Fatalf("read PostgreSQL temporary block: %v", err)
	}
	if offenseCount != 2 || expiryUnix != secondExpiry.Unix() {
		t.Fatalf("PostgreSQL temporary block = count %d, expiry %d; want count 2 and expiry %d", offenseCount, expiryUnix, secondExpiry.Unix())
	}
}
