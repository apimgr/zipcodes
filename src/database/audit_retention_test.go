package database

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanupAuditLogMirrorHonorsCutoffAndPreservesAuthoritativeFile(t *testing.T) {
	db := testDB(t)
	cutoff := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, timestamp := range []int64{cutoff.Unix() - 1, cutoff.Unix()} {
		if _, err := db.conn.ExecContext(context.Background(), `INSERT INTO audit_log(timestamp,level,category,action,success) VALUES(?,?,?,?,?)`, timestamp, "info", "test", "retention.test", true); err != nil {
			t.Fatal(err)
		}
	}

	logPath := filepath.Join(t.TempDir(), "audit.log")
	const authoritative = "authoritative audit record\n"
	if err := os.WriteFile(logPath, []byte(authoritative), 0o600); err != nil {
		t.Fatal(err)
	}
	deleted, err := db.CleanupAuditLogMirror(context.Background(), cutoff)
	if err != nil || deleted != 1 {
		t.Fatalf("CleanupAuditLogMirror() = %d, %v; want 1 row deleted", deleted, err)
	}
	var rows int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("audit mirror rows = %d, want cutoff row preserved", rows)
	}
	contents, err := os.ReadFile(logPath)
	if err != nil || string(contents) != authoritative {
		t.Fatalf("authoritative audit.log = %q, err=%v", contents, err)
	}
}

func TestCleanupAuditLogMirrorRejectsZeroCutoff(t *testing.T) {
	db := testDB(t)
	if _, err := db.CleanupAuditLogMirror(context.Background(), time.Time{}); err == nil {
		t.Fatal("CleanupAuditLogMirror accepted an empty cutoff")
	}
}
