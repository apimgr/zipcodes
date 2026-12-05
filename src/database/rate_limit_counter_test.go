package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRateLimitStorageRetainsNetworkIdentityAndHashesTokenIdentity(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ipIdentity := "ip:203.0.113.71"
	group, err := db.RateLimitIdentityKey(ipIdentity)
	if err != nil {
		t.Fatal(err)
	}
	counter, err := db.RateLimitKey(ipIdentity, "read")
	if err != nil {
		t.Fatal(err)
	}
	if group != ipIdentity || counter != ipIdentity+"|read" {
		t.Fatalf("IP group/counter keys = %q / %q, want exact IP identity", group, counter)
	}
	if _, err := db.ConsumeRateLimitTokenBucket(ipIdentity, "read", 100, 60, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var storedKey, storedIdentity string
	query := fmt.Sprintf(`SELECT key, identity_key FROM %s WHERE key=?`, db.rateLimitTable())
	if err := db.conn.QueryRow(query, counter).Scan(&storedKey, &storedIdentity); err != nil {
		t.Fatal(err)
	}
	if storedKey != counter || storedIdentity != ipIdentity {
		t.Fatalf("stored rate-limit identity = %q / %q, want exact IP address", storedKey, storedIdentity)
	}

	torIdentity := "tor:12345678abcdef01"
	torGroup, err := db.RateLimitIdentityKey(torIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if torGroup != torIdentity {
		t.Fatalf("Tor identity group key = %q, want %q", torGroup, torIdentity)
	}

	tokenIdentity := "token:owner-id"
	tokenGroup, err := db.RateLimitIdentityKey(tokenIdentity)
	if err != nil {
		t.Fatal(err)
	}
	tokenCounter, err := db.RateLimitKey(tokenIdentity, "read")
	if err != nil {
		t.Fatal(err)
	}
	if len(tokenGroup) != 64 || len(tokenCounter) != 64 || strings.Contains(tokenGroup, tokenIdentity) || strings.Contains(tokenCounter, tokenIdentity) {
		t.Fatalf("token identity leaked into storage keys: group=%q counter=%q", tokenGroup, tokenCounter)
	}
}

func TestRateLimitDatabaseIdentityLRUEvictsAllClassRowsAndRejectsStaleSnapshot(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	victimIdentity := "ip:203.0.113.72"
	victimGroup, err := db.RateLimitIdentityKey(victimIdentity)
	if err != nil {
		t.Fatal(err)
	}
	oldestOther := fmt.Sprintf("%064x", 1)
	if oldestOther == victimGroup {
		oldestOther = fmt.Sprintf("%064x", 2)
	}
	now := time.Now().UTC().Truncate(time.Second)
	err = db.Transaction(ctx, 30*time.Second, func(tx *instrumentedTx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_identity_groups(identity_key, last_seen) VALUES(?, 1)`, victimGroup); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+db.rateLimitTable()+`(key, identity_key, count, prev_count, window_start, updated_at) VALUES('victim-read', ?, 4, 2, ?, ?)`, victimGroup, now.Unix(), now.Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+db.rateLimitTable()+`(key, identity_key, count, prev_count, window_start, updated_at) VALUES('victim-write', ?, 3, 1, ?, ?)`, victimGroup, now.Unix(), now.Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_identity_groups(identity_key, last_seen) VALUES(?, 2)`, oldestOther); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+db.rateLimitTable()+`(key, identity_key, count, prev_count, window_start, updated_at) VALUES('other-read', ?, 1, 0, ?, ?)`, oldestOther, now.Unix(), now.Unix()); err != nil {
			return err
		}
		for i := 3; i <= RateLimitIdentityCap; i++ {
			group := fmt.Sprintf("%064x", i)
			if group == victimGroup || group == oldestOther {
				group = fmt.Sprintf("%064x", i+RateLimitIdentityCap)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_identity_groups(identity_key, last_seen) VALUES(?, ?)`, group, i); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE rate_limit_identity_state SET identity_count = ? WHERE id = 1`, RateLimitIdentityCap)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConsumeRateLimit(victimIdentity, "read", 100, time.Minute, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	newIdentity := "ip:203.0.113.73"
	if _, err := db.ConsumeRateLimit(newIdentity, "read", 100, time.Minute, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ConsumeRateLimit("ip:203.0.113.72", "read", 100, time.Minute, now.Add(2*time.Second)); err != nil {
		t.Fatalf("fresh request for evicted identity was rejected: %v", err)
	}
	var victimRows, otherRows, groupCount int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+db.rateLimitTable()+` WHERE identity_key = ?`, victimGroup).Scan(&victimRows); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+db.rateLimitTable()+` WHERE identity_key = ?`, oldestOther).Scan(&otherRows); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRowContext(ctx, `SELECT identity_count FROM rate_limit_identity_state WHERE id = 1`).Scan(&groupCount); err != nil {
		t.Fatal(err)
	}
	if victimRows != 3 || otherRows != 0 || groupCount != RateLimitIdentityCap {
		t.Fatalf("LRU results: touched class rows=%d oldest rows=%d groups=%d", victimRows, otherRows, groupCount)
	}
	staleKey := "stale-snapshot-counter"
	db.QueueRateLimitSnapshot(staleKey, RateLimitCounter{IdentityKey: oldestOther, IdentityUpdatedAt: now.UnixMilli(), UpdatedAt: now.Unix()})
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	if _, found, err := db.GetRateLimitSnapshot(staleKey); err != nil || found {
		t.Fatalf("evicted identity snapshot was restored: found=%t err=%v", found, err)
	}
	var networkRows int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+db.rateLimitTable()+` WHERE key LIKE ? OR identity_key LIKE ?`, "%203.0.113.%", "%203.0.113.%").Scan(&networkRows); err != nil || networkRows == 0 {
		t.Fatalf("exact network identities were not retained: rows=%d err=%v", networkRows, err)
	}
}

func TestRateLimitSnapshotFlushAndReopenPreservesIdentityGroup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rate-limit.sqlite")
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	identity := "ip:203.0.113.74"
	key, err := db.RateLimitKey(identity, "read")
	if err != nil {
		t.Fatal(err)
	}
	group, err := db.RateLimitIdentityKey(identity)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	db.QueueRateLimitSnapshot(key, RateLimitCounter{IdentityKey: group, IdentityUpdatedAt: now.UnixMilli(), Count: 7, Previous: 2, WindowStart: now.Unix(), UpdatedAt: now.Unix()})
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	got, found, err := db.GetRateLimitSnapshot(key)
	if err != nil || !found || got.IdentityKey != group || got.IdentityUpdatedAt != now.UnixMilli() || got.Count != 7 || got.Previous != 2 {
		t.Fatalf("reopened snapshot = %+v found=%t err=%v", got, found, err)
	}
	if got.IdentityKey != identity || key != identity+"|read" {
		t.Fatalf("persisted snapshot identity = %q, key = %q; want exact address", got.IdentityKey, key)
	}
}

func TestLegacyRateLimitEventsMigrateAdditively(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	if _, err := db.conn.ExecContext(ctx, `DROP TABLE rate_limits`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(ctx, `CREATE TABLE rate_limits (client_key TEXT NOT NULL, class TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	identity := "ip:192.0.2.5"
	legacyDigest := sha256.Sum256([]byte("192.0.2.5"))
	if _, err := db.conn.ExecContext(ctx, `INSERT INTO rate_limits(client_key, class, created_at, expires_at) VALUES(?, ?, ?, ?)`, hex.EncodeToString(legacyDigest[:]), "read", now.UnixNano(), now.Add(time.Minute).UnixNano()); err != nil {
		t.Fatal(err)
	}
	if err := db.createSchema(); err != nil {
		t.Fatal(err)
	}
	if db.rateLimitTable() != "rate_limit_counters" {
		t.Fatalf("legacy schema selected counter table %q", db.rateLimitTable())
	}
	if retry, err := db.ConsumeRateLimit(identity, "read", 2, time.Minute, now); err != nil || retry != 0 {
		t.Fatalf("migrated request wait=%s err=%v", retry, err)
	}
	key, err := db.RateLimitKey(identity, "read")
	if err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.conn.QueryRowContext(ctx, `SELECT count FROM rate_limit_counters WHERE key = ?`, key).Scan(&count); err != nil || count != 2 {
		t.Fatalf("migrated weighted count=%d err=%v", count, err)
	}
	var legacyRows int
	if err := db.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM rate_limits WHERE client_key = ?`, hex.EncodeToString(legacyDigest[:])).Scan(&legacyRows); err != nil || legacyRows != 1 {
		t.Fatalf("legacy rows after additive migration=%d err=%v", legacyRows, err)
	}
}

func TestConsumeRateLimitTokenBucketUsesCapacityAndContinuousRefill(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UTC().Truncate(time.Second)
	for i := 0; i < 2; i++ {
		if wait, err := db.ConsumeRateLimitTokenBucket("ip:192.0.2.10", "reports", 2, 60, now); err != nil || wait != 0 {
			t.Fatalf("initial token %d wait=%s err=%v", i+1, wait, err)
		}
	}
	if wait, err := db.ConsumeRateLimitTokenBucket("ip:192.0.2.10", "reports", 2, 60, now); err != nil || wait != time.Second {
		t.Fatalf("empty-bucket wait=%s err=%v, want 1s", wait, err)
	}
	if wait, err := db.ConsumeRateLimitTokenBucket("ip:192.0.2.10", "reports", 2, 60, now.Add(time.Second)); err != nil || wait != 0 {
		t.Fatalf("refilled token wait=%s err=%v, want allowed", wait, err)
	}
	if wait, err := db.ConsumeRateLimitTokenBucket("ip:192.0.2.11", "reports", 2, 60, now); err != nil || wait != 0 {
		t.Fatalf("independent identity wait=%s err=%v, want allowed", wait, err)
	}
}
