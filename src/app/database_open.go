package app

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
)

func openMaintenanceDatabase(cfg *config.ServerConfig, dataDir string) (*database.DB, string, error) {
	driver := config.NormalizeDatabaseDriver(cfg.Server.Database.Driver)
	databaseURL := strings.TrimSpace(cfg.Server.Database.URL)
	if inferred := config.DatabaseDriverFromURL(databaseURL); inferred != "" {
		driver = inferred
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
		db, err := initializeRemoteDatabaseWithMirror(databaseURL, cfg, dataDir, maxLifetime, maxIdleTime)
		if err == nil && db.CachePath() != "" {
			localPath = db.CachePath()
		}
		return db, localPath, err
	}
	if driver == "postgres" {
		if databaseURL == "" {
			return nil, "", fmt.Errorf("PostgreSQL database URL is required")
		}
		localPath := filepath.Join(paths.GetDatabaseDir(dataDir), "cache.db")
		db, err := initializePostgresDatabaseWithMirror(databaseURL, cfg, dataDir, maxLifetime, maxIdleTime)
		return db, localPath, err
	}
	if driver == "mysql" {
		if databaseURL == "" {
			return nil, "", fmt.Errorf("MySQL database URL is required")
		}
		localPath := filepath.Join(paths.GetDatabaseDir(dataDir), "cache.db")
		db, err := initializeMySQLDatabaseWithMirror(databaseURL, cfg, dataDir, maxLifetime, maxIdleTime)
		return db, localPath, err
	}
	if driver == "sqlserver" {
		if databaseURL == "" {
			return nil, "", fmt.Errorf("SQL Server database URL is required")
		}
		localPath := filepath.Join(paths.GetDatabaseDir(dataDir), "cache.db")
		db, err := initializeMSSQLDatabaseWithMirror(databaseURL, cfg, dataDir, maxLifetime, maxIdleTime)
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
		localPath, err = paths.ResolveAppFileTarget(localPath)
		if err != nil {
			return nil, "", fmt.Errorf("resolve SQLite database target %s: %w", localPath, err)
		}
		if err := os.MkdirAll(filepath.Dir(localPath), 0o700); err != nil {
			return nil, "", fmt.Errorf("create database directory: %w", err)
		}
		if !strings.HasPrefix(strings.ToLower(databaseURL), "file:") {
			databaseURL = localPath
		} else {
			parsed, parseErr := url.Parse(databaseURL)
			if parseErr != nil {
				return nil, "", fmt.Errorf("invalid SQLite file URL: %w", parseErr)
			}
			parsed.Path = localPath
			parsed.RawPath = ""
			databaseURL = parsed.String()
		}
	}
	db, err := database.InitializeWithPool(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime)
	if databaseURL == ":memory:" {
		localPath = databaseURL
	}
	return db, localPath, err
}

func initializeMSSQLDatabaseWithMirror(databaseURL string, cfg *config.ServerConfig, dataDir string, maxLifetime, maxIdleTime time.Duration, templateReset ...bool) (*database.DB, error) {
	tlsOptions, err := databaseTLSOptions(cfg)
	if err != nil {
		return nil, err
	}
	db, err := database.InitializeMSSQLWithTLS(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, tlsOptions, resetRequested(templateReset))
	if err == nil {
		if err := requireRemoteDatabaseCache(db, cfg, dataDir, templateReset...); err != nil {
			return nil, fmt.Errorf("configure required local SQLite mirror: %w", err)
		}
		return db, nil
	}
	if !database.IsConnectionError(err) {
		return nil, err
	}
	candidate, candidateErr := database.OpenMSSQLMirrorCandidateWithTLS(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, tlsOptions)
	if candidateErr == nil {
		candidateErr = configureRemoteDatabaseCache(candidate, cfg, dataDir, templateReset...)
	}
	if candidateErr == nil && candidate.IsDegraded() {
		return candidate, nil
	}
	if candidate != nil {
		_ = candidate.Close()
	}
	if candidateErr != nil {
		return nil, fmt.Errorf("SQL Server is unreachable; no usable synchronized local mirror: %w", candidateErr)
	}
	return nil, err
}

