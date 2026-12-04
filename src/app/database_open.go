package app

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
)

var remoteDatabaseCacheWarning sync.Once

func openMaintenanceDatabase(cfg *config.ServerConfig, dataDir string) (*database.DB, string, error) {
	driver := config.NormalizeDatabaseDriver(cfg.Server.Database.Driver)
	databaseURL := strings.TrimSpace(cfg.Server.Database.URL)
	if strings.HasPrefix(strings.ToLower(databaseURL), "libsql://") || strings.HasPrefix(strings.ToLower(databaseURL), "https://") || strings.HasPrefix(strings.ToLower(databaseURL), "http://") {
		driver = "libsql"
	}
	if databaseURL == "" && driver == "sqlite" {
		databaseURL = filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
	}
	maxLifetime, err := time.ParseDuration(cfg.Server.Database.Pool.MaxLifetime)
	if err != nil || maxLifetime <= 0 {
		maxLifetime = 5 * time.Minute
	}
	maxIdleTime, err := time.ParseDuration(cfg.Server.Database.Pool.MaxIdleTime)
	if err != nil || maxIdleTime <= 0 {
		maxIdleTime = time.Minute
	}
	if driver == "libsql" {
		if databaseURL == "" {
			return nil, "", fmt.Errorf("remote database URL is required")
		}
		localPath := filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
		if localPath != ":memory:" {
			localPath, err = filepath.Abs(localPath)
			if err != nil {
				return nil, "", fmt.Errorf("resolve local database path: %w", err)
			}
		}
		db, err := database.InitializeRemote(databaseURL, cfg.Secrets.Server.Database.Token, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime)
		if err == nil {
			configureOptionalRemoteDatabaseCache(db, cfg, dataDir)
		}
		if err == nil && db.CachePath() != "" {
			localPath = db.CachePath()
		}
		return db, localPath, err
	}
	if driver != "sqlite" {
		return nil, "", fmt.Errorf("unsupported database driver %q", driver)
	}
	localPath := databaseURL
	if strings.HasPrefix(strings.ToLower(databaseURL), "file:") {
		parsed, parseErr := url.Parse(databaseURL)
		if parseErr != nil || parsed.Path == "" {
			return nil, "", fmt.Errorf("invalid SQLite file URL %q", databaseURL)
		}
		localPath = parsed.Path
	}
	if databaseURL != ":memory:" {
		localPath, err = filepath.Abs(localPath)
		if err != nil {
			return nil, "", fmt.Errorf("resolve database path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(localPath), 0o700); err != nil {
			return nil, "", fmt.Errorf("create database directory: %w", err)
		}
		if !strings.HasPrefix(strings.ToLower(databaseURL), "file:") {
			databaseURL = localPath
		}
	}
	db, err := database.InitializeWithPool(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime)
	if databaseURL == ":memory:" {
		localPath = databaseURL
	}
	return db, localPath, err
}

func configureOptionalRemoteDatabaseCache(db *database.DB, cfg *config.ServerConfig, dataDir string) {
	err := configureRemoteDatabaseCache(db, cfg, dataDir)
	warnOptionalFeatureOnce(&remoteDatabaseCacheWarning, err, func(err error) {
		log.Printf("WARN optional remote SQLite cache disabled for this run: %v", err)
	})
}

func warnOptionalFeatureOnce(once *sync.Once, err error, warn func(error)) {
	if err != nil {
		once.Do(func() { warn(err) })
	}
}

func configureRemoteDatabaseCache(db *database.DB, cfg *config.ServerConfig, dataDir string) error {
	cacheConfig := cfg.Server.Database.Cache
	if !cacheConfig.Enabled {
		return nil
	}
	cachePath := strings.TrimSpace(cacheConfig.Path)
	if cachePath == "" {
		cachePath = filepath.Join(paths.GetDatabaseDir(dataDir), "cache.db")
	} else {
		cachePath = strings.ReplaceAll(cachePath, "${DATA_DIR}", dataDir)
		cachePath = strings.ReplaceAll(cachePath, "${data_dir}", dataDir)
		cachePath = os.ExpandEnv(cachePath)
	}
	cachePath, err := filepath.Abs(cachePath)
	if err != nil {
		return fmt.Errorf("resolve database cache path: %w", err)
	}
	syncInterval, err := time.ParseDuration(cacheConfig.SyncInterval)
	if err != nil || syncInterval <= 0 {
		return fmt.Errorf("invalid server.database.cache.sync_interval %q", cacheConfig.SyncInterval)
	}
	maxAge, err := time.ParseDuration(cacheConfig.MaxAge)
	if err != nil || maxAge <= 0 {
		return fmt.Errorf("invalid server.database.cache.max_age %q", cacheConfig.MaxAge)
	}
	maxLifetime, err := time.ParseDuration(cfg.Server.Database.Pool.MaxLifetime)
	if err != nil || maxLifetime <= 0 {
		maxLifetime = 5 * time.Minute
	}
	maxIdleTime, err := time.ParseDuration(cfg.Server.Database.Pool.MaxIdleTime)
	if err != nil || maxIdleTime <= 0 {
		maxIdleTime = time.Minute
	}
	pool := cfg.Server.Database.Pool
	return db.ConfigureSQLiteCache(cachePath, syncInterval, maxAge, cacheConfig.OfflineMode, pool.MaxOpen, pool.MaxIdle, maxLifetime, maxIdleTime)
}
