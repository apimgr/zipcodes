package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestAPITokenPrefixExistsMatchesStoredPrefixOnly(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "token-prefix.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("owner-prefix", APIToken{
		Kind: "primary", TokenHash: "prefix-hash", TokenPrefix: "own_A1B2C3D4", TokenLast4: "C3D4", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		prefix string
		want   bool
	}{
		{prefix: "own_A1B2", want: true},
		{prefix: "own_Z9Y8", want: false},
	} {
		got, err := db.APITokenPrefixExists(test.prefix)
		if err != nil || got != test.want {
			t.Fatalf("APITokenPrefixExists(%q) = %t, error %v; want %t", test.prefix, got, err, test.want)
		}
	}
	if _, err := db.APITokenPrefixExists("short"); err == nil {
		t.Fatal("short token prefix was accepted")
	}
}

func TestOwnerTokenLifecycleAndHotCounters(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	primary := APIToken{Kind: "primary", TokenHash: "primary-hash", TokenPrefix: "own_", TokenLast4: "1234", TokenEnc: "encrypted"}
	if err := db.CreateOwnerWithPrimaryToken("owner-1", primary); err != nil {
		t.Fatal(err)
	}
	storedPrimary, err := db.APITokenByHash("primary-hash")
	if err != nil {
		t.Fatal(err)
	}
	if storedPrimary.OwnerID != "owner-1" || storedPrimary.Kind != "primary" || storedPrimary.Scope != "global" || storedPrimary.CreatedAt.IsZero() {
		t.Fatalf("stored primary = %#v", storedPrimary)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(storedPrimary.ID) {
		t.Fatalf("primary token ID is not UUID v7: %q", storedPrimary.ID)
	}
	if _, err := db.APITokenByHash("missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing token error = %v", err)
	}

	expires := now.Add(time.Hour)
	linked := APIToken{Kind: "linked", Name: "automation", Scope: "read", TokenHash: "linked-hash", TokenPrefix: "own_", TokenLast4: "5678", TokenEnc: "linked-encrypted", ExpiresAt: &expires}
	linkedID, err := db.CreateLinkedTokenLimited("owner-1", linked, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedTokenLimited("owner-1", APIToken{Kind: "linked", TokenHash: "second"}, 1, now); !errors.Is(err, ErrLinkedTokenLimit) {
		t.Fatalf("linked token limit error = %v", err)
	}
	if _, err := db.CreateLinkedToken("owner-1", APIToken{Kind: "linked", TokenHash: "legacy-linked"}); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchAPIToken(linkedID, now); err != nil {
		t.Fatal(err)
	}
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	storedLinked, err := db.APITokenByID("owner-1", linkedID)
	if err != nil {
		t.Fatal(err)
	}
	if storedLinked.Scope != "read" || storedLinked.LastUsedAt == nil || !storedLinked.LastUsedAt.Equal(now) || storedLinked.ExpiresAt == nil || !storedLinked.ExpiresAt.Equal(expires) {
		t.Fatalf("stored linked token timestamps = %#v", storedLinked)
	}
	defaultScope, err := db.APITokenByHash("legacy-linked")
	if err != nil || defaultScope.Scope != "read-write" {
		t.Fatalf("default linked token scope = %q, err=%v", defaultScope.Scope, err)
	}
	if err := db.UpdateLinkedToken("owner-1", linkedID, "renamed", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceAPIToken(storedPrimary.ID, "rotated-hash", "own_", "9999", "rotated-encrypted", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	rotated, err := db.APITokenByID("owner-1", storedPrimary.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.TokenHash != "rotated-hash" || rotated.TokenLast4 != "9999" || rotated.RotatedAt == nil {
		t.Fatalf("rotated token = %#v", rotated)
	}

	tokens, err := db.ListAPITokens("owner-1")
	if err != nil || len(tokens) != 3 {
		t.Fatalf("listed tokens = %d, err=%v", len(tokens), err)
	}
	primaryCount, linkedCount, err := db.ActiveAPITokenCounts(now)
	if err != nil || primaryCount != 1 || linkedCount != 2 {
		t.Fatalf("active counts = %d/%d, err=%v", primaryCount, linkedCount, err)
	}
	if count, err := db.CountActiveLinkedTokens("owner-1", now); err != nil || count != 2 {
		t.Fatalf("active linked count = %d, err=%v", count, err)
	}
	if count, legacyCount, err := db.CountOwnerTokens("owner-1"); err != nil || count != 3 || legacyCount != 0 {
		t.Fatalf("owner token count = %d/%d, err=%v", count, legacyCount, err)
	}
	if _, inUse := db.ConnectionStats(); inUse < 0 {
		t.Fatalf("negative connection use count: %d", inUse)
	}

	if err := db.RevokeLinkedToken("owner-1", linkedID, "operator request", now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.RevokeLinkedToken("owner-1", linkedID, "again", now.Add(3*time.Minute)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("repeated revoke error = %v", err)
	}
	if err := db.ReplaceAPIToken("missing-id", "no", "", "", "", now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("replace missing token error = %v", err)
	}
	if err := db.DeleteOwner("owner-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteOwner("owner-1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing owner error = %v", err)
	}
	if tokens, err := db.ListAPITokens("owner-1"); err != nil || len(tokens) != 0 {
		t.Fatalf("tokens after delete = %d, err=%v", len(tokens), err)
	}

	if !(APIToken{ExpiresAt: &expires}).ActiveAt(now) || (APIToken{ExpiresAt: &expires}).ActiveAt(expires) || (APIToken{RevokedAt: &now}).ActiveAt(now) {
		t.Fatal("token activity did not honor expiry and revocation")
	}

	if err := db.Write(context.Background(), func(tx *instrumentedTx) error {
		_, err := tx.Exec(`INSERT INTO owners(id) VALUES(?)`, "write-path")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	limitNow := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	if retry, err := db.ConsumeRateLimit("client-digest", "read", 1, time.Minute, limitNow); err != nil || retry != 0 {
		t.Fatalf("first rate-limit event = %s, err=%v", retry, err)
	}
	if retry, err := db.ConsumeRateLimit("client-digest", "read", 1, time.Minute, limitNow.Add(time.Second)); err != nil || retry <= 0 {
		t.Fatalf("rate-limit rejection = %s, err=%v", retry, err)
	}
	if retry, err := db.CheckRateLimit("client-digest", "read", 1, time.Minute, limitNow.Add(2*time.Second)); err != nil || retry <= 0 {
		t.Fatalf("active rate-limit check = %s, err=%v", retry, err)
	}
	if _, err := db.CheckRateLimit("client-digest", "read", 0, time.Minute, limitNow); err == nil {
		t.Fatal("invalid rate-limit check settings were accepted")
	}
	if _, err := db.ConsumeRateLimit("client-digest", "read", 0, time.Minute, limitNow); err == nil {
		t.Fatal("invalid rate-limit settings were accepted")
	}
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	rateKey, err := db.RateLimitKey("client-digest", "read")
	if err != nil {
		t.Fatal(err)
	}
	var persistedEvents int
	var persistedCount, persistedPrevious int
	if err := db.conn.QueryRow(`SELECT COUNT(*), MAX(count), MAX(prev_count) FROM rate_limits WHERE key = ?`, rateKey).Scan(&persistedEvents, &persistedCount, &persistedPrevious); err != nil || persistedEvents != 1 || persistedCount != 2 || persistedPrevious != 0 {
		t.Fatalf("persisted rate-limit counters rows=%d count=%d previous=%d err=%v", persistedEvents, persistedCount, persistedPrevious, err)
	}
	var rawIdentityEvents int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM rate_limits WHERE key = ?`, "client-digest").Scan(&rawIdentityEvents); err != nil || rawIdentityEvents != 0 {
		t.Fatalf("raw rate-limit identities persisted = %d, err=%v", rawIdentityEvents, err)
	}
	if err := db.loadRateLimitEvents(); err != nil {
		t.Fatal(err)
	}
	if retry, err := db.CheckRateLimit("client-digest", "read", 1, time.Minute, limitNow.Add(2*time.Minute)); err != nil || retry != 0 {
		t.Fatalf("expired rate-limit check = %s, err=%v", retry, err)
	}
	weightedStart := time.Unix(time.Now().Unix()/60*60, 0).UTC()
	for i := 0; i < 4; i++ {
		if retry, err := db.ConsumeRateLimit("weighted-client", "read", 4, time.Minute, weightedStart.Add(time.Duration(i)*time.Second)); err != nil || retry != 0 {
			t.Fatalf("prior-window request %d wait=%s err=%v", i, retry, err)
		}
	}
	if retry, err := db.ConsumeRateLimit("weighted-client", "read", 4, time.Minute, weightedStart.Add(time.Minute)); err != nil || retry != 15*time.Second {
		t.Fatalf("first current-window request wait=%s err=%v; want 15s", retry, err)
	}
	if retry, err := db.CheckRateLimit("weighted-client", "read", 4, time.Minute, weightedStart.Add(time.Minute+16*time.Second)); err != nil || retry != 0 {
		t.Fatalf("weighted counter check at 16s wait=%s err=%v", retry, err)
	}
	if retry, err := db.CheckRateLimit("weighted-client", "read", 4, time.Minute, weightedStart.Add(time.Minute+14*time.Second)); err != nil || retry != 2*time.Second {
		t.Fatalf("weighted counter check at 14s wait=%s err=%v; want 2s", retry, err)
	}
	weightedKey, err := db.RateLimitKey("weighted-client", "read")
	if err != nil {
		t.Fatal(err)
	}
	weightedIdentity, err := db.RateLimitIdentityKey("weighted-client")
	if err != nil {
		t.Fatal(err)
	}
	db.QueueRateLimitSnapshot(weightedKey, RateLimitCounter{IdentityKey: weightedIdentity, IdentityUpdatedAt: weightedStart.UnixMilli(), Count: 3, Previous: 2, WindowStart: weightedStart.Unix(), UpdatedAt: weightedStart.Unix()})
	if err := db.FlushHotCounters(); err != nil {
		t.Fatal(err)
	}
	if snapshot, found, err := db.GetRateLimitSnapshot(weightedKey); err != nil || !found || snapshot.Count != 3 || snapshot.Previous != 2 {
		t.Fatalf("flushed rate-limit snapshot = %+v found=%t err=%v", snapshot, found, err)
	}

	nextRun := now.Add(time.Hour)
	if _, exists, err := db.GetScheduledTask("test-task"); err != nil || exists {
		t.Fatalf("initial scheduled task exists=%t, err=%v", exists, err)
	}
	if err := db.SaveScheduledTask("test-task", 5*time.Minute, nextRun, true); err != nil {
		t.Fatal(err)
	}
	state, exists, err := db.GetScheduledTask("test-task")
	if err != nil || !exists || state.Interval != 5*time.Minute || !state.Enabled || !state.NextRun.Equal(nextRun) {
		t.Fatalf("saved scheduler state = %#v, exists=%t, err=%v", state, exists, err)
	}
	if err := db.SaveScheduledTask("test-task", 10*time.Minute, nextRun.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}
	state, exists, err = db.GetScheduledTask("test-task")
	if err != nil || !exists || state.Interval != 10*time.Minute || state.Enabled {
		t.Fatalf("updated scheduler state = %#v, exists=%t, err=%v", state, exists, err)
	}
	started, finished := now, now.Add(250*time.Millisecond)
	if err := db.RecordScheduledTaskRun("test-task", started, finished, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordScheduledTaskRun("test-task", started, finished, errors.New("failure")); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledTokenCleanupRemovesExpiredChallengesAndIdleOwners(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "token-cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := time.Now().UTC()
	if err := db.IssueCaptchaChallenge(context.Background(), "expired", "answer", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.IssueCaptchaChallenge(context.Background(), "fresh", "answer", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	deletedChallenges, err := db.CleanupExpiredCaptchaChallenges(context.Background(), now.Add(90*time.Minute))
	if err != nil || deletedChallenges != 1 {
		t.Fatalf("expired challenges deleted = %d, err=%v", deletedChallenges, err)
	}
	var challengeCount int
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM captcha_challenges`).Scan(&challengeCount); err != nil || challengeCount != 1 {
		t.Fatalf("remaining captcha challenges = %d, err=%v", challengeCount, err)
	}
	for _, ownerID := range []string{"owner-old", "owner-recent", "system"} {
		token := APIToken{Kind: "primary", TokenHash: ownerID + "-hash", TokenPrefix: "own_", TokenLast4: "1234", TokenEnc: "encrypted"}
		if err := db.CreateOwnerWithPrimaryToken(ownerID, token); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := now.Add(-24 * time.Hour)
	if _, err := db.conn.Exec(`UPDATE owners SET last_seen_at = ? WHERE id = 'owner-old'`, cutoff.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.Exec(`UPDATE owners SET last_seen_at = ? WHERE id = 'system'`, cutoff.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	deletedOwners, err := db.PurgeIdleOwners(context.Background(), cutoff)
	if err != nil || deletedOwners != 1 {
		t.Fatalf("idle owners deleted = %d, err=%v", deletedOwners, err)
	}
	if _, err := db.APITokenByHash("owner-old-hash"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("purged owner token lookup error = %v", err)
	}
	if _, err := db.APITokenByHash("system-hash"); err != nil {
		t.Fatalf("system owner token was removed: %v", err)
	}
}

func TestLegacyIntegerTokenIDsUseOpaquePublicIDsWithoutRebuilding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-tokens.db")
	legacy, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE owners (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')), last_seen_at INTEGER NOT NULL DEFAULT (strftime('%s','now')))`,
		`INSERT INTO owners(id) VALUES('owner-legacy')`,
		`CREATE TABLE api_tokens (id INTEGER PRIMARY KEY AUTOINCREMENT, owner_id TEXT NOT NULL REFERENCES owners(id) ON DELETE CASCADE, kind TEXT NOT NULL CHECK(kind IN ('primary','linked')), name TEXT, token_hash TEXT NOT NULL UNIQUE, token_prefix TEXT NOT NULL, token_last4 TEXT NOT NULL, token_enc TEXT NOT NULL, created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')), rotated_at INTEGER, expires_at INTEGER, last_used_at INTEGER, revoked_at INTEGER, revoked_reason TEXT)`,
		`INSERT INTO api_tokens(owner_id,kind,name,token_hash,token_prefix,token_last4,token_enc) VALUES('owner-legacy','primary',NULL,'legacy-hash','own_12345678','1234','encrypted')`,
		`INSERT INTO api_tokens(owner_id,kind,name,token_hash,token_prefix,token_last4,token_enc) VALUES('owner-legacy','linked','legacy-linked','legacy-linked-hash','own_abcdefgh','5678','encrypted')`,
	}
	for _, statement := range statements {
		if _, err := legacy.Exec(statement); err != nil {
			_ = legacy.Close()
			t.Fatal(err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Initialize(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	token, err := db.APITokenByHash("legacy-hash")
	if err != nil {
		t.Fatal(err)
	}
	if token.OwnerID != "owner-legacy" || token.Kind != "primary" || token.Scope != "global" || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(token.ID) {
		t.Fatalf("migrated token = %#v", token)
	}
	encoded, err := json.Marshal(token)
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`"id"\s*:\s*[12]([,}])`).Match(encoded) {
		t.Fatalf("JSON exposed an integer token key: %s", encoded)
	}
	byID, err := db.APITokenByID("owner-legacy", token.ID)
	if err != nil || byID.ID != token.ID {
		t.Fatalf("legacy token lookup by public ID = %#v, err=%v", byID, err)
	}
	linked, err := db.APITokenByHash("legacy-linked-hash")
	if err != nil || linked.Scope != "read-write" {
		t.Fatalf("migrated linked token scope = %#v, err=%v", linked, err)
	}
	var internalType string
	var internalPrimary int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT type,pk FROM pragma_table_info('api_tokens') WHERE name='id'`).Scan(&internalType, &internalPrimary); err != nil {
		t.Fatal(err)
	}
	if internalType != "INTEGER" || internalPrimary != 1 {
		t.Fatalf("legacy id schema changed: type=%q primary=%d", internalType, internalPrimary)
	}
	var publicType string
	var publicPrimary int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT type,pk FROM pragma_table_info('api_tokens') WHERE name='public_id'`).Scan(&publicType, &publicPrimary); err != nil {
		t.Fatal(err)
	}
	if publicType != "TEXT" || publicPrimary != 0 {
		t.Fatalf("public_id schema = type %q primary %d", publicType, publicPrimary)
	}
	var firstInternalID, secondInternalID int64
	var firstPublicID, secondPublicID string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT id,public_id FROM api_tokens WHERE token_hash='legacy-hash'`).Scan(&firstInternalID, &firstPublicID); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT id,public_id FROM api_tokens WHERE token_hash='legacy-linked-hash'`).Scan(&secondInternalID, &secondPublicID); err != nil {
		t.Fatal(err)
	}
	if firstInternalID != 1 || secondInternalID != 2 || firstPublicID != token.ID || secondPublicID != linked.ID {
		t.Fatalf("legacy and public identifiers changed: internal=(%d,%d) public=(%q,%q)", firstInternalID, secondInternalID, firstPublicID, secondPublicID)
	}
	createdID, err := db.CreateLinkedToken("owner-legacy", APIToken{Kind: "linked", Name: "new-token", TokenHash: "new-hash", TokenPrefix: "own_newtoken", TokenLast4: "9876", TokenEnc: "encrypted"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := db.APITokenByID("owner-legacy", createdID)
	if err != nil || created.ID != createdID {
		t.Fatalf("new legacy-schema token lookup = %#v, err=%v", created, err)
	}
	var createdInternalID int64
	var createdPublicID string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT id,public_id FROM api_tokens WHERE token_hash='new-hash'`).Scan(&createdInternalID, &createdPublicID); err != nil {
		t.Fatal(err)
	}
	if createdInternalID != 3 || createdPublicID != createdID {
		t.Fatalf("new token keys = internal %d public %q, want internal 3/public %q", createdInternalID, createdPublicID, createdID)
	}
	touchedAt := time.Now().UTC().Truncate(time.Second)
	if err := db.TouchAPIToken(createdID, touchedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.FlushHotCounters(); err != nil {
		t.Fatalf("flush legacy token touch by public ID: %v", err)
	}
	var lastUsed sql.NullInt64
	if err := db.conn.QueryRowContext(context.Background(), `SELECT last_used_at FROM api_tokens WHERE public_id=?`, createdID).Scan(&lastUsed); err != nil || !lastUsed.Valid || lastUsed.Int64 != touchedAt.Unix() {
		t.Fatalf("legacy token last-used = %v, err=%v", lastUsed, err)
	}
	if err := db.UpdateLinkedToken("owner-legacy", createdID, "renamed", nil); err != nil {
		t.Fatalf("update new linked token by public ID: %v", err)
	}
	if err := db.ReencryptTokenValue(context.Background(), "encrypted", "re-encrypted"); err != nil {
		t.Fatalf("reencrypt legacy token by public ID: %v", err)
	}
	var rotatedCiphertext string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT token_enc FROM api_tokens WHERE public_id=?`, token.ID).Scan(&rotatedCiphertext); err != nil || rotatedCiphertext != "re-encrypted" {
		t.Fatalf("legacy token ciphertext = %q, err=%v", rotatedCiphertext, err)
	}
	if err := db.RevokeLinkedToken("owner-legacy", createdID, "test", time.Now()); err != nil {
		t.Fatalf("revoke new linked token by public ID: %v", err)
	}
	var legacyTableCount int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='api_tokens_legacy'`).Scan(&legacyTableCount); err != nil {
		t.Fatal(err)
	}
	if legacyTableCount != 0 {
		t.Fatal("legacy table copy was created")
	}
}
