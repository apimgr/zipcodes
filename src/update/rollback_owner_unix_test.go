//go:build !windows

package update

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRestoreRollbackBinaryReappliesSavedOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to create a snapshot owned by another UID")
	}
	dir := t.TempDir()
	current := filepath.Join(dir, "zipcodes")
	if err := os.WriteFile(current, []byte("candidate"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshotData := []byte("previous")
	previous := current + ".previous"
	if err := os.WriteFile(previous, snapshotData, 0o600); err != nil {
		t.Fatal(err)
	}
	owner := "65534"
	if err := os.Chown(previous, 65534, -1); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(snapshotData)
	metadata, err := json.Marshal(rollbackMetadata{
		Version: "1.0.0", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		Owner: owner, Mode: 0o750, SHA256: hex.EncodeToString(digest[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
	metadataPath := previous + ".json"
	if err := os.WriteFile(metadataPath, metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(metadataPath, 65534, -1); err != nil {
		t.Fatal(err)
	}
	files := &rollbackFiles{binary: previous, metadata: metadataPath, dir: dir}
	target := installTarget{owner: owner}
	if err := restoreRollbackFile(current, files, target); err != nil {
		t.Fatal(err)
	}
	actualOwner, err := ownerOfPath(current)
	if err != nil || actualOwner != owner {
		t.Fatalf("restored owner = %q, %v; want %q", actualOwner, err, owner)
	}
	info, err := os.Stat(current)
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("restored mode = %v, %v; want 0750", info.Mode().Perm(), err)
	}
}
