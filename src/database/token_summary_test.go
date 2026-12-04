package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestListAPITokenSummariesExposesOnlyPrefixMetadata(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if err := db.CreateOwnerWithPrimaryToken("owner-summary", APIToken{Kind: "primary", TokenHash: "hash-primary", TokenPrefix: "own_primary", TokenLast4: "1111", TokenEnc: "enc-primary"}); err != nil {
		t.Fatal(err)
	}
	expiredAt := now.Add(-time.Minute)
	expiredID, err := db.CreateLinkedToken("owner-summary", APIToken{Kind: "linked", Name: "expired", TokenHash: "hash-expired", TokenPrefix: "own_expired", TokenLast4: "2222", TokenEnc: "enc-expired", ExpiresAt: &expiredAt})
	if err != nil {
		t.Fatal(err)
	}
	revokedID, err := db.CreateLinkedToken("owner-summary", APIToken{Kind: "linked", Name: "revoked", TokenHash: "hash-revoked", TokenPrefix: "own_revoked", TokenLast4: "3333", TokenEnc: "enc-revoked"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RevokeLinkedToken("owner-summary", revokedID, "test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE api_tokens SET last_used_at=? WHERE token_prefix=?`, now.Unix(), "own_primary"); err != nil {
		t.Fatal(err)
	}
	summaries, err := db.ListAPITokenSummaries(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 3 {
		t.Fatalf("summary count = %d, want 3", len(summaries))
	}
	byPrefix := make(map[string]APITokenSummary, len(summaries))
	for _, summary := range summaries {
		byPrefix[summary.Prefix] = summary
	}
	if byPrefix["own_primary"].Kind != "primary" || byPrefix["own_primary"].Status != "active" || byPrefix["own_primary"].LastUsedAt == nil {
		t.Fatalf("primary summary = %#v", byPrefix["own_primary"])
	}
	if byPrefix["own_expired"].Status != "expired" || byPrefix["own_expired"].Name != "expired" {
		t.Fatalf("expired summary = %#v", byPrefix["own_expired"])
	}
	if byPrefix["own_revoked"].Status != "revoked" || byPrefix["own_revoked"].Name != "revoked" {
		t.Fatalf("revoked summary = %#v", byPrefix["own_revoked"])
	}
	if byPrefix["own_primary"].OwnerID != "owner-summary" || expiredID == revokedID {
		t.Fatal("owner or token summary metadata is incorrect")
	}
}

func TestExportOwnerDataContainsOnlyOwnerAndSafeTokenMetadata(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "owner-export.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if err := db.CreateOwnerWithPrimaryToken("owner-export", APIToken{
		Kind: "primary", TokenHash: "private-hash", TokenPrefix: "own_export", TokenLast4: "1234", TokenEnc: "private-ciphertext",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("unrelated-owner", APIToken{
		Kind: "primary", TokenHash: "other-hash", TokenPrefix: "own_other", TokenLast4: "5678", TokenEnc: "other-ciphertext",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE api_tokens SET last_used_at=? WHERE token_prefix=?`, now.Unix(), "own_export"); err != nil {
		t.Fatal(err)
	}
	export, err := db.ExportOwnerData(context.Background(), "own_export", now)
	if err != nil {
		t.Fatalf("ExportOwnerData() error = %v", err)
	}
	if export.Format != 1 || export.Owner.ID != "owner-export" || len(export.Tokens) != 1 || export.Resources == nil {
		t.Fatalf("owner export metadata = %#v", export)
	}
	if export.Tokens[0].Prefix != "own_export" || export.Tokens[0].Kind != "primary" || export.Tokens[0].Status != "active" || export.Tokens[0].LastUsedAt == nil {
		t.Fatalf("token export metadata = %#v", export.Tokens)
	}
	encoded, err := json.Marshal(export)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-hash", "private-ciphertext", "other-hash", "other-ciphertext", "unrelated-owner"} {
		if bytes.Contains(encoded, []byte(secret)) {
			t.Fatalf("owner export disclosed unrelated or secret data %q: %s", secret, encoded)
		}
	}
	if _, err := db.ExportOwnerData(context.Background(), "missing", now); !errors.Is(err, ErrOwnerPrefixNotFound) {
		t.Fatalf("missing prefix error = %v", err)
	}
}
