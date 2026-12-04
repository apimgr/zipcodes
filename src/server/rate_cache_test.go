package server

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
)

func TestRateCacheLocalIdentityCapTouchesAndEvictsWholeLRUGroups(t *testing.T) {
	cache := newRateCache()
	base := time.UnixMilli(1_800_000_000_000)
	cache.mu.Lock()
	for i := 1; i <= maxRateLimitIdentityGroups; i++ {
		group := fmt.Sprintf("%064x", i)
		counterKey := group + "\x00read"
		cache.storeLocalLocked(counterKey, rateCounter{identityGroup: group, windowStart: 1}, base.Add(48*time.Hour))
		if i == 1 {
			cache.storeLocalLocked(group+"\x00write", rateCounter{identityGroup: group, windowStart: 1}, base.Add(48*time.Hour))
		}
	}
	touched := fmt.Sprintf("%064x", 1)
	cache.touchLocalGroupLocked(touched, touched+"\x00read")
	newGroup := fmt.Sprintf("%064x", maxRateLimitIdentityGroups+1)
	cache.storeLocalLocked(newGroup+"\x00read", rateCounter{identityGroup: newGroup, windowStart: 1}, base.Add(48*time.Hour))
	evicted := fmt.Sprintf("%064x", 2)
	_, touchedRead := cache.local[touched+"\x00read"]
	_, touchedWrite := cache.local[touched+"\x00write"]
	_, evictedRead := cache.local[evicted+"\x00read"]
	groupCount := cache.localGroupLRU.Len()
	heapCount, counterCount := len(cache.localQueue), len(cache.local)
	cache.mu.Unlock()
	if !touchedRead || !touchedWrite || evictedRead || groupCount != maxRateLimitIdentityGroups || heapCount != counterCount {
		t.Fatalf("identity LRU: touched=%t/%t evicted=%t groups=%d expiry-index=%d counters=%d", touchedRead, touchedWrite, evictedRead, groupCount, heapCount, counterCount)
	}
}

func TestRateCacheLocalWeightedWindow(t *testing.T) {
	cache := newRateCache()
	start := time.Unix(60*100000, 0).UTC()
	for i := 0; i < 4; i++ {
		if wait := cache.localConsume("client", "strict", 4, time.Minute, start.Add(time.Duration(i)*time.Second)); wait != 0 {
			t.Fatalf("prior-window request %d wait = %s", i, wait)
		}
	}
	if wait := cache.localConsume("client", "strict", 4, time.Minute, start.Add(time.Minute)); wait != 15*time.Second {
		t.Fatalf("first current-window request wait = %s, want 15s", wait)
	}
	if wait := cache.localCheck("client", "strict", 4, time.Minute, start.Add(time.Minute+16*time.Second)); wait != 0 {
		t.Fatalf("weighted check at 16s wait = %s, want 0", wait)
	}
	if wait := cache.localCheck("client", "strict", 4, time.Minute, start.Add(time.Minute+14*time.Second)); wait != 2*time.Second {
		t.Fatalf("weighted check at 14s wait = %s, want 2s", wait)
	}
}

func TestRateCacheProbeRetriesExternalBackendDuringFallback(t *testing.T) {
	url := os.Getenv("ZIPCODES_TEST_REDIS_URL")
	if url == "" {
		t.Skip("ZIPCODES_TEST_REDIS_URL is not configured")
	}
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Cache.Type = "redis"
		cfg.Server.Cache.Prefix = "zipcodes_test_recovery_probe:"
		cfg.Secrets.Server.Cache.URL = url
	})
	cache := server.cacheCounters
	t.Cleanup(func() {
		cache.mu.Lock()
		client := cache.client
		cache.client = nil
		cache.mu.Unlock()
		if client != nil {
			if err := client.Close(); err != nil {
				t.Errorf("close Redis test client: %v", err)
			}
		}
	})
	cache.mu.Lock()
	cache.degraded = true
	cache.externalHealthy = false
	cache.mu.Unlock()
	if err := cache.probe(); err != nil {
		t.Fatalf("probe recovered external cache: %v", err)
	}
	status, fallback := cache.healthState()
	if status != "ok" || !fallback {
		t.Fatalf("cache health = %q, fallback=%v; want ok, true", status, fallback)
	}
	cache.mu.Lock()
	degraded := cache.degraded
	cache.mu.Unlock()
	if !degraded {
		t.Fatal("cache probe left local fallback mode without a counter handoff")
	}
}

