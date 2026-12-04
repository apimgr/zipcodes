//go:build !windows

package update

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstalledUpdateMarkerUsesDataDirectoryOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to prepare a service-owned data directory")
	}
	dir := t.TempDir()
	if err := os.Chown(dir, 65534, -1); err != nil {
		t.Fatal(err)
	}
	installer := Installer{DataDir: dir}
	if err := installer.writeInstalledEventVersion("1.0.0", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "update-installed-event")
	owner, err := ownerOfPath(path)
	if err != nil || owner != "65534" {
		t.Fatalf("installed marker owner = %q, %v; want data directory owner 65534", owner, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("installed marker mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
}
