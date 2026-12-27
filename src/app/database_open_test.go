package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestDatabaseTLSOptionsResolveFilesInsideConfigSSLDirectory(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ca.pem", "client.pem", "client-key.pem"} {
		if err := os.WriteFile(filepath.Join(sslDir, name), []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = configDir
	cfg.Server.Database.SSLMode = "verify-full"
	cfg.Server.Database.SSLCA = "ca.pem"
	cfg.Server.Database.SSLCert = "client.pem"
	cfg.Server.Database.SSLKey = "client-key.pem"
	options, err := databaseTLSOptions(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if options.Mode != "verify-full" || options.CAFile != filepath.Join(sslDir, "ca.pem") || options.CertFile != filepath.Join(sslDir, "client.pem") || options.KeyFile != filepath.Join(sslDir, "client-key.pem") {
		t.Fatalf("resolved database TLS options = %#v", options)
	}
	cfg.Server.Database.SSLCA = "../outside.pem"
	if _, err := databaseTLSOptions(cfg); err == nil {
		t.Fatal("database TLS file traversal was accepted")
	}
}

func TestDatabaseTLSOptionsReadsLinkedSSLDirectoryAndFileTargets(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	sslTarget := filepath.Join(root, "external-ssl")
	fileTarget := filepath.Join(root, "external-certificate.pem")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sslTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileTarget, []byte("certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	sslLink := filepath.Join(configDir, "ssl")
	if err := os.Symlink(sslTarget, sslLink); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	certificateLink := filepath.Join(sslTarget, "ca.pem")
	if err := os.Symlink(fileTarget, certificateLink); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Runtime.ConfigDir = configDir
	cfg.Server.Database.SSLMode = "verify-full"
	cfg.Server.Database.SSLCA = "ca.pem"
	options, err := databaseTLSOptions(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if options.CAFile != fileTarget {
		t.Fatalf("resolved database TLS CA = %q, want %q", options.CAFile, fileTarget)
	}
	for _, link := range []string{sslLink, certificateLink} {
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("database TLS resolution changed symlink %s: info=%v error=%v", link, info, err)
		}
	}
}

func TestRemoteDatabaseCacheFailureClosesDatabase(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("00", 32)
	db, err := database.InitializeWithPool(":memory:", 2, 1, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := requireRemoteDatabaseCache(db, cfg, t.TempDir()); err == nil || !strings.Contains(err.Error(), "remote database") {
		t.Fatalf("required mirror setup error = %v, want remote database rejection", err)
	}
	if _, err := db.SearchByZipCode(90210); err == nil {
		t.Fatal("database remained usable after required mirror setup failed")
	}
}

func TestOpenMaintenanceDatabaseUsesSQLiteSymlinkTarget(t *testing.T) {
	root := t.TempDir()
	targetDir := filepath.Join(root, "external")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(targetDir, "server.db")
	link := filepath.Join(root, "data", "db", "server.db")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Database.URL = link
	db, resolved, err := openMaintenanceDatabase(cfg, filepath.Join(root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if resolved != target {
		t.Fatalf("maintenance database path = %q, want resolved target %q", resolved, target)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("database link was replaced: info=%v error=%v", info, err)
	}
	if info, err := os.Stat(target); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("database target was not created: info=%v error=%v", info, err)
	}
}

func TestOpenMaintenanceDatabaseResolvesSQLiteFileURL(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "real", "server.db")
	link := filepath.Join(root, "link.db")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Database.URL = "file:" + link + "?mode=rwc"
	db, resolved, err := openMaintenanceDatabase(cfg, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if resolved != target {
		t.Fatalf("maintenance database path = %q, want %q", resolved, target)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("SQLite URL did not create resolved target: %v", err)
	}
}

func TestMySQLStartupConfiguresSQLiteMirror(t *testing.T) {
	databaseURL := os.Getenv("MYSQL_TEST_URL")
	if databaseURL == "" {
		t.Skip("MYSQL_TEST_URL is not configured")
	}
	seed, err := database.InitializeMySQL(databaseURL, 4, 2, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.SetAppSecret("mysql-mirror-integration", "synced-secret"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Database.Driver = "mysql"
	cfg.Server.Database.URL = databaseURL
	cfg.Server.Database.SSLMode = "require"
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("01", 32)
	db, err := initializeMySQLDatabaseWithMirror(databaseURL, cfg, t.TempDir(), time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close MySQL database: %v", err)
		}
	}()
	if db.CachePath() == "" {
		t.Fatal("MySQL startup did not configure its required local SQLite mirror")
	}
	if db.IsDegraded() {
		t.Fatal("reachable MySQL startup entered degraded mode")
	}
	if value, found, err := db.GetAppSecret("mysql-mirror-integration"); err != nil || !found || value != "synced-secret" {
		t.Fatalf("MySQL mirrored secret = %q, found=%t error=%v", value, found, err)
	}
}

func TestMSSQLStartupConfiguresSQLiteMirror(t *testing.T) {
	databaseURL := os.Getenv("MSSQL_TEST_URL")
	if databaseURL == "" {
		t.Skip("MSSQL_TEST_URL is not configured")
	}
	seed, err := database.InitializeMSSQL(databaseURL, 4, 2, time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.SetAppSecret("mssql-mirror-integration", "synced-secret"); err != nil {
		_ = seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Database.Driver = "sqlserver"
	cfg.Server.Database.URL = databaseURL
	cfg.Server.Database.SSLMode = "require"
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("02", 32)
	db, err := initializeMSSQLDatabaseWithMirror(databaseURL, cfg, t.TempDir(), time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close SQL Server database: %v", err)
		}
	}()
	if db.CachePath() == "" || db.IsDegraded() {
		t.Fatalf("SQL Server startup mirror state: cache path=%q degraded=%v", db.CachePath(), db.IsDegraded())
	}
	if value, found, err := db.GetAppSecret("mssql-mirror-integration"); err != nil || !found || value != "synced-secret" {
		t.Fatalf("SQL Server mirrored secret = %q, found=%t error=%v", value, found, err)
	}
}

func TestRemoteStartupKeepsMaintenancePathWithoutSynchronizedMirror(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Secrets.Server.Database.Token = "test-token"
	cfg.Secrets.Server.Security.EncryptionKey = strings.Repeat("00", 32)
	cfg.Server.Database.Pool.MaxOpen = 2
	cfg.Server.Database.Pool.MaxIdle = 1
	_, err := initializeRemoteDatabaseWithMirror("http://127.0.0.1:1", cfg, t.TempDir(), time.Minute, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "no usable synchronized local mirror") {
		t.Fatalf("remote startup without a prior mirror error = %v, want maintenance-path error", err)
	}
}
