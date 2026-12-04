package app

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/notifications"
	"github.com/apimgr/zipcodes/src/paths"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"golang.org/x/term"
)

func handleSecurityMaintenance(arguments []string, configDir, dataDir string, languages ...string) error {
	language := ""
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(arguments) == 0 || arguments[0] == "--help" || arguments[0] == "help" {
		fmt.Println(i18n.T(language, "cli.security_help", nil))
		return nil
	}
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("zipcodes")
	}
	cfg, err := config.LoadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.security_config_load_failed", map[string]any{"error": err.Error()}))
	}
	if err := authorizeSecurityMaintenance(cfg, language); err != nil {
		return err
	}
	command, args := arguments[0], arguments[1:]
	dbPath := cfg.Server.Database.URL
	if dbPath == "" {
		dbPath = filepath.Join(paths.GetDatabaseDir(dataDir), "server.db")
	}
	if cfg.Server.Database.Driver != "" && cfg.Server.Database.Driver != "sqlite" {
		return errors.New(i18n.T(language, "cli.security_unsupported_driver", map[string]any{"driver": cfg.Server.Database.Driver}))
	}
	db, err := database.Initialize(dbPath)
	if err != nil {
		return errors.New(i18n.T(language, "cli.security_database_open_failed", map[string]any{"error": err.Error()}))
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch command {
	case "list":
		status, err := securityStatusArgument(args, language)
		if err != nil {
			return err
		}
		reports, err := db.ListSecurityReports(ctx, status)
		if err != nil {
			return errors.New(i18n.T(language, "cli.security_report_list_failed", map[string]any{"error": err.Error()}))
		}
		for _, report := range reports {
			fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n", report.TrackingID, localizedSecurityValue(language, "status", report.Status), localizedSecurityValue(language, "severity", report.Severity), report.Component, i18n.FormatTimeInZone(report.CreatedAt, language, i18n.LocalTimeZone()), i18n.FormatTimeInZone(report.UpdatedAt, language, i18n.LocalTimeZone()))
		}
		return nil
	case "show":
		if len(args) != 1 || !validTrackingID(args[0]) {
			return errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
		}
		report, err := db.GetSecurityReport(ctx, args[0])
		if err != nil {
			return securityReportLookupError(err, language)
		}
		fmt.Printf("%s: %s\n%s: %s\n%s: %s\n%s: %s\n%s: %t\n%s: %s\n%s: %s\n%s: %s\n",
			i18n.T(language, "cli.security_tracking_id", nil), report.TrackingID,
			i18n.T(language, "cli.security_status_label", nil), localizedSecurityValue(language, "status", report.Status),
			i18n.T(language, "cli.security_severity_label", nil), localizedSecurityValue(language, "severity", report.Severity),
			i18n.T(language, "cli.security_component_label", nil), report.Component,
			i18n.T(language, "cli.security_cve_requested_label", nil), report.CVERequested,
			i18n.T(language, "cli.security_credit_preference_label", nil), report.CreditPreference,
			i18n.T(language, "cli.security_created_label", nil), i18n.FormatTimeInZone(report.CreatedAt, language, i18n.LocalTimeZone()),
			i18n.T(language, "cli.security_updated_label", nil), i18n.FormatTimeInZone(report.UpdatedAt, language, i18n.LocalTimeZone()))
		if report.CreditName.Valid {
			fmt.Printf("%s: %s\n", i18n.T(language, "cli.security_credit_name_label", nil), report.CreditName.String)
		}
		if report.ResearcherComment != "" {
			fmt.Printf("%s: %s\n", i18n.T(language, "cli.security_researcher_comment_label", nil), report.ResearcherComment)
		}
		if report.DisclosureDate.Valid {
			fmt.Printf("%s: %s\n", i18n.T(language, "cli.security_disclosure_date_label", nil), report.DisclosureDate.String)
		}
		return nil
	case "export":
		if len(args) < 1 || !validTrackingID(args[0]) {
			return errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
		}
		output, err := securityOutputArgument(args[1:], language)
		if err != nil {
			return err
		}
		report, err := db.GetSecurityReport(ctx, args[0])
		if err != nil {
			return securityReportLookupError(err, language)
		}
		if len(report.BodyEncrypted) == 0 {
			return errors.New(i18n.T(language, "cli.security_no_encrypted_body", nil))
		}
		if output == "-" {
			if _, err := os.Stdout.Write(report.BodyEncrypted); err != nil {
				return errors.New(i18n.T(language, "cli.security_report_export_write_failed", map[string]any{"error": err.Error()}))
			}
		} else {
			if output == "" {
				output = report.TrackingID + ".asc"
			}
			file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
			if err != nil {
				return errors.New(i18n.T(language, "cli.security_report_export_file_failed", map[string]any{"error": err.Error()}))
			}
			if err := file.Chmod(0o600); err != nil {
				_ = file.Close()
				return errors.New(i18n.T(language, "cli.security_report_export_file_failed", map[string]any{"error": err.Error()}))
			}
			_, writeErr := file.Write(report.BodyEncrypted)
			closeErr := file.Close()
			if writeErr != nil {
				return errors.New(i18n.T(language, "cli.security_report_export_file_failed", map[string]any{"error": writeErr.Error()}))
			}
			if closeErr != nil {
				return errors.New(i18n.T(language, "cli.security_report_export_file_failed", map[string]any{"error": closeErr.Error()}))
			}
		}
		if err := db.RecordAuditEventFromSource("security", "security.report_exported", "cli", "", "security_report", report.TrackingID, map[string]any{"body_algorithm": report.BodyAlgorithm}, true); err != nil {
			return errors.New(i18n.T(language, "cli.security_report_export_audit_failed", map[string]any{"error": err.Error()}))
		}
		return nil
	case "update":
		if len(args) < 1 || !validTrackingID(args[0]) {
			return errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
		}
		update, err := parseSecurityUpdate(args[1:], language)
		if err != nil {
			return err
		}
		if err := db.UpdateSecurityReport(ctx, args[0], update.status, update.comment, update.disclosureDate, update.severity, time.Now().UTC()); err != nil {
			return errors.New(i18n.T(language, "cli.security_report_update_failed", map[string]any{"error": err.Error()}))
		}
		if update.status != nil {
			notifySecurityReportUpdate(ctx, db, cfg, configDir, args[0])
		}
		fmt.Println(i18n.T(language, "cli.security_updated_success", map[string]any{"tracking_id": args[0]}))
		return nil
	default:
		return errors.New(i18n.T(language, "cli.security_unknown_action", map[string]any{"action": command}))
	}
}

