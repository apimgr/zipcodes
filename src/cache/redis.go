package cache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/redis/go-redis/v9"
)

type redisStore struct {
	client *redis.Client
	prefix string
}

func newRedisStore(cfg config.CacheConfig, secretURL, configDir string) (Store, error) {
	options, err := redisOptions(cfg, secretURL, configDir)
	if err != nil {
		return nil, err
	}
	return &redisStore{client: redis.NewClient(options), prefix: cfg.Prefix}, nil
}

func redisOptions(cfg config.CacheConfig, secretURL, configDir string) (*redis.Options, error) {
	url := strings.TrimSpace(cfg.URL)
	if strings.TrimSpace(secretURL) != "" {
		url = strings.TrimSpace(secretURL)
	}
	parsedURL, err := urlpkgParse(url)
	if err != nil && url != "" {
		return nil, fmt.Errorf("invalid cache connection URL")
	}
	query := parsedURL.Query()
	if strings.EqualFold(parsedURL.Scheme, "unix") {
		return unixSocketOptions(cfg, parsedURL, query)
	}
	if url == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.Host)), "unix://") {
		parsedHost, err := urlpkgParse(strings.TrimSpace(cfg.Host))
		if err != nil || parsedHost.User != nil || parsedHost.RawQuery != "" || parsedHost.Fragment != "" {
			return nil, fmt.Errorf("invalid cache Unix socket host")
		}
		return unixSocketOptions(cfg, parsedHost, nil)
	}
	tlsEnabled := cfg.TLS || strings.EqualFold(parsedURL.Scheme, "rediss") || strings.EqualFold(parsedURL.Scheme, "valkeys")
	if values, ok := query["tls"]; ok {
		if len(values) != 1 {
			return nil, fmt.Errorf("invalid cache TLS URL option")
		}
		tlsEnabled, err = config.ParseBool(values[0], tlsEnabled)
		if err != nil {
			return nil, fmt.Errorf("invalid cache TLS URL option")
		}
	}
	driverURL := url
	if url != "" {
		redisQuery := parsedURL.Query()
		redisQuery.Del("tls")
		redisQuery.Del("tls_skip_verify")
		parsedURL.RawQuery = redisQuery.Encode()
		driverURL = parsedURL.String()
	}
	var options *redis.Options
	if url != "" {
		parsed := strings.Replace(driverURL, "valkeys://", "rediss://", 1)
		parsed = strings.Replace(parsed, "valkey://", "redis://", 1)
		var err error
		options, err = redis.ParseURL(parsed)
		if err != nil {
			return nil, fmt.Errorf("invalid cache connection URL")
		}
	} else {
		options = &redis.Options{
			Addr:     fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
			Username: cfg.Username,
			Password: cfg.Password,
			DB:       cfg.DB,
		}
	}
	if cfg.Password != "" && options.Password == "" {
		options.Password = cfg.Password
	}
	if cfg.Username != "" && options.Username == "" {
		options.Username = cfg.Username
	}
	if !tlsEnabled {
		options.TLSConfig = nil
	}
	options.PoolSize = cfg.PoolSize
	options.MinIdleConns = cfg.MinIdle
	timeout, err := time.ParseDuration(cfg.Timeout)
	if err != nil || timeout <= 0 {
		timeout = 5 * time.Second
	}
	options.DialTimeout, options.ReadTimeout, options.WriteTimeout = timeout, timeout, timeout
	if tlsEnabled {
		skipVerify := cfg.TLSSkipVerify
		if cfg.TLSCA != "" {
			skipVerify = false
		}
		if values, ok := query["tls_skip_verify"]; ok {
			if len(values) != 1 {
				return nil, fmt.Errorf("invalid cache TLS verification URL option")
			}
			skipVerify, err = config.ParseBool(values[0], skipVerify)
			if err != nil {
				return nil, fmt.Errorf("invalid cache TLS verification URL option")
			}
		}
		// #nosec G402 -- skipping verification is an explicit operator setting.
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: skipVerify}
		sslDir := filepath.Join(configDir, "ssl")
		if configDir == "" {
			return nil, fmt.Errorf("cache TLS requires a configuration directory")
		}
		if cfg.TLSCA != "" {
			caPath, err := cacheTLSFile(sslDir, cfg.TLSCA)
			if err != nil {
				return nil, fmt.Errorf("invalid cache TLS CA path")
			}
			data, err := os.ReadFile(caPath)
			if err != nil {
				return nil, fmt.Errorf("unable to read cache TLS CA")
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(data) {
				return nil, fmt.Errorf("invalid cache TLS CA")
			}
			tlsConfig.RootCAs = roots
		}
		if cfg.TLSCert != "" || cfg.TLSKey != "" {
			if cfg.TLSCert == "" || cfg.TLSKey == "" {
				return nil, fmt.Errorf("cache TLS certificate and key must both be configured")
			}
			certPath, err := cacheTLSFile(sslDir, cfg.TLSCert)
			if err != nil {
				return nil, fmt.Errorf("invalid cache TLS certificate path")
			}
			keyPath, err := cacheTLSFile(sslDir, cfg.TLSKey)
			if err != nil {
				return nil, fmt.Errorf("invalid cache TLS key path")
			}
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, fmt.Errorf("unable to load cache TLS certificate")
			}
			tlsConfig.Certificates = []tls.Certificate{cert}
		}
		options.TLSConfig = tlsConfig
	}
	return options, nil
}

