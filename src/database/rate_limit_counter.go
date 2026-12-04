package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	RateLimitIdentityCap   = 100_000
	legacyRateLimitRowsCap = 100_000
)

// RateLimitCounter is the durable weighted-window state for one HMAC identity/class key.
type RateLimitCounter struct {
	IdentityKey       string
	IdentityUpdatedAt int64
	Count             int64
	Previous          int64
	WindowStart       int64
	UpdatedAt         int64
	BucketTokens      float64
	BucketUpdatedAt   int64
}

// GetRateLimitSnapshot returns the latest durable state for an HMAC counter key.
func (db *DB) GetRateLimitSnapshot(key string) (RateLimitCounter, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var counter RateLimitCounter
	query := fmt.Sprintf(`SELECT identity_key, count, prev_count, window_start, updated_at, bucket_tokens, bucket_updated_at FROM %s WHERE key = ?`, db.rateLimitTable())
	err := db.conn.QueryRowContext(ctx, query, key).Scan(&counter.IdentityKey, &counter.Count, &counter.Previous, &counter.WindowStart, &counter.UpdatedAt, &counter.BucketTokens, &counter.BucketUpdatedAt)
	if err == sql.ErrNoRows {
		return RateLimitCounter{}, false, nil
	}
	if err == nil && counter.IdentityKey != "" {
		groupErr := db.conn.QueryRowContext(ctx, `SELECT last_seen FROM rate_limit_identity_groups WHERE identity_key = ?`, counter.IdentityKey).Scan(&counter.IdentityUpdatedAt)
		if groupErr != nil && groupErr != sql.ErrNoRows {
			return RateLimitCounter{}, false, groupErr
		}
	}
	return counter, err == nil, err
}

func (db *DB) migrateRateLimitSchema(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(rate_limits)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primary int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(columns) == 0 {
		return nil
	}
	if columns["key"] && columns["prev_count"] && columns["window_start"] && columns["updated_at"] {
		db.rateTable = "rate_limits"
		return nil
	}
	// Preserve event rows from the earlier schema and move live counters to an additive table.
	db.rateTable = "rate_limit_counters"
	_, err = db.conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS rate_limit_counters (key TEXT PRIMARY KEY, identity_key TEXT NOT NULL DEFAULT '', count INTEGER NOT NULL DEFAULT 1, prev_count INTEGER NOT NULL DEFAULT 0, window_start INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), updated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), bucket_tokens REAL NOT NULL DEFAULT -1, bucket_updated_at INTEGER NOT NULL DEFAULT 0)`)
	return err
}

func (db *DB) ensureRateLimitBucketColumns(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(`+db.rateLimitTable()+`)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primary int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, column := range []struct {
		name string
		ddl  string
	}{
		{name: "bucket_tokens", ddl: `ALTER TABLE ` + db.rateLimitTable() + ` ADD COLUMN bucket_tokens REAL NOT NULL DEFAULT -1`},
		{name: "bucket_updated_at", ddl: `ALTER TABLE ` + db.rateLimitTable() + ` ADD COLUMN bucket_updated_at INTEGER NOT NULL DEFAULT 0`},
	} {
		if !columns[column.name] {
			if _, err := db.conn.ExecContext(ctx, column.ddl); err != nil {
				return err
			}
		}
	}
	return nil
}

func (db *DB) ensureRateLimitIdentityColumns(ctx context.Context) error {
	rows, err := db.conn.QueryContext(ctx, `PRAGMA table_info(`+db.rateLimitTable()+`)`)
	if err != nil {
		return err
	}
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primary int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !columns["identity_key"] {
		if _, err := db.conn.ExecContext(ctx, `ALTER TABLE `+db.rateLimitTable()+` ADD COLUMN identity_key TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

