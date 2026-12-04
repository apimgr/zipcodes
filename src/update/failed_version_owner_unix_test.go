//go:build !windows

package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFailedUpdateVersionUsesDataDirectoryOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to prepare a service-owned update directory")
	}
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.Mkdir(updateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dataDir, 65534, -1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(updateDir, 65534, -1); err != nil {
		t.Fatal(err)
	}
	installer := Installer{DataDir: dataDir}
	if err := installer.MarkFailure("2.0.0"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(updateDir, "failed-version")
	owner, err := ownerOfPath(path)
	if err != nil || owner != "65534" {
		t.Fatalf("failed-version owner = %q, %v; want data directory owner 65534", owner, err)
	}
	if got := installer.FailedVersion(); got != "2.0.0" {
		t.Fatalf("FailedVersion() = %q, want 2.0.0", got)
	}
}
