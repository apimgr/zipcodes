package server

import (
	"container/heap"
	"container/list"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/server/metrics"
	"github.com/redis/go-redis/v9"
)

type rateCache struct {
	mu                       sync.Mutex
	metricsMu                sync.Mutex
	redisScanCursor          uint64
	redisScanPendingCursor   uint64
	redisScanPending         []string
	redisVerifyCursor        uint64
	redisVerifyPendingCursor uint64
	redisVerifyPending       []string
	redisEvictionsSeen       int64
	client                   *redis.Client
	clientKey                string
	warned                   bool
	degraded                 bool
	externalHealthy          bool
	local                    map[string]rateCounter
	localExpiry              map[string]int64
	localExpiryEntries       map[string]*rateExpiry
	localQueue               rateExpiryHeap
	localBytes               int64
	localGroups              map[string]map[string]struct{}
	localGroupLRU            *list.List
	localGroupEntries        map[string]*list.Element
}

type rateCounter struct {
	identityGroup   string
	windowStart     int64
	count           int64
	previous        int64
	updatedAt       int64
	bucketTokens    float64
	bucketUpdatedAt int64
}

type rateExpiry struct {
	key      string
	deadline int64
	index    int
}

type rateExpiryHeap []*rateExpiry

const maxRateLimitIdentityGroups = 100_000

func (h rateExpiryHeap) Len() int           { return len(h) }
func (h rateExpiryHeap) Less(i, j int) bool { return h[i].deadline < h[j].deadline }
func (h rateExpiryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *rateExpiryHeap) Push(value any) {
	entry := value.(*rateExpiry)
	entry.index = len(*h)
	*h = append(*h, entry)
}
func (h *rateExpiryHeap) Pop() any {
	old := *h
	entry := old[len(old)-1]
	old[len(old)-1] = nil
	entry.index = -1
	*h = old[:len(old)-1]
	return entry
}

func newRateCache() *rateCache {
	metrics.CacheHits.WithLabelValues("rate_limit").Add(0)
	metrics.CacheMisses.WithLabelValues("rate_limit").Add(0)
	metrics.CacheEvictions.WithLabelValues("rate_limit").Add(0)
	metrics.CacheSize.WithLabelValues("rate_limit").Set(0)
	metrics.CacheBytes.WithLabelValues("rate_limit").Set(0)
	metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(0)
	return &rateCache{local: make(map[string]rateCounter), localExpiry: make(map[string]int64), localExpiryEntries: make(map[string]*rateExpiry), localGroups: make(map[string]map[string]struct{}), localGroupLRU: list.New(), localGroupEntries: make(map[string]*list.Element)}
}

var consumeRateScript = redis.NewScript(`
local now = tonumber(ARGV[1]); local window = tonumber(ARGV[2]); local limit = tonumber(ARGV[3]); local consume = tonumber(ARGV[4]); local ttl = tonumber(ARGV[5])
local index = KEYS[2]; local sizes = KEYS[3]; local stats = KEYS[4]; local groups = KEYS[5]; local reverse = KEYS[6]; local group = ARGV[7]; local max_cleanup = tonumber(ARGV[6])
local redis_time = redis.call('TIME'); local expiry_now = tonumber(redis_time[1]) * 1000 + math.floor(tonumber(redis_time[2]) / 1000)
local removed = redis.call('ZRANGEBYSCORE', index, '-inf', expiry_now, 'LIMIT', 0, max_cleanup)
local evictions = 0
for _, expired_key in ipairs(removed) do
  local bytes = tonumber(redis.call('HGET', sizes, expired_key)) or 0
  redis.call('HDEL', sizes, expired_key)
  redis.call('ZREM', index, expired_key)
  local owner = redis.call('HGET', reverse, expired_key)
  if owner then
    local owner_members = ARGV[8] .. owner
    redis.call('SREM', owner_members, expired_key)
    if redis.call('SCARD', owner_members) == 0 then redis.call('DEL', owner_members); redis.call('ZREM', groups, owner) end
    redis.call('HDEL', reverse, expired_key)
  end
  redis.call('HINCRBY', stats, 'size', -1)
  redis.call('HINCRBY', stats, 'bytes', -bytes)
  evictions = evictions + 1
end
local group_members = ARGV[8] .. group
redis.call('ZADD', groups, expiry_now + 1, group)
if redis.call('SADD', group_members, KEYS[1]) == 1 then redis.call('HSET', reverse, KEYS[1], group) end
while redis.call('ZCARD', groups) > 100000 do
  local victim = redis.call('ZRANGE', groups, 0, 0)[1]
  if not victim then break end
  local victim_members = ARGV[8] .. victim
  local victim_keys = redis.call('SMEMBERS', victim_members)
  for _, victim_key in ipairs(victim_keys) do
    local old_bytes = tonumber(redis.call('HGET', sizes, victim_key)) or 0
    if redis.call('EXISTS', victim_key) == 1 then redis.call('DEL', victim_key) end
    redis.call('ZREM', index, victim_key); redis.call('HDEL', sizes, victim_key); redis.call('HDEL', reverse, victim_key)
    redis.call('ZREM', ARGV[9], victim_key)
    redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -old_bytes)
  end
  redis.call('DEL', victim_members); redis.call('ZREM', groups, victim)
  evictions = evictions + 1
end
local bucket = math.floor(now / window) * window
local saved_bucket = tonumber(redis.call('HGET', KEYS[1], 'window_start'))
local hit = saved_bucket and 1 or 0
if not hit and redis.call('ZSCORE', index, KEYS[1]) then
  local old_bytes = tonumber(redis.call('HGET', sizes, KEYS[1])) or 0
  redis.call('HDEL', sizes, KEYS[1]); redis.call('ZREM', index, KEYS[1])
  redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -old_bytes)
  redis.call('ZREM', ARGV[9], KEYS[1])
  local old_group = redis.call('HGET', reverse, KEYS[1])
  if old_group and old_group ~= group then
    local old_members = ARGV[8] .. old_group
    redis.call('SREM', old_members, KEYS[1]); redis.call('HDEL', reverse, KEYS[1])
    if redis.call('SCARD', old_members) == 0 then redis.call('DEL', old_members); redis.call('ZREM', groups, old_group) end
  end
  evictions = evictions + 1
end
local count = tonumber(redis.call('HGET', KEYS[1], 'count')) or 0
local previous = tonumber(redis.call('HGET', KEYS[1], 'prev_count')) or 0
if not saved_bucket then
  saved_bucket = bucket
elseif bucket > saved_bucket then
  if bucket - saved_bucket >= window * 2 then previous = 0 else previous = count end
  count = 0
  saved_bucket = bucket
end
local elapsed = math.max(0, math.min(window, now - saved_bucket))
local candidate = count + consume
local weighted = previous * (1 - elapsed / window) + candidate
if consume == 1 then count = count + 1 end
redis.call('HSET', KEYS[1], 'window_start', saved_bucket, 'count', count, 'prev_count', previous, 'updated_at', now)
redis.call('PEXPIRE', KEYS[1], ttl)
	local payload_bytes = string.len(KEYS[1]) + 37 + string.len(tostring(saved_bucket)) + string.len(tostring(count)) + string.len(tostring(previous)) + string.len(tostring(now))
local old_bytes = tonumber(redis.call('HGET', sizes, KEYS[1])) or 0
if not redis.call('ZSCORE', index, KEYS[1]) then redis.call('HINCRBY', stats, 'size', 1) end
redis.call('HINCRBY', stats, 'bytes', payload_bytes - old_bytes)
redis.call('HSET', sizes, KEYS[1], payload_bytes)
redis.call('ZADD', index, expiry_now + ttl, KEYS[1])
redis.call('ZREM', ARGV[9], KEYS[1])
local size = tonumber(redis.call('HGET', stats, 'size')) or 0
local bytes = tonumber(redis.call('HGET', stats, 'bytes')) or 0
if evictions > 0 then redis.call('HINCRBY', stats, 'evictions', evictions) end
local more = redis.call('ZRANGEBYSCORE', index, '-inf', expiry_now, 'LIMIT', 0, 1)
if (consume == 1 and weighted <= limit) or (consume == 0 and weighted < limit) then return {0, 0, count, previous, saved_bucket, hit, size, bytes, evictions, #more} end
local retry
if previous > 0 and previous + count - limit <= previous then
  retry = math.max(1, saved_bucket + math.ceil(window * (previous + count - limit) / previous) - now + (consume == 0 and 1 or 0))
else
  retry = math.max(1, saved_bucket + window - now + math.ceil(window * math.max(0, count - limit) / math.max(1, count)) + (consume == 0 and 1 or 0))
end
return {1, retry, count, previous, saved_bucket, hit, size, bytes, evictions, #more}
`)

