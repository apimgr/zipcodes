package app

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/paths"
)

type complianceAuditLine struct {
	Time     string `json:"time"`
	Category string `json:"category"`
	Event    string `json:"event"`
}

func HandleComplianceMaintenance(arguments []string, configDir, dataDir, logsDir, backupDir string, languages ...string) error {
	language := securityCommandLanguage(languages)
	if len(arguments) == 1 && (arguments[0] == "help" || arguments[0] == "--help") {
		fmt.Println(i18n.T(language, "cli.compliance_help", nil))
		return nil
	}
	if len(arguments) != 1 || arguments[0] != "report" {
		return errors.New(i18n.T(language, "cli.compliance_invalid_arguments", nil))
	}
	configDir, err := tokenConfigDir(configDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_config_failed", nil))
	}
	cfg, err := config.LoadReadOnly(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_config_failed", nil))
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_config_failed", nil))
	}
	cfg.Secrets = secrets
	if secrets.Server.Database.URL != "" {
		cfg.Server.Database.URL = secrets.Server.Database.URL
	}
	if err := authorizeSecurityMaintenance(cfg, language); err != nil {
		return err
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("zipcodes")
	}
	dataDir, err = paths.SafeDirPath(dataDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_database_failed", nil))
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_database_failed", nil))
	}
	defer func() { _ = db.Close() }()
	if logsDir == "" {
		logsDir = paths.GetLogsDir("zipcodes")
	}
	logsDir, err = paths.SafeDirPath(logsDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_audit_failed", nil))
	}
	if backupDir == "" {
		backupDir = os.Getenv("BACKUP_DIR")
	}
	if backupDir == "" {
		backupDir = ResolveBackupDir(dataDir)
	}
	backupDir, err = paths.SafeDirPath(backupDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_backup_failed", nil))
	}
	now := time.Now().UTC()
	owners, resources, activeTokens, openReports, err := db.ComplianceCounts(context.Background(), now)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_database_failed", nil))
	}
	auditManager, err := configureDataAuditLogger(cfg, logsDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_audit_failed", nil))
	}
	defer func() { _ = auditManager.Close() }()
	if err := db.RecordAuditEventFromSource("compliance", "compliance.report_generated", "cli", "local", "report", "compliance", map[string]any{"report_type": "summary", "generated_by": "cli"}, true); err != nil {
		return errors.New(i18n.T(language, "cli.compliance_audit_failed", nil))
	}
	auditName := strings.TrimSpace(cfg.Server.Logs.Audit.Filename)
	if auditName == "" {
		auditName = "audit.log"
	}
	if filepath.Base(auditName) != auditName {
		return errors.New(i18n.T(language, "cli.compliance_audit_failed", nil))
	}
	events, err := recentComplianceEvents(logsDir, auditName, now.Add(-30*24*time.Hour))
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_audit_failed", nil))
	}
	auditPath := filepath.Join(logsDir, auditName)
	auditEntries, brokenLine, err := logging.VerifyAuditFile(auditPath)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_audit_failed", nil))
	}
	lastBackup, err := latestBackupTime(backupDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.compliance_backup_failed", nil))
	}
	content := renderComplianceReport(language, cfg, owners, resources, activeTokens, openReports, events, lastBackup, auditName, auditEntries, brokenLine)
	if _, err := io.WriteString(os.Stdout, content); err != nil {
		return errors.New(i18n.T(language, "cli.compliance_output_failed", nil))
	}
	return nil
}

