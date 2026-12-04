package app

import (
	"context"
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
	"github.com/apimgr/zipcodes/src/paths"
)

// HandleTokenMaintenance lists token metadata without exposing token values.
func HandleTokenMaintenance(arguments []string, configDir, dataDir string, languages ...string) error {
	language := securityCommandLanguage(languages)
	if len(arguments) == 1 && (arguments[0] == "help" || arguments[0] == "--help") {
		fmt.Println(i18n.T(language, "cli.token_help", nil))
		return nil
	}
	operation, prefix, skipConfirmation, err := parseTokenMaintenanceArguments(arguments, language)
	if err != nil {
		return errors.New(i18n.T(language, "cli.token_invalid_arguments", nil))
	}
	configDir, err = tokenConfigDir(configDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.token_config_failed", nil))
	}
	cfg, err := config.LoadReadOnly(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.token_config_failed", nil))
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return errors.New(i18n.T(language, "cli.token_config_failed", nil))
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
		return errors.New(i18n.T(language, "cli.token_database_failed", nil))
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.token_database_failed", nil))
	}
	defer func() { _ = db.Close() }()
	if operation == "list" {
		summaries, err := db.ListAPITokenSummaries(context.Background(), time.Now().UTC())
		if err != nil {
			return errors.New(i18n.T(language, "cli.token_database_failed", nil))
		}
		if err := writeTokenSummaries(os.Stdout, summaries, language); err != nil {
			return errors.New(i18n.T(language, "cli.token_output_failed", nil))
		}
		return nil
	}
	logsDir := paths.GetLogsDir("zipcodes")
	auditManager, err := configureDataAuditLogger(cfg, logsDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.token_audit_failed", nil))
	}
	defer func() { _ = auditManager.Close() }()
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		return errors.New(i18n.T(language, "cli.token_audit_failed", nil))
	}
	target, err := db.OwnerDeletionTargetByPrefix(context.Background(), prefix)
	if err != nil {
		return tokenTargetError(err, language)
	}
	expected := target.TokenPrefix
	promptKey := "cli.token_revoke_linked_prompt"
	if target.TokenKind == "primary" {
		expected = target.OwnerID
		promptKey = "cli.token_revoke_owner_prompt"
	}
	if _, err := fmt.Fprint(os.Stdout, i18n.T(language, "cli.token_revoke_summary", map[string]any{
		"owner": target.OwnerID, "kind": localizedTokenKind(language, target.TokenKind),
		"tokens": target.TokenCount, "resources": target.ResourceCount,
	})); err != nil {
		return errors.New(i18n.T(language, "cli.token_output_failed", nil))
	}
	if err := confirmFromTerminal(language, promptKey, expected, skipConfirmation); err != nil {
		if errors.Is(err, errConfirmationRequired) {
			return errors.New(i18n.T(language, "cli.token_confirmation_required", nil))
		}
		return errors.New(i18n.T(language, "cli.destructive_confirmation_mismatch", nil))
	}
	revoked, err := db.RevokeTokenWithAudit(context.Background(), prefix)
	if err != nil {
		return tokenTargetError(err, language)
	}
	if err := db.FlushAuditOutbox(context.Background()); err != nil {
		return errors.New(i18n.T(language, "cli.token_audit_pending", nil))
	}
	var outputErr error
	if revoked.TokenKind == "primary" {
		_, outputErr = fmt.Fprintln(os.Stdout, i18n.T(language, "cli.token_owner_deleted", map[string]any{"owner": revoked.OwnerID}))
	} else {
		_, outputErr = fmt.Fprintln(os.Stdout, i18n.T(language, "cli.token_linked_revoked", map[string]any{"prefix": revoked.TokenPrefix}))
	}
	if outputErr != nil {
		return errors.New(i18n.T(language, "cli.token_output_failed", nil))
	}
	return nil
}

func parseTokenMaintenanceArguments(arguments []string, language string) (string, string, bool, error) {
	if len(arguments) == 1 && arguments[0] == "list" {
		return "list", "", false, nil
	}
	if len(arguments) < 2 || arguments[0] != "revoke" || strings.TrimSpace(arguments[1]) == "" {
		return "", "", false, errors.New(i18n.T(language, "cli.token_invalid_arguments", nil))
	}
	skip := false
	for _, argument := range arguments[2:] {
		if argument != "--yes" || skip {
			return "", "", false, errors.New(i18n.T(language, "cli.token_invalid_arguments", nil))
		}
		skip = true
	}
	return "revoke", strings.TrimSpace(arguments[1]), skip, nil
}

func tokenTargetError(err error, language string) error {
	switch {
	case errors.Is(err, database.ErrOwnerTokenNotFound):
		return errors.New(i18n.T(language, "cli.token_prefix_not_found", nil))
	case errors.Is(err, database.ErrOwnerTokenAmbiguous):
		return errors.New(i18n.T(language, "cli.token_prefix_ambiguous", nil))
	default:
		return errors.New(i18n.T(language, "cli.token_database_failed", nil))
	}
}

func writeTokenSummaries(output io.Writer, summaries []database.APITokenSummary, language string) error {
	if _, err := fmt.Fprintln(output, i18n.T(language, "cli.token_list_header", nil)); err != nil {
		return err
	}
	for _, token := range summaries {
		lastUsed := ""
		if token.LastUsedAt != nil {
			lastUsed = i18n.FormatTimeInZone(*token.LastUsedAt, language, i18n.LocalTimeZone())
		}
		kind := localizedTokenKind(language, token.Kind)
		status := i18n.T(language, "cli.token_status_"+token.Status, nil)
		if _, err := fmt.Fprintf(output, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", token.Prefix, kind, token.OwnerID, token.Name, i18n.FormatTimeInZone(token.CreatedAt, language, i18n.LocalTimeZone()), lastUsed, status); err != nil {
			return err
		}
	}
	return nil
}

func localizedTokenKind(language, kind string) string {
	if kind != "primary" && kind != "linked" {
		return kind
	}
	return i18n.T(language, "cli.token_kind_"+kind, nil)
}

func tokenConfigDir(configDir string) (string, error) {
	if strings.TrimSpace(configDir) == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if strings.TrimSpace(configDir) == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	return paths.SafeDirPath(configDir)
}