func TestRateCacheLocalTokenBucketRefillsContinuously(t *testing.T) {
	cache := newRateCache()
	start := time.Unix(1_800_000_000, 0).UTC()
	for i := 0; i < 2; i++ {
		if wait := cache.localConsumeTokenBucket("client", "reports", 2, 60, start); wait != 0 {
			t.Fatalf("initial token %d wait = %s", i+1, wait)
		}
	}
	if wait := cache.localConsumeTokenBucket("client", "reports", 2, 60, start); wait != time.Second {
		t.Fatalf("empty bucket wait = %s, want 1s", wait)
	}
	if wait := cache.localConsumeTokenBucket("client", "reports", 2, 60, start.Add(500*time.Millisecond)); wait != 500*time.Millisecond {
		t.Fatalf("half-refilled bucket wait = %s, want 500ms", wait)
	}
	if wait := cache.localConsumeTokenBucket("other-client", "reports", 2, 60, start); wait != 0 {
		t.Fatalf("independent identity wait = %s, want 0", wait)
	}
}

func TestRateCacheMetricsTrackLocalEntriesAndExpiration(t *testing.T) {
	cache := newRateCache()
	now := time.Unix(1_800_000_000, 0).UTC()
	hitsBefore := testutil.ToFloat64(metrics.CacheHits.WithLabelValues("rate_limit"))
	missesBefore := testutil.ToFloat64(metrics.CacheMisses.WithLabelValues("rate_limit"))
	evictionsBefore := testutil.ToFloat64(metrics.CacheEvictions.WithLabelValues("rate_limit"))
	cache.localConsume("client-key", "strict", 4, time.Minute, now)
	cache.localConsume("client-key", "strict", 4, time.Minute, now.Add(time.Second))
	if got := testutil.ToFloat64(metrics.CacheHits.WithLabelValues("rate_limit")); got != hitsBefore+1 {
		t.Fatalf("cache hits = %v, want %v", got, hitsBefore+1)
	}
	if got := testutil.ToFloat64(metrics.CacheMisses.WithLabelValues("rate_limit")); got != missesBefore+1 {
		t.Fatalf("cache misses = %v, want %v", got, missesBefore+1)
	}
	if got := testutil.ToFloat64(metrics.CacheSize.WithLabelValues("rate_limit")); got != 1 {
		t.Fatalf("cache size = %v, want 1", got)
	}
	if got := testutil.ToFloat64(metrics.CacheBytes.WithLabelValues("rate_limit")); got <= 0 {
		t.Fatalf("cache bytes = %v, want positive logical payload size", got)
	}
	cache.localConsume("client-key", "strict", 4, time.Minute, now.Add(49*time.Hour))
	if got := testutil.ToFloat64(metrics.CacheEvictions.WithLabelValues("rate_limit")); got != evictionsBefore+1 {
		t.Fatalf("cache evictions = %v, want %v", got, evictionsBefore+1)
	}
}

func TestRateCacheFallbackSeedsFromDatabaseSnapshot(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	key, err := db.RateLimitKey("ip:192.0.2.8", "read")
	if err != nil {
		t.Fatal(err)
	}
	identityGroup, err := db.RateLimitIdentityKey("ip:192.0.2.8")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	db.QueueRateLimitSnapshot(key, database.RateLimitCounter{IdentityKey: identityGroup, IdentityUpdatedAt: now.UnixMilli(), Count: 5, Previous: 3, WindowStart: now.Unix(), UpdatedAt: now.Unix(), BucketTokens: 1.5, BucketUpdatedAt: now.UnixMilli()})
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	cache := newRateCache()
	if err := cache.seedLocalFromDatabase(db, key, "read", identityGroup); err != nil {
		t.Fatal(err)
	}
	got := cache.localSnapshot(key, "read", identityGroup, now)
	if got.Count != 5 || got.Previous != 3 || got.WindowStart != now.Unix() || got.BucketTokens != 1.5 || got.BucketUpdatedAt != now.UnixMilli() {
		t.Fatalf("seeded fallback counter = %+v", got)
	}
}