var consumeTokenBucketScript = redis.NewScript(`
local now = tonumber(ARGV[1]); local capacity = tonumber(ARGV[2]); local refill_per_minute = tonumber(ARGV[3]); local ttl = tonumber(ARGV[4]); local max_cleanup = tonumber(ARGV[5])
local index = KEYS[2]; local sizes = KEYS[3]; local stats = KEYS[4]; local groups = KEYS[5]; local reverse = KEYS[6]; local group = ARGV[6]
local redis_time = redis.call('TIME'); local expiry_now = tonumber(redis_time[1]) * 1000 + math.floor(tonumber(redis_time[2]) / 1000)
local removed = redis.call('ZRANGEBYSCORE', index, '-inf', expiry_now, 'LIMIT', 0, max_cleanup)
local evictions = 0
for _, expired_key in ipairs(removed) do
  local old_bytes = tonumber(redis.call('HGET', sizes, expired_key)) or 0
  redis.call('HDEL', sizes, expired_key); redis.call('ZREM', index, expired_key)
  redis.call('ZREM', ARGV[8], expired_key)
  local owner = redis.call('HGET', reverse, expired_key)
  if owner then
    local owner_members = ARGV[7] .. owner
    redis.call('SREM', owner_members, expired_key)
    if redis.call('SCARD', owner_members) == 0 then redis.call('DEL', owner_members); redis.call('ZREM', groups, owner) end
    redis.call('HDEL', reverse, expired_key)
  end
  redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -old_bytes)
  evictions = evictions + 1
end
local group_members = ARGV[7] .. group
redis.call('ZADD', groups, expiry_now + 1, group)
if redis.call('SADD', group_members, KEYS[1]) == 1 then redis.call('HSET', reverse, KEYS[1], group) end
while redis.call('ZCARD', groups) > 100000 do
  local victim = redis.call('ZRANGE', groups, 0, 0)[1]
  if not victim then break end
  local victim_members = ARGV[7] .. victim
  local victim_keys = redis.call('SMEMBERS', victim_members)
  for _, victim_key in ipairs(victim_keys) do
    local old_bytes = tonumber(redis.call('HGET', sizes, victim_key)) or 0
    if redis.call('EXISTS', victim_key) == 1 then redis.call('DEL', victim_key) end
    redis.call('ZREM', index, victim_key); redis.call('HDEL', sizes, victim_key); redis.call('HDEL', reverse, victim_key)
    redis.call('ZREM', ARGV[8], victim_key)
    redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -old_bytes)
  end
  redis.call('DEL', victim_members); redis.call('ZREM', groups, victim)
  evictions = evictions + 1
end
local saved_tokens = tonumber(redis.call('HGET', KEYS[1], 'bucket_tokens'))
local saved_updated_at = tonumber(redis.call('HGET', KEYS[1], 'bucket_updated_at'))
local hit = saved_tokens and 1 or 0
if not saved_tokens then saved_tokens = capacity; saved_updated_at = now end
local elapsed = math.max(0, now - saved_updated_at)
local tokens = math.min(capacity, saved_tokens + elapsed * refill_per_minute / 60000)
local limited = 0; local retry = 0
if tokens >= 1 then
  tokens = tokens - 1
else
  limited = 1
  retry = math.max(1, math.ceil((1 - tokens) * 60000 / refill_per_minute))
end
redis.call('HSET', KEYS[1], 'bucket_tokens', tokens, 'bucket_updated_at', now)
redis.call('PEXPIRE', KEYS[1], ttl)
local payload_bytes = string.len(KEYS[1]) + 45 + string.len(tostring(tokens)) + string.len(tostring(now))
local old_bytes = tonumber(redis.call('HGET', sizes, KEYS[1])) or 0
if not redis.call('ZSCORE', index, KEYS[1]) then redis.call('HINCRBY', stats, 'size', 1) end
redis.call('HINCRBY', stats, 'bytes', payload_bytes - old_bytes)
redis.call('HSET', sizes, KEYS[1], payload_bytes)
redis.call('ZADD', index, expiry_now + ttl, KEYS[1])
redis.call('ZREM', ARGV[8], KEYS[1])
local size = tonumber(redis.call('HGET', stats, 'size')) or 0
local bytes = tonumber(redis.call('HGET', stats, 'bytes')) or 0
if evictions > 0 then redis.call('HINCRBY', stats, 'evictions', evictions) end
local more = redis.call('ZRANGEBYSCORE', index, '-inf', expiry_now, 'LIMIT', 0, 1)
return {limited, retry, tokens, now, hit, size, bytes, evictions, #more}
`)

