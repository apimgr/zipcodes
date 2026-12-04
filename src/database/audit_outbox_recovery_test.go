package database

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/zipcodes/src/logging"
)

func TestAuditOutboxRecoveryDeduplicatesFileAppendAfterCrash(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "audit-outbox-crash.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.CreateOwnerWithPrimaryToken("audit-outbox-owner", APIToken{
		Kind: "primary", TokenHash: "audit-outbox-hash", TokenPrefix: "own_audit-outbox", TokenLast4: "1234", TokenEnc: "encrypted",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteOwnerWithAudit(context.Background(), "own_audit-outbox", "compliance.data_deletion_completed"); err != nil {
		t.Fatal(err)
	}

	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	var eventJSON string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT event_json FROM audit_outbox`).Scan(&eventJSON); err != nil {
		t.Fatal(err)
	}
	var event logging.AuditEvent
	if err := json.Unmarshal([]byte(eventJSON), &event); err != nil {
		t.Fatal(err)
	}
	if id, err := logging.AuditRequiredWithID(event); err != nil || id == "" {
		t.Fatalf("pre-crash authoritative append = %q, %v", id, err)
	}
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		t.Fatalf("recover outbox after authoritative append: %v", err)
	}
	var pending int
	if err := db.conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_outbox`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending outbox rows after recovery = %d, %v; want 0", pending, err)
	}
	audit, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(audit), []byte("\n"))
	if len(lines) != 1 {
		t.Fatalf("authoritative events after recovery = %d, want 1", len(lines))
	}
	var persisted map[string]any
	if err := json.Unmarshal(lines[0], &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted["event"] != "compliance.data_deletion_completed" {
		t.Fatalf("recovered authoritative event = %#v", persisted["event"])
	}
}
