package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/cache"
	"github.com/apimgr/zipcodes/src/common/specversion"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
)

func resetDirectoryContents(path string, preserved ...string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("reset directory path is empty")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset directory: %w", err)
	}
	root := path
	if info.Mode()&os.ModeSymlink != 0 {
		root, err = filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("resolve reset directory link: %w", err)
		}
		info, err = os.Stat(root)
		if err != nil {
			return fmt.Errorf("inspect reset directory target: %w", err)
		}
	}
	if !info.IsDir() {
		return fmt.Errorf("reset path is not a directory")
	}
	kept := make(map[string]struct{}, len(preserved))
	for _, name := range preserved {
		clean := filepath.Clean(name)
		if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("invalid preserved reset path")
		}
		kept[clean] = struct{}{}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("read reset directory: %w", err)
	}
	for _, entry := range entries {
		if _, keep := kept[entry.Name()]; keep {
			continue
		}
		if err := removeResetEntry(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func removeResetEntry(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect reset entry: %w", err)
	}
	if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("read reset subdirectory: %w", err)
		}
		for _, entry := range entries {
			if err := removeResetEntry(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove reset entry: %w", err)
	}
	return nil
}

type startupResetResult struct {
	Config          *config.ServerConfig
	Started         bool
	Completed       bool
	AlreadyRunning  bool
	NodeVersion     string
	DatabaseVersion string
	DatabaseExists  bool
	FirstRun        bool
}

func runStartupAppReset(ctx context.Context, configPath, configDir, dataDir, logsDir, cacheDir, backupDir, pidFile string, systemMode bool) (startupResetResult, error) {
	result := startupResetResult{}
	lock, err := paths.AcquireInstanceLock(configDir)
	if errors.Is(err, paths.ErrAlreadyRunning) {
		result.AlreadyRunning = true
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("acquire instance lock before reset preflight: %w", err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			log.Printf("WARN could not release reset preflight instance lock: %v", err)
		}
	}()
	return runStartupAppResetWithLock(ctx, configPath, configDir, dataDir, logsDir, cacheDir, backupDir, pidFile, systemMode, lock)
}

func runStartupAppResetWithLock(ctx context.Context, configPath, configDir, dataDir, logsDir, cacheDir, backupDir, pidFile string, systemMode bool, lock *paths.InstanceLock) (startupResetResult, error) {
	result := startupResetResult{}
	if !specversion.ResetEnabled() {
		return result, nil
	}
	cfg, err := config.LoadAppResetReadOnly(configPath)
	if err != nil {
		return result, fmt.Errorf("read reset configuration without writing: %w", err)
	}
	result.Config = cfg
	if cfg.Secrets.Unavailable {
		return result, nil
	}
	if cfg.Server.PIDFile && !paths.IsContainer() {
		pidPath := ResolvePIDFilePath(pidFile, os.Getenv("PID_FILE"), paths.DefaultPIDFile("zipcodes", dataDir, systemMode))
		running, _, pidErr := paths.ExistingServerPIDReadOnly(pidPath)
		if pidErr != nil {
			return result, fmt.Errorf("check existing server process without changing its PID file: %w", pidErr)
		}
		if running {
			result.AlreadyRunning = true
			return result, nil
		}
	}
	result.NodeVersion = strings.TrimSpace(cfg.Server.SpecVersion)
	driver := resolveRuntimeDatabaseDriver(cfg.Server.Database.Driver, cfg.Server.Database.URL)
	databaseURL := strings.TrimSpace(cfg.Server.Database.URL)
	if driver == "sqlite" && databaseURL == "" {
		databaseURL = filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
	}
	originalSQLitePath := databaseURL
	if parsed, parseErr := url.Parse(databaseURL); parseErr == nil && strings.EqualFold(parsed.Scheme, "file") {
		originalSQLitePath = parsed.Path
	}
	if driver == "sqlite" && originalSQLitePath != "" {
		originalSQLitePath, err = filepath.Abs(originalSQLitePath)
		if err != nil {
			return result, fmt.Errorf("resolve configured SQLite link path: %w", err)
		}
	}
	probe := database.SpecVersionProbe{
		Driver: driver, URL: databaseURL, Token: cfg.Secrets.Server.Database.Token,
	}
	if driver == "sqlite" {
		resolvedURL, resolvedPath, resolveErr := resolveRuntimeSQLiteURL(databaseURL)
		if resolveErr != nil {
			return result, resolveErr
		}
		probe.URL = resolvedURL
		probe.SQLitePath = resolvedPath
	}
	if driver != "sqlite" {
		probe.TLS, err = databaseTLSOptions(cfg)
		if err != nil {
			return result, fmt.Errorf("resolve database TLS for reset preflight: %w", err)
		}
	}
	probeContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result.DatabaseVersion, result.DatabaseExists, err = database.ReadSpecVersion(probeContext, probe)
	if err != nil {
		return result, fmt.Errorf("read database reset state: %w", err)
	}
	cutoff := specversion.ResetThreshold(time.Now())
	priorData := appDataExists(dataDir)
	result.FirstRun = result.NodeVersion == "" && !result.DatabaseExists && !priorData
	databaseStale := result.DatabaseExists && !validSpecVersionAtLeast(result.DatabaseVersion, cutoff)
	nodeStale := result.NodeVersion != "" && !validSpecVersionAtLeast(result.NodeVersion, cutoff)
	if result.NodeVersion == "" && !result.DatabaseExists && priorData {
		nodeStale = true
	}
	if result.DatabaseExists && !validSpecVersionAtLeast(result.NodeVersion, cutoff) {
		nodeStale = true
	}
	if (databaseStale || nodeStale) && lock != nil && !lock.Exclusive() {
		upgraded, err := lock.TryUpgrade()
		if err != nil {
			return result, fmt.Errorf("acquire exclusive instance lock for reset: %w", err)
		}
		if !upgraded {
			result.AlreadyRunning = true
			return result, nil
		}
		result, err = runStartupAppResetWithLock(ctx, configPath, configDir, dataDir, logsDir, cacheDir, backupDir, pidFile, systemMode, lock)
		if err != nil {
			return result, err
		}
		if err := lock.Downgrade(); err != nil {
			return result, fmt.Errorf("downgrade instance lock after reset: %w", err)
		}
		return result, nil
	}
	if !databaseStale && !nodeStale {
		return result, nil
	}
	if result.DatabaseExists && result.NodeVersion == "" {
		nodeStale = true
	}
	recorded := fmt.Sprintf("node=%s database=%s", resetVersionLabel(result.NodeVersion), resetVersionLabel(result.DatabaseVersion))
	if databaseStale {
		cacheStore, cacheErr := cache.New(cfg.Server.Cache, cfg.Secrets.Server.Cache.URL, configDir)
		if cacheErr != nil {
			log.Printf("WARN application cache keys could not be cleared before reset: %v", cacheErr)
		} else {
			cacheContext, cacheCancel := context.WithTimeout(ctx, 10*time.Second)
			clearErr := cache.ResetApplicationKeys(cacheContext, cacheStore)
			closeErr := cacheStore.Close()
			cacheCancel()
			if clearErr != nil || closeErr != nil {
				log.Printf("WARN application cache keys could not be cleared before reset: %v", errors.Join(clearErr, closeErr))
			}
		}
		resetContext, resetCancel := context.WithTimeout(ctx, 5*time.Minute)
		resetErr := database.ResetApplicationTables(resetContext, probe)
		resetCancel()
		if resetErr != nil {
			return result, fmt.Errorf("reset stale application database: %w", resetErr)
		}
		result.Started = true
	}
	if nodeStale {
		result.Started = true
		if err := config.ResetFilesForAppReset(configPath); err != nil {
			return result, err
		}
		logDir := ResolveDirectoryPath(logsDir, os.Getenv("LOG_DIR"), cfg.Server.Logs.Dir, paths.GetLogsDir("zipcodes"))
		resolvedCacheDir := ResolveDirectoryPath(cacheDir, os.Getenv("CACHE_DIR"), cfg.Runtime.CacheDir, paths.GetCacheDir("zipcodes"))
		resolvedBackupDir := strings.TrimSpace(backupDir)
		if resolvedBackupDir == "" {
			resolvedBackupDir = strings.TrimSpace(os.Getenv("BACKUP_DIR"))
		}
		if resolvedBackupDir == "" {
			resolvedBackupDir = strings.TrimSpace(cfg.Backup.Dir)
		}
		if resolvedBackupDir == "" {
			resolvedBackupDir = ResolveBackupDir(dataDir)
		}
		if driver == "sqlite" && databaseStale && resetPathOwned(filepath.Dir(originalSQLitePath), paths.GetDatabaseDir(dataDir), configDir, dataDir) {
			if err := removeLinkedSQLiteFiles(originalSQLitePath); err != nil {
				return result, err
			}
		}
		if err := wipeStartupResetDirectories(configDir, dataDir, logDir, resolvedCacheDir, resolvedBackupDir, driver == "sqlite" && !databaseStale); err != nil {
			return result, err
		}
		if err := config.RemoveResetSpecVersion(configPath); err != nil {
			return result, err
		}
	}
	result.Completed = true
	log.Printf("WARN application reset completed: recorded %s, required %s; operator configuration must be set again", recorded, cutoff)
	return result, nil
}

func appDataExists(dataDir string) bool {
	entries, err := os.ReadDir(dataDir)
	return err == nil && len(entries) > 0
}

func removeLinkedSQLiteFiles(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect linked SQLite database path: %w", err)
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve linked SQLite database path: %w", err)
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("inspect linked SQLite database target: %w", err)
	}
	if !targetInfo.Mode().IsRegular() {
		return fmt.Errorf("linked SQLite database target is not a regular file")
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm", ""} {
		if err := removeResetEntry(target + suffix); err != nil {
			return fmt.Errorf("remove linked SQLite database component: %w", err)
		}
	}
	return nil
}