var reconcileRateCacheScript = redis.NewScript(`
local index = KEYS[1]; local sizes = KEYS[2]; local stats = KEYS[3]; local groups = KEYS[4]; local reverse = KEYS[5]; local legacy = KEYS[6]; local members_prefix = ARGV[1]
local redis_time = redis.call('TIME'); local expiry_now = tonumber(redis_time[1]) * 1000 + math.floor(tonumber(redis_time[2]) / 1000)
local evictions = 0
for i = 7, #KEYS do
  local key = KEYS[i]; local expires = tonumber(redis.call('ZSCORE', index, key))
  if expires then
  local exists = redis.call('EXISTS', key)
  if exists == 0 then
    local bytes = tonumber(redis.call('HGET', sizes, key)) or 0
    redis.call('HDEL', sizes, key); redis.call('ZREM', index, key)
    redis.call('ZREM', legacy, key)
    local owner = redis.call('HGET', reverse, key)
    if owner then
      local owner_members = members_prefix .. owner
      redis.call('SREM', owner_members, key); redis.call('HDEL', reverse, key)
      if redis.call('SCARD', owner_members) == 0 then redis.call('DEL', owner_members); redis.call('ZREM', groups, owner) end
    end
    redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -bytes)
    evictions = evictions + 1
  elseif expires <= expiry_now then
    local ttl = redis.call('PTTL', key)
    if ttl <= 0 then
      local bytes = tonumber(redis.call('HGET', sizes, key)) or 0
      redis.call('DEL', key); redis.call('HDEL', sizes, key); redis.call('ZREM', index, key)
      redis.call('ZREM', legacy, key)
      local owner = redis.call('HGET', reverse, key)
      if owner then
        local owner_members = members_prefix .. owner
        redis.call('SREM', owner_members, key); redis.call('HDEL', reverse, key)
        if redis.call('SCARD', owner_members) == 0 then redis.call('DEL', owner_members); redis.call('ZREM', groups, owner) end
      end
      redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -bytes)
      evictions = evictions + 1
    else
      redis.call('ZADD', index, expiry_now + ttl, key)
    end
  end
  end
end
local size = tonumber(redis.call('HGET', stats, 'size')) or 0
local bytes = tonumber(redis.call('HGET', stats, 'bytes')) or 0
if evictions > 0 then redis.call('HINCRBY', stats, 'evictions', evictions) end
return {size, bytes, evictions}
`)

var indexLegacyRateCacheKeyScript = redis.NewScript(`
local key = KEYS[1]; local index = KEYS[2]; local sizes = KEYS[3]; local stats = KEYS[4]; local legacy = KEYS[5]
if redis.call('EXISTS', key) == 0 then return 0 end
local ttl = redis.call('PTTL', key)
if ttl < 0 then return -1 end
local redis_time = redis.call('TIME'); local expiry_now = tonumber(redis_time[1]) * 1000 + math.floor(tonumber(redis_time[2]) / 1000)
local values = redis.call('HGETALL', key); local bytes = string.len(key)
for i = 1, #values, 2 do bytes = bytes + string.len(values[i]) + string.len(values[i + 1]) end
local old_bytes = tonumber(redis.call('HGET', sizes, key)) or 0
if not redis.call('ZSCORE', index, key) then redis.call('HINCRBY', stats, 'size', 1) end
redis.call('HINCRBY', stats, 'bytes', bytes - old_bytes)
redis.call('HSET', sizes, key, bytes)
redis.call('ZADD', index, expiry_now + ttl, key)
redis.call('ZADD', legacy, expiry_now + ttl, key)
while redis.call('ZCARD', legacy) > 100000 do
  local victim = redis.call('ZRANGE', legacy, 0, 0)[1]
  if not victim then break end
  local old_bytes = tonumber(redis.call('HGET', sizes, victim)) or 0
  redis.call('DEL', victim); redis.call('ZREM', index, victim); redis.call('ZREM', legacy, victim); redis.call('HDEL', sizes, victim)
  redis.call('HINCRBY', stats, 'size', -1); redis.call('HINCRBY', stats, 'bytes', -old_bytes); redis.call('HINCRBY', stats, 'evictions', 1)
end
return 1
`)

func (c *rateCache) refreshMetrics() {
	c.metricsMu.Lock()
	defer c.metricsMu.Unlock()
	c.mu.Lock()
	client, prefix, _, enabled := c.externalLocked()
	if !enabled || client == nil || c.degraded {
		c.sweepLocalLocked(time.Now().UnixMilli(), 1000)
		c.updateLocalMetricGaugesLocked(time.Now().UnixMilli())
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	indexKey, sizesKey, statsKey := rateCacheIndexKeys(prefix)
	groupsKey, reverseKey, membersPrefix := rateCacheGroupKeys(prefix)
	legacyKey := indexKey[:len(indexKey)-len(":expiry")] + ":legacy"
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	ready, err := c.migrateLegacyRateCacheIndex(ctx, client, prefix, indexKey, sizesKey, statsKey)
	if err != nil || !ready {
		metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(1)
		return
	}
	complete, err := c.reconcileRedisCacheBatch(ctx, client, indexKey, sizesKey, statsKey, groupsKey, reverseKey, legacyKey, membersPrefix)
	if err != nil || !complete {
		metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(1)
		return
	}
	var size, bytes int64
	stats, err := client.HMGet(ctx, statsKey, "size", "bytes", "evictions").Result()
	if err != nil || len(stats) != 3 {
		metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(1)
		return
	}
	if stats[0] != nil {
		size, err = redisInt(stats[0])
	}
	if err == nil && stats[1] != nil {
		bytes, err = redisInt(stats[1])
	}
	evictions, evictionErr := int64(0), error(nil)
	if stats[2] != nil {
		evictions, evictionErr = redisInt(stats[2])
	}
	if err != nil || evictionErr != nil || size < 0 || bytes < 0 || evictions < 0 {
		metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(1)
		return
	}
	if evictions >= c.redisEvictionsSeen {
		metrics.CacheEvictions.WithLabelValues("rate_limit").Add(float64(evictions - c.redisEvictionsSeen))
	}
	c.redisEvictionsSeen = evictions
	metrics.CacheSize.WithLabelValues("rate_limit").Set(float64(size))
	metrics.CacheBytes.WithLabelValues("rate_limit").Set(float64(bytes))
	metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(0)
}

func (c *rateCache) reconcileRedisCacheBatch(ctx context.Context, client *redis.Client, indexKey, sizesKey, statsKey, groupsKey, reverseKey, legacyKey, membersPrefix string) (bool, error) {
	if len(c.redisVerifyPending) == 0 {
		members, next, err := client.ZScan(ctx, indexKey, c.redisVerifyCursor, "*", 100).Result()
		if err != nil {
			return false, err
		}
		for index := 0; index+1 < len(members); index += 2 {
			c.redisVerifyPending = append(c.redisVerifyPending, members[index])
		}
		c.redisVerifyPendingCursor = next
	}
	count := min(len(c.redisVerifyPending), 100)
	keys := make([]string, 6, 6+count)
	keys[0], keys[1], keys[2], keys[3], keys[4], keys[5] = indexKey, sizesKey, statsKey, groupsKey, reverseKey, legacyKey
	keys = append(keys, c.redisVerifyPending[:count]...)
	c.redisVerifyPending = c.redisVerifyPending[count:]
	if count > 0 {
		result, err := reconcileRateCacheScript.Run(ctx, client, keys, membersPrefix).Slice()
		if err != nil || len(result) != 3 {
			if err == nil {
				err = fmt.Errorf("unexpected cache reconciliation response")
			}
			return false, err
		}
		evictions, err := redisInt(result[2])
		if err != nil || evictions < 0 {
			return false, fmt.Errorf("unexpected cache eviction count")
		}
	}
	if len(c.redisVerifyPending) > 0 {
		return false, nil
	}
	c.redisVerifyCursor = c.redisVerifyPendingCursor
	return c.redisVerifyCursor == 0, nil
}

func (c *rateCache) migrateLegacyRateCacheIndex(ctx context.Context, client *redis.Client, prefix, indexKey, sizesKey, statsKey string) (bool, error) {
	versionKey := prefix + "rate:index:version"
	version, err := client.Get(ctx, versionKey).Result()
	if err == nil && version == "2" {
		return true, nil
	}
	if err != nil && err != redis.Nil {
		return false, err
	}
	if len(c.redisScanPending) == 0 {
		keys, next, err := client.Scan(ctx, c.redisScanCursor, redisGlobPrefix(prefix)+"rate:*", 100).Result()
		if err != nil {
			return false, err
		}
		for _, key := range keys {
			if !strings.HasPrefix(key, prefix+"rate:index:") && !strings.HasPrefix(key, prefix+"rate:identity:") {
				c.redisScanPending = append(c.redisScanPending, key)
			}
		}
		c.redisScanPendingCursor = next
	}
	batchCount := min(len(c.redisScanPending), 100)
	filtered := c.redisScanPending[:batchCount]
	c.redisScanPending = c.redisScanPending[batchCount:]
	if len(filtered) > 0 {
		pipeline := client.Pipeline()
		ttls := make([]*redis.DurationCmd, len(filtered))
		for i, key := range filtered {
			ttls[i] = pipeline.PTTL(ctx, key)
		}
		if _, err := pipeline.Exec(ctx); err != nil && err != redis.Nil {
			return false, err
		}
		importPipeline := client.Pipeline()
		imports := make([]*redis.Cmd, len(filtered))
		for i, key := range filtered {
			if ttls[i].Err() != nil {
				return false, ttls[i].Err()
			}
			ttl := ttls[i].Val()
			if ttl == -2*time.Millisecond {
				continue
			}
			if ttl <= 0 {
				return false, fmt.Errorf("legacy rate-limit cache entry has no finite TTL")
			}
			imports[i] = indexLegacyRateCacheKeyScript.Run(ctx, importPipeline, []string{key, indexKey, sizesKey, statsKey, indexKey[:len(indexKey)-len(":expiry")] + ":legacy"})
		}
		if _, err := importPipeline.Exec(ctx); err != nil && err != redis.Nil {
			return false, err
		}
		for _, command := range imports {
			if command == nil {
				continue
			}
			result, err := command.Int64()
			if err != nil {
				return false, err
			}
			if result < 0 {
				return false, fmt.Errorf("legacy rate-limit cache entry has no finite TTL")
			}
		}
	}
	if len(c.redisScanPending) > 0 {
		return false, nil
	}
	c.redisScanCursor = c.redisScanPendingCursor
	if c.redisScanCursor != 0 {
		return false, nil
	}
	if err := client.Set(ctx, versionKey, "2", 0).Err(); err != nil {
		return false, err
	}
	// Start index reconciliation on the next scrape to keep each scan bounded.
	return false, nil
}

func redisGlobPrefix(prefix string) string {
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]").Replace(prefix)
}

