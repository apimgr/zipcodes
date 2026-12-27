package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/data"
	"github.com/apimgr/zipcodes/src/mode"
	shellcmd "github.com/apimgr/zipcodes/src/shell"
	"github.com/apimgr/zipcodes/src/svcmgr"
)

var prepareRootMaintenanceCommandForRun = prepareRootMaintenanceCommand

func runCommand(ctx context.Context, applicationConfig config.ServerConfig) (exitCode int) {
	options := applicationConfig.Runtime
	language := resolveServerCommandLanguage(options.Lang, options.ConfigDir)
	startedElevated := IsElevatedAtStart()
	if handled, code := shellcmd.Handle(options.RawArguments, filepath.Base(os.Args[0]), language, os.Stdout, os.Stderr); handled {
		return code
	}
	colorSetting := strings.TrimSpace(options.Color)
	if colorSetting != "" && !strings.EqualFold(colorSetting, "auto") {
		enabled, err := config.ParseBool(colorSetting, false)
		if err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(language, "cli.invalid_color_option", map[string]any{"value": options.Color}))
			fmt.Fprintln(os.Stderr, i18n.T(language, "cli.usage_hint", map[string]any{"command": filepath.Base(os.Args[0])}))
			return 2
		}
		if !enabled {
			if err := os.Setenv("NO_COLOR", "1"); err != nil {
				fatalExit(70, "cannot disable colored output: %v", err)
			}
		}
	}
	if options.Debug {
		log.SetFlags(log.LstdFlags | log.Lshortfile)
		if err := os.Setenv("DEBUG", "1"); err != nil {
			fatalExit(70, "cannot enable debug mode: %v", err)
		}
	}
	if options.UpdateProvided && (options.Update == "--help" || options.Update == "help") {
		printUpdateHelp(language, options.ConfigDir, options.DataDir)
		return 0
	}
	if options.Maintenance == "--help" || options.Maintenance == "help" {
		printHelp(language, options.ConfigDir)
		return 0
	}
	if options.Help {
		printHelp(language, options.ConfigDir)
		return 0
	}
	if options.ShowVersion {
		fmt.Printf("%s %s (%s)\n", filepath.Base(os.Args[0]), RuntimeVersion, RuntimeCommitID)
		fmt.Printf("%s %s\n", i18n.T(language, "cli.version_built", nil), processBuildTime())
		fmt.Printf("%s %s\n", i18n.T(language, "cli.version_go", nil), runtime.Version())
		fmt.Printf("%s %s/%s\n", i18n.T(language, "cli.version_os_arch", nil), runtime.GOOS, runtime.GOARCH)
		return 0
	}
	if err := mode.Initialize(options.Mode); err != nil {
		log.Printf("Warning: invalid mode: %v", err)
	}
	if options.ShowStatus {
		printPersistedUpdateStatus(&applicationConfig, options.DataDir, language)
		return checkServerStatus(options.Port, language)
	}
	if options.Service != "" {
		uninstallPaths := uninstallPathsForOptions(options, svcmgr.DefaultUninstallPaths())
		if err := handleServiceCommandWithInstallConfig(options.Service, uninstallPaths, &applicationConfig, language); err != nil {
			printCLICommandError(language, "service_command_failed", err)
			return 70
		}
		return 0
	}
	if options.Maintenance != "" {
		maintenanceCommand := options.Maintenance
		maintenanceArguments := options.Arguments
		if strings.HasPrefix(maintenanceCommand, "update") {
			maintenanceArguments = append([]string{strings.TrimSpace(strings.TrimPrefix(maintenanceCommand, "update"))}, maintenanceArguments...)
			maintenanceCommand = "update"
		}
		if rootMaintenanceNeedsPrivilegeDrop(startedElevated, runtime.GOOS, maintenanceCommand, maintenanceArguments...) {
			if err := prepareRootMaintenanceCommandForRun(options); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 70
			}
		}
		switch {
		case options.Maintenance == "on" || options.Maintenance == "off":
			handleMaintenanceMode(options.Maintenance, language)
		case options.Maintenance == "mode":
			if !validMaintenanceModeArgument(options.Arguments) {
				printCLIUsageError(language, "maintenance_mode_usage", nil)
				return 2
			}
			if err := HandleModeMaintenance(options.Arguments, options.ConfigDir, language); err != nil {
				printCLICommandError(language, "maintenance_mode_change_failed", err)
				var authorizationErr modeMaintenanceAuthorizationError
				if errors.As(err, &authorizationErr) {
					return 77
				}
				return 74
			}
		case options.Maintenance == "email":
			if err := HandleEmailTest(options.Arguments, options.ConfigDir, language); err != nil {
				printCLICommandError(language, "email_command_failed", err)
				return 65
			}
		case strings.HasPrefix(options.Maintenance, "update"):
			arguments := append([]string{strings.TrimSpace(strings.TrimPrefix(options.Maintenance, "update"))}, options.Arguments...)
			return handleUpdateCommand(strings.TrimSpace(strings.Join(arguments, " ")), nil, options.ConfigDir, options.DataDir, startedElevated, language)
		case options.Maintenance == "security":
			if err := HandleSecurityMaintenance(options.Arguments, options.ConfigDir, options.DataDir, language); err != nil {
				printCLICommandError(language, "security_command_failed", err)
				return 65
			}
		case options.Maintenance == "pgp":
			if err := HandlePGPMaintenance(options.Arguments, options.ConfigDir, options.DataDir, language); err != nil {
				printCLICommandError(language, "pgp_command_failed", err)
				return 65
			}
		case options.Maintenance == "secret":
			if err := HandleSecretMaintenance(options.Arguments, options.ConfigDir, options.DataDir, language); err != nil {
				printCLICommandError(language, "secret_command_failed", err)
				return 65
			}
		case options.Maintenance == "setup":
			if err := HandleSetupMaintenance(options.Arguments, options.ConfigDir, options.DataDir, language); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 65
			}
		case options.Maintenance == "config":
			if len(options.Arguments) != 1 || options.Arguments[0] != "show" {
				printCLIUsageError(language, "maintenance_unknown_command", map[string]any{"command": "config " + strings.Join(options.Arguments, " ")})
				return 2
			}
			if err := writeConfigShow(os.Stdout, configShowPath(options), options); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 74
			}
		case options.Maintenance == "token":
			if err := HandleTokenMaintenance(options.Arguments, options.ConfigDir, options.DataDir, language); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 65
			}
		case options.Maintenance == "data":
			if err := HandleDataMaintenance(options.Arguments, options.ConfigDir, options.DataDir, options.LogsDir, language); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 65
			}
		case options.Maintenance == "compliance":
			if err := HandleComplianceMaintenance(options.Arguments, options.ConfigDir, options.DataDir, options.LogsDir, options.BackupDir, language); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 65
			}
		case options.Maintenance == "tor":
			if err := HandleTorMaintenance(options.Arguments, options.ConfigDir, options.DataDir, options.Port, language); err != nil {
				printCLICommandError(language, "tor_command_failed", err)
				return 65
			}
		case options.Maintenance == "scheduler":
			runTask := func(name string) error {
				zipcodeData, err := data.ReadFile("zipcodes.json")
				if err != nil {
					return fmt.Errorf("read embedded zipcode data: %w", err)
				}
				backupDir := options.BackupDir
				if backupDir == "" {
					backupDir = ResolveBackupDir(options.DataDir)
				}
				backupDir, err = filepath.Abs(backupDir)
				if err != nil {
					return fmt.Errorf("resolve backup directory: %w", err)
				}
				return RunWithConfig(ctx, RunConfig{
					ApplicationConfig: nil,
					ConfigPath:        options.ConfigPath, ConfigDir: options.ConfigDir, DataDir: options.DataDir,
					LogsDir: options.LogsDir, CacheDir: options.CacheDir, BackupDir: backupDir,
					BackupDirExplicit: options.BackupDirProvided || strings.TrimSpace(os.Getenv("BACKUP_DIR")) != "", PIDFile: options.PIDFile,
					AddressOverride: options.Address, PortOverride: options.Port,
					BaseURLOverride: options.BaseURL, BaseURLProvided: options.BaseURLProvided,
					Version: RuntimeVersion, CommitID: RuntimeCommitID, BuildEpoch: RuntimeBuildEpoch,
					BuildDate: RuntimeBuildDate, OfficialSite: RuntimeOfficialSite,
					Elevated: startedElevated, ModeOverride: options.Mode, Color: options.Color, Lang: options.Lang,
					DebugFlagProvided: options.DebugProvided, DebugFlagValue: options.Debug,
					I2PRequested: options.I2PProvided, I2PFlagValue: options.I2P,
					SchedulerTask: name, ZipcodeData: zipcodeData,
				})
			}
			if err := HandleSchedulerMaintenanceWithRunner(options.Arguments, options.ConfigDir, options.DataDir, runTask, language); err != nil {
				printCLICommandError(language, "scheduler_command_failed", err)
				return 65
			}
		case options.Maintenance == "backup" || options.Maintenance == "restore":
			if err := HandleBackupMaintenance(options.Maintenance, options.Arguments, options.ConfigDir, options.DataDir, options.BackupDir, options.IncludeSSL, options.IncludeData, language); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 70
			}
		default:
			printCLIUsageError(language, "maintenance_unknown_command", map[string]any{"command": options.Maintenance})
			return 2
		}
		return 0
	}
	if options.UpdateProvided {
		if rootMaintenanceNeedsPrivilegeDrop(startedElevated, runtime.GOOS, "update", append([]string{options.Update}, options.Arguments...)...) {
			if err := prepareRootMaintenanceCommandForRun(options); err != nil {
				printCLICommandError(language, "maintenance_command_failed", err)
				return 70
			}
		}
		return handleUpdateCommand(options.Update, options.Arguments, options.ConfigDir, options.DataDir, startedElevated, language)
	}
	if options.DebugProvided {
		mode.SetDebugEnabled(options.Debug)
	}
	backupDir := options.BackupDir
	if backupDir == "" {
		backupDir = ResolveBackupDir(options.DataDir)
	}
	resolvedBackupDir, err := filepath.Abs(backupDir)
	if err != nil {
		fatalExit(70, "Failed to resolve backup directory: %v", err)
	}
	zipcodesData, err := data.ReadFile("zipcodes.json")
	if err != nil {
		fatalExit(70, "Failed to read embedded zipcode data: %v", err)
	}
	runtimeConfig := RunConfig{
		ApplicationConfig: nil,
		ConfigPath:        options.ConfigPath, ConfigDir: options.ConfigDir, DataDir: options.DataDir,
		LogsDir: options.LogsDir, CacheDir: options.CacheDir, BackupDir: resolvedBackupDir,
		BackupDirExplicit: options.BackupDirProvided || strings.TrimSpace(os.Getenv("BACKUP_DIR")) != "", PIDFile: options.PIDFile,
		AddressOverride: options.Address, PortOverride: options.Port,
		BaseURLOverride: options.BaseURL, BaseURLProvided: options.BaseURLProvided,
		Version: RuntimeVersion, CommitID: RuntimeCommitID, BuildEpoch: RuntimeBuildEpoch, BuildDate: RuntimeBuildDate, OfficialSite: RuntimeOfficialSite,
		Elevated: startedElevated, Daemonize: options.Daemonize, ModeOverride: options.Mode, Color: options.Color, Lang: options.Lang,
		DebugFlagProvided: options.DebugProvided, DebugFlagValue: options.Debug,
		I2PRequested: options.I2PProvided, I2PFlagValue: options.I2P,
		ZipcodeData: zipcodesData,
	}
	if runErr := RunWithConfig(ctx, runtimeConfig); runErr != nil {
		if errors.Is(runErr, ErrRestartRequired) {
			return 75
		}
		var startupErr StartupError
		if errors.As(runErr, &startupErr) {
			fmt.Fprintln(os.Stderr, i18n.T(language, "cli.startup_failed", map[string]any{"error": startupErr.Err}))
			return startupErr.Code
		}
		fmt.Fprintln(os.Stderr, i18n.T(language, "cli.startup_failed", map[string]any{"error": runErr}))
		return 70
	}
	return 0
}

func uninstallPathsForOptions(options config.RuntimeOptions, defaults svcmgr.UninstallPaths) svcmgr.UninstallPaths {
	if options.Service == "--help" {
		return defaults
	}
	if options.ConfigDirProvided && options.ConfigDir != "" {
		defaults.Config = options.ConfigDir
	}
	if options.DataDirProvided && options.DataDir != "" {
		defaults.Data = options.DataDir
	}
	if options.CacheDirProvided && options.CacheDir != "" {
		defaults.Cache = options.CacheDir
	}
	if options.LogsDirProvided && options.LogsDir != "" {
		defaults.Logs = options.LogsDir
	}
	if options.BackupDirProvided && options.BackupDir != "" {
		defaults.Backup = options.BackupDir
	}
	if options.PIDFileProvided && options.PIDFile != "" {
		defaults.PID = options.PIDFile
	}
	return defaults
}

func RunCommand(ctx context.Context, applicationConfig config.ServerConfig) int {
	return runCommand(ctx, applicationConfig)
}