func HandleSecurityMaintenance(arguments []string, configDir, dataDir string, languages ...string) error {
	return handleSecurityMaintenance(arguments, configDir, dataDir, languages...)
}

func localizedSecurityValue(language, category, value string) string {
	if category != "status" && category != "severity" {
		return value
	}
	key := "cli.security_" + category + "_" + value
	translated := i18n.T(language, key, nil)
	if translated == key {
		return value
	}
	return translated
}

func notifySecurityReportUpdate(ctx context.Context, db *database.DB, cfg *config.ServerConfig, configDir, trackingID string) {
	manager := notifications.New(BuildNotificationConfig(cfg, configDir), NotificationLogAdapter{})
	if !ReloadNotifications(manager, cfg, configDir).Enabled {
		return
	}
	report, err := db.GetSecurityReport(ctx, trackingID)
	if err != nil || len(report.ContactEncrypted) == 0 {
		return
	}
	key, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		log.Printf("WARN security status notification skipped: at-rest key unavailable")
		return
	}
	plaintext, err := projectsecurity.DecryptAESGCM(key, report.ContactEncrypted)
	if err != nil {
		previous, found, previousErr := previousEncryptionKey(db, key)
		until, untilFound, untilErr := db.GetAppSecret("encryption_key_previous_until")
		expires, parseErr := time.Parse(time.RFC3339Nano, until)
		if previousErr != nil || untilErr != nil || !found || !untilFound || parseErr != nil || !time.Now().Before(expires) {
			log.Printf("WARN security.decrypt_failed table=security_reports row_id=%s", trackingID)
			return
		}
		plaintext, err = projectsecurity.DecryptAESGCM(previous, report.ContactEncrypted)
		if err != nil {
			log.Printf("WARN security.decrypt_failed table=security_reports row_id=%s", trackingID)
			return
		}
		reencrypted, encryptErr := projectsecurity.EncryptAESGCM(key, plaintext)
		if encryptErr != nil || db.ReencryptSecurityContact(ctx, trackingID, reencrypted) != nil {
			log.Printf("WARN security.decrypt_failed table=security_reports row_id=%s", trackingID)
			return
		}
	}
	var contact struct {
		Email         string `json:"email"`
		ResearcherPGP string `json:"researcher_gpg"`
	}
	if json.Unmarshal(plaintext, &contact) != nil || strings.TrimSpace(contact.Email) == "" {
		return
	}
	values := map[string]string{"tracking_id": report.TrackingID, "status": report.Status, "language": report.ResearcherLanguage}
	if strings.TrimSpace(contact.ResearcherPGP) != "" {
		subject, body, renderErr := manager.RenderTemplate("security_report_status", values)
		if renderErr != nil {
			log.Printf("WARN security status notification template failed tracking_id=%s", trackingID)
			return
		}
		message := subject + "\n\n" + body + "\n"
		encrypted, encryptErr := projectsecurity.EncryptArmoredToKeySource(ctx, []byte(contact.ResearcherPGP), []byte(message))
		if encryptErr != nil {
			log.Printf("WARN security status notification skipped: researcher key invalid")
			return
		}
		if err := manager.NotifyWithAttachment(ctx, "security_status_encrypted", contact.Email, "", "security-status.asc", encrypted, values); err != nil {
			log.Printf("WARN security status notification failed tracking_id=%s", trackingID)
		}
		return
	}
	if err := manager.Notify(ctx, "security_report_status", contact.Email, values); err != nil {
		log.Printf("WARN security status notification failed tracking_id=%s", trackingID)
	}
}