func (c *rateCache) consume(db *database.DB, clientKey, class string, limit int, window time.Duration, now time.Time) (time.Duration, error) {
	if limit <= 0 || window <= 0 {
		return 0, fmt.Errorf("rate limit and window must be positive")
	}
	if db == nil {
		return 0, fmt.Errorf("rate-limit database is unavailable")
	}
	storageKey, err := db.RateLimitKey(clientKey, class)
	if err != nil {
		return 0, err
	}
	identityGroup, err := db.RateLimitIdentityKey(clientKey)
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	client, prefix, _, enabled := c.externalLocked()
	if !enabled {
		c.mu.Unlock()
		return db.ConsumeRateLimit(clientKey, class, limit, window, now)
	}
	if c.degraded || client == nil {
		c.mu.Unlock()
		if err := c.seedLocalFromDatabase(db, storageKey, class, identityGroup); err != nil {
			return 0, err
		}
		wait := c.localConsumeGroup(storageKey, class, identityGroup, limit, window, now)
		db.QueueRateLimitSnapshot(storageKey, c.localSnapshot(storageKey, class, identityGroup, now))
		return wait, nil
	}
	key := prefix + "rate:" + storageKey
	indexKey, sizesKey, statsKey := rateCacheIndexKeys(prefix)
	groupsKey, reverseKey, membersPrefix := rateCacheGroupKeys(prefix)
	legacyKey := indexKey[:len(indexKey)-len(":expiry")] + ":legacy"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	keyTTL := max(48*time.Hour, window*2)
	result, err := consumeRateScript.Run(ctx, client, []string{key, indexKey, sizesKey, statsKey, groupsKey, reverseKey}, now.UnixMilli(), window.Milliseconds(), limit, 1, keyTTL.Milliseconds(), 100, identityGroup, membersPrefix, legacyKey).Slice()
	if err == nil {
		if len(result) != 10 {
			err = fmt.Errorf("unexpected rate-limit cache response length %d", len(result))
		} else {
			limited, limitedErr := redisInt(result[0])
			retry, retryErr := redisInt(result[1])
			count, countErr := redisInt(result[2])
			previous, previousErr := redisInt(result[3])
			windowStart, windowErr := redisInt(result[4])
			hit, hitErr := redisInt(result[5])
			size, sizeErr := redisInt(result[6])
			bytes, bytesErr := redisInt(result[7])
			evictions, evictionsErr := redisInt(result[8])
			more, moreErr := redisInt(result[9])
			if limitedErr != nil {
				err = limitedErr
			} else if retryErr != nil {
				err = retryErr
			} else if countErr != nil {
				err = countErr
			} else if previousErr != nil {
				err = previousErr
			} else if windowErr != nil {
				err = windowErr
			} else if hitErr != nil || sizeErr != nil || bytesErr != nil || evictionsErr != nil || moreErr != nil {
				err = fmt.Errorf("unexpected rate-limit cache metrics response")
			} else if limited != 0 && limited != 1 {
				err = fmt.Errorf("unexpected rate-limit cache status %d", limited)
			} else if retry < 0 || count < 0 || previous < 0 || windowStart < 0 || size < 0 || bytes < 0 || evictions < 0 {
				err = fmt.Errorf("unexpected negative rate-limit retry time %d", retry)
			} else {
				recordRateCacheMetrics(hit, more == 0)
				db.QueueRateLimitSnapshot(storageKey, database.RateLimitCounter{IdentityKey: identityGroup, IdentityUpdatedAt: now.UnixMilli(), Count: count, Previous: previous, WindowStart: windowStart / 1000, UpdatedAt: now.Unix()})
				if limited == 1 {
					return time.Duration(retry) * time.Millisecond, nil
				}
				return 0, nil
			}
		}
	}
	c.markDegraded(err)
	if err := c.seedLocalFromDatabase(db, storageKey, class, identityGroup); err != nil {
		return 0, err
	}
	wait := c.localConsumeGroup(storageKey, class, identityGroup, limit, window, now)
	db.QueueRateLimitSnapshot(storageKey, c.localSnapshot(storageKey, class, identityGroup, now))
	return wait, nil
}

