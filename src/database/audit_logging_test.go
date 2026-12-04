package database

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/zipcodes/src/logging"
)

func TestRecordAuditEventAppendsAuthoritativeULIDBeforeMirroring(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit":  {Filename: "audit.log", Format: "json", Enabled: true},
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err := db.RecordAuditEventFromSourceWithUserAgent("security", "security.test", "api", "203.0.113.7", "test-agent", "endpoint", "/api/v1/test", map[string]any{"ok": true, "items": []any{map[string]any{"access_token": "must-not-appear"}}}, true); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		ID      string            `json:"id"`
		Source  string            `json:"source"`
		Actor   map[string]string `json:"actor"`
		Details map[string]any    `json:"details"`
	}
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		_ = file.Close()
		t.Fatal("audit.log has no authoritative event")
	}
	if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if len(entry.ID) != 26 || entry.Source != "api" || entry.Actor["ip"] != "203.0.113.7" {
		t.Fatalf("authoritative audit entry = %+v", entry)
	}
	if entry.Details["audit_id"] != entry.ID {
		t.Fatalf("audit log details ID = %v, entry ID = %q", entry.Details["audit_id"], entry.ID)
	}
	var mirrored string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT details FROM audit_log WHERE action = ?`, "security.test").Scan(&mirrored); err != nil {
		t.Fatal(err)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(mirrored), &details); err != nil {
		t.Fatal(err)
	}
	if details["audit_id"] != entry.ID {
		t.Fatalf("database mirror details ID = %v, want %q", details["audit_id"], entry.ID)
	}
	if bytes.Contains([]byte(mirrored), []byte("must-not-appear")) {
		t.Fatal("sensitive nested audit detail was written to the database mirror")
	}
	if bytes.Contains([]byte(scanAuditEvent(mustReadFile(t, filepath.Join(logDir, "audit.log")), "security.test")), []byte("must-not-appear")) {
		t.Fatal("sensitive nested audit detail was written to the authoritative log")
	}
}

func TestRecordAuditEventKeepsFileEntryWhenDatabaseMirrorFails(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit":  {Filename: "audit.log", Format: "json", Enabled: true},
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.conn.Exec(`DROP TABLE audit_log`); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordAuditEvent("security", "security.test", "", "", "", nil, true); err != nil {
		t.Fatalf("authoritative audit event was blocked by mirror failure: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid([]byte(scanAuditEvent(data, "security.test"))) || !json.Valid([]byte(scanAuditEvent(data, "audit.mirror_failed"))) {
		t.Fatalf("audit.log does not contain both the original and mirror failure events: %s", data)
	}
}

func TestRecordRateLimitHitAppendsAuthoritativeEventBeforeMirroring(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit":  {Filename: "audit.log", Format: "json", Enabled: true},
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	if err := db.RecordRateLimitHit("write", "203.0.113.19"); err != nil {
		t.Fatal(err)
	}
	auditLog := mustReadFile(t, filepath.Join(logDir, "audit.log"))
	line := scanAuditEvent(auditLog, "rate_limit_hit")
	if line == "" || !json.Valid([]byte(line)) {
		t.Fatalf("rate-limit event is absent from authoritative audit log: %s", auditLog)
	}
	var event struct {
		Actor map[string]string `json:"actor"`
	}
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatal(err)
	}
	if event.Actor["ip"] != "203.0.113.19" {
		t.Fatalf("rate-limit audit actor IP = %q, want the real client address", event.Actor["ip"])
	}
	var mirror string
	if err := db.conn.QueryRowContext(context.Background(), `SELECT details FROM audit_log WHERE action = ?`, "rate_limit_hit").Scan(&mirror); err != nil {
		t.Fatal(err)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(mirror), &details); err != nil {
		t.Fatal(err)
	}
	if details["audit_id"] == nil {
		t.Fatalf("database mirror has no authoritative audit ID: %s", mirror)
	}
	if details["class"] != "write" {
		t.Fatalf("database mirror rate-limit class = %v, want write", details["class"])
	}
}

func scanAuditEvent(data []byte, eventName string) string {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		var entry struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) == nil && entry.Event == eventName {
			return scanner.Text()
		}
	}
	return ""
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
