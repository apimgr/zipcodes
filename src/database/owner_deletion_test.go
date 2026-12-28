package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/logging"
)

func TestOwnerDeletionUsesDurableAuditOutbox(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "owner-deletion.db")
	db, err := Initialize(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("owner-delete", APIToken{
		Kind: "primary", TokenHash: "primary-hash", TokenPrefix: "own_primary-prefix", TokenLast4: "1234", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateLinkedToken("owner-delete", APIToken{
		Kind: "linked", TokenHash: "linked-hash", TokenPrefix: "own_linked-prefix", TokenLast4: "5678", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	target, err := db.OwnerDeletionTargetByPrefix(context.Background(), "own_primary")
	if err != nil || target.OwnerID != "owner-delete" || target.TokenKind != "primary" || target.TokenCount != 2 {
		t.Fatalf("owner deletion target = %+v, err = %v", target, err)
	}
	if _, err := db.OwnerDeletionTargetByPrefix(context.Background(), "own_"); !errors.Is(err, ErrOwnerTokenAmbiguous) {
		t.Fatalf("ambiguous prefix error = %v", err)
	}
	deleted, err := db.DeleteOwnerWithAudit(context.Background(), "own_primary-prefix", "compliance.data_deletion_completed")
	if err != nil || deleted.OwnerID != "owner-delete" || deleted.TokenCount != 2 {
		t.Fatalf("DeleteOwnerWithAudit() = %+v, %v", deleted, err)
	}
	if _, err := db.APITokenByHash("primary-hash"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("owner token after deletion error = %v", err)
	}
	var pending int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_outbox`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending audit outbox rows = %d, %v", pending, err)
	}
	console := logging.ConfigureConsole(logging.Config{Level: "info"})
	if err := db.FlushAuditOutbox(context.Background()); !errors.Is(err, logging.ErrAuditUnavailable) {
		t.Fatalf("flush without audit file error = %v", err)
	}
	if err := console.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Initialize(dbPath)
	if err != nil {
		t.Fatalf("reopen database with pending audit event: %v", err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_outbox`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending audit outbox rows after reopen = %d, %v", pending, err)
	}
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var flushers sync.WaitGroup
	flushErrors := make(chan error, 8)
	for range 8 {
		flushers.Add(1)
		go func() {
			defer flushers.Done()
			flushErrors <- db.FlushAuditOutbox(context.Background())
		}()
	}
	flushers.Wait()
	close(flushErrors)
	for err := range flushErrors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_outbox`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending audit outbox rows after flush = %d, %v", pending, err)
	}
	audit, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range splitNonemptyLines(audit) {
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if len(events) != 1 || events[0]["event"] != "compliance.data_deletion_completed" {
		t.Fatalf("authoritative audit events = %#v", events)
	}
	actor, _ := events[0]["actor"].(map[string]any)
	if _, exists := actor["ip"]; exists {
		t.Fatalf("local CLI audit event contains actor IP: %#v", actor)
	}
	var mirrored int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE action='compliance.data_deletion_completed' AND actor_ip IS NULL`).Scan(&mirrored); err != nil || mirrored != 1 {
		t.Fatalf("database audit mirror rows = %d, %v; want 1", mirrored, err)
	}
	details, _ := events[0]["details"].(map[string]any)
	if details["deleted_count"] != float64(3) || details["anonymized_count"] != float64(0) || details["operation_id"] == "" {
		t.Fatalf("deletion audit details = %#v", details)
	}
}

func TestOwnerDeletionResolvesRevokedLinkedTokenPrefix(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "revoked-linked-delete.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("owner-revoked-link", APIToken{
		Kind: "primary", TokenHash: "revoked-link-primary", TokenPrefix: "own_primary_live", TokenLast4: "1122", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	linkedID, err := db.CreateLinkedToken("owner-revoked-link", APIToken{
		Kind: "linked", TokenHash: "revoked-link-token", TokenPrefix: "own_linked_revoked", TokenLast4: "3344", TokenEnc: "encrypted",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.conn.ExecContext(context.Background(), `UPDATE api_tokens SET revoked_at=?,revoked_reason='operator' WHERE `+db.tokenIDColumn()+`=?`, time.Now().UTC().Unix(), linkedID); err != nil {
		t.Fatal(err)
	}
	deleted, err := db.DeleteOwnerWithAudit(context.Background(), "own_linked_revoked", "compliance.data_deletion_completed")
	if err != nil || deleted.OwnerID != "owner-revoked-link" || deleted.TokenCount != 2 {
		t.Fatalf("DeleteOwnerWithAudit(revoked linked prefix) = %+v, %v", deleted, err)
	}
	for _, hash := range []string{"revoked-link-primary", "revoked-link-token"} {
		if _, err := db.APITokenByHash(hash); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("token %q after deletion error = %v, want no rows", hash, err)
		}
	}
}

func TestRevokeTokenWithAuditDistinguishesLinkedFromPrimary(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "token-revoke.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("owner-revoke", APIToken{
		Kind: "primary", TokenHash: "revoke-primary", TokenPrefix: "own_primary_revoke", TokenLast4: "1122", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	linkedID, err := db.CreateLinkedToken("owner-revoke", APIToken{
		Kind: "linked", TokenHash: "revoke-linked", TokenPrefix: "own_linked_revoke", TokenLast4: "3344", TokenEnc: "encrypted",
	})
	if err != nil {
		t.Fatal(err)
	}
	linked, err := db.RevokeTokenWithAudit(context.Background(), "own_linked_revoke")
	if err != nil || linked.TokenKind != "linked" {
		t.Fatalf("linked revoke = %+v, %v", linked, err)
	}
	stored, err := db.APITokenByID("owner-revoke", linkedID)
	if err != nil || stored.RevokedAt == nil {
		t.Fatalf("linked token after revoke = %+v, %v", stored, err)
	}
	primary, err := db.RevokeTokenWithAudit(context.Background(), "own_primary_revoke")
	if err != nil || primary.TokenKind != "primary" || primary.TokenCount != 2 {
		t.Fatalf("primary revoke = %+v, %v", primary, err)
	}
	if _, err := db.OwnerDeletionTargetByPrefix(context.Background(), "own_"); !errors.Is(err, ErrOwnerTokenNotFound) {
		t.Fatalf("tokens remained after primary revoke: %v", err)
	}
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	audit, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(audit), `"event":"token.revoked"`) != 2 || !strings.Contains(string(audit), `"scope":"linked"`) || !strings.Contains(string(audit), `"scope":"owner"`) || !strings.Contains(string(audit), `"owner_id":"owner-revoke"`) || !strings.Contains(string(audit), `"token_prefix":"own_linked_revoke"`) {
		t.Fatalf("token revoke audit events = %s", audit)
	}
}

func TestScheduledRunAuditUsesDurableOutbox(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "scheduler-outbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := time.Now().UTC().Truncate(time.Second)
	for _, name := range []string{"recorded", "leased"} {
		if err := db.SaveScheduledTaskWithSchedule(name, "@every 1h", now, true); err != nil {
			t.Fatal(err)
		}
	}
	console := logging.ConfigureConsole(logging.Config{Level: "info"})
	acquired, err := db.BeginScheduledTaskRun("recorded", "node:test:0", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("BeginScheduledTaskRun(success) acquired=%t err=%v", acquired, err)
	}
	if err := db.CompleteScheduledTaskRun("recorded", "node:test:0", now, now.Add(time.Second), nil); !errors.Is(err, logging.ErrAuditUnavailable) {
		t.Fatalf("CompleteScheduledTaskRun(success) error = %v, want unavailable audit sink", err)
	}
	acquired, err = db.BeginScheduledTaskRun("leased", "node:test:1", now.Add(time.Minute), time.Hour)
	if err != nil || !acquired {
		t.Fatalf("BeginScheduledTaskRun() acquired=%t err=%v", acquired, err)
	}
	if err := db.CompleteScheduledTaskRun("leased", "node:test:1", now.Add(time.Minute), now.Add(time.Minute+time.Second), errors.New("temporary failure")); !errors.Is(err, logging.ErrAuditUnavailable) {
		t.Fatalf("CompleteScheduledTaskRun() error = %v, want unavailable audit sink", err)
	}
	if err := console.Close(); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_outbox`).Scan(&pending); err != nil || pending != 2 {
		t.Fatalf("pending scheduler audit rows = %d, %v; want success and failure events", pending, err)
	}
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	audit, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(audit), `"event":"scheduler.task_succeeded"`) != 1 || strings.Count(string(audit), `"event":"scheduler.task_failed"`) != 1 {
		t.Fatalf("scheduler audit should contain one success and one failure event: %s", audit)
	}
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_outbox`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending scheduler audit rows after recovery = %d, %v", pending, err)
	}
}

func splitNonemptyLines(data []byte) [][]byte {
	var lines [][]byte
	start := 0
	for index, value := range data {
		if value != '\n' {
			continue
		}
		if index > start {
			lines = append(lines, data[start:index])
		}
		start = index + 1
	}
	return lines
}
