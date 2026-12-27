package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/paths"
)

func HandleDataMaintenance(arguments []string, configDir, dataDir, logsDir string, languages ...string) (returnErr error) {
	language := securityCommandLanguage(languages)
	if len(arguments) == 1 && (arguments[0] == "help" || arguments[0] == "--help") {
		fmt.Println(i18n.T(language, "cli.data_help", nil))
		return nil
	}
	if len(arguments) == 0 {
		return errors.New(i18n.T(language, "cli.data_invalid_arguments", nil))
	}
	operation := arguments[0]
	var ownerPrefix, output string
	var skipConfirmation bool
	var err error
	switch operation {
	case "export":
		ownerPrefix, output, err = parseDataExportArguments(arguments[1:], language)
	case "delete":
		ownerPrefix, skipConfirmation, err = parseDataDeleteArguments(arguments[1:], language)
	default:
		err = errors.New(i18n.T(language, "cli.data_invalid_arguments", nil))
	}
	if err != nil {
		return err
	}
	configDir, err = tokenConfigDir(configDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_config_failed", nil))
	}
	cfg, err := config.LoadReadOnly(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_config_failed", nil))
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_config_failed", nil))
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
		return errors.New(i18n.T(language, "cli.data_database_failed", nil))
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_database_failed", nil))
	}
	defer func() { returnErr = errors.Join(returnErr, db.Close()) }()
	auditManager, err := configureDataAuditLogger(cfg, logsDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_audit_failed", nil))
	}
	defer func() { returnErr = errors.Join(returnErr, auditManager.Close()) }()
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		return errors.New(i18n.T(language, "cli.data_audit_failed", nil))
	}
	if operation == "delete" {
		return deleteOwnerData(db, ownerPrefix, skipConfirmation, language)
	}
	now := time.Now().UTC()
	export, err := db.ExportOwnerData(context.Background(), ownerPrefix, now)
	if err != nil {
		if errors.Is(err, database.ErrOwnerPrefixNotFound) || errors.Is(err, database.ErrOwnerPrefixAmbiguous) {
			return errors.New(i18n.T(language, "cli.data_owner_not_found", nil))
		}
		return errors.New(i18n.T(language, "cli.data_database_failed", nil))
	}
	requestID, err := database.NewAPITokenID()
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_export_failed", nil))
	}
	if err := db.RecordAuditEventFromSource("compliance", "compliance.data_export_requested", "cli", "local", "owner", export.Owner.ID, map[string]any{"request_id": requestID}, true); err != nil {
		return errors.New(i18n.T(language, "cli.data_audit_failed", nil))
	}
	encoded, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_export_failed", nil))
	}
	encoded = append(encoded, '\n')
	if err := writeOwnerDataExport(output, export.Owner.ID, now, encoded, os.Stdout); err != nil {
		return errors.New(i18n.T(language, "cli.data_export_write_failed", nil))
	}
	if err := db.RecordAuditEventFromSource("compliance", "compliance.data_export_completed", "cli", "local", "owner", export.Owner.ID, map[string]any{"request_id": requestID, "file_size": len(encoded)}, true); err != nil {
		return errors.New(i18n.T(language, "cli.data_audit_failed", nil))
	}
	return nil
}

func parseDataDeleteArguments(arguments []string, language string) (string, bool, error) {
	owner := ""
	skip := false
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch {
		case argument == "--owner" && index+1 < len(arguments):
			index++
			if owner != "" || strings.TrimSpace(arguments[index]) == "" {
				return "", false, errors.New(i18n.T(language, "cli.data_delete_invalid_arguments", nil))
			}
			owner = strings.TrimSpace(arguments[index])
		case strings.HasPrefix(argument, "--owner="):
			if owner != "" || strings.TrimSpace(strings.TrimPrefix(argument, "--owner=")) == "" {
				return "", false, errors.New(i18n.T(language, "cli.data_delete_invalid_arguments", nil))
			}
			owner = strings.TrimSpace(strings.TrimPrefix(argument, "--owner="))
		case argument == "--yes" && !skip:
			skip = true
		default:
			return "", false, errors.New(i18n.T(language, "cli.data_delete_invalid_arguments", nil))
		}
	}
	if owner == "" {
		return "", false, errors.New(i18n.T(language, "cli.data_delete_invalid_arguments", nil))
	}
	return owner, skip, nil
}

func deleteOwnerData(db *database.DB, ownerPrefix string, skipConfirmation bool, language string) error {
	target, err := db.OwnerDeletionTargetByPrefix(context.Background(), ownerPrefix)
	if err != nil {
		return dataOwnerTargetError(err, language)
	}
	if _, err := fmt.Fprint(os.Stdout, i18n.T(language, "cli.data_delete_summary", map[string]any{
		"owner": target.OwnerID, "tokens": target.TokenCount, "resources": target.ResourceCount,
	})); err != nil {
		return errors.New(i18n.T(language, "cli.data_output_failed", nil))
	}
	if err := confirmFromTerminal(language, "cli.data_delete_prompt", target.OwnerID, skipConfirmation); err != nil {
		if errors.Is(err, errConfirmationRequired) {
			return errors.New(i18n.T(language, "cli.data_confirmation_required", nil))
		}
		return errors.New(i18n.T(language, "cli.destructive_confirmation_mismatch", nil))
	}
	requestID, err := database.NewAPITokenID()
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_database_failed", nil))
	}
	if err := db.RecordAuditEventFromSource("compliance", "compliance.data_deletion_requested", "cli", "local", "owner", target.OwnerID, map[string]any{"request_id": requestID}, true); err != nil {
		return errors.New(i18n.T(language, "cli.data_audit_failed", nil))
	}
	deleted, err := db.DeleteOwnerWithAudit(context.Background(), ownerPrefix, "compliance.data_deletion_completed")
	if err != nil {
		return dataOwnerTargetError(err, language)
	}
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		return errors.New(i18n.T(language, "cli.data_audit_pending", nil))
	}
	_, err = fmt.Fprint(os.Stdout, i18n.T(language, "cli.data_delete_completed", map[string]any{
		"deleted": deleted.TokenCount + 1 + deleted.ResourceCount, "anonymized": 0,
	}))
	if err != nil {
		return errors.New(i18n.T(language, "cli.data_output_failed", nil))
	}
	return nil
}