func unixSocketOptions(cfg config.CacheConfig, parsedURL *url.URL, query url.Values) (*redis.Options, error) {
	if parsedURL.Host != "" || parsedURL.Opaque != "" || !filepath.IsAbs(parsedURL.Path) || filepath.Clean(parsedURL.Path) != parsedURL.Path {
		return nil, fmt.Errorf("invalid cache Unix socket URL")
	}
	if cfg.TLS || cfg.TLSCA != "" || cfg.TLSCert != "" || cfg.TLSKey != "" {
		return nil, fmt.Errorf("TLS is not supported for cache Unix sockets")
	}
	for key := range query {
		if key != "db" {
			return nil, fmt.Errorf("unsupported cache Unix socket URL option")
		}
	}
	database := cfg.DB
	if values, ok := query["db"]; ok {
		if len(values) != 1 {
			return nil, fmt.Errorf("invalid cache Unix socket database")
		}
		parsed, err := strconv.Atoi(values[0])
		if err != nil || parsed < 0 {
			return nil, fmt.Errorf("invalid cache Unix socket database")
		}
		database = parsed
	}
	username, password := cfg.Username, cfg.Password
	if parsedURL.User != nil {
		username = parsedURL.User.Username()
		if value, ok := parsedURL.User.Password(); ok {
			password = value
		}
	}
	return &redis.Options{
		Network: "unix", Addr: parsedURL.Path, Username: username, Password: password,
		DB: database, PoolSize: cfg.PoolSize, MinIdleConns: cfg.MinIdle,
		DialTimeout: cacheTimeout(cfg.Timeout), ReadTimeout: cacheTimeout(cfg.Timeout), WriteTimeout: cacheTimeout(cfg.Timeout),
	}, nil
}

func cacheTimeout(value string) time.Duration {
	timeout, err := time.ParseDuration(value)
	if err != nil || timeout <= 0 {
		return 5 * time.Second
	}
	return timeout
}

func urlpkgParse(value string) (*url.URL, error) {
	if value == "" {
		return &url.URL{}, nil
	}
	return url.Parse(value)
}

func cacheTLSFile(directory, name string) (string, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", fmt.Errorf("invalid cache TLS file name")
	}
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", err
	}
	path, err := paths.SafeFilePath(root, name)
	if err != nil {
		return "", err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("cache TLS path escaped the SSL directory")
	}
	return path, nil
}

func (s *redisStore) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, s.prefix+key, data, ttl).Err()
}

func (s *redisStore) Get(ctx context.Context, key string, destination any) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	data, err := s.client.Get(ctx, s.prefix+key).Bytes()
	if err == redis.Nil {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, destination)
}

func (s *redisStore) Delete(ctx context.Context, key string) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	return s.client.Del(ctx, s.prefix+key).Err()
}

func (s *redisStore) Reset(ctx context.Context) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if s.prefix == "" {
		return fmt.Errorf("cache key prefix is empty; refusing to clear a shared Redis database")
	}
	var cursor uint64
	for {
		keys, next, err := s.client.Scan(ctx, cursor, s.prefix+"*", 500).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := s.client.Unlink(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}

func (s *redisStore) Close() error { return s.client.Close() }
