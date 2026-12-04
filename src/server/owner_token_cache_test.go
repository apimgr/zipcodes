package server

import (
	"context"
	"testing"
	"time"

	runtimecache "github.com/apimgr/zipcodes/src/cache"
	"github.com/apimgr/zipcodes/src/config"
)

type countedOwnerTokenCache struct {
	store            runtimecache.Store
	gets             int
	sets             int
	dels             int
	deleteContextErr error
}

func (c *countedOwnerTokenCache) Get(ctx context.Context, key string, value any) error {
	c.gets++
	return c.store.Get(ctx, key, value)
}

func (c *countedOwnerTokenCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	c.sets++
	return c.store.Set(ctx, key, value, ttl)
}

func (c *countedOwnerTokenCache) Delete(ctx context.Context, key string) error {
	c.dels++
	c.deleteContextErr = ctx.Err()
	return c.store.Delete(ctx, key)
}

func (c *countedOwnerTokenCache) Close() error { return c.store.Close() }

func TestOwnerTokenLookupUsesShortLivedHashedCacheAndInvalidates(t *testing.T) {
	server, _ := newTestServer(t)
	ownerID, raw, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	store, err := runtimecache.New(config.CacheConfig{Type: "memory", Prefix: "test:"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	counted := &countedOwnerTokenCache{store: store}
	server.SetOwnerTokenCache(counted)

	ctx := context.Background()
	hash := tokenHash(raw)
	for i := range 2 {
		token, lookupErr := server.lookupOwnerToken(ctx, hash)
		if lookupErr != nil || token.OwnerID != ownerID || (i == 1 && token.TokenEnc != "") {
			t.Fatalf("owner token lookup = %+v, %v", token, lookupErr)
		}
	}
	if counted.gets != 2 || counted.sets != 1 {
		t.Fatalf("cache access counts = gets %d sets %d, want 2 and 1", counted.gets, counted.sets)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	server.invalidateOwnerTokenCache(canceled, hash)
	if counted.dels != 1 {
		t.Fatalf("cache delete count = %d, want 1", counted.dels)
	}
	if counted.deleteContextErr != nil {
		t.Fatalf("cache invalidation inherited a canceled request context: %v", counted.deleteContextErr)
	}
	if _, err := server.lookupOwnerToken(ctx, hash); err != nil {
		t.Fatalf("lookup after invalidation: %v", err)
	}
	if counted.sets != 2 {
		t.Fatalf("cache set count after invalidation = %d, want 2", counted.sets)
	}
}