func dataOwnerTargetError(err error, language string) error {
	switch {
	case errors.Is(err, database.ErrOwnerTokenNotFound), errors.Is(err, database.ErrOwnerPrefixNotFound):
		return errors.New(i18n.T(language, "cli.data_owner_not_found", nil))
	case errors.Is(err, database.ErrOwnerTokenAmbiguous), errors.Is(err, database.ErrOwnerPrefixAmbiguous):
		return errors.New(i18n.T(language, "cli.data_owner_ambiguous", nil))
	default:
		return errors.New(i18n.T(language, "cli.data_database_failed", nil))
	}
}

func parseDataExportArguments(arguments []string, language string) (string, string, error) {
	owner, output := "", ""
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch {
		case argument == "--owner" && index+1 < len(arguments):
			index++
			if owner != "" || strings.TrimSpace(arguments[index]) == "" {
				return "", "", errors.New(i18n.T(language, "cli.data_export_invalid_arguments", nil))
			}
			owner = strings.TrimSpace(arguments[index])
		case strings.HasPrefix(argument, "--owner="):
			if owner != "" || strings.TrimSpace(strings.TrimPrefix(argument, "--owner=")) == "" {
				return "", "", errors.New(i18n.T(language, "cli.data_export_invalid_arguments", nil))
			}
			owner = strings.TrimSpace(strings.TrimPrefix(argument, "--owner="))
		case argument == "--output" && index+1 < len(arguments):
			index++
			if output != "" || strings.TrimSpace(arguments[index]) == "" {
				return "", "", errors.New(i18n.T(language, "cli.data_export_invalid_arguments", nil))
			}
			output = strings.TrimSpace(arguments[index])
		case strings.HasPrefix(argument, "--output="):
			if output != "" || strings.TrimSpace(strings.TrimPrefix(argument, "--output=")) == "" {
				return "", "", errors.New(i18n.T(language, "cli.data_export_invalid_arguments", nil))
			}
			output = strings.TrimSpace(strings.TrimPrefix(argument, "--output="))
		default:
			return "", "", errors.New(i18n.T(language, "cli.data_export_invalid_arguments", nil))
		}
	}
	if owner == "" {
		return "", "", errors.New(i18n.T(language, "cli.data_export_invalid_arguments", nil))
	}
	return owner, output, nil
}

func writeOwnerDataExport(output, ownerID string, now time.Time, contents []byte, stdout io.Writer) error {
	if output == "-" {
		_, err := stdout.Write(contents)
		return err
	}
	if output == "" {
		ownerBytes, decodeErr := hex.DecodeString(ownerID)
		if decodeErr != nil || len(ownerBytes) != 16 {
			return errors.New("owner identifier is not a safe export filename component")
		}
		output = fmt.Sprintf("zipcodes-export-%s-%s.json", ownerID, now.UTC().Format("20060102"))
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(output)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func configureDataAuditLogger(cfg *config.ServerConfig, logsDir string) (*logging.Manager, error) {
	if cfg == nil || !cfg.Server.Logs.Audit.Enabled {
		return nil, logging.ErrAuditUnavailable
	}
	if strings.TrimSpace(logsDir) == "" {
		logsDir = paths.GetLogsDir("zipcodes")
	}
	audit := cfg.Server.Logs.Audit
	rotate := audit.Rotate
	if rotate == "" {
		rotate = cfg.Server.Logs.Defaults.Rotate
	}
	if rotate == "" {
		rotate = "daily"
	}
	keep := audit.Keep
	if keep == "" {
		keep = cfg.Server.Logs.Defaults.Keep
	}
	if keep == "" {
		keep = "none"
	}
	manager, err := logging.Configure(logsDir, logging.Config{
		Level: cfg.Server.Logs.Level, SystemMode: paths.IsSystemMode(),
		Defaults: logging.FileConfig{Rotate: rotate, Keep: keep, Custom: cfg.Server.Logs.Defaults.Custom},
		Files: map[string]logging.FileConfig{"audit": {
			Filename: audit.Filename, Format: audit.Format, Rotate: rotate, Keep: keep,
			Enabled: true, Compress: config.EffectiveLogCompression(cfg.Server.Logs, audit), Custom: cfg.Server.Logs.Defaults.Custom,
			Events: audit.Events, IncludeUserAgent: audit.IncludeUserAgent, Group: audit.Group,
		}},
	})
	return manager, err
}
