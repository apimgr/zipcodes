package app

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
)

func TestSecurityReportLookupErrorsRemainUseful(t *testing.T) {
	if got := securityReportLookupError(sql.ErrNoRows).Error(); got != "Security report not found." {
		t.Fatalf("missing report error = %q", got)
	}
	underlying := errors.New("database unavailable")
	got := securityReportLookupError(underlying)
	if got == nil || !strings.Contains(got.Error(), underlying.Error()) || !errors.Is(got, underlying) {
		t.Fatalf("database report lookup error = %v", got)
	}
	if got := securityReportLookupError(sql.ErrNoRows, "es").Error(); got != "No se encontró el informe de seguridad." {
		t.Fatalf("Spanish missing report error = %q", got)
	}
	if got := securityReportLookupError(underlying, "es").Error(); got != "No se pudo leer el informe de seguridad: database unavailable" {
		t.Fatalf("Spanish report read error = %q", got)
	}
}

func TestSecurityTokenPromptErrorHidesSystemDetails(t *testing.T) {
	cause := errors.New("/private/tty: operation not permitted")
	err := localizedCLIOperationFailure("es", "security_token_read_failed", cause)
	want := "No se pudo leer el token del operador: se produjo un error subyacente del sistema"
	if err == nil || err.Error() != want {
		t.Fatalf("localized token prompt error = %v, want %q", err, want)
	}
	if strings.Contains(err.Error(), cause.Error()) || !errors.Is(err, cause) {
		t.Fatalf("token prompt error leaked details or lost its cause: %v", err)
	}
}