func TestRateCacheRedisTokenBucket(t *testing.T) {
	url := os.Getenv("ZIPCODES_TEST_REDIS_URL")
	if url == "" {
		t.Skip("ZIPCODES_TEST_REDIS_URL is not configured")
	}
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Cache.Type = "redis"
		cfg.Server.Cache.Prefix = "zipcodes_test_token_bucket:"
		cfg.Secrets.Server.Cache.URL = url
	})
	cache := server.cacheCounters
	t.Cleanup(func() {
		cache.mu.Lock()
		client := cache.client
		cache.client = nil
		cache.mu.Unlock()
		if client != nil {
			if err := client.Close(); err != nil {
				t.Errorf("close Redis test client: %v", err)
			}
		}
	})
	start := time.Now().UTC().Truncate(time.Millisecond)
	for i := 0; i < 2; i++ {
		if wait, err := cache.consumeTokenBucket(server.db, "ip:192.0.2.50", "reports", 2, 60, start); err != nil || wait != 0 {
			t.Fatalf("Redis initial token %d wait=%s err=%v", i+1, wait, err)
		}
	}
	if wait, err := cache.consumeTokenBucket(server.db, "ip:192.0.2.50", "reports", 2, 60, start); err != nil || wait != time.Second {
		t.Fatalf("Redis empty-bucket wait=%s err=%v, want 1s", wait, err)
	}
	if wait, err := cache.consumeTokenBucket(server.db, "ip:192.0.2.50", "reports", 2, 60, start.Add(500*time.Millisecond)); err != nil || wait != 500*time.Millisecond {
		t.Fatalf("Redis half-refilled bucket wait=%s err=%v, want 500ms", wait, err)
	}
}

func TestRateCacheRedisIdentityLRUEvictsAllClassKeysAtomically(t *testing.T) {
	url := os.Getenv("ZIPCODES_TEST_REDIS_URL")
	if url == "" {
		t.Skip("ZIPCODES_TEST_REDIS_URL is not configured")
	}
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Cache.Type = "redis"
		cfg.Server.Cache.Prefix = "zipcodes_test_identity_lru:"
		cfg.Secrets.Server.Cache.URL = url
	})
	cache := server.cacheCounters
	cache.mu.Lock()
	client, prefix, _, _ := cache.externalLocked()
	cache.mu.Unlock()
	if client == nil {
		t.Fatal("configured Redis client is unavailable")
	}
	t.Cleanup(func() {
		cache.mu.Lock()
		client := cache.client
		cache.client = nil
		cache.mu.Unlock()
		if client != nil {
			if err := client.Close(); err != nil {
				t.Errorf("close Redis test client: %v", err)
			}
		}
	})
	ctx := context.Background()
	index, sizes, stats := rateCacheIndexKeys(prefix)
	groups, reverse, membersPrefix := rateCacheGroupKeys(prefix)
	victimGroup := fmt.Sprintf("%064x", 1)
	expires := time.Now().Add(48 * time.Hour).UnixMilli()
	groupEntries := make([]redis.Z, maxRateLimitIdentityGroups)
	for i := range groupEntries {
		groupEntries[i] = redis.Z{Score: float64(i + 1), Member: fmt.Sprintf("%064x", i+1)}
	}
	if err := client.ZAdd(ctx, groups, groupEntries...).Err(); err != nil {
		t.Fatal(err)
	}
	victimKeys := []string{prefix + "rate:" + fmt.Sprintf("%064x", maxRateLimitIdentityGroups+1), prefix + "rate:" + fmt.Sprintf("%064x", maxRateLimitIdentityGroups+2)}
	pipe := client.Pipeline()
	for _, key := range victimKeys {
		pipe.HSet(ctx, key, "count", 1, "window_start", 1)
		pipe.PExpire(ctx, key, 48*time.Hour)
		pipe.ZAdd(ctx, index, redis.Z{Score: float64(expires), Member: key})
		pipe.HSet(ctx, sizes, key, 10)
		pipe.SAdd(ctx, membersPrefix+victimGroup, key)
		pipe.HSet(ctx, reverse, key, victimGroup)
	}
	pipe.HSet(ctx, stats, "size", 2, "bytes", 20, "evictions", 0)
	if _, err := pipe.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := cache.consume(server.db, "private-test-identity", "read", 10, time.Minute, now); err != nil {
		t.Fatal(err)
	}
	for _, key := range victimKeys {
		if exists, err := client.Exists(ctx, key).Result(); err != nil || exists != 0 {
			t.Fatalf("evicted class key %q exists=%d err=%v", key, exists, err)
		}
	}
	if count, err := client.ZCard(ctx, groups).Result(); err != nil || count != maxRateLimitIdentityGroups {
		t.Fatalf("identity group count=%d err=%v, want cap %d", count, err, maxRateLimitIdentityGroups)
	}
	if strings.Contains(membersPrefix+victimGroup, "private-test-identity") {
		t.Fatal("Redis group key contains the raw identity")
	}
}

