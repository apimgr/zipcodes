package cache

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

type memoryEntry struct {
	value     []byte
	expiresAt time.Time
}

type memoryStore struct {
	mu     sync.RWMutex
	values map[string]memoryEntry
	prefix string
}

func newMemoryStore(prefix string) *memoryStore {
	return &memoryStore{values: make(map[string]memoryEntry), prefix: prefix}
}

func (s *memoryStore) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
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
	entry := memoryEntry{value: data}
	if ttl > 0 {
		entry.expiresAt = time.Now().Add(ttl)
	}
	s.mu.Lock()
	s.values[s.prefix+key] = entry
	s.mu.Unlock()
	return nil
}

func (s *memoryStore) Get(ctx context.Context, key string, destination any) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	fullKey := s.prefix + key
	s.mu.Lock()
	entry, ok := s.values[fullKey]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	if !entry.expiresAt.IsZero() && !time.Now().Before(entry.expiresAt) {
		delete(s.values, fullKey)
		s.mu.Unlock()
		return ErrNotFound
	}
	s.mu.Unlock()
	return json.Unmarshal(entry.value, destination)
}

func (s *memoryStore) Delete(ctx context.Context, key string) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.values, s.prefix+key)
	s.mu.Unlock()
	return nil
}

func (s *memoryStore) Reset(ctx context.Context) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	clear(s.values)
	s.mu.Unlock()
	return nil
}

func (*memoryStore) Close() error { return nil }

func (noOpStore) Reset(ctx context.Context) error { return validateContext(ctx) }

type noOpStore struct{}

func (noOpStore) Set(ctx context.Context, key string, _ any, _ time.Duration) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	return validateKey(key)
}

func (noOpStore) Get(ctx context.Context, key string, _ any) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	return ErrNotFound
}

func (noOpStore) Delete(ctx context.Context, key string) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	return validateKey(key)
}

func (noOpStore) Close() error { return nil }
