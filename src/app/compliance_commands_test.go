package app

import (
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

func TestRecentComplianceEventsCountsOnlyRecentComplianceEvents(t *testing.T) {
	directory := t.TempDir()
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	active := "{\"time\":\"2026-11-29T12:00:00.000Z\",\"category\":\"compliance\",\"event\":\"compliance.data_export_completed\",\"target\":{\"id\":\"private-owner\"}}\n" +
		"{\"time\":\"2026-10-01T12:00:00.000Z\",\"category\":\"compliance\",\"event\":\"compliance.data_export_completed\"}\n" +
		"{\"time\":\"2026-11-29T12:00:00.000Z\",\"category\":\"security\",\"event\":\"security.report_received\"}\n"
	if err := os.WriteFile(filepath.Join(directory, "audit.log"), []byte(active), 0o600); err != nil {
		t.Fatal(err)
	}
	rotated, err := os.Create(filepath.Join(directory, "audit.log.1.gz"))
	if err != nil {
		t.Fatal(err)
	}
	compressor := gzip.NewWriter(rotated)
	if _, err := compressor.Write([]byte("{\"time\":\"2026-11-02T00:00:00.000Z\",\"category\":\"compliance\",\"event\":\"compliance.consent_updated\"}\n")); err != nil {
		t.Fatal(err)
	}
	if err := compressor.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rotated.Close(); err != nil {
		t.Fatal(err)
	}
	counts, err := recentComplianceEvents(directory, "audit.log", cutoff)
	if err != nil {
		t.Fatalf("recentComplianceEvents() error = %v", err)
	}
	if counts["compliance.data_export_completed"] != 1 || counts["compliance.consent_updated"] != 1 || len(counts) != 2 {
		t.Fatalf("recent compliance counts = %#v", counts)
	}
	for event := range counts {
		if strings.Contains(event, "private-owner") {
			t.Fatalf("reportable event name contains personal data: %q", event)
		}
	}
}

func TestComplianceRetentionValueUsesSelectedLanguageAndDefault(t *testing.T) {
	period := map[string]any{"en": "one year", "default": "two years"}
	if got := complianceRetentionValue(period, "en"); got != "one year" {
		t.Fatalf("English retention period = %q", got)
	}
	if got := complianceRetentionValue(period, "fr"); got != "two years" {
		t.Fatalf("default retention period = %q", got)
	}
	if got := complianceRetentionValue("  90 days ", "ar"); got != "90 days" {
		t.Fatalf("string retention period = %q", got)
	}
}

func TestLatestBackupTimeIncludesFullAndIncrementalArchives(t *testing.T) {
	directory := t.TempDir()
	files := map[string]time.Time{
		"zipcodes_backup_2026-11-28.tar.gz": time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC),
		"zipcodes-daily.tar.gz.enc":         time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		"zipcodes-hourly.tar.gz":            time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC),
		"zipcodes_backup_incomplete.tmp":    time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC),
	}
	for name, modified := range files {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	got, err := latestBackupTime(directory)
	if err != nil {
		t.Fatalf("latestBackupTime() error = %v", err)
	}
	want := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("latest backup time = %s, want %s", got, want)
	}
}

func TestComplianceReportContainsAggregateSettingsOnly(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Compliance.GDPR = true
	cfg.Server.Compliance.HIPAA = true
	cfg.Server.Privacy.Retention.Period = "90 days"
	report := renderComplianceReport("es", cfg, 3, 42, 5, 2, map[string]int{"compliance.data_export_completed": 4}, time.Time{}, "audit.log", 9, 0)
	for _, expected := range []string{"Resumen de cumplimiento", "GDPR", "Activado", "90 days", "Retención mínima de auditoría exigida por las normas habilitadas: 6 años (HIPAA)", "Propietarios: 3", "Recursos: 42", "Tokens activos: 5", "Informes de seguridad abiertos: 2", "compliance.data_export_completed: 4", "9 entradas"} {
		if !strings.Contains(report, expected) {
			t.Errorf("compliance report does not include %q:\n%s", expected, report)
		}
	}
	for _, forbidden := range []string{"owner-id", "token-value", "email@example.com"} {
		if strings.Contains(report, forbidden) {
			t.Errorf("compliance report contains personal or credential data %q", forbidden)
		}
	}
}

func TestComplianceAuditRetentionMinimumUsesLongestEnabledStandard(t *testing.T) {
	cfg := config.DefaultConfig()
	if minimum, standard := complianceAuditRetentionMinimum(cfg); minimum != 0 || standard != "" {
		t.Fatalf("minimum without enabled standard = %d, %q; want empty", minimum, standard)
	}
	cfg.Server.Compliance.ISO27001 = true
	cfg.Server.Compliance.HIPAA = true
	if minimum, standard := complianceAuditRetentionMinimum(cfg); minimum != 6 || standard != "HIPAA" {
		t.Fatalf("minimum with HIPAA and ISO 27001 = %d, %q; want 6, HIPAA", minimum, standard)
	}
}

func TestHandleComplianceMaintenanceBuildsReportAndAuditEvent(t *testing.T) {
	root := t.TempDir()
	configDir, dataDir := filepath.Join(root, "config"), filepath.Join(root, "data")
	logsDir, backupDir := filepath.Join(root, "logs"), filepath.Join(root, "backups")
	legacyLogsDir := filepath.Join(root, "legacy-logs")
	t.Setenv("LOG_DIR", logsDir)
	t.Setenv("LOGS_DIR", legacyLogsDir)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dataDir, "db", "sqlite", "server.db")
	if err := os.MkdirAll(filepath.Dir(databasePath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := database.Initialize(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateOwnerWithPrimaryToken("compliance-owner", database.APIToken{Kind: "primary", TokenHash: "hash", TokenPrefix: "own_compliance", TokenLast4: "1234", TokenEnc: "encrypted"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	contents := fmt.Sprintf("server:\n  database:\n    driver: sqlite\n    url: %q\n  logs:\n    audit:\n      enabled: true\n      events: {}\n  compliance:\n    gdpr: true\n  privacy:\n    retention:\n      period: 90 days\n      export_available: true\n      deletion_available: true\n", databasePath)
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := HandleComplianceMaintenance([]string{"report"}, configDir, dataDir, "", backupDir, "en"); err != nil {
			t.Errorf("HandleComplianceMaintenance() error = %v", err)
		}
	})
	for _, expected := range []string{"Compliance summary", "GDPR: Enabled", "90 days", "Owners: 1", "Active tokens: 1", "compliance.report_generated: 1", "Audit log integrity: intact (1 entries)"} {
		if !strings.Contains(output, expected) {
			t.Errorf("report does not contain %q:\n%s", expected, output)
		}
	}
	audit, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "compliance.report_generated") || strings.Contains(string(audit), "compliance-owner") || strings.Contains(string(audit), "encrypted") {
		t.Fatalf("compliance report audit event has missing action or personal data: %s", audit)
	}
	if _, err := os.Stat(filepath.Join(legacyLogsDir, "audit.log")); !os.IsNotExist(err) {
		t.Fatalf("compliance command wrote audit log under undocumented LOGS_DIR: err=%v", err)
	}
}
