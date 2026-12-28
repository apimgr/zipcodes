package app

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/svcmgr"
)

func resolveSystemdInstallPaths(cfg config.ServerConfig) (svcmgr.SystemdInstallPaths, error) {
	configDir := cfg.Runtime.ConfigDir
	if configDir == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	configDir, err := systemdAbsolutePath(configDir)
	if err != nil {
		return svcmgr.SystemdInstallPaths{}, fmt.Errorf("resolve config directory: %w", err)
	}
	dataDir, err := resolveServiceDataDir(cfg)
	if err != nil {
		return svcmgr.SystemdInstallPaths{}, err
	}
	databaseDir, databaseDirEnv, err := systemdDatabaseDirectory(cfg, dataDir)
	if err != nil {
		return svcmgr.SystemdInstallPaths{}, err
	}
	backupDir := strings.TrimSpace(cfg.Runtime.BackupDir)
	if backupDir == "" {
		backupDir = strings.TrimSpace(os.Getenv("BACKUP_DIR"))
	}
	if backupDir == "" {
		backupDir = ResolveBackupDir(dataDir)
	}
	backupDir, err = systemdAbsolutePath(backupDir)
	if err != nil {
		return svcmgr.SystemdInstallPaths{}, fmt.Errorf("resolve backup directory: %w", err)
	}
	return svcmgr.SystemdInstallPaths{
		ConfigDir: configDir, DataDir: dataDir, DatabaseDir: databaseDir,
		BackupDir: backupDir, DatabaseDirEnv: databaseDirEnv,
	}, nil
}

func resolveServiceDataDir(cfg config.ServerConfig) (string, error) {
	dataDir := strings.TrimSpace(cfg.Runtime.DataDir)
	if dataDir == "" {
		dataDir = paths.GetDataDir("zipcodes")
	}
	resolved, err := systemdAbsolutePath(dataDir)
	if err != nil {
		return "", fmt.Errorf("resolve data directory: %w", err)
	}
	return resolved, nil
}

func systemdDatabaseDirectory(cfg config.ServerConfig, dataDir string) (string, string, error) {
	databaseURL := strings.TrimSpace(cfg.Server.Database.URL)
	driver := config.NormalizeDatabaseDriver(cfg.Server.Database.Driver)
	if inferred := config.DatabaseDriverFromURL(databaseURL); inferred != "" {
		driver = inferred
	}
	if databaseURL == "" {
		if driver != "sqlite" {
			return "", "", fmt.Errorf("systemd cannot resolve a local database path for driver %q without db.url", driver)
		}
		directory := paths.GetDatabaseDir(dataDir)
		directory, err := systemdAbsolutePath(directory)
		if err != nil {
			return "", "", fmt.Errorf("resolve database directory: %w", err)
		}
		return directory, directory, nil
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", "", fmt.Errorf("parse db.url for systemd: invalid URL")
	}
	if driver == "libsql" || driver == "postgres" || driver == "mysql" || driver == "sqlserver" {
		if !validSystemdRemoteDatabaseURL(driver, parsed.Scheme) {
			return "", "", fmt.Errorf("systemd cannot resolve local storage for db.url scheme %q", parsed.Scheme)
		}
		cache := cfg.Server.Database.Cache
		cachePath := strings.TrimSpace(cache.Path)
		if cachePath == "" {
			directory := filepath.Join(dataDir, "db")
			directory, err = systemdAbsolutePath(directory)
			if err != nil {
				return "", "", fmt.Errorf("resolve remote database cache directory: %w", err)
			}
			return directory, directory, nil
		}
		cachePath = strings.ReplaceAll(cachePath, "${DATA_DIR}", dataDir)
		cachePath = strings.ReplaceAll(cachePath, "${data_dir}", dataDir)
		if strings.Contains(cachePath, "$") {
			return "", "", fmt.Errorf("systemd cannot resolve environment variables in db.cache.path except DATA_DIR")
		}
		cachePath, err = systemdAbsolutePath(cachePath)
		if err != nil {
			return "", "", fmt.Errorf("resolve remote database cache path: %w", err)
		}
		return filepath.Dir(cachePath), "", nil
	}
	if driver != "sqlite" {
		return "", "", fmt.Errorf("systemd cannot resolve a local database path for driver %q", driver)
	}
	var databasePath string
	switch parsed.Scheme {
	case "":
		databasePath = databaseURL
	case "file":
		databasePath = parsed.Path
		if databasePath == "" {
			return "", "", fmt.Errorf("systemd cannot resolve an empty SQLite file URL path")
		}
	default:
		return "", "", fmt.Errorf("systemd cannot resolve db.url scheme %q as a SQLite path", parsed.Scheme)
	}
	if databasePath == ":memory:" {
		return "", "", nil
	}
	databasePath, err = systemdAbsolutePath(databasePath)
	if err != nil {
		return "", "", fmt.Errorf("resolve SQLite database path: %w", err)
	}
	return filepath.Dir(databasePath), "", nil
}

func validSystemdRemoteDatabaseURL(driver, scheme string) bool {
	switch driver {
	case "libsql":
		return scheme == "libsql" || scheme == "https" || scheme == "http"
	case "postgres":
		return scheme == "" || scheme == "postgres" || scheme == "postgresql"
	case "mysql":
		return scheme == "mysql" || scheme == "mariadb"
	case "sqlserver":
		return scheme == "" || scheme == "sqlserver" || scheme == "mssql"
	default:
		return false
	}
}

func systemdAbsolutePath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("path is empty")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(string(filepath.Separator), path)
	}
	return paths.ResolveAppFileTarget(filepath.Clean(path))
}