func initializeMySQLDatabaseWithMirror(databaseURL string, cfg *config.ServerConfig, dataDir string, maxLifetime, maxIdleTime time.Duration, templateReset ...bool) (*database.DB, error) {
	tlsOptions, err := databaseTLSOptions(cfg)
	if err != nil {
		return nil, err
	}
	db, err := database.InitializeMySQLWithTLS(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, tlsOptions, resetRequested(templateReset))
	if err == nil {
		if err := requireRemoteDatabaseCache(db, cfg, dataDir, templateReset...); err != nil {
			return nil, fmt.Errorf("configure required local SQLite mirror: %w", err)
		}
		return db, nil
	}
	if !database.IsConnectionError(err) {
		return nil, err
	}
	candidate, candidateErr := database.OpenMySQLMirrorCandidateWithTLS(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, tlsOptions)
	if candidateErr == nil {
		candidateErr = configureRemoteDatabaseCache(candidate, cfg, dataDir, templateReset...)
	}
	if candidateErr == nil && candidate.IsDegraded() {
		return candidate, nil
	}
	if candidate != nil {
		_ = candidate.Close()
	}
	if candidateErr != nil {
		return nil, fmt.Errorf("MySQL is unreachable; no usable synchronized local mirror: %w", candidateErr)
	}
	return nil, err
}

func initializePostgresDatabaseWithMirror(databaseURL string, cfg *config.ServerConfig, dataDir string, maxLifetime, maxIdleTime time.Duration, templateReset ...bool) (*database.DB, error) {
	tlsOptions, err := databaseTLSOptions(cfg)
	if err != nil {
		return nil, err
	}
	db, err := database.InitializePostgresWithTLS(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, tlsOptions, resetRequested(templateReset))
	if err == nil {
		if err := requireRemoteDatabaseCache(db, cfg, dataDir, templateReset...); err != nil {
			return nil, fmt.Errorf("configure required local SQLite mirror: %w", err)
		}
		return db, nil
	}

	if !database.IsConnectionError(err) {
		return nil, err
	}
	candidate, candidateErr := database.OpenPostgresMirrorCandidateWithTLS(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, tlsOptions)
	if candidateErr == nil {
		candidateErr = configureRemoteDatabaseCache(candidate, cfg, dataDir, templateReset...)
	}
	if candidateErr == nil && candidate.IsDegraded() {
		return candidate, nil
	}
	if candidate != nil {
		_ = candidate.Close()
	}
	if candidateErr != nil {
		return nil, fmt.Errorf("PostgreSQL is unreachable; no usable synchronized local mirror: %w", candidateErr)
	}
	return nil, err
}

func databaseTLSOptions(cfg *config.ServerConfig) (database.RemoteTLSOptions, error) {
	configured := cfg.Server.Database
	options := database.RemoteTLSOptions{Mode: configured.SSLMode}
	if configured.SSLCA == "" && configured.SSLCert == "" && configured.SSLKey == "" {
		return options, nil
	}
	if strings.TrimSpace(cfg.Runtime.ConfigDir) == "" {
		return database.RemoteTLSOptions{}, fmt.Errorf("database TLS files require a configuration directory")
	}
	sslDir := filepath.Join(cfg.Runtime.ConfigDir, "ssl")
	root, err := paths.ResolveAppFileTarget(sslDir)
	if err != nil {
		return database.RemoteTLSOptions{}, fmt.Errorf("resolve database TLS directory: %w", err)
	}
	if filepath.Clean(sslDir) != filepath.Clean(root) {
		log.Printf("INFO: resolved app path %s -> %s", sslDir, root)
	}
	resolve := func(name string) (string, error) {
		if name == "" {
			return "", nil
		}
		candidate, err := paths.SafeFilePath(root, name)
		if err != nil {
			return "", fmt.Errorf("invalid database TLS file name")
		}
		resolved, err := paths.ResolveAppFileTarget(candidate)
		if err != nil {
			return "", fmt.Errorf("resolve database TLS file")
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("database TLS path must target a regular file")
		}
		if filepath.Clean(candidate) != filepath.Clean(resolved) {
			log.Printf("INFO: resolved app path %s -> %s", candidate, resolved)
		}
		return resolved, nil
	}
	options.CAFile, err = resolve(configured.SSLCA)
	if err != nil {
		return database.RemoteTLSOptions{}, err
	}
	options.CertFile, err = resolve(configured.SSLCert)
	if err != nil {
		return database.RemoteTLSOptions{}, err
	}
	options.KeyFile, err = resolve(configured.SSLKey)
	if err != nil {
		return database.RemoteTLSOptions{}, err
	}
	return options, nil
}

