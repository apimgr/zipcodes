package cache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/config"
)

var ErrNotFound = errors.New("cache entry not found")

type Store interface {
	Set(context.Context, string, any, time.Duration) error
	Get(context.Context, string, any) error
	Delete(context.Context, string) error
	Close() error
}

type resettableStore interface {
	Reset(context.Context) error
}

// ResetApplicationKeys removes only entries owned by the configured app cache.
func ResetApplicationKeys(ctx context.Context, store Store) error {
	resetter, ok := store.(resettableStore)
	if !ok {
		return fmt.Errorf("cache store cannot reset application keys")
	}
	return resetter.Reset(ctx)
}

func New(cfg config.CacheConfig, secretURL, configDir string) (Store, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "", "memory":
		return newMemoryStore(cfg.Prefix), nil
	case "none":
		return noOpStore{}, nil
	case "redis", "valkey":
		return newRedisStore(cfg, secretURL, configDir)
	default:
		return nil, fmt.Errorf("unsupported cache driver")
	}
}

func GetOrSet[T any](ctx context.Context, store Store, key string, ttl time.Duration, load func() (T, error)) (T, error) {
	if load == nil {
		var zero T
		return zero, fmt.Errorf("cache store and loader are required")
	}
	return GetOrSetContext(ctx, store, key, ttl, func(context.Context) (T, error) { return load() })
}

func GetOrSetContext[T any](ctx context.Context, store Store, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	var zero T
	if store == nil || load == nil {
		return zero, fmt.Errorf("cache store and loader are required")
	}
	if err := validateContext(ctx); err != nil {
		return zero, err
	}
	var value T
	if err := store.Get(ctx, key, &value); err == nil {
		return value, nil
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	value, err := load(ctx)
	if err != nil {
		return zero, err
	}
	if err := store.Set(ctx, key, value, ttl); err != nil {
		return zero, err
	}
	return value, nil
}

func validateKey(key string) error {
	if strings.TrimSpace(key) == "" || strings.ContainsRune(key, '\x00') {
		return fmt.Errorf("cache key is invalid")
	}
	return nil
}

func validateContext(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("cache context is required")
	}
	return ctx.Err()
}
