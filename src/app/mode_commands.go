package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/paths"
)

type modeMaintenanceAuthorizationError struct {
	cause error
}

func (err modeMaintenanceAuthorizationError) Error() string { return err.cause.Error() }

func (err modeMaintenanceAuthorizationError) Unwrap() error { return err.cause }

func validMaintenanceModeArgument(arguments []string) bool {
	return len(arguments) == 1 && validConfiguredMode(arguments[0])
}

func validConfiguredMode(value string) bool {
	switch strings.TrimSpace(value) {
	case "production", "development", "debug":
		return true
	default:
		return false
	}
}

// HandleModeMaintenance changes server.mode in server.yml for the next restart.
func HandleModeMaintenance(arguments []string, configDir string, languages ...string) error {
	language := securityCommandLanguage(languages)
	current, err := user.Current()
	username := ""
	if err == nil {
		username = current.Username
	}
	return handleModeMaintenance(arguments, configDir, language, IsElevatedAtStart(), username, authorizeSecurityMaintenance)
}

func handleModeMaintenance(arguments []string, configDir, language string, elevated bool, username string, authorize func(*config.ServerConfig, ...string) error) error {
	return handleModeMaintenanceWithOutput(arguments, configDir, language, elevated, username, authorize, os.Stdout, os.Stderr)
}

func handleModeMaintenanceWithOutput(arguments []string, configDir, language string, elevated bool, username string, authorize func(*config.ServerConfig, ...string) error, stdout, stderr io.Writer) error {
	if !validMaintenanceModeArgument(arguments) {
		return errors.New(i18n.T(language, "cli.maintenance_mode_usage", nil))
	}
	mode := strings.TrimSpace(arguments[0])
	configDir, err := tokenConfigDir(configDir)
	if err != nil {
		return localizedCLIOperationFailure(language, "maintenance_mode_config_failed", err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	cfg, err := config.LoadReadOnly(configPath)
	if err != nil {
		return localizedCLIOperationFailure(language, "maintenance_mode_config_failed", err)
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return localizedCLIOperationFailure(language, "maintenance_mode_config_failed", err)
	}
	cfg.Secrets = secrets
	if elevated {
		if _, err := fmt.Fprintln(stderr, i18n.T(language, "cli.maintenance_mode_root_warning", nil)); err != nil {
			return localizedCLIOperationFailure(language, "maintenance_mode_persist_failed", err)
		}
	} else if username != paths.ProjectName {
		return modeMaintenanceAuthorizationError{cause: errors.New(i18n.T(language, "cli.security_authorization_required", nil))}
	} else if err := authorize(cfg, language); err != nil {
		return modeMaintenanceAuthorizationError{cause: err}
	}
	if err := config.PersistServerMode(configPath, mode); err != nil {
		return localizedCLIOperationFailure(language, "maintenance_mode_persist_failed", err)
	}
	if _, err := fmt.Fprintln(stdout, i18n.T(language, "cli.maintenance_mode_saved", map[string]any{"mode": mode})); err != nil {
		return localizedCLIOperationFailure(language, "maintenance_mode_persist_failed", err)
	}
	if _, err := fmt.Fprintln(stdout, i18n.T(language, "cli.maintenance_mode_restart_required", nil)); err != nil {
		return localizedCLIOperationFailure(language, "maintenance_mode_persist_failed", err)
	}
	return nil
}
