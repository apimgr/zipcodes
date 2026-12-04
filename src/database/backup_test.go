package database

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotToCreatesIndependentDatabase(t *testing.T) {
	base := filepath.Join(os.TempDir(), "apimgr")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(base, "zipcodes-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })

	sourcePath := filepath.Join(directory, "source.db")
	db, err := Initialize(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	destination := filepath.Join(directory, "snapshot.db")
	if err := db.SnapshotTo(context.Background(), destination); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(destination); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %v, %v", info, err)
	}
	snapshot, err := Initialize(destination)
	if err != nil {
		t.Fatalf("snapshot is not a valid database: %v", err)
	}
	if err := snapshot.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.SnapshotTo(context.Background(), destination); err == nil {
		t.Fatal("SnapshotTo overwrote an existing destination")
	}
}