func renderComplianceReport(language string, cfg *config.ServerConfig, owners, resources, activeTokens, openReports int64, events map[string]int, lastBackup time.Time, auditName string, auditEntries int, brokenLine int) string {
	labels := []struct {
		key     string
		enabled bool
	}{
		{"GDPR", cfg.Server.Compliance.GDPR}, {"CCPA", cfg.Server.Compliance.CCPA},
		{"HIPAA", cfg.Server.Compliance.HIPAA}, {"SOC2", cfg.Server.Compliance.SOC2},
		{"PCI DSS", cfg.Server.Compliance.PCIDSS}, {"ISO 27001", cfg.Server.Compliance.ISO27001},
		{"FedRAMP", cfg.Server.Compliance.FedRAMP}, {"LGPD", cfg.Server.Compliance.LGPD},
		{"PIPEDA", cfg.Server.Compliance.PIPEDA}, {"APPI", cfg.Server.Compliance.APPI}, {"PDPA", cfg.Server.Compliance.PDPA},
	}
	var report strings.Builder
	fmt.Fprintln(&report, i18n.T(language, "cli.compliance_report_title", nil))
	fmt.Fprintln(&report, i18n.T(language, "cli.compliance_standards", nil))
	for _, standard := range labels {
		state := i18n.T(language, "common.disabled", nil)
		if standard.enabled {
			state = i18n.T(language, "common.enabled", nil)
		}
		fmt.Fprintf(&report, "  %s: %s\n", standard.key, state)
	}
	period := complianceRetentionValue(cfg.Server.Privacy.Retention.Period, language)
	if period == "" {
		period = i18n.T(language, "cli.compliance_retention_unspecified", nil)
	}
	fmt.Fprintf(&report, "%s: %s\n", i18n.T(language, "cli.compliance_retention", nil), period)
	minimum, standard := complianceAuditRetentionMinimum(cfg)
	if minimum > 0 {
		minimumValue := fmt.Sprintf(i18n.T(language, "cli.compliance_retention_minimum", nil), minimum, standard)
		fmt.Fprintf(&report, "%s\n", minimumValue)
	}
	fmt.Fprintf(&report, "%s: %t\n", i18n.T(language, "cli.compliance_export_available", nil), cfg.Server.Privacy.Retention.ExportAvailable)
	fmt.Fprintf(&report, "%s: %t\n", i18n.T(language, "cli.compliance_deletion_available", nil), cfg.Server.Privacy.Retention.DeletionAvailable)
	fmt.Fprintf(&report, "%s: %d\n", i18n.T(language, "cli.compliance_owners", nil), owners)
	fmt.Fprintf(&report, "%s: %d\n", i18n.T(language, "cli.compliance_resources", nil), resources)
	fmt.Fprintf(&report, "%s: %d\n", i18n.T(language, "cli.compliance_active_tokens", nil), activeTokens)
	fmt.Fprintf(&report, "%s: %d\n", i18n.T(language, "cli.compliance_open_reports", nil), openReports)
	fmt.Fprintln(&report, i18n.T(language, "cli.compliance_recent_events", nil))
	if len(events) == 0 {
		fmt.Fprintf(&report, "  %s\n", i18n.T(language, "cli.compliance_no_events", nil))
	} else {
		names := make([]string, 0, len(events))
		for name := range events {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(&report, "  %s: %d\n", name, events[name])
		}
	}
	backupValue := i18n.T(language, "cli.compliance_backup_none", nil)
	if !lastBackup.IsZero() {
		backupValue = i18n.FormatTimeInZone(lastBackup, language, i18n.LocalTimeZone())
	}
	fmt.Fprintf(&report, "%s: %s\n", i18n.T(language, "cli.compliance_last_backup", nil), backupValue)
	integrity := fmt.Sprintf(i18n.T(language, "cli.compliance_audit_intact", nil), auditEntries)
	if brokenLine > 0 {
		integrity = fmt.Sprintf(i18n.T(language, "cli.compliance_audit_broken", nil), auditName, brokenLine)
	}
	fmt.Fprintf(&report, "%s: %s\n", i18n.T(language, "cli.compliance_audit_integrity", nil), integrity)
	return report.String()
}

func complianceAuditRetentionMinimum(cfg *config.ServerConfig) (int, string) {
	if cfg == nil {
		return 0, ""
	}
	standards := []struct {
		name    string
		enabled bool
		years   int
	}{
		{name: "GDPR", enabled: cfg.Server.Compliance.GDPR, years: 1},
		{name: "CCPA", enabled: cfg.Server.Compliance.CCPA, years: 1},
		{name: "HIPAA", enabled: cfg.Server.Compliance.HIPAA, years: 6},
		{name: "SOC2", enabled: cfg.Server.Compliance.SOC2, years: 1},
		{name: "PCI-DSS", enabled: cfg.Server.Compliance.PCIDSS, years: 1},
		{name: "ISO27001", enabled: cfg.Server.Compliance.ISO27001, years: 3},
	}
	minimumYears := 0
	minimumStandard := ""
	for _, standard := range standards {
		if standard.enabled && standard.years > minimumYears {
			minimumYears = standard.years
			minimumStandard = standard.name
		}
	}
	if minimumYears == 0 {
		return 0, ""
	}
	return minimumYears, minimumStandard
}

func complianceRetentionValue(value any, language string) string {
	switch period := value.(type) {
	case string:
		return strings.TrimSpace(period)
	case map[string]any:
		for _, key := range []string{language, "default"} {
			if text, ok := period[key].(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	case map[any]any:
		for _, key := range []string{language, "default"} {
			if text, ok := period[key].(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

func recentComplianceEvents(directory, filename string, since time.Time) (map[string]int, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]int{}, nil
	}
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for _, entry := range entries {
		name := entry.Name()
		if name != filename && !strings.HasPrefix(name, filename+".") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		file, err := os.Open(filepath.Join(directory, name))
		if err != nil {
			return nil, err
		}
		var reader io.Reader = file
		var compressed *gzip.Reader
		if strings.HasSuffix(name, ".gz") {
			compressed, err = gzip.NewReader(file)
			if err != nil {
				_ = file.Close()
				return nil, err
			}
			reader = compressed
		}
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			var event complianceAuditLine
			if json.Unmarshal(scanner.Bytes(), &event) != nil || event.Category != "compliance" || !strings.HasPrefix(event.Event, "compliance.") {
				continue
			}
			at, parseErr := time.Parse("2006-01-02T15:04:05.000Z", event.Time)
			if parseErr == nil && !at.Before(since) {
				counts[event.Event]++
			}
		}
		scanErr := scanner.Err()
		if compressed != nil {
			scanErr = errors.Join(scanErr, compressed.Close())
		}
		closeErr := file.Close()
		if err := errors.Join(scanErr, closeErr); err != nil {
			return nil, err
		}
	}
	return counts, nil
}

func latestBackupTime(directory string) (time.Time, error) {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, entry := range entries {
		name := entry.Name()
		if !isComplianceBackupName(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest.UTC(), nil
}

func isComplianceBackupName(name string) bool {
	archive := strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc")
	if archive && strings.HasPrefix(name, paths.ProjectName+"_backup_") {
		return true
	}
	for _, period := range []string{"daily", "hourly"} {
		base := paths.ProjectName + "-" + period + ".tar.gz"
		if name == base || name == base+".enc" {
			return true
		}
	}
	return false
}
