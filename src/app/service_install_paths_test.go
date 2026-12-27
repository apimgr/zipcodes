package app

import (
	"os"
	"path/filepath"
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

func TestResolveSystemdInstallPathsUsesResolvedAppTargets(t *testing.T) {
	root := t.TempDir()
	for _, directory := range []string{"config-target", "data-target", "backup-target", "database-target"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(root, "config-link"):   filepath.Join(root, "config-target"),
		filepath.Join(root, "data-link"):     filepath.Join(root, "data-target"),
		filepath.Join(root, "backup-link"):   filepath.Join(root, "backup-target"),
		filepath.Join(root, "database-link"): filepath.Join(root, "database-target", "server.db"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
	}
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = filepath.Join(root, "config-link")
	cfg.Runtime.DataDir = filepath.Join(root, "data-link")
	cfg.Runtime.BackupDir = filepath.Join(root, "backup-link")
	cfg.Server.Database.URL = filepath.Join(root, "database-link")

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConfigDir != filepath.Join(root, "config-target") || got.DataDir != filepath.Join(root, "data-target") || got.BackupDir != filepath.Join(root, "backup-target") || got.DatabaseDir != filepath.Join(root, "database-target") {
		t.Fatalf("systemd install paths = %#v", got)
	}
	for link := range map[string]struct{}{
		filepath.Join(root, "config-link"): {}, filepath.Join(root, "data-link"): {},
		filepath.Join(root, "backup-link"): {}, filepath.Join(root, "database-link"): {},
	} {
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("systemd path resolution changed symlink %s: info=%v error=%v", link, info, err)
		}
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

func TestResolveSystemdInstallPathsUsesPostgresMirrorDirectory(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
	cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
	cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.URL = "postgres://database.example.test/zipcodes"

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseDir != "/var/lib/apimgr/zipcodes/db" || got.DatabaseDirEnv != got.DatabaseDir {
		t.Fatalf("PostgreSQL mirror paths = (%q, %q), want the local database directory", got.DatabaseDir, got.DatabaseDirEnv)
	}
}

func TestResolveSystemdInstallPathsUsesConfiguredPostgresMirrorPath(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
	cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
	cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.URL = "postgresql://database.example.test/zipcodes"
	cfg.Server.Database.Cache.Path = "/mnt/zipcodes/mirror/cache.db"

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseDir != "/mnt/zipcodes/mirror" || got.DatabaseDirEnv != "" {
		t.Fatalf("configured PostgreSQL mirror paths = (%q, %q), want configured directory without DATABASE_DIR", got.DatabaseDir, got.DatabaseDirEnv)
	}
}

func TestResolveSystemdInstallPathsUsesMirrorForEveryRemoteDriver(t *testing.T) {
	for _, tc := range []struct {
		name, driver, databaseURL string
	}{
		{name: "libsql", driver: "libsql", databaseURL: "libsql://db.example.test"},
		{name: "postgres", driver: "postgres", databaseURL: "postgresql://db.example.test/zipcodes"},
		{name: "postgres native", driver: "postgres", databaseURL: "host=db.example.test port=5432 dbname=zipcodes"},
		{name: "mysql", driver: "mysql", databaseURL: "mysql://db.example.test/zipcodes"},
		{name: "mariadb", driver: "mariadb", databaseURL: "mariadb://db.example.test/zipcodes"},
		{name: "mssql", driver: "mssql", databaseURL: "sqlserver://db.example.test?database=zipcodes"},
		{name: "sqlserver native", driver: "sqlserver", databaseURL: "Server=db.example.test;Database=zipcodes;Encrypt=True"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
			cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
			cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
			cfg.Server.Database.Driver = tc.driver
			cfg.Server.Database.URL = tc.databaseURL

			got, err := resolveSystemdInstallPaths(*cfg)
			if err != nil {
				t.Fatal(err)
			}
			want := "/var/lib/apimgr/zipcodes/db"
			if got.DatabaseDir != want || got.DatabaseDirEnv != want {
				t.Fatalf("%s mirror paths = (%q, %q), want (%q, %q)", tc.name, got.DatabaseDir, got.DatabaseDirEnv, want, want)
			}
		})
	}
}

func TestResolveSystemdInstallPathsUsesConfiguredRemoteMirrorPath(t *testing.T) {
	for _, tc := range []struct {
		name, driver, databaseURL string
	}{
		{name: "mysql", driver: "mysql", databaseURL: "mysql://db.example.test/zipcodes"},
		{name: "mssql", driver: "mssql", databaseURL: "sqlserver://db.example.test?database=zipcodes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
			cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
			cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
			cfg.Server.Database.Driver = tc.driver
			cfg.Server.Database.URL = tc.databaseURL
			cfg.Server.Database.Cache.Path = "/mnt/zipcodes/mirror/cache.db"

			got, err := resolveSystemdInstallPaths(*cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got.DatabaseDir != "/mnt/zipcodes/mirror" || got.DatabaseDirEnv != "" {
				t.Fatalf("%s configured mirror paths = (%q, %q), want configured directory without DATABASE_DIR", tc.name, got.DatabaseDir, got.DatabaseDirEnv)
			}
		})
	}
}

func TestResolveSystemdInstallPathsRequiresLocalMirrorForRemoteDatabase(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = "/etc/apimgr/zipcodes"
	cfg.Runtime.DataDir = "/var/lib/apimgr/zipcodes"
	cfg.Runtime.BackupDir = "/mnt/Backups/apimgr/zipcodes"
	cfg.Server.Database.URL = "libsql://db.example.test?authToken=hidden"

	got, err := resolveSystemdInstallPaths(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseDir == "" || got.DatabaseDirEnv != got.DatabaseDir {
		t.Fatalf("remote DB mirror paths = %q / %q, want one shared non-empty path", got.DatabaseDir, got.DatabaseDirEnv)
	}
}