func TestSecurityMaintenanceHelpUsesSelectedLanguage(t *testing.T) {
	output := captureStdout(t, func() {
		if err := HandleSecurityMaintenance([]string{"--help"}, "", "", "es"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(output, "Comandos de informes de seguridad:") || !strings.Contains(output, "show TRACKING_ID") || strings.Contains(output, `\\n`) {
		t.Fatalf("Spanish security help is not rendered correctly: %q", output)
	}
}

func TestSecurityDatabaseOpenFailureUsesSelectedLanguage(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databaseDir := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(databaseDir, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_DIR", databaseDir)
	err := handleSecurityMaintenance([]string{"list"}, configDir, dataDir, "es")
	if err == nil || !strings.HasPrefix(err.Error(), "No se pudo abrir la base de datos de informes de seguridad:") {
		t.Fatalf("Spanish security database error = %v", err)
	}
}

func TestSecurityReportStatusAndSeverityValuesUseSelectedLanguage(t *testing.T) {
	if got := localizedSecurityValue("es", "status", "received"); got != "Recibido" {
		t.Fatalf("Spanish report status = %q", got)
	}
	if got := localizedSecurityValue("es", "severity", "high"); got != "Alta" {
		t.Fatalf("Spanish report severity = %q", got)
	}
	if got := localizedSecurityValue("es", "status", "unknown"); got != "unknown" {
		t.Fatalf("unknown report status = %q", got)
	}
}

func TestSecurityMaintenanceRejectsInvalidCommands(t *testing.T) {
	if !isElevatedAtStart() {
		t.Skip("security maintenance command requires an elevated test process")
	}
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  database:\n    driver: sqlite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: adm_test-only-00000000000000000000000000000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_DIR", root)

	for _, arguments := range [][]string{{"unknown"}, {"list", "--status", "invalid"}, {"show", "bad"}, {"export", "bad"}, {"update", "bad"}} {
		if err := handleSecurityMaintenance(arguments, configDir, dataDir); err == nil {
			t.Errorf("security maintenance accepted invalid arguments %v", arguments)
		}
	}
	db, err := database.Initialize(filepath.Join(root, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	creditName := "researcher"
	if err := db.CreateSecurityReport(context.Background(), database.SecurityReport{
		TrackingID: "sec_0123456789abcdef", Severity: "high", Component: "server", Status: "received",
		BodyEncrypted: []byte("encrypted-report"), BodyAlgorithm: "aes-256-gcm", ContactEncrypted: []byte("encrypted-contact"),
		CreditPreference: "handle", CreditName: &creditName, CVERequested: true, TokenHash: strings.Repeat("a", 64), CreatedAt: time.Now().UTC(),
	}); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][]string{
		{"list", "--status=received"},
		{"show", "sec_0123456789abcdef"},
		{"export", "sec_0123456789abcdef", "--output", filepath.Join(root, "report.asc")},
		{"update", "sec_0123456789abcdef", "--status=triaged", "--comment", "Review started", "--disclosure-date=2026-12-01", "--severity=critical"},
	} {
		var commandErr error
		output := captureStdout(t, func() { commandErr = handleSecurityMaintenance(arguments, configDir, dataDir) })
		if commandErr != nil {
			t.Errorf("security maintenance %v: %v", arguments, commandErr)
		}
		if arguments[0] == "show" && !strings.Contains(output, "CVE requested: true") {
			t.Errorf("security report show omitted CVE request metadata: %s", output)
		}
		if arguments[0] == "show" && (!strings.Contains(output, "Credit preference: handle") || !strings.Contains(output, "Credit name: researcher")) {
			t.Errorf("security report show omitted credit metadata: %s", output)
		}
		if arguments[0] == "show" && (!strings.Contains(output, "Status: Received") || !strings.Contains(output, "Severity: High")) {
			t.Errorf("security report show omitted localized status values: %s", output)
		}
	}
	missingOutput := filepath.Join(root, "missing", "report.asc")
	localizedFileError := handleSecurityMaintenance([]string{"export", "sec_0123456789abcdef", "--output", missingOutput}, configDir, dataDir, "es")
	expectedFilePrefix := i18n.T("es", "cli.security_report_export_file_failed", map[string]any{"error": ""})
	if localizedFileError == nil || !strings.HasPrefix(localizedFileError.Error(), strings.TrimSpace(expectedFilePrefix)) {
		t.Fatalf("Spanish security export filesystem error = %v", localizedFileError)
	}
	manager := logging.ConfigureConsole(logging.Config{Level: "info"})
	defer func() {
		if err := manager.Close(); err != nil {
			t.Errorf("restore audit manager after export audit failure test: %v", err)
		}
	}()
	auditFailure := handleSecurityMaintenance([]string{"export", "sec_0123456789abcdef", "--output", filepath.Join(root, "audit-failure.asc")}, configDir, dataDir, "es")
	expectedAuditPrefix := i18n.T("es", "cli.security_report_export_audit_failed", map[string]any{"error": ""})
	if auditFailure == nil || !strings.HasPrefix(auditFailure.Error(), strings.TrimSpace(expectedAuditPrefix)) {
		t.Fatalf("Spanish security export audit error = %v", auditFailure)
	}
	if exported, err := os.ReadFile(filepath.Join(root, "report.asc")); err != nil || string(exported) != "encrypted-report" {
		t.Fatalf("exported report = %q, err=%v", exported, err)
	}
}

func TestSecurityMaintenanceArgumentParsing(t *testing.T) {
	if !validTrackingID("sec_0123456789abcdef") || validTrackingID("sec_0123456789abcdeg") || validTrackingID("sec_short") {
		t.Fatal("security tracking ID validation is incorrect")
	}
	for _, args := range [][]string{{"--status", "triaged"}, {"--status=disclosed"}} {
		status, err := securityStatusArgument(args)
		if err != nil || status == "" {
			t.Errorf("securityStatusArgument(%v) = %q, %v", args, status, err)
		}
	}
	if _, err := securityStatusArgument([]string{"--status", "unknown"}, "es"); err == nil {
		t.Fatal("unknown report status was accepted")
	} else if err.Error() != i18n.T("es", "cli.security_invalid_status", nil) {
		t.Fatalf("Spanish invalid report status error = %v", err)
	}
	for _, args := range [][]string{{"--output", "report.asc"}, {"--output=-"}} {
		if _, err := securityOutputArgument(args); err != nil {
			t.Errorf("securityOutputArgument(%v): %v", args, err)
		}
	}
	if _, err := securityOutputArgument([]string{"--other"}); err == nil {
		t.Fatal("unknown export option was accepted")
	}
	update, err := parseSecurityUpdate([]string{"--status=triaged", "--comment", "reviewed", "--disclosure-date=2026-12-01", "--severity", "high"})
	if err != nil || update.status == nil || *update.status != "triaged" || update.comment == nil || *update.comment != "reviewed" || update.disclosureDate == nil || update.severity == nil {
		t.Fatalf("parsed security update = %#v, err=%v", update, err)
	}
	if _, err := parseSecurityUpdate(nil); err == nil {
		t.Fatal("empty report update was accepted")
	}
	if _, err := parseSecurityUpdate([]string{"--severity"}, "es"); err == nil {
		t.Fatal("missing option value was accepted")
	} else if err.Error() != i18n.T("es", "cli.security_invalid_arguments", nil) {
		t.Fatalf("Spanish invalid update arguments error = %v", err)
	}
}

func TestSecurityStatusNotificationIsDisabledWithoutWorkingSMTP(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	cfg.Server.Notifications.Email.SMTP.Port = 1
	cfg.Server.Notifications.Email.SMTP.TLS = "none"
	notifySecurityReportUpdate(context.Background(), db, cfg, t.TempDir(), "sec_0123456789abcdef")
}