func (c *rateCache) consumeTokenBucket(db *database.DB, clientKey, class string, capacity int, refillPerMinute float64, now time.Time) (time.Duration, error) {
	if capacity <= 0 || refillPerMinute <= 0 {
		return 0, fmt.Errorf("rate limit capacity and refill rate must be positive")
	}
	if db == nil {
		return 0, fmt.Errorf("rate-limit database is unavailable")
	}
	storageKey, err := db.RateLimitKey(clientKey, class)
	if err != nil {
		return 0, err
	}
	identityGroup, err := db.RateLimitIdentityKey(clientKey)
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	client, prefix, _, enabled := c.externalLocked()
	if !enabled {
		c.mu.Unlock()
		return db.ConsumeRateLimitTokenBucket(clientKey, class, capacity, refillPerMinute, now)
	}
	if c.degraded || client == nil {
		c.mu.Unlock()
		if err := c.seedLocalFromDatabase(db, storageKey, class, identityGroup); err != nil {
			return 0, err
		}
		wait := c.localConsumeTokenBucketGroup(storageKey, class, identityGroup, capacity, refillPerMinute, now)
		db.QueueRateLimitSnapshot(storageKey, c.localSnapshot(storageKey, class, identityGroup, now))
		return wait, nil
	}
	key := prefix + "rate:" + storageKey
	indexKey, sizesKey, statsKey := rateCacheIndexKeys(prefix)
	groupsKey, reverseKey, membersPrefix := rateCacheGroupKeys(prefix)
	legacyKey := indexKey[:len(indexKey)-len(":expiry")] + ":legacy"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	keyTTL := 48 * time.Hour
	result, err := consumeTokenBucketScript.Run(ctx, client, []string{key, indexKey, sizesKey, statsKey, groupsKey, reverseKey}, now.UnixMilli(), capacity, refillPerMinute, keyTTL.Milliseconds(), 100, identityGroup, membersPrefix, legacyKey).Slice()
	if err == nil {
		if len(result) != 9 {
			err = fmt.Errorf("unexpected token-bucket cache response length %d", len(result))
		} else {
			limited, limitedErr := redisInt(result[0])
			retry, retryErr := redisInt(result[1])
			tokens, tokensErr := redisFloat(result[2])
			updatedAt, updatedErr := redisInt(result[3])
			hit, hitErr := redisInt(result[4])
			size, sizeErr := redisInt(result[5])
			bytes, bytesErr := redisInt(result[6])
			evictions, evictionsErr := redisInt(result[7])
			more, moreErr := redisInt(result[8])
			if limitedErr != nil || retryErr != nil || tokensErr != nil || updatedErr != nil || hitErr != nil || sizeErr != nil || bytesErr != nil || evictionsErr != nil || moreErr != nil {
				err = fmt.Errorf("invalid token-bucket cache result")
			} else if (limited != 0 && limited != 1) || retry < 0 || tokens < 0 || tokens > float64(capacity) || updatedAt < 0 || size < 0 || bytes < 0 || evictions < 0 || more < 0 {
				err = fmt.Errorf("out-of-range token-bucket cache result")
			} else {
				recordRateCacheMetrics(hit, more == 0)
				db.QueueRateLimitSnapshot(storageKey, database.RateLimitCounter{IdentityKey: identityGroup, IdentityUpdatedAt: updatedAt, WindowStart: updatedAt / 1000, UpdatedAt: updatedAt / 1000, BucketTokens: tokens, BucketUpdatedAt: updatedAt})
				if limited == 1 {
					return time.Duration(retry) * time.Millisecond, nil
				}
				return 0, nil
			}
		}
	}
	c.markDegraded(err)
	if err := c.seedLocalFromDatabase(db, storageKey, class, identityGroup); err != nil {
		return 0, err
	}
	wait := c.localConsumeTokenBucketGroup(storageKey, class, identityGroup, capacity, refillPerMinute, now)
	db.QueueRateLimitSnapshot(storageKey, c.localSnapshot(storageKey, class, identityGroup, now))
	return wait, nil
}

func (c *rateCache) check(db *database.DB, clientKey, class string, limit int, window time.Duration, now time.Time) (time.Duration, error) {
	if db == nil {
		return 0, fmt.Errorf("rate-limit database is unavailable")
	}
	storageKey, err := db.RateLimitKey(clientKey, class)
	if err != nil {
		return 0, err
	}
	identityGroup, err := db.RateLimitIdentityKey(clientKey)
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	client, prefix, _, enabled := c.externalLocked()
	if !enabled {
		c.mu.Unlock()
		return db.CheckRateLimit(clientKey, class, limit, window, now)
	}
	if c.degraded || client == nil {
		c.mu.Unlock()
		if err := c.seedLocalFromDatabase(db, storageKey, class, identityGroup); err != nil {
			return 0, err
		}
		wait := c.localCheckGroup(storageKey, class, identityGroup, limit, window, now)
		db.QueueRateLimitSnapshot(storageKey, c.localSnapshot(storageKey, class, identityGroup, now))
		return wait, nil
	}
	key := prefix + "rate:" + storageKey
	indexKey, sizesKey, statsKey := rateCacheIndexKeys(prefix)
	groupsKey, reverseKey, membersPrefix := rateCacheGroupKeys(prefix)
	legacyKey := indexKey[:len(indexKey)-len(":expiry")] + ":legacy"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	keyTTL := max(48*time.Hour, window*2)
	result, err := consumeRateScript.Run(ctx, client, []string{key, indexKey, sizesKey, statsKey, groupsKey, reverseKey}, now.UnixMilli(), window.Milliseconds(), limit, 0, keyTTL.Milliseconds(), 100, identityGroup, membersPrefix, legacyKey).Slice()
	if err == nil {
		if len(result) != 10 {
			err = fmt.Errorf("unexpected rate-limit cache response length %d", len(result))
		} else {
			limited, limitedErr := redisInt(result[0])
			retry, retryErr := redisInt(result[1])
			count, countErr := redisInt(result[2])
			previous, previousErr := redisInt(result[3])
			windowStart, windowErr := redisInt(result[4])
			hit, hitErr := redisInt(result[5])
			size, sizeErr := redisInt(result[6])
			bytes, bytesErr := redisInt(result[7])
			evictions, evictionsErr := redisInt(result[8])
			more, moreErr := redisInt(result[9])
			if limitedErr != nil {
				err = limitedErr
			} else if retryErr != nil {
				err = retryErr
			} else if countErr != nil {
				err = countErr
			} else if previousErr != nil {
				err = previousErr
			} else if windowErr != nil {
				err = windowErr
			} else if hitErr != nil || sizeErr != nil || bytesErr != nil || evictionsErr != nil || moreErr != nil {
				err = fmt.Errorf("unexpected rate-limit cache metrics response")
			} else if limited != 0 && limited != 1 {
				err = fmt.Errorf("unexpected rate-limit cache status %d", limited)
			} else if retry < 0 || count < 0 || previous < 0 || windowStart < 0 || size < 0 || bytes < 0 || evictions < 0 {
				err = fmt.Errorf("unexpected negative rate-limit retry time %d", retry)
			} else {
				recordRateCacheMetrics(hit, more == 0)
				db.QueueRateLimitSnapshot(storageKey, database.RateLimitCounter{IdentityKey: identityGroup, IdentityUpdatedAt: now.UnixMilli(), Count: count, Previous: previous, WindowStart: windowStart / 1000, UpdatedAt: now.Unix()})
				if limited == 1 {
					return time.Duration(retry) * time.Millisecond, nil
				}
				return 0, nil
			}
		}
	}
	c.markDegraded(err)
	if err := c.seedLocalFromDatabase(db, storageKey, class, identityGroup); err != nil {
		return 0, err
	}
	wait := c.localCheckGroup(storageKey, class, identityGroup, limit, window, now)
	db.QueueRateLimitSnapshot(storageKey, c.localSnapshot(storageKey, class, identityGroup, now))
	return wait, nil
}