func resetVersionLabel(value string) string {
	if strings.TrimSpace(value) == "" {
		return "missing"
	}
	return value
}

func wipeStartupResetDirectories(configDir, dataDir, logsDir, cacheDir, backupDir string, preserveSQLite bool) error {
	type target struct {
		path  string
		keep  map[string]struct{}
		owned map[string]struct{}
	}
	targets := make(map[string]target)
	add := func(path string, owned []string, preserve ...string) {
		path = filepath.Clean(path)
		if path == "." || path == "" {
			return
		}
		entry, ok := targets[path]
		if !ok {
			entry = target{path: path, keep: make(map[string]struct{}), owned: make(map[string]struct{})}
		}
		for _, name := range owned {
			entry.owned[name] = struct{}{}
		}
		for _, name := range preserve {
			entry.keep[name] = struct{}{}
		}
		targets[path] = entry
	}
	add(configDir, []string{"server.d", "yaml.d", "security", "update", "server.yml.bak", "secrets.yml.bak", "secrets.yml.new"}, "server.yml", "secrets.yml", "instance.lock", "ssl", "tor", "i2p")
	dataOwned := []string{"assets", "backup", "security", "update", "cli", "web", "maintenance-state.json"}
	dataPreserved := []string{"tor", "i2p"}
	if preserveSQLite {
		dataPreserved = append(dataPreserved, "db")
	} else {
		dataOwned = append(dataOwned, "db")
	}
	add(dataDir, dataOwned, dataPreserved...)
	defaultCache := paths.GetCacheDir("zipcodes")
	if resetPathOwned(cacheDir, defaultCache, configDir, dataDir) {
		add(cacheDir, nil)
	} else if strings.TrimSpace(cacheDir) != "" {
		log.Printf("WARN app reset left externally configured cache directory untouched: %s", cacheDir)
	}
	defaultLogs := paths.GetLogsDir("zipcodes")
	if resetPathOwned(logsDir, defaultLogs, configDir, dataDir) {
		add(logsDir, nil, "audit.log", "audit.log.anchor", "audit")
	} else if strings.TrimSpace(logsDir) != "" {
		log.Printf("WARN app reset left externally configured log directory untouched: %s", logsDir)
	}
	defaultBackup := ResolveBackupDir(dataDir)
	if resetPathOwned(backupDir, defaultBackup, configDir, dataDir) {
		add(backupDir, nil)
	} else if strings.TrimSpace(backupDir) != "" {
		log.Printf("WARN app reset left externally configured backup directory untouched: %s", backupDir)
	}
	ordered := []string{filepath.Clean(configDir), filepath.Clean(dataDir), filepath.Clean(logsDir), filepath.Clean(cacheDir), filepath.Clean(backupDir)}
	seen := make(map[string]struct{}, len(ordered))
	for _, path := range ordered {
		entry, ok := targets[path]
		if !ok {
			continue
		}
		if _, exists := seen[path]; exists {
			continue
		}
		seen[path] = struct{}{}
		preserve := make([]string, 0, len(entry.keep))
		for name := range entry.keep {
			preserve = append(preserve, name)
		}
		if err := resetAppOwnedDirectory(entry.path, entry.owned, preserve...); err != nil {
			return fmt.Errorf("wipe reset directory %s: %w", entry.path, err)
		}
	}
	return nil
}

