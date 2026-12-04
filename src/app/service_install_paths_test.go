package app

import (
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestResolveSystemdInstallPathsUsesConfiguredDatabaseAndBackupPaths(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/zipcodes-config"
	cfg.Runtime.DataDir = "/var/lib/zipcodes-data"
	cfg.Runtime.BackupDir = "/mnt/archive/zipcodes"
	cfg.Server.Database.URL = "file:///srv/sqlite/zipcodes.db"

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConfigDir != cfg.Runtime.ConfigDir || got.DataDir != cfg.Runtime.DataDir {
		t.Fatalf("effective config/data paths = (%q, %q)", got.ConfigDir, got.DataDir)
	}
	if got.DatabaseDir != "/srv/sqlite" || got.DatabaseDirEnv != "" {
		t.Fatalf("configured SQLite path resolution = database %q, env %q", got.DatabaseDir, got.DatabaseDirEnv)
	}
	if got.BackupDir != cfg.Runtime.BackupDir {
		t.Fatalf("effective backup path = %q, want %q", got.BackupDir, cfg.Runtime.BackupDir)
	}
}

func TestResolveSystemdInstallPathsUsesDefaultDatabaseAndBackupPaths(t *testing.T) {
	t.Setenv("DATABASE_DIR", "")
	t.Setenv("BACKUP_DIR", "")
	t.Setenv("INVOCATION_ID", "systemd-test")
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
	cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
	cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseDir != "/var/lib/apimgr/zipcodes/db" || got.DatabaseDirEnv != got.DatabaseDir {
		t.Fatalf("default database paths = (%q, %q)", got.DatabaseDir, got.DatabaseDirEnv)
	}
	if got.BackupDir != "/mnt/Backups/apimgr/zipcodes" {
		t.Fatalf("default backup path = %q", got.BackupDir)
	}
}

func TestResolveSystemdInstallPathsRejectsUnknownDatabaseURLSchemes(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
	cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
	cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
	cfg.Server.Database.URL = "postgres://database.example.test/zipcodes"

	_, err := resolveSystemdInstallPaths(*cfg)
	if err == nil || !strings.Contains(err.Error(), `scheme "postgres"`) {
		t.Fatalf("unknown database URL scheme error = %v", err)
	}
}

func TestResolveSystemdInstallPathsAllowsKnownRemoteWithoutLocalDatabaseDir(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
	cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
	cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
	cfg.Server.Database.URL = "libsql://db.example.test?authToken=hidden"

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseDir != "" || got.DatabaseDirEnv != "" {
		t.Fatalf("remote DB unexpectedly produced local writable path %q / %q", got.DatabaseDir, got.DatabaseDirEnv)
	}
}