func (c *rateCache) seedLocalFromDatabase(db *database.DB, key, class, identityGroup string) error {
	localKey := key + "\x00" + class
	c.mu.Lock()
	_, exists := c.local[localKey]
	c.mu.Unlock()
	if exists {
		return nil
	}
	counter, found, err := db.GetRateLimitSnapshot(key)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	c.mu.Lock()
	if _, exists := c.local[localKey]; !exists {
		if counter.IdentityKey != "" {
			identityGroup = counter.IdentityKey
		}
		seed := rateCounter{identityGroup: identityGroup, windowStart: counter.WindowStart, count: counter.Count, previous: counter.Previous, updatedAt: counter.UpdatedAt * 1000, bucketTokens: counter.BucketTokens, bucketUpdatedAt: counter.BucketUpdatedAt}
		c.storeLocalLocked(localKey, seed, time.Now().Add(48*time.Hour))
	}
	c.mu.Unlock()
	return nil
}

func (c *rateCache) localSnapshot(key, class, identityGroup string, now time.Time) database.RateLimitCounter {
	c.mu.Lock()
	counter := c.local[key+"\x00"+class]
	c.mu.Unlock()
	windowStart := counter.windowStart
	updatedAt := counter.updatedAt / 1000
	if counter.bucketUpdatedAt > 0 {
		if windowStart == 0 {
			windowStart = counter.bucketUpdatedAt / 1000
		}
		if updatedAt == 0 {
			updatedAt = counter.bucketUpdatedAt / 1000
		}
	}
	if windowStart == 0 {
		windowStart = now.Unix()
	}
	if updatedAt == 0 {
		updatedAt = now.Unix()
	}
	return database.RateLimitCounter{IdentityKey: identityGroup, IdentityUpdatedAt: now.UnixMilli(), Count: counter.count, Previous: counter.previous, WindowStart: windowStart, UpdatedAt: updatedAt, BucketTokens: counter.bucketTokens, BucketUpdatedAt: counter.bucketUpdatedAt}
}

func (c *rateCache) localConsumeTokenBucket(client, class string, capacity int, refillPerMinute float64, now time.Time) time.Duration {
	return c.localConsumeTokenBucketGroup(client, class, client, capacity, refillPerMinute, now)
}

func (c *rateCache) localConsumeTokenBucketGroup(client, class, identityGroup string, capacity int, refillPerMinute float64, now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweepLocalLocked(now.UnixMilli(), 100)
	key := client + "\x00" + class
	counter, found := c.local[key]
	if found {
		metrics.CacheHits.WithLabelValues("rate_limit").Inc()
	} else {
		metrics.CacheMisses.WithLabelValues("rate_limit").Inc()
	}
	if !found || counter.bucketUpdatedAt <= 0 {
		counter.bucketTokens = float64(capacity)
		counter.bucketUpdatedAt = now.UnixMilli()
	}
	elapsed := now.UnixMilli() - counter.bucketUpdatedAt
	if elapsed < 0 {
		elapsed = 0
	}
	tokens := math.Min(float64(capacity), counter.bucketTokens+float64(elapsed)*refillPerMinute/60000)
	wait := time.Duration(0)
	if tokens >= 1 {
		tokens--
	} else {
		wait = time.Duration(math.Max(1, math.Ceil((1-tokens)*60000/refillPerMinute))) * time.Millisecond
	}
	counter.bucketTokens = tokens
	counter.bucketUpdatedAt = now.UnixMilli()
	counter.identityGroup = identityGroup
	c.storeLocalLocked(key, counter, now.Add(48*time.Hour))
	c.updateLocalMetricGaugesLocked(now.UnixMilli())
	return wait
}

func (c *rateCache) localConsume(client, class string, limit int, window time.Duration, now time.Time) time.Duration {
	return c.localConsumeGroup(client, class, client, limit, window, now)
}

func (c *rateCache) localConsumeGroup(client, class, identityGroup string, limit int, window time.Duration, now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.localCounterGroupLocked(client, class, identityGroup, limit, window, now, true)
}

func (c *rateCache) localCheck(client, class string, limit int, window time.Duration, now time.Time) time.Duration {
	return c.localCheckGroup(client, class, client, limit, window, now)
}

func (c *rateCache) localCheckGroup(client, class, identityGroup string, limit int, window time.Duration, now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.localCounterGroupLocked(client, class, identityGroup, limit, window, now, false)
}

func (c *rateCache) localCounterGroupLocked(client, class, identityGroup string, limit int, window time.Duration, now time.Time, consume bool) time.Duration {
	c.sweepLocalLocked(now.UnixMilli(), 100)
	windowSeconds := int64(window / time.Second)
	if windowSeconds <= 0 {
		return 0
	}
	windowStart := now.Unix() / windowSeconds * windowSeconds
	key := client + "\x00" + class
	counter := c.local[key]
	_, hit := c.local[key]
	if hit {
		metrics.CacheHits.WithLabelValues("rate_limit").Inc()
	} else {
		metrics.CacheMisses.WithLabelValues("rate_limit").Inc()
	}
	counter.identityGroup = identityGroup
	if counter.windowStart == 0 {
		counter.windowStart = windowStart
	} else if windowStart > counter.windowStart {
		if windowStart-counter.windowStart >= windowSeconds*2 {
			counter.previous = 0
		} else {
			counter.previous = counter.count
		}
		counter.count = 0
		counter.windowStart = windowStart
	}
	elapsed := now.Unix() - counter.windowStart
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > windowSeconds {
		elapsed = windowSeconds
	}
	candidate := counter.count
	if consume {
		candidate++
	}
	weighted := float64(counter.previous)*(1-float64(elapsed)/float64(windowSeconds)) + float64(candidate)
	if consume {
		counter.count++
	}
	counter.updatedAt = now.UnixMilli()
	c.storeLocalLocked(key, counter, now.Add(max(48*time.Hour, window*2)))
	c.updateLocalMetricGaugesLocked(now.UnixMilli())
	blocked := weighted > float64(limit)
	if !consume {
		blocked = weighted >= float64(limit)
	}
	if !blocked {
		return 0
	}
	if counter.previous > 0 && counter.count <= int64(limit) {
		needed := float64(windowSeconds) * float64(counter.previous+counter.count-int64(limit)) / float64(counter.previous)
		wait := counter.windowStart + int64(math.Ceil(needed)) - now.Unix()
		if !consume {
			wait++
		}
		return max(time.Second, time.Duration(wait)*time.Second)
	}
	untilBoundary := counter.windowStart + windowSeconds - now.Unix()
	extra := int64(math.Ceil(float64(windowSeconds) * math.Max(0, float64(counter.count-int64(limit))/math.Max(1, float64(counter.count)))))
	wait := untilBoundary + extra
	if !consume {
		wait++
	}
	return max(time.Second, time.Duration(wait)*time.Second)
}