func initializeRemoteDatabaseWithMirror(databaseURL string, cfg *config.ServerConfig, dataDir string, maxLifetime, maxIdleTime time.Duration, templateReset ...bool) (*database.DB, error) {
	db, err := database.InitializeRemote(databaseURL, cfg.Secrets.Server.Database.Token, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, resetRequested(templateReset))
	if err == nil {
		if err := requireRemoteDatabaseCache(db, cfg, dataDir, templateReset...); err != nil {
			return nil, fmt.Errorf("configure required local SQLite mirror: %w", err)
		}
		return db, nil
	}
	if !database.IsConnectionError(err) {
		return nil, err
	}
	remoteErr := err
	candidate, candidateErr := database.OpenRemoteMirrorCandidate(databaseURL, cfg.Secrets.Server.Database.Token, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime)
	if candidateErr != nil {
		return nil, fmt.Errorf("%w; no usable synchronized local mirror: %v", remoteErr, candidateErr)
	}
	candidateErr = configureRemoteDatabaseCache(candidate, cfg, dataDir, templateReset...)
	if candidateErr == nil && candidate.IsDegraded() {
		return candidate, nil
	}
	_ = candidate.Close()
	if candidateErr != nil {
		return nil, fmt.Errorf("%w; no usable synchronized local mirror: %v", remoteErr, candidateErr)
	}
	return nil, remoteErr
}
func requireRemoteDatabaseCache(db *database.DB, cfg *config.ServerConfig, dataDir string, templateReset ...bool) error {
	if err := configureRemoteDatabaseCache(db, cfg, dataDir, templateReset...); err != nil {
		if db != nil {
			if closeErr := db.Close(); closeErr != nil {
				return errors.Join(err, fmt.Errorf("close remote database without required mirror: %w", closeErr))
			}
		}
		return err
	}
	return nil
}

func resetRequested(value []bool) bool {
	return len(value) > 0 && value[0]
}

func configureRemoteDatabaseCache(db *database.DB, cfg *config.ServerConfig, dataDir string, templateReset ...bool) error {
	cacheConfig := cfg.Server.Database.Cache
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
		return fmt.Errorf("invalid db.cache.sync_interval %q", cacheConfig.SyncInterval)
	}
	maxAge, err := time.ParseDuration(cacheConfig.MaxAge)
	if err != nil || maxAge <= 0 {
		return fmt.Errorf("invalid db.cache.max_age %q", cacheConfig.MaxAge)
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
	encryptionKey, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	if err != nil || len(encryptionKey) != 32 {
		return fmt.Errorf("server.security.encryption_key must be a 32-byte hexadecimal key to protect the local database mirror")
	}
	return db.ConfigureSQLiteCache(cachePath, syncInterval, maxAge, encryptionKey, pool.MaxOpen, pool.MaxIdle, maxLifetime, maxIdleTime, resetRequested(templateReset))
}