func TestRateCacheTokenBucketFallsBackToDurableSnapshot(t *testing.T) {
	server, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Cache.Type = "redis"
		cfg.Server.Cache.Prefix = "zipcodes_test_token_bucket_fallback:"
		cfg.Secrets.Server.Cache.URL = "redis://127.0.0.1:1/0"
	})
	now := time.Now().UTC().Truncate(time.Second)
	key, err := db.RateLimitKey("ip:192.0.2.51", "reports")
	if err != nil {
		t.Fatal(err)
	}
	identityGroup, err := db.RateLimitIdentityKey("ip:192.0.2.51")
	if err != nil {
		t.Fatal(err)
	}
	db.QueueRateLimitSnapshot(key, database.RateLimitCounter{IdentityKey: identityGroup, IdentityUpdatedAt: now.UnixMilli(), WindowStart: now.Unix(), UpdatedAt: now.Unix(), BucketTokens: 0, BucketUpdatedAt: now.UnixMilli()})
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	if wait, err := server.cacheCounters.consumeTokenBucket(db, "ip:192.0.2.51", "reports", 10, 60, now); err != nil || wait != time.Second {
		t.Fatalf("fallback empty-bucket wait=%s err=%v, want 1s", wait, err)
	}
	if !server.cacheCounters.degraded {
		t.Fatal("failed external cache did not mark the fallback degraded")
	}
	if wait, err := server.cacheCounters.consumeTokenBucket(db, "ip:192.0.2.51", "reports", 10, 60, now.Add(time.Second)); err != nil || wait != 0 {
		t.Fatalf("fallback refilled-bucket wait=%s err=%v, want allowed", wait, err)
	}
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	if snapshot, found, err := db.GetRateLimitSnapshot(key); err != nil || !found || snapshot.BucketUpdatedAt != now.Add(time.Second).UnixMilli() {
		t.Fatalf("fallback durable bucket snapshot=%+v found=%t err=%v", snapshot, found, err)
	}
}

func TestRedisIntResponseTypes(t *testing.T) {
	for _, test := range []struct {
		value any
		want  int64
	}{
		{value: int64(3), want: 3},
		{value: "4", want: 4},
	} {
		got, err := redisInt(test.value)
		if err != nil || got != test.want {
			t.Errorf("redisInt(%v) = %d, %v; want %d, nil", test.value, got, err, test.want)
		}
	}
	for _, value := range []any{"not-a-number", true, float64(1)} {
		if _, err := redisInt(value); err == nil {
			t.Errorf("redisInt(%v) accepted an invalid response", value)
		}
	}
}

func TestRedisFloatResponseTypes(t *testing.T) {
	for _, test := range []struct {
		value any
		want  float64
	}{
		{value: float64(2.5), want: 2.5},
		{value: int64(3), want: 3},
		{value: "4.25", want: 4.25},
	} {
		got, err := redisFloat(test.value)
		if err != nil || got != test.want {
			t.Errorf("redisFloat(%v) = %v, %v; want %v, nil", test.value, got, err, test.want)
		}
	}
	for _, value := range []any{"not-a-number", "NaN", true} {
		if _, err := redisFloat(value); err == nil {
			t.Errorf("redisFloat(%v) accepted an invalid response", value)
		}
	}
}

func TestRedisOptionsAcceptValkeyURL(t *testing.T) {
	options, err := redisOptions(config.CacheConfig{Type: "valkey", PoolSize: 10, MinIdle: 2, Timeout: "5s", TTL: "1h", TLSSkipVerify: false}, "valkeys://cache-user:cache-password@cache.example:6380/3")
	if err != nil {
		t.Fatalf("redisOptions returned error: %v", err)
	}
	if options.Addr != "cache.example:6380" || options.Username != "cache-user" || options.Password != "cache-password" || options.DB != 3 || options.TLSConfig == nil {
		t.Fatalf("unexpected Valkey URL options: %+v", options)
	}
}

func TestRateCacheHealthReportsConfiguredBackendFailureAndFallback(t *testing.T) {
	for _, test := range []struct {
		name                         string
		enabled, reachable, degraded bool
		status                       string
		fallback                     bool
	}{
		{name: "memory backend", enabled: false, status: "ok", fallback: false},
		{name: "external healthy", enabled: true, reachable: true, status: "ok", fallback: false},
		{name: "external recovered while local fallback remains active", enabled: true, reachable: true, degraded: true, status: "ok", fallback: true},
		{name: "external unavailable", enabled: true, reachable: false, degraded: true, status: "error", fallback: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, fallback := rateCacheHealth(test.enabled, test.reachable, test.degraded)
			if status != test.status || fallback != test.fallback {
				t.Fatalf("health = %q, fallback=%v; want %s, fallback=%v", status, fallback, test.status, test.fallback)
			}
		})
	}
}