func (c *rateCache) storeLocalLocked(key string, counter rateCounter, expires time.Time) {
	if old, ok := c.local[key]; ok && old.identityGroup != "" && old.identityGroup != counter.identityGroup {
		c.removeLocalCounterFromGroupLocked(old.identityGroup, key)
	}
	if counter.identityGroup != "" {
		c.touchLocalGroupLocked(counter.identityGroup, key)
	}
	if old, ok := c.local[key]; ok {
		c.localBytes -= rateCounterLogicalBytes(key, old)
	}
	c.local[key] = counter
	c.localBytes += rateCounterLogicalBytes(key, counter)
	deadline := expires.UnixMilli()
	entry := c.localExpiryEntries[key]
	if entry == nil {
		entry = &rateExpiry{key: key, deadline: deadline}
		c.localExpiryEntries[key] = entry
		heap.Push(&c.localQueue, entry)
	} else {
		entry.deadline = deadline
		heap.Fix(&c.localQueue, entry.index)
	}
	c.localExpiry[key] = deadline
}

func (c *rateCache) touchLocalGroupLocked(identityGroup, counterKey string) {
	if c.localGroups == nil {
		c.localGroups = make(map[string]map[string]struct{})
	}
	if c.localGroupLRU == nil {
		c.localGroupLRU = list.New()
	}
	if c.localGroupEntries == nil {
		c.localGroupEntries = make(map[string]*list.Element)
	}
	group := c.localGroups[identityGroup]
	if group == nil {
		group = make(map[string]struct{})
		c.localGroups[identityGroup] = group
	}
	group[counterKey] = struct{}{}
	if entry := c.localGroupEntries[identityGroup]; entry != nil {
		c.localGroupLRU.MoveToFront(entry)
	} else {
		c.localGroupEntries[identityGroup] = c.localGroupLRU.PushFront(identityGroup)
	}
	for c.localGroupLRU.Len() > maxRateLimitIdentityGroups {
		entry := c.localGroupLRU.Back()
		if entry == nil {
			return
		}
		victim := entry.Value.(string)
		c.localGroupLRU.Remove(entry)
		delete(c.localGroupEntries, victim)
		for key := range c.localGroups[victim] {
			if counter, exists := c.local[key]; exists {
				c.localBytes -= rateCounterLogicalBytes(key, counter)
			}
			if expiry := c.localExpiryEntries[key]; expiry != nil && expiry.index >= 0 {
				heap.Remove(&c.localQueue, expiry.index)
			}
			delete(c.local, key)
			delete(c.localExpiry, key)
			delete(c.localExpiryEntries, key)
		}
		delete(c.localGroups, victim)
		metrics.CacheEvictions.WithLabelValues("rate_limit").Inc()
	}
}

func (c *rateCache) sweepLocalLocked(now int64, maximum int) {
	removed := 0
	for len(c.localQueue) > 0 && c.localQueue[0].deadline <= now && removed < maximum {
		entry := heap.Pop(&c.localQueue).(*rateExpiry)
		if c.localExpiryEntries[entry.key] != entry || c.localExpiry[entry.key] != entry.deadline {
			continue
		}
		if counter, exists := c.local[entry.key]; exists {
			c.localBytes -= rateCounterLogicalBytes(entry.key, counter)
			if counter.identityGroup != "" {
				c.removeLocalCounterFromGroupLocked(counter.identityGroup, entry.key)
			}
			delete(c.local, entry.key)
			delete(c.localExpiry, entry.key)
			delete(c.localExpiryEntries, entry.key)
			metrics.CacheEvictions.WithLabelValues("rate_limit").Inc()
			removed++
		}
	}
}

func (c *rateCache) removeLocalCounterFromGroupLocked(identityGroup, counterKey string) {
	group := c.localGroups[identityGroup]
	if group == nil {
		return
	}
	delete(group, counterKey)
	if len(group) != 0 {
		return
	}
	delete(c.localGroups, identityGroup)
	if entry := c.localGroupEntries[identityGroup]; entry != nil {
		c.localGroupLRU.Remove(entry)
		delete(c.localGroupEntries, identityGroup)
	}
}

func (c *rateCache) updateLocalMetricGaugesLocked(now int64) bool {
	if len(c.localQueue) > 0 && c.localQueue[0].deadline <= now {
		metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(1)
		return false
	}
	metrics.CacheSize.WithLabelValues("rate_limit").Set(float64(len(c.local)))
	metrics.CacheBytes.WithLabelValues("rate_limit").Set(float64(max(c.localBytes, 0)))
	metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(0)
	return true
}

func rateCounterLogicalBytes(key string, counter rateCounter) int64 {
	return int64(len(key) + 37 + len(strconv.FormatInt(counter.windowStart, 10)) + len(strconv.FormatInt(counter.count, 10)) + len(strconv.FormatInt(counter.previous, 10)) + len(strconv.FormatInt(counter.updatedAt, 10)))
}

func rateCacheIndexKeys(prefix string) (string, string, string) {
	base := prefix + "rate:index"
	return base + ":expiry", base + ":sizes", base + ":stats"
}

func rateCacheGroupKeys(prefix string) (string, string, string) {
	base := prefix + "rate:identity"
	return base + ":lru", base + ":counter-groups", base + ":group:"
}

func recordRateCacheMetrics(hit int64, noExpiredBacklog bool) {
	if hit == 1 {
		metrics.CacheHits.WithLabelValues("rate_limit").Inc()
	} else {
		metrics.CacheMisses.WithLabelValues("rate_limit").Inc()
	}
	if !noExpiredBacklog {
		metrics.CacheReconcileErrors.WithLabelValues("rate_limit").Set(1)
	}
}

func (c *rateCache) markDegraded(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.degraded = true
	c.externalHealthy = false
	c.logOnce(err)
}

func (c *rateCache) status() string {
	c.mu.Lock()
	client, _, _, enabled := c.externalLocked()
	degraded := c.degraded
	c.mu.Unlock()
	if !enabled {
		return "ok"
	}
	if degraded || client == nil {
		return "degraded"
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		c.markDegraded(err)
		return "degraded"
	}
	return "ok"
}

