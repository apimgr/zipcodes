package database

import (
	"context"
	"fmt"
	"strings"
	"time"
)

func (db *DB) flushHotCountersLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	defer close(db.hotDone)
	for {
		select {
		case <-db.hotStop:
			_ = db.FlushHotCounters()
			return
		case <-ticker.C:
			_ = db.FlushHotCounters()
		}
	}
}

// queueTokenTouch keeps request bookkeeping out of the per-request write path.
func (db *DB) queueTokenTouch(id string, now time.Time) {
	db.hotMu.Lock()
	if now.Unix() > db.hotTokens[id] {
		db.hotTokens[id] = now.Unix()
	}
	db.hotMu.Unlock()
}

// QueueRateLimitSnapshot coalesces the latest external-cache counter state for durable recovery.
func (db *DB) QueueRateLimitSnapshot(key string, counter RateLimitCounter) {
	db.hotMu.Lock()
	if db.hotRates == nil {
		db.hotRates = make(map[string]RateLimitCounter)
	}
	current, exists := db.hotRates[key]
	if !exists || counter.IdentityUpdatedAt > current.IdentityUpdatedAt || (counter.IdentityUpdatedAt == 0 && counter.UpdatedAt > current.UpdatedAt) {
		db.hotRates[key] = counter
	}
	db.hotMu.Unlock()
}

// FlushHotCounters persists coalesced token usage updates in one short transaction.
func (db *DB) FlushHotCounters() error {
	db.hotMu.Lock()
	queued := db.hotTokens
	rates := db.hotRates
	db.hotTokens = make(map[string]int64)
	db.hotRates = make(map[string]RateLimitCounter)
	db.hotMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if len(queued) > 0 || len(rates) > 0 {
		err := db.Transaction(ctx, 10*time.Second, func(tx *instrumentedTx) error {
			for id, unix := range queued {
				idColumn := db.tokenIDColumn()
				if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE `+idColumn+` = ? AND (last_used_at IS NULL OR last_used_at < ?)`, unix, id, unix-60); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE owners SET last_seen_at = ? WHERE id = (SELECT owner_id FROM api_tokens WHERE `+idColumn+` = ?)`, unix, id); err != nil {
					return err
				}
			}
			table := db.rateLimitTable()
			query := fmt.Sprintf(`INSERT INTO %s(key, identity_key, count, prev_count, window_start, updated_at, bucket_tokens, bucket_updated_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(key) DO UPDATE SET identity_key=excluded.identity_key, count=excluded.count, prev_count=excluded.prev_count, window_start=excluded.window_start, updated_at=excluded.updated_at, bucket_tokens=excluded.bucket_tokens, bucket_updated_at=excluded.bucket_updated_at`, table)
			for key, counter := range rates {
				if counter.IdentityKey == "" {
					continue
				}
				identityUpdatedAt := counter.IdentityUpdatedAt
				if identityUpdatedAt == 0 {
					identityUpdatedAt = counter.UpdatedAt * 1000
					if counter.BucketUpdatedAt > identityUpdatedAt {
						identityUpdatedAt = counter.BucketUpdatedAt
					}
				}
				if err := db.touchRateLimitIdentity(ctx, tx, counter.IdentityKey, identityUpdatedAt, identityUpdatedAt, true); err != nil {
					if strings.Contains(err.Error(), "stale rate-limit snapshot") {
						continue
					}
					return err
				}
				if _, err := tx.ExecContext(ctx, query, key, counter.IdentityKey, counter.Count, counter.Previous, counter.WindowStart, counter.UpdatedAt, counter.BucketTokens, counter.BucketUpdatedAt); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			db.restoreHotTokens(queued)
			db.restoreHotRateLimits(rates)
			return err
		}
	}
	return db.flushRateLimitEvents(ctx)
}

func (db *DB) restoreHotRateLimits(queued map[string]RateLimitCounter) {
	db.hotMu.Lock()
	defer db.hotMu.Unlock()
	if db.hotRates == nil {
		db.hotRates = make(map[string]RateLimitCounter)
	}
	for key, counter := range queued {
		current, exists := db.hotRates[key]
		if !exists || counter.UpdatedAt > current.UpdatedAt {
			db.hotRates[key] = counter
		}
	}
}

func (db *DB) flushRateLimitEvents(ctx context.Context) error {
	return db.cleanupRateLimitCounters(ctx)
}

func (db *DB) restoreHotTokens(queued map[string]int64) {
	db.hotMu.Lock()
	defer db.hotMu.Unlock()
	for id, unix := range queued {
		if unix > db.hotTokens[id] {
			db.hotTokens[id] = unix
		}
	}
}
