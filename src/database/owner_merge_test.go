package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMergeOwnersMovesTokensAndStagesAuditAtomically(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "owner-merge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err := db.CreateOwnerWithPrimaryToken("owner-source", APIToken{
		Kind: "primary", TokenHash: "source-primary-hash", TokenPrefix: "own_source-primary",
		TokenLast4: "1111", TokenEnc: "source-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedToken("owner-source", APIToken{
		Kind: "linked", Name: "ci", Scope: "read", TokenHash: "source-linked-hash",
		TokenPrefix: "own_source-linked", TokenLast4: "2222", TokenEnc: "linked-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("owner-target", APIToken{
		Kind: "primary", TokenHash: "target-primary-hash", TokenPrefix: "own_target-primary",
		TokenLast4: "3333", TokenEnc: "target-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedToken("owner-target", APIToken{
		Kind: "linked", Name: "ci", Scope: "read-write", TokenHash: "target-linked-hash",
		TokenPrefix: "own_target-linked", TokenLast4: "4444", TokenEnc: "target-linked-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	result, err := db.MergeOwnersWithAudit(context.Background(), "owner-source", "owner-target", "target-primary-hash", "203.0.113.8", "test-agent", 5, now)
	if err != nil {
		t.Fatalf("MergeOwnersWithAudit() error = %v", err)
	}
	if result.LinkedTokensMoved != 1 || result.ResourcesMoved != 0 || result.ActiveLinkedTokens != 3 {
		t.Fatalf("merge result = %+v", result)
	}
	if len(result.MovedTokenHashes) != 2 {
		t.Fatalf("moved token cache invalidations = %d, want 2", len(result.MovedTokenHashes))
	}
	if err := db.conn.QueryRowContext(context.Background(), "SELECT id FROM owners WHERE id='owner-source'").Scan(new(string)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("source owner remains after merge, error = %v", err)
	}
	primary, err := db.APITokenByHash("source-primary-hash")
	if err != nil || primary.OwnerID != "owner-target" || primary.Kind != "linked" || primary.Scope != "read-write" || primary.Name != "Linked from this browser (2026-12-04)" || primary.ExpiresAt != nil {
		t.Fatalf("converted source primary = %+v, error = %v", primary, err)
	}
	linked, err := db.APITokenByHash("source-linked-hash")
	if err != nil || linked.OwnerID != "owner-target" || linked.Kind != "linked" || linked.Name != "ci (2)" || linked.Scope != "read" {
		t.Fatalf("moved source linked token = %+v, error = %v", linked, err)
	}
	var eventJSON string
	if err := db.conn.QueryRowContext(context.Background(), "SELECT event_json FROM audit_outbox").Scan(&eventJSON); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(eventJSON), &event); err != nil {
		t.Fatal(err)
	}
	details, ok := event["Details"].(map[string]any)
	if !ok || event["Event"] != "token.merged" || details["source_owner_id"] != "owner-source" || details["target_owner_id"] != "owner-target" || details["source_primary_prefix"] != "own_source-primary" || details["target_primary_prefix"] != "own_target-primary" || details["linked_tokens_moved"] != float64(1) || details["resources_moved"] != float64(0) {
		t.Fatalf("merge audit event = %s", eventJSON)
	}
	if strings.Contains(eventJSON, "source-primary-hash") || strings.Contains(eventJSON, "source-encrypted") {
		t.Fatal("merge audit event contains credential material")
	}
}

func TestMergeOwnersRefusesLinkedTokenLimitWithoutMutation(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "owner-merge-limit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err := db.CreateOwnerWithPrimaryToken("owner-source", APIToken{
		Kind: "primary", TokenHash: "source-primary-hash", TokenPrefix: "own_source-primary",
		TokenLast4: "1111", TokenEnc: "source-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("owner-target", APIToken{
		Kind: "primary", TokenHash: "target-primary-hash", TokenPrefix: "own_target-primary",
		TokenLast4: "3333", TokenEnc: "target-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedToken("owner-source", APIToken{
		Kind: "linked", Name: "source", TokenHash: "source-linked-hash",
		TokenPrefix: "own_source-linked", TokenLast4: "2222", TokenEnc: "source-linked-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedToken("owner-target", APIToken{
		Kind: "linked", Name: "existing", TokenHash: "target-linked-hash",
		TokenPrefix: "own_target-linked", TokenLast4: "4444", TokenEnc: "linked-encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	result, err := db.MergeOwnersWithAudit(context.Background(), "owner-source", "owner-target", "target-primary-hash", "", "", 2, time.Now().UTC())
	if !errors.Is(err, ErrOwnerMergeLinkedTokenLimit) || result.ActiveLinkedTokens != 3 {
		t.Fatalf("merge limit result = %+v, error = %v", result, err)
	}
	if _, err := db.APITokenByHash("source-primary-hash"); err != nil {
		t.Fatalf("source primary changed despite refused merge: %v", err)
	}
	var owners, pending int
	if err := db.conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM owners").Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_outbox").Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if owners != 2 || pending != 0 {
		t.Fatalf("refused merge state: owners=%d pending_audit=%d", owners, pending)
	}
}
