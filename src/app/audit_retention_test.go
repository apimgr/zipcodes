package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
)

func TestAuditMirrorRetentionCutoff(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		keep       string
		compliance func(*config.ComplianceConfig)
		want       time.Time
		prune      bool
	}{
		{name: "none uses ninety days", keep: "none", want: now.AddDate(0, 0, -90), prune: true},
		{name: "file count uses ninety days", keep: "12", want: now.AddDate(0, 0, -90), prune: true},
		{name: "day age", keep: "30d", want: now.AddDate(0, 0, -30), prune: true},
		{name: "week age", keep: "2w", want: now.AddDate(0, 0, -14), prune: true},
		{name: "month age", keep: "2m", want: now.AddDate(0, -2, 0), prune: true},
		{name: "weekly age", keep: "weekly:2", want: now.AddDate(0, 0, -14), prune: true},
		{name: "monthly age", keep: "monthly:2", want: now.AddDate(0, -2, 0), prune: true},
		{name: "forever disables deletion", keep: "forever", prune: false},
		{name: "HIPAA minimum extends age", keep: "30d", compliance: func(value *config.ComplianceConfig) { value.HIPAA = true }, want: now.AddDate(-6, 0, 0), prune: true},
		{name: "strictest enabled minimum wins", keep: "30d", compliance: func(value *config.ComplianceConfig) { value.GDPR = true; value.HIPAA = true }, want: now.AddDate(-6, 0, 0), prune: true},
		{name: "forever remains forever under compliance", keep: "forever", compliance: func(value *config.ComplianceConfig) { value.HIPAA = true }, prune: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Server.Logs.Audit.Keep = test.keep
			if test.compliance != nil {
				test.compliance(&cfg.Server.Compliance)
			}
			got, prune := auditMirrorRetentionCutoff(cfg, now)
			if prune != test.prune || (prune && !got.Equal(test.want)) {
				t.Fatalf("auditMirrorRetentionCutoff() = %s, %t; want %s, %t", got, prune, test.want, test.prune)
			}
		})
	}
}

func TestCleanupAuditLogMirrorUsesRetentionAndLeavesAuditFile(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit":  {Filename: "audit.log", Format: "json", Enabled: true},
		"server": {Filename: "server.log", Format: "text", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.RecordAuditEvent("test", "security.retention_test", "203.0.113.9", "test", "retention", nil, true); err != nil {
		t.Fatal(err)
	}

	auditPath := filepath.Join(logDir, "audit.log")
	before, err := os.ReadFile(auditPath)
	if err != nil || len(before) == 0 {
		t.Fatalf("read authoritative audit.log before cleanup: bytes=%d err=%v", len(before), err)
	}
	cfg := config.DefaultConfig()
	cfg.Server.Logs.Audit.Keep = "none"
	deleted, err := cleanupAuditLogMirror(context.Background(), db, cfg, time.Now().UTC().AddDate(0, 0, 91))
	if err != nil || deleted != 1 {
		t.Fatalf("cleanupAuditLogMirror() = %d, %v; want one old mirror row deleted", deleted, err)
	}
	after, err := os.ReadFile(auditPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("authoritative audit.log changed during mirror retention: before=%d after=%d err=%v", len(before), len(after), err)
	}
}
