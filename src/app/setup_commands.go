package app

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/paths"
	"golang.org/x/term"
)

// HandleSetupMaintenance creates a missing first-run server.yml or prints
// read-only recovery guidance for an existing installation.
func HandleSetupMaintenance(arguments []string, configDir, dataDir string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	return handleSetupMaintenance(arguments, configDir, dataDir, language, IsElevatedAtStart(), terminalSetupConfirmation, database.IsSQLiteFileEmpty)
}

func handleSetupMaintenance(arguments []string, configDir, dataDir, language string, elevated bool, confirm func(string) bool, isEmpty func(string) (bool, error)) error {
	if len(arguments) == 1 && (arguments[0] == "help" || arguments[0] == "--help") {
		fmt.Println(i18n.T(language, "cli.setup_help", nil))
		return nil
	}
	if len(arguments) != 0 {
		return errors.New(i18n.T(language, "cli.setup_invalid_arguments", nil))
	}
	configPath, err := setupConfigPath(configDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.setup_path_invalid", nil))
	}
	if _, err := os.Lstat(configPath); err == nil {
		if elevated {
			messageKey := "cli.setup_recovery_guidance"
			if _, loadErr := config.LoadReadOnly(configPath); loadErr != nil {
				messageKey = "cli.setup_recovery_config_invalid"
			}
			fmt.Println(i18n.T(language, messageKey, map[string]any{"path": configPath}))
		} else {
			fmt.Println(i18n.T(language, "cli.setup_complete", map[string]any{"command": filepath.Base(os.Args[0])}))
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New(i18n.T(language, "cli.setup_path_invalid", nil))
	}
	if elevated {
		if confirm == nil || !confirm(language) {
			return errors.New(i18n.T(language, "cli.setup_confirmation_required", nil))
		}
	} else {
		resolvedDataDir, err := setupDataDir(dataDir)
		if err != nil {
			return errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
		}
		databasePath, err := setupFirstRunDatabasePath(resolvedDataDir, configPath, language)
		if err != nil {
			fmt.Println(i18n.T(language, "cli.setup_complete", map[string]any{"command": filepath.Base(os.Args[0])}))
			return nil
		}
		empty, err := isEmpty(databasePath)
		if err != nil || !empty {
			fmt.Println(i18n.T(language, "cli.setup_complete", map[string]any{"command": filepath.Base(os.Args[0])}))
			return nil
		}
	}
	created, err := config.CreateDefaultConfigFile(configPath)
	if err != nil {
		return errors.New(i18n.T(language, "cli.setup_create_failed", nil))
	}
	if !created {
		fmt.Println(i18n.T(language, "cli.setup_complete", map[string]any{"command": filepath.Base(os.Args[0])}))
		return nil
	}
	fmt.Println(i18n.T(language, "cli.setup_created", map[string]any{"path": configPath}))
	return nil
}

func terminalSetupConfirmation(language string) bool {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false
	}
	phrase := "CREATE server.yml"
	fmt.Fprint(os.Stderr, i18n.T(language, "cli.setup_create_prompt", map[string]any{"phrase": phrase}))
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false
	}
	return strings.TrimSpace(answer) == phrase
}

func setupConfigPath(configDir string) (string, error) {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	resolved, err := paths.SafeDirPath(configDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, "server.yml"), nil
}

func setupDataDir(dataDir string) (string, error) {
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("zipcodes")
	}
	return paths.SafeDirPath(dataDir)
}

func setupFirstRunDatabasePath(dataDir, configPath, language string) (string, error) {
	settings, err := config.LoadReadOnly(configPath)
	if err != nil {
		return "", errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		return "", errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
	}
	databaseURL := strings.TrimSpace(settings.Server.Database.URL)
	if secrets.Server.Database.URL != "" {
		databaseURL = strings.TrimSpace(secrets.Server.Database.URL)
	}
	if databaseURL == "" {
		databaseURL = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	}
	if databaseURL == "" {
		if config.NormalizeDatabaseDriver(settings.Server.Database.Driver) != "sqlite" {
			return "", errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
		}
		return filepath.Join(paths.GetDatabaseDir(dataDir), "server.db"), nil
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
	}
	if parsed.Scheme == "file" {
		return databaseURL, nil
	}
	if parsed.Scheme != "" || config.NormalizeDatabaseDriver(settings.Server.Database.Driver) != "sqlite" {
		return "", errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
	}
	if !filepath.IsAbs(databaseURL) {
		return "", errors.New(i18n.T(language, "cli.setup_database_unavailable", nil))
	}
	return databaseURL, nil
}