// healthState returns the cached configured-cache state without making a
// network request. Health handlers use this only from RefreshHealth.
func (c *rateCache) healthState() (string, bool) {
	c.mu.Lock()
	_, _, _, enabled := c.externalLocked()
	degraded := c.degraded
	reachable := c.externalHealthy
	c.mu.Unlock()
	return rateCacheHealth(enabled, reachable, degraded)
}

// probe verifies the configured cache with a bounded SET/GET/DEL round trip.
// Memory mode performs the same operations against its in-process counter map.
func (c *rateCache) probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	c.mu.Lock()
	client, prefix, _, enabled := c.externalLocked()
	if !enabled {
		key := "healthz:probe"
		c.local[key] = rateCounter{windowStart: time.Now().Unix(), count: 1}
		_, found := c.local[key]
		delete(c.local, key)
		c.mu.Unlock()
		if !found {
			return fmt.Errorf("in-process cache probe value mismatch")
		}
		return nil
	}
	c.mu.Unlock()
	if client == nil {
		err := fmt.Errorf("configured cache client is unavailable")
		c.markDegraded(err)
		return err
	}
	key := prefix + "healthz:probe"
	value := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := client.Set(ctx, key, value, time.Second).Err(); err != nil {
		c.markDegraded(err)
		return fmt.Errorf("cache probe set failed")
	}
	got, err := client.Get(ctx, key).Result()
	if err != nil {
		c.markDegraded(err)
		return fmt.Errorf("cache probe get failed")
	}
	deleteErr := client.Del(ctx, key).Err()
	if deleteErr != nil {
		c.markDegraded(deleteErr)
		return fmt.Errorf("cache probe delete failed")
	}
	if got != value {
		err := fmt.Errorf("cache probe value mismatch")
		c.markDegraded(err)
		return err
	}
	c.mu.Lock()
	c.externalHealthy = true
	c.mu.Unlock()
	return nil
}

func rateCacheHealth(enabled, reachable, fallbackActive bool) (string, bool) {
	if !enabled {
		return "ok", false
	}
	if !reachable {
		return "error", true
	}
	return "ok", fallbackActive
}

func (c *rateCache) externalLocked() (*redis.Client, string, time.Duration, bool) {
	current := config.Get()
	cfg := current.Server.Cache
	if cfg.Type != "redis" && cfg.Type != "valkey" {
		return nil, "", 0, false
	}
	key := fmt.Sprintf("%+v:%s", cfg, current.Secrets.Server.Cache.URL)
	if c.client != nil && c.clientKey == key {
		return c.client, cfg.Prefix, durationOr(cfg.TTL, time.Hour), true
	}
	if c.clientKey != key {
		c.redisScanCursor = 0
		c.redisScanPendingCursor = 0
		c.redisScanPending = nil
		c.redisVerifyCursor = 0
		c.redisVerifyPendingCursor = 0
		c.redisVerifyPending = nil
	}
	if c.client != nil {
		_ = c.client.Close()
		c.client = nil
	}
	options, err := redisOptions(cfg, current.Secrets.Server.Cache.URL)
	if err != nil {
		c.degraded = true
		c.externalHealthy = false
		c.logOnce(err)
		return nil, cfg.Prefix, 0, true
	}
	c.client = redis.NewClient(options)
	c.clientKey = key
	c.degraded = false
	c.externalHealthy = false
	return c.client, cfg.Prefix, durationOr(cfg.TTL, time.Hour), true
}

func (c *rateCache) logOnce(err error) {
	if !c.warned {
		log.Printf("WARN external rate-limit cache unavailable; using in-process counters: %v", err)
		c.warned = true
	}
}

func durationOr(value string, fallback time.Duration) time.Duration {
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return fallback
	}
	return duration
}

func redisInt(value any) (int64, error) {
	switch item := value.(type) {
	case int64:
		return item, nil
	case string:
		return strconv.ParseInt(item, 10, 64)
	default:
		return 0, fmt.Errorf("unexpected redis value %T", value)
	}
}

func redisFloat(value any) (float64, error) {
	var text string
	switch item := value.(type) {
	case float64:
		return item, nil
	case int64:
		return float64(item), nil
	case string:
		text = item
	default:
		return 0, fmt.Errorf("unexpected redis value %T", value)
	}
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, fmt.Errorf("invalid redis floating-point value")
	}
	return parsed, nil
}

func redisOptions(cfg config.CacheConfig, secretURL string) (*redis.Options, error) {
	url := cfg.URL
	if secretURL != "" {
		url = secretURL
	}
	var options *redis.Options
	if strings.TrimSpace(url) != "" {
		parsed := strings.Replace(url, "valkeys://", "rediss://", 1)
		parsed = strings.Replace(parsed, "valkey://", "redis://", 1)
		var err error
		options, err = redis.ParseURL(parsed)
		if err != nil {
			return nil, err
		}
	} else {
		options = &redis.Options{Addr: fmt.Sprintf("%s:%d", cfg.Host, cfg.Port), Username: cfg.Username, Password: cfg.Password, DB: cfg.DB}
	}
	if cfg.Password != "" && options.Password == "" {
		options.Password = cfg.Password
	}
	if cfg.Username != "" && options.Username == "" {
		options.Username = cfg.Username
	}
	options.PoolSize, options.MinIdleConns = cfg.PoolSize, cfg.MinIdle
	timeout := durationOr(cfg.Timeout, 5*time.Second)
	options.DialTimeout, options.ReadTimeout, options.WriteTimeout = timeout, timeout, timeout
	if cfg.TLS || strings.HasPrefix(url, "rediss://") || strings.HasPrefix(url, "valkeys://") {
		// #nosec G402 -- certificate verification is an explicit operator setting.
		tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.TLSSkipVerify}
		sslDir := filepath.Join(paths.GetConfigDir("zipcodes"), "ssl")
		if cfg.TLSCA != "" {
			caPath, err := cacheTLSFile(sslDir, cfg.TLSCA)
			if err != nil {
				return nil, err
			}
			data, err := os.ReadFile(caPath)
			if err != nil {
				return nil, err
			}
			roots := x509.NewCertPool()
			if !roots.AppendCertsFromPEM(data) {
				return nil, fmt.Errorf("invalid cache TLS CA")
			}
			tlsConfig.RootCAs = roots
		}
		if cfg.TLSCert != "" || cfg.TLSKey != "" {
			certPath, err := cacheTLSFile(sslDir, cfg.TLSCert)
			if err != nil {
				return nil, err
			}
			keyPath, err := cacheTLSFile(sslDir, cfg.TLSKey)
			if err != nil {
				return nil, err
			}
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, err
			}
			tlsConfig.Certificates = []tls.Certificate{cert}
		}
		options.TLSConfig = tlsConfig
	}
	return options, nil
}

func cacheTLSFile(directory, name string) (string, error) {
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return "", fmt.Errorf("cache TLS file must be a file name inside the SSL directory")
	}
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, name))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("cache TLS file must remain inside the SSL directory")
	}
	return path, nil
}
