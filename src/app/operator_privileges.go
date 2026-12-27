package app

import (
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/paths"
)

func rootMaintenanceNeedsPrivilegeDrop(startedElevated bool, goos, command string, arguments ...string) bool {
	if !startedElevated || goos == "windows" {
		return false
	}
	parts := strings.Fields(strings.Join(arguments, " "))
	if command == "update" {
		if len(parts) == 0 {
			return false
		}
		switch parts[0] {
		case "yes":
			return false
		case "check", "branch", "rollback":
			return true
		default:
			return false
		}
	}
	switch command {
	case "mode":
		return validMaintenanceModeArgument(parts)
	case "email":
		return len(parts) == 1 && parts[0] == "test"
	case "security", "pgp", "secret":
		return len(parts) > 0 && parts[0] != "help" && parts[0] != "--help"
	case "setup", "token", "data", "compliance":
		return len(parts) == 0 || (parts[0] != "help" && parts[0] != "--help")
	case "tor", "scheduler", "backup", "restore":
		return true
	default:
		return false
	}
}

func prepareRootMaintenanceCommand(options config.RuntimeOptions) error {
	configDir := options.ConfigDir
	if configDir == "" {
		configDir = paths.GetConfigDir(paths.ProjectName)
	}
	dataDir := options.DataDir
	if dataDir == "" {
		dataDir = paths.GetDataDir(paths.ProjectName)
	}
	logsDir := options.LogsDir
	if logsDir == "" {
		logsDir = paths.GetLogsDir(paths.ProjectName)
	}
	cacheDir := options.CacheDir
	if cacheDir == "" {
		cacheDir = paths.GetCacheDir(paths.ProjectName)
	}
	backupDir := options.BackupDir
	if backupDir == "" {
		backupDir = ResolveBackupDir(dataDir)
	}
	for _, entry := range []struct {
		label     string
		directory *string
	}{
		{label: "config", directory: &configDir},
		{label: "data", directory: &dataDir},
		{label: "logs", directory: &logsDir},
		{label: "cache", directory: &cacheDir},
		{label: "backup", directory: &backupDir},
	} {
		resolved, err := paths.SafeDirPath(*entry.directory)
		if err != nil {
			return fmt.Errorf("resolve %s directory: %w", entry.label, err)
		}
		*entry.directory = resolved
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	if err := secureStartupPaths(configDir, dataDir); err != nil {
		return fmt.Errorf("secure startup paths: %w", err)
	}

	configPath := options.ConfigPath
	if configPath == "" {
		configPath = filepath.Join(configDir, "server.yml")
	}
	settings, err := config.LoadReadOnly(configPath)
	if err != nil {
		return fmt.Errorf("read merged configuration: %w", err)
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return fmt.Errorf("read secrets configuration: %w", err)
	}
	settings.Secrets = secrets
	databaseURL := strings.TrimSpace(settings.Server.Database.URL)
	if secrets.Server.Database.URL != "" {
		databaseURL = strings.TrimSpace(secrets.Server.Database.URL)
	}
	if databaseURL == "" {
		databaseURL = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	}
	databaseDir, err := maintenanceDatabaseDirectory(databaseURL, settings.Server.Database.Driver, dataDir)
	if err != nil {
		return err
	}
	if databaseDir == "" {
		databaseDir = paths.GetDatabaseDir(dataDir)
	}
	cachePath := ""
	driver := config.NormalizeDatabaseDriver(settings.Server.Database.Driver)
	if config.DatabaseDriverFromURL(databaseURL) != "" {
		driver = config.DatabaseDriverFromURL(databaseURL)
	}
	if driver == "libsql" {
		cachePath = strings.TrimSpace(settings.Server.Database.Cache.Path)
		cachePath = strings.ReplaceAll(cachePath, "${DATA_DIR}", dataDir)
		cachePath = strings.ReplaceAll(cachePath, "${data_dir}", dataDir)
		cachePath = os.ExpandEnv(cachePath)
		if cachePath == "" {
			cachePath = filepath.Join(databaseDir, "cache.db")
		}
		cachePath, err = filepath.Abs(cachePath)
		if err != nil {
			return fmt.Errorf("resolve database cache path: %w", err)
		}
		cachePath = filepath.Dir(cachePath)
	}
	optionalDirectories := []struct {
		path    string
		created bool
	}{{cacheDir, false}, {logsDir, false}, {backupDir, false}}
	for index := range optionalDirectories {
		directory := optionalDirectories[index].path
		if err := os.MkdirAll(directory, 0o755); err != nil {
			if directory == backupDir {
				fmt.Fprintf(os.Stderr, "WARN could not create backup directory %s: %v\n", directory, err)
				continue
			}
			fmt.Fprintf(os.Stderr, "WARN could not create optional directory %s: %v\n", directory, err)
			continue
		}
		optionalDirectories[index].created = true
	}
	for _, directory := range []string{databaseDir, cachePath} {
		if directory == "" {
			continue
		}
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return fmt.Errorf("create database or cache directory: %w", err)
		}
	}
	createPrivateStartupDirectories([]string{
		filepath.Join(dataDir, "assets"), filepath.Join(configDir, "ssl"), filepath.Join(configDir, "tor"), filepath.Join(configDir, "i2p"),
		filepath.Join(dataDir, "security"), filepath.Join(dataDir, "tor", "site"), filepath.Join(dataDir, "i2p", "site"),
	}, os.MkdirAll, func(format string, arguments ...any) { fmt.Fprintf(os.Stderr, format+"\n", arguments...) })

	account, err := user.Lookup(paths.ProjectName)
	if err != nil {
		return fmt.Errorf("look up service account: %w", err)
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return fmt.Errorf("parse service UID: %w", err)
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return fmt.Errorf("parse service GID: %w", err)
	}
	managed := []startupRepairPath{{path: configDir}, {path: dataDir}, {path: databaseDir}}
	if assetsDir, resolveErr := paths.ResolveAppFileTarget(filepath.Join(dataDir, "assets")); resolveErr == nil {
		managed = append(managed, startupRepairPath{path: assetsDir, private: true})
	} else {
		fmt.Fprintf(os.Stderr, "WARN could not resolve branding assets directory %s: %v\n", filepath.Join(dataDir, "assets"), resolveErr)
	}
	if optionalDirectories[0].created {
		managed = append(managed, startupRepairPath{path: cacheDir})
	}
	if cachePath != "" {
		managed = append(managed, startupRepairPath{path: cachePath})
	}
	if optionalDirectories[1].created {
		managed = append(managed, startupRepairPath{path: logsDir, rootModeOnly: true})
	}
	if optionalDirectories[2].created {
		managed = append(managed, startupRepairPath{path: backupDir, backupOnly: true})
	}
	if err := repairStartupPaths(managed, uid, gid, true); err != nil {
		return fmt.Errorf("repair startup paths: %w", err)
	}
	return dropServicePrivileges()
}

func maintenanceDatabaseDirectory(databaseURL, configuredDriver, dataDir string) (string, error) {
	driver := config.NormalizeDatabaseDriver(configuredDriver)
	if inferred := config.DatabaseDriverFromURL(databaseURL); inferred != "" {
		driver = inferred
	}
	if driver == "libsql" {
		return paths.GetDatabaseDir(dataDir), nil
	}
	if driver != "sqlite" {
		return "", fmt.Errorf("unsupported database driver %q", driver)
	}
	if databaseURL == "" || databaseURL == ":memory:" {
		return paths.GetDatabaseDir(dataDir), nil
	}
	localPath := databaseURL
	if strings.HasPrefix(strings.ToLower(localPath), "file:") {
		parsed, err := url.Parse(localPath)
		if err != nil || parsed.Path == "" {
			return "", fmt.Errorf("invalid SQLite file URL")
		}
		localPath = parsed.Path
	} else if parsed, err := url.Parse(localPath); err != nil || parsed.Scheme != "" {
		return "", fmt.Errorf("unsupported SQLite database URL")
	}
	absolute, err := filepath.Abs(localPath)
	if err != nil {
		return "", fmt.Errorf("resolve SQLite database path: %w", err)
	}
	return filepath.Dir(absolute), nil
}