func resetAppOwnedDirectory(path string, owned map[string]struct{}, preserved ...string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode()&os.ModeSymlink == 0 {
		return resetDirectoryContents(path, preserved...)
	}
	if err != nil {
		return fmt.Errorf("inspect linked reset directory: %w", err)
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve linked reset directory: %w", err)
	}
	info, err = os.Stat(root)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("linked reset path is not a directory")
	}
	kept := make(map[string]struct{}, len(preserved))
	for _, name := range preserved {
		kept[name] = struct{}{}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("read linked reset directory: %w", err)
	}
	var untouched []string
	for _, entry := range entries {
		if _, preserve := kept[entry.Name()]; preserve {
			continue
		}
		if _, appOwned := owned[entry.Name()]; !appOwned {
			untouched = append(untouched, entry.Name())
			continue
		}
		if err := removeResetEntry(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	if len(untouched) != 0 {
		log.Printf("WARN app reset preserved entries in linked directory %s: %s", path, strings.Join(untouched, ", "))
	}
	return nil
}

func resetPathOwned(path, defaultPath string, configDir, dataDir string) bool {
	path = filepath.Clean(path)
	if path == "." || path == "" {
		return false
	}
	for _, candidate := range []string{defaultPath, configDir, dataDir} {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		absolutePath, pathErr := filepath.Abs(path)
		absoluteCandidate, candidateErr := filepath.Abs(candidate)
		if pathErr == nil && candidateErr == nil && (absolutePath == absoluteCandidate || pathWithin(absolutePath, absoluteCandidate)) {
			return true
		}
	}
	return false
}
