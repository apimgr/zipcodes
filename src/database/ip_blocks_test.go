package database

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTemporaryIPBlocksPersistAndExpire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	now := time.Unix(1_800_000_000, 0).UTC()
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	created, err := db.AddTemporaryIPBlock("192.0.2.10", "request flood", now, now.Add(time.Hour))
	if err != nil || !created {
		t.Fatalf("add temporary block created=%t err=%v", created, err)
	}
	created, err = db.AddTemporaryIPBlock("192.0.2.10", "request flood", now.Add(time.Minute), now.Add(2*time.Hour))
	if err != nil || created {
		t.Fatalf("extend active block created=%t err=%v", created, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if blocked, err := db.IsTemporaryIPBlocked("192.0.2.10", now.Add(90*time.Minute)); err != nil || !blocked {
		t.Fatalf("persisted block = %t, err=%v", blocked, err)
	}
	if removed, err := db.DeleteExpiredIPBlocks(now.Add(3 * time.Hour)); err != nil || removed != 1 {
		t.Fatalf("expired blocks removed=%d err=%v", removed, err)
	}
	if blocked, err := db.IsTemporaryIPBlocked("192.0.2.10", now.Add(3*time.Hour)); err != nil || blocked {
		t.Fatalf("expired block remains active=%t err=%v", blocked, err)
	}
}

func TestExpiredTemporaryIPBlocksAreDroppedOnDatabaseLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	now := time.Now().Add(-2 * time.Hour)
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTemporaryIPBlock("198.51.100.20", "request flood", now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var count int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM ip_blocks WHERE ip='198.51.100.20'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired row count=%d err=%v", count, err)
	}
}
