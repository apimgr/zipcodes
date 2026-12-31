package cache

import (
	"context"
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
)

func TestMemoryStoreSetGetDeleteAndPrefix(t *testing.T) {
	store := newMemoryStore("test:")
	ctx := context.Background()
	want := map[string]any{"count": float64(3), "name": "example"}
	if err := store.Set(ctx, "record", want, time.Minute); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := store.Get(ctx, "record", &got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != want["name"] || got["count"] != want["count"] {
		t.Fatalf("Get() = %#v, want %#v", got, want)
	}
	if err := store.Get(ctx, "test:record", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("prefix leaked through public key: Get() error = %v", err)
	}
	if err := store.Delete(ctx, "record"); err != nil {
		t.Fatal(err)
	}
	if err := store.Get(ctx, "record", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() after Delete error = %v, want ErrNotFound", err)
	}
}

func TestResetApplicationKeysClearsConfiguredMemoryStore(t *testing.T) {
	store := newMemoryStore("app:")
	ctx := context.Background()
	if err := store.Set(ctx, "security:blocklist", "cached", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := ResetApplicationKeys(ctx, store); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := store.Get(ctx, "security:blocklist", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() after reset error = %v, want ErrNotFound", err)
	}
}

func TestMemoryStoreExpiresEntries(t *testing.T) {
	store := newMemoryStore("")
	ctx := context.Background()
	if err := store.Set(ctx, "short", "value", time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	var got string
	if err := store.Get(ctx, "short", &got); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() error = %v, want ErrNotFound", err)
	}
}

func TestGetOrSetLoadsOnceAndHonorsContext(t *testing.T) {
	store := newMemoryStore("")
	ctx := context.Background()
	calls := 0
	load := func() (string, error) {
		calls++
		return "loaded", nil
	}
	for i := 0; i < 2; i++ {
		value, err := GetOrSet(ctx, store, "item", time.Minute, load)
		if err != nil || value != "loaded" {
			t.Fatalf("GetOrSet() = %q, %v", value, err)
		}
	}
	if calls != 1 {
		t.Fatalf("loader called %d times, want 1", calls)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := GetOrSet(canceled, store, "other", time.Minute, load); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetOrSet() error = %v, want context.Canceled", err)
	}
}

func TestNoOpStoreAlwaysMisses(t *testing.T) {
	store := noOpStore{}
	ctx := context.Background()
	if err := store.Set(ctx, "key", "value", time.Minute); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := store.Get(ctx, "key", &value); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get() error = %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, "key"); err != nil {
		t.Fatal(err)
	}
}

func TestRedisOptionsHonorURLSecretsAndValkeyTLS(t *testing.T) {
	cfg := config.CacheConfig{
		Type: "redis", URL: "redis://url-user:url-pass@localhost:6380/4", Username: "config-user",
		Password: "config-pass", PoolSize: 7, MinIdle: 2, Timeout: "3s", Prefix: "app:",
	}
	options, err := redisOptions(cfg, "valkeys://secret-user:secret-pass@cache.example:6381/5", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if options.Addr != "cache.example:6381" || options.Username != "secret-user" || options.Password != "secret-pass" || options.DB != 5 {
		t.Fatalf("secret URL options not honored: %#v", options)
	}
	if options.TLSConfig == nil || options.TLSConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("valkeys TLS config = %#v, want TLS 1.2+", options.TLSConfig)
	}
	if options.PoolSize != 7 || options.MinIdleConns != 2 || options.DialTimeout != 3*time.Second {
		t.Fatalf("pool/timeout options = %#v", options)
	}
}

func TestRedisOptionsSupportValkeyUnixSocketURL(t *testing.T) {
	cfg := config.CacheConfig{Type: "valkey", URL: "unix:///run/valkey/valkey.sock?db=0", DB: 4, PoolSize: 7, MinIdle: 2, Timeout: "3s"}
	options, err := redisOptions(cfg, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if options.Network != "unix" || options.Addr != "/run/valkey/valkey.sock" || options.DB != 0 {
		t.Fatalf("Unix socket options = %#v", options)
	}
	if options.PoolSize != 7 || options.MinIdleConns != 2 || options.DialTimeout != 3*time.Second {
		t.Fatalf("pool/timeout options = %#v", options)
	}

	cfg.URL = "unix://:socket-pass@/run/valkey/valkey.sock?db=2"
	options, err = redisOptions(cfg, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if options.Network != "unix" || options.Password != "socket-pass" || options.DB != 2 {
		t.Fatalf("authenticated Unix socket options = %#v", options)
	}
}

func TestRedisOptionsSupportUnixSocketHostWithSeparateCredentials(t *testing.T) {
	cfg := config.CacheConfig{Type: "valkey", Host: "unix:///run/valkey/valkey.sock", Port: 6380, Username: "cache-user", Password: "cache-pass", DB: 3, PoolSize: 7, MinIdle: 2, Timeout: "3s"}
	options, err := redisOptions(cfg, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if options.Network != "unix" || options.Addr != "/run/valkey/valkey.sock" || options.Username != "cache-user" || options.Password != "cache-pass" || options.DB != 3 {
		t.Fatalf("Unix socket host options = %#v", options)
	}
	if options.PoolSize != 7 || options.MinIdleConns != 2 || options.DialTimeout != 3*time.Second {
		t.Fatalf("pool/timeout options = %#v", options)
	}
}

func TestRedisOptionsRejectsCredentialsOrQueryInUnixSocketHost(t *testing.T) {
	for _, host := range []string{
		"unix://:password@/run/valkey.sock",
		"unix:///run/valkey.sock?db=2",
	} {
		t.Run(host, func(t *testing.T) {
			cfg := config.CacheConfig{Type: "valkey", Host: host}
			if _, err := redisOptions(cfg, "", t.TempDir()); err == nil {
				t.Fatalf("redisOptions accepted Unix socket host %q", host)
			}
		})
	}
}

func TestRedisOptionsRejectInvalidUnixSocketURLs(t *testing.T) {
	for _, value := range []string{
		"unix://relative/socket",
		"unix://host/run/valkey.sock",
		"unix:///run/valkey/../socket",
		"unix:///run/valkey.sock?tls=true",
		"unix:///run/valkey.sock?db=-1",
		"unix:///run/valkey.sock?unknown=value",
	} {
		t.Run(value, func(t *testing.T) {
			cfg := config.CacheConfig{Type: "valkey", URL: value}
			if _, err := redisOptions(cfg, "", t.TempDir()); err == nil {
				t.Fatalf("redisOptions accepted %q", value)
			}
		})
	}
	cfg := config.CacheConfig{Type: "valkey", URL: "unix:///run/valkey.sock", TLS: true}
	if _, err := redisOptions(cfg, "", t.TempDir()); err == nil {
		t.Fatal("redisOptions accepted TLS settings for a Unix socket")
	}
}

func TestRedisOptionsMapTLSURLOptions(t *testing.T) {
	cfg := config.CacheConfig{Type: "redis", URL: "redis://cache.example:6379/0?tls=true", TLSSkipVerify: true}
	options, err := redisOptions(cfg, "", "unused")
	if err != nil {
		t.Fatal(err)
	}
	if options.TLSConfig == nil || options.TLSConfig.MinVersion != tls.VersionTLS12 || !options.TLSConfig.InsecureSkipVerify {
		t.Fatalf("tls=true URL options = %#v", options.TLSConfig)
	}

	cfg.URL = "redis://cache.example:6379/0?tls=true&tls_skip_verify=false"
	options, err = redisOptions(cfg, "", "unused")
	if err != nil {
		t.Fatal(err)
	}
	if options.TLSConfig == nil || options.TLSConfig.InsecureSkipVerify {
		t.Fatalf("verified URL TLS options = %#v", options.TLSConfig)
	}

	cfg.URL = "redis://cache.example:6379/0?tls=false"
	cfg.TLS = true
	options, err = redisOptions(cfg, "", "unused")
	if err != nil {
		t.Fatal(err)
	}
	if options.TLSConfig != nil {
		t.Fatalf("tls=false URL option left TLS enabled: %#v", options.TLSConfig)
	}

	cfg.URL = "redis://cache.example:6379/0?tls=invalid"
	if _, err := redisOptions(cfg, "", "unused"); err == nil {
		t.Fatal("invalid TLS URL option was accepted")
	}
}

func TestRedisOptionsUseProjectBooleanAliasesForTLSURL(t *testing.T) {
	cfg := config.CacheConfig{Type: "redis", URL: "redis://cache.example:6379/0?tls=yes&tls_skip_verify=off"}
	options, err := redisOptions(cfg, "", "unused")
	if err != nil {
		t.Fatalf("parse project boolean aliases: %v", err)
	}
	if options.TLSConfig == nil || options.TLSConfig.InsecureSkipVerify {
		t.Fatalf("project boolean aliases produced TLS config %#v, want enabled verified TLS", options.TLSConfig)
	}
}

func TestRedisOptionsRejectTLSPathEscape(t *testing.T) {
	root := t.TempDir()
	sslDir := filepath.Join(root, "ssl")
	if err := os.Mkdir(sslDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside.pem")
	if err := os.WriteFile(outside, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sslDir, "escape.pem")); err != nil {
		t.Fatal(err)
	}
	cfg := config.CacheConfig{Type: "redis", Host: "localhost", Port: 6379, TLS: true, TLSCA: "escape.pem"}
	if _, err := redisOptions(cfg, "", root); err == nil {
		t.Fatal("redisOptions accepted a TLS symlink escaping the SSL directory")
	}
}