// ConsumeRateLimitTokenBucket atomically refills and consumes one shared token.
func (db *DB) ConsumeRateLimitTokenBucket(identity, class string, capacity int, refillPerMinute float64, now time.Time) (time.Duration, error) {
	if capacity <= 0 || refillPerMinute <= 0 {
		return 0, fmt.Errorf("rate limit capacity and refill rate must be positive")
	}
	key, err := db.RateLimitKey(identity, class)
	if err != nil {
		return 0, err
	}
	identityKey, err := db.RateLimitIdentityKey(identity)
	if err != nil {
		return 0, err
	}
	updatedAt := now.UnixMilli()
	timeout := 10 * time.Second
	if db.conn.remote {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var retry time.Duration
	err = db.Transaction(ctx, timeout, func(tx *instrumentedTx) error {
		table := db.rateLimitTable()
		if err := db.touchRateLimitIdentity(ctx, tx, identityKey, now.UnixMilli(), now.UnixMilli(), false); err != nil {
			return err
		}
		var tokens float64
		var previousUpdate int64
		query := fmt.Sprintf(`SELECT bucket_tokens, bucket_updated_at FROM %s WHERE key = ?`, table)
		err := tx.QueryRowContext(ctx, query, key).Scan(&tokens, &previousUpdate)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == sql.ErrNoRows || tokens < 0 {
			tokens = float64(capacity)
			previousUpdate = updatedAt
		}
		elapsed := updatedAt - previousUpdate
		if elapsed < 0 {
			elapsed = 0
		}
		tokens = math.Min(float64(capacity), tokens+float64(elapsed)*refillPerMinute/60000)
		if tokens >= 1 {
			tokens--
			retry = 0
		} else {
			waitMilliseconds := math.Ceil((1 - tokens) * 60000 / refillPerMinute)
			retry = time.Duration(math.Max(1, waitMilliseconds)) * time.Millisecond
		}
		query = fmt.Sprintf(`INSERT INTO %s(key, identity_key, count, prev_count, window_start, updated_at, bucket_tokens, bucket_updated_at) VALUES(?, ?, 0, 0, ?, ?, ?, ?) ON CONFLICT(key) DO UPDATE SET identity_key=excluded.identity_key, bucket_tokens=excluded.bucket_tokens, bucket_updated_at=excluded.bucket_updated_at, updated_at=excluded.updated_at`, table)
		_, err = tx.ExecContext(ctx, query, key, identityKey, now.Unix(), now.Unix(), tokens, updatedAt)
		return err
	})
	return retry, err
}

func (db *DB) rateLimitTable() string {
	if db.rateTable == "rate_limit_counters" {
		return db.rateTable
	}
	return "rate_limits"
}

func (db *DB) consumeWeightedRateLimit(identity, class string, limit int, window time.Duration, now time.Time, consume bool) (time.Duration, error) {
	if limit <= 0 || window < time.Second || window%time.Second != 0 {
		return 0, fmt.Errorf("rate limit must be positive and window must be an integer number of seconds")
	}
	key, err := db.RateLimitKey(identity, class)
	if err != nil {
		return 0, err
	}
	identityKey, err := db.RateLimitIdentityKey(identity)
	if err != nil {
		return 0, err
	}
	windowSeconds := int64(window / time.Second)
	currentStart := now.Unix() / windowSeconds * windowSeconds
	var retry time.Duration
	timeout := 10 * time.Second
	if db.conn.remote {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err = db.Transaction(ctx, timeout, func(tx *instrumentedTx) error {
		var count, previous, storedStart int64
		table := db.rateLimitTable()
		if err := db.touchRateLimitIdentity(ctx, tx, identityKey, now.UnixMilli(), now.UnixMilli(), false); err != nil {
			return err
		}
		query := fmt.Sprintf(`SELECT count, prev_count, window_start FROM %s WHERE key = ?`, table)
		err := tx.QueryRowContext(ctx, query, key).Scan(&count, &previous, &storedStart)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == sql.ErrNoRows {
			count, previous, storedStart = 0, 0, currentStart
			if db.rateTable == "rate_limit_counters" {
				count, previous, err = db.legacyRateLimitCounts(ctx, tx, identity, class, currentStart, windowSeconds)
				if err != nil {
					return err
				}
				storedStart = currentStart
			}
		} else if currentStart > storedStart {
			if currentStart-storedStart >= windowSeconds*2 {
				previous = 0
			} else {
				previous = count
			}
			count = 0
			storedStart = currentStart
		}
		elapsed := now.Unix() - storedStart
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed > windowSeconds {
			elapsed = windowSeconds
		}
		candidate := count
		if consume {
			candidate++
		}
		weighted := float64(previous)*(1-float64(elapsed)/float64(windowSeconds)) + float64(candidate)
		blocked := weighted > float64(limit)
		if !consume {
			blocked = weighted >= float64(limit)
		}
		if blocked {
			retry = weightedRateLimitRetry(now.Unix(), storedStart, windowSeconds, previous, candidate, int64(limit), !consume)
		}
		if consume {
			count++
		}
		query = fmt.Sprintf(`INSERT INTO %s(key, identity_key, count, prev_count, window_start, updated_at) VALUES(?, ?, ?, ?, ?, ?) ON CONFLICT(key) DO UPDATE SET identity_key=excluded.identity_key, count=excluded.count, prev_count=excluded.prev_count, window_start=excluded.window_start, updated_at=excluded.updated_at`, table)
		_, err = tx.ExecContext(ctx, query, key, identityKey, count, previous, storedStart, now.Unix())
		return err
	})
	return retry, err
}

func (db *DB) touchRateLimitIdentity(ctx context.Context, tx *instrumentedTx, identityKey string, now, counterUpdatedAt int64, rejectStaleSnapshot bool) error {
	if rejectStaleSnapshot {
		var watermark int64
		if err := tx.QueryRowContext(ctx, `SELECT eviction_watermark FROM rate_limit_identity_state WHERE id = 1`).Scan(&watermark); err != nil {
			return err
		}
		if counterUpdatedAt < watermark {
			return fmt.Errorf("stale rate-limit snapshot predates an identity eviction")
		}
		var evictedAt int64
		err := tx.QueryRowContext(ctx, `SELECT evicted_at FROM rate_limit_identity_evictions WHERE identity_key = ?`, identityKey).Scan(&evictedAt)
		if err == nil && evictedAt >= counterUpdatedAt {
			return fmt.Errorf("stale rate-limit snapshot belongs to an evicted identity")
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_identity_evictions WHERE identity_key = ?`, identityKey); err != nil {
		return err
	}
	var groupExists int
	groupErr := tx.QueryRowContext(ctx, `SELECT 1 FROM rate_limit_identity_groups WHERE identity_key = ?`, identityKey).Scan(&groupExists)
	if groupErr != nil && groupErr != sql.ErrNoRows {
		return groupErr
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_identity_groups(identity_key, last_seen) VALUES(?, ?) ON CONFLICT(identity_key) DO UPDATE SET last_seen = CASE WHEN excluded.last_seen > last_seen THEN excluded.last_seen ELSE last_seen END`, identityKey, now); err != nil {
		return err
	}
	if groupErr == sql.ErrNoRows {
		if _, err := tx.ExecContext(ctx, `UPDATE rate_limit_identity_state SET identity_count = identity_count + 1 WHERE id = 1`); err != nil {
			return err
		}
	}
	for {
		var count int64
		if err := tx.QueryRowContext(ctx, `SELECT identity_count FROM rate_limit_identity_state WHERE id = 1`).Scan(&count); err != nil {
			return err
		}
		if count <= RateLimitIdentityCap {
			break
		}
		var victim string
		if err := tx.QueryRowContext(ctx, `SELECT identity_key FROM rate_limit_identity_groups WHERE identity_key <> ? ORDER BY last_seen ASC, identity_key ASC LIMIT 1`, identityKey).Scan(&victim); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+db.rateLimitTable()+` WHERE identity_key = ?`, victim); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_identity_evictions(identity_key, evicted_at) VALUES(?, ?) ON CONFLICT(identity_key) DO UPDATE SET evicted_at = excluded.evicted_at`, victim, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rate_limit_identity_state SET eviction_watermark = CASE WHEN eviction_watermark < ? THEN ? ELSE eviction_watermark END WHERE id = 1`, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_identity_groups WHERE identity_key = ?`, victim); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE rate_limit_identity_state SET identity_count = identity_count - 1 WHERE id = 1`); err != nil {
			return err
		}
	}
	// Pre-cap rows from versions without identity_key are retained as individual
	// stale entries, but only up to the same cap; oldest rows are discarded.
	var legacyCount int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+db.rateLimitTable()+` WHERE identity_key = ''`).Scan(&legacyCount); err != nil {
		return err
	}
	if legacyCount > legacyRateLimitRowsCap {
		_, err := tx.ExecContext(ctx, `DELETE FROM `+db.rateLimitTable()+` WHERE key IN (SELECT key FROM `+db.rateLimitTable()+` WHERE identity_key = '' ORDER BY updated_at ASC, key ASC LIMIT ?)`, legacyCount-legacyRateLimitRowsCap)
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_identity_evictions WHERE evicted_at < ?`, now-172800000); err != nil {
		return err
	}
	var tombstones int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rate_limit_identity_evictions`).Scan(&tombstones); err != nil {
		return err
	}
	if tombstones > RateLimitIdentityCap {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_identity_evictions WHERE identity_key IN (SELECT identity_key FROM rate_limit_identity_evictions ORDER BY evicted_at ASC, identity_key ASC LIMIT ?)`, tombstones-RateLimitIdentityCap); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) legacyRateLimitCounts(ctx context.Context, tx *instrumentedTx, identity, class string, currentStart, windowSeconds int64) (int64, int64, error) {
	if !strings.HasPrefix(identity, "ip:") {
		return 0, 0, nil
	}
	legacyDigest := sha256.Sum256([]byte(strings.TrimPrefix(identity, "ip:")))
	start := time.Unix(currentStart-windowSeconds, 0).UnixNano()
	end := time.Unix(currentStart+windowSeconds, 0).UnixNano()
	rows, err := tx.QueryContext(ctx, `SELECT created_at FROM rate_limits WHERE client_key = ? AND class = ? AND created_at >= ? AND created_at < ?`, hex.EncodeToString(legacyDigest[:]), class, start, end)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rows.Close() }()
	var current, previous int64
	for rows.Next() {
		var createdAt int64
		if err := rows.Scan(&createdAt); err != nil {
			return 0, 0, err
		}
		start := createdAt / int64(time.Second)
		start = start / windowSeconds * windowSeconds
		switch start {
		case currentStart:
			current++
		case currentStart - windowSeconds:
			previous++
		}
	}
	return current, previous, rows.Err()
}

func weightedRateLimitRetry(now, windowStart, windowSeconds, previous, count, limit int64, inclusive bool) time.Duration {
	var wait int64
	if previous > 0 && count <= limit {
		needed := math.Ceil(float64(windowSeconds) * float64(previous+count-limit) / float64(previous))
		wait = windowStart + int64(needed) - now
	} else {
		untilBoundary := windowStart + windowSeconds - now
		extra := math.Ceil(float64(windowSeconds) * math.Max(0, float64(count-limit)/math.Max(1, float64(count))))
		wait = untilBoundary + int64(extra)
	}
	if inclusive {
		wait++
	}
	if wait < 1 {
		wait = 1
	}
	return time.Duration(wait) * time.Second
}

func (db *DB) cleanupRateLimitCounters(ctx context.Context) error {
	cutoffTime := time.Now().Add(-48 * time.Hour)
	cutoff := cutoffTime.Unix()
	query := fmt.Sprintf(`DELETE FROM %s WHERE window_start < ?`, db.rateLimitTable())
	if _, err := db.conn.ExecContext(ctx, query, cutoff); err != nil {
		return err
	}
	if _, err := db.conn.ExecContext(ctx, `UPDATE rate_limit_identity_state SET eviction_watermark = CASE WHEN eviction_watermark < ? THEN ? ELSE eviction_watermark END WHERE id = 1`, cutoffTime.UnixMilli(), cutoffTime.UnixMilli()); err != nil {
		return err
	}
	if _, err := db.conn.ExecContext(ctx, `DELETE FROM `+db.rateLimitTable()+` WHERE identity_key IN (SELECT identity_key FROM rate_limit_identity_groups WHERE last_seen < ?)`, cutoffTime.UnixMilli()); err != nil {
		return err
	}
	if _, err := db.conn.ExecContext(ctx, `DELETE FROM rate_limit_identity_groups WHERE last_seen < ?`, cutoffTime.UnixMilli()); err != nil {
		return err
	}
	if _, err := db.conn.ExecContext(ctx, `UPDATE rate_limit_identity_state SET identity_count = (SELECT COUNT(*) FROM rate_limit_identity_groups) WHERE id = 1`); err != nil {
		return err
	}
	if _, err := db.conn.ExecContext(ctx, `DELETE FROM rate_limit_identity_evictions WHERE evicted_at < ?`, cutoffTime.UnixMilli()); err != nil {
		return err
	}
	if db.rateTable == "rate_limit_counters" {
		_, err := db.conn.ExecContext(ctx, `DELETE FROM rate_limits WHERE expires_at <= ?`, time.Now().UnixNano())
		return err
	}
	return nil
}