func authorizeSecurityMaintenance(cfg *config.ServerConfig, languages ...string) error {
	language := securityCommandLanguage(languages)
	if isElevatedAtStart() {
		return nil
	}
	if cfg == nil || cfg.Secrets.Unavailable || cfg.Secrets.InvalidToken || !config.ValidOperatorToken(cfg.Secrets.Server.Token) {
		return errors.New(i18n.T(language, "cli.security_authorization_required", nil))
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New(i18n.T(language, "cli.security_interactive_required", nil))
	}
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.security_operator_token_prompt", nil))
	provided, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return localizedCLIOperationFailure(language, "security_token_read_failed", err)
	}
	if subtle.ConstantTimeCompare(provided, []byte(cfg.Secrets.Server.Token)) != 1 {
		return errors.New(i18n.T(language, "cli.security_token_invalid", nil))
	}
	return nil
}

func validTrackingID(value string) bool {
	if len(value) != 20 || !strings.HasPrefix(value, "sec_") {
		return false
	}
	for _, character := range value[4:] {
		if character < '0' || character > '9' {
			if character < 'a' || character > 'f' {
				return false
			}
		}
	}
	return true
}

func securityStatusArgument(args []string, languages ...string) (string, error) {
	language := securityCommandLanguage(languages)
	status := ""
	for index := 0; index < len(args); index++ {
		if args[index] == "--status" && index+1 < len(args) {
			status = args[index+1]
			index++
		} else if strings.HasPrefix(args[index], "--status=") {
			status = strings.TrimPrefix(args[index], "--status=")
		} else {
			return "", errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
		}
	}
	if status != "" && !database.ValidSecurityReportStatus(status) {
		return "", errors.New(i18n.T(language, "cli.security_invalid_status", nil))
	}
	return status, nil
}

func securityOutputArgument(args []string, languages ...string) (string, error) {
	language := securityCommandLanguage(languages)
	output := ""
	for index := 0; index < len(args); index++ {
		if args[index] == "--output" && index+1 < len(args) {
			output = args[index+1]
			index++
		} else if strings.HasPrefix(args[index], "--output=") {
			output = strings.TrimPrefix(args[index], "--output=")
		} else {
			return "", errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
		}
	}
	return output, nil
}

type securityReportUpdate struct {
	status         *string
	comment        *string
	disclosureDate *string
	severity       *string
}

func parseSecurityUpdate(args []string, languages ...string) (securityReportUpdate, error) {
	language := securityCommandLanguage(languages)
	var update securityReportUpdate
	fields := map[string]*(*string){"--status": &update.status, "--comment": &update.comment, "--disclosure-date": &update.disclosureDate, "--severity": &update.severity}
	for index := 0; index < len(args); index++ {
		key := args[index]
		if field := fields[key]; field != nil {
			if index+1 >= len(args) {
				return update, errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
			}
			value := args[index+1]
			index++
			*field = &value
			continue
		}
		matched := false
		for key, field := range fields {
			if strings.HasPrefix(args[index], key+"=") {
				value := strings.TrimPrefix(args[index], key+"=")
				*field = &value
				matched = true
				break
			}
		}
		if !matched {
			return update, errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
		}
	}
	if update.status == nil && update.comment == nil && update.disclosureDate == nil && update.severity == nil {
		return update, errors.New(i18n.T(language, "cli.security_invalid_arguments", nil))
	}
	return update, nil
}

func securityCommandLanguage(languages []string) string {
	if len(languages) == 0 || strings.TrimSpace(languages[0]) == "" {
		return "en"
	}
	return languages[0]
}

func securityReportLookupError(err error, languages ...string) error {
	if errors.Is(err, sql.ErrNoRows) {
		language := securityCommandLanguage(languages)
		return errors.New(i18n.T(language, "cli.security_report_not_found", nil))
	}
	language := securityCommandLanguage(languages)
	message := i18n.T(language, "cli.security_report_read_failed", map[string]any{"error": err.Error()})
	return localizedSecurityReportReadError{message: message, cause: err}
}

type localizedSecurityReportReadError struct {
	message string
	cause   error
}

func (err localizedSecurityReportReadError) Error() string { return err.message }
func (err localizedSecurityReportReadError) Unwrap() error { return err.cause }
