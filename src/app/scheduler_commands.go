package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/overlay"
	"github.com/apimgr/zipcodes/src/paths"
)

func HandleSchedulerMaintenance(args []string, configDir, dataDir string, languages ...string) error {
	return HandleSchedulerMaintenanceWithRunner(args, configDir, dataDir, nil, languages...)
}

func HandleSchedulerMaintenanceWithRunner(args []string, configDir, dataDir string, runTask func(string) error, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		printSchedulerMaintenanceHelp(language)
		return nil
	}
	if len(args) < 1 {
		return errors.New(i18n.T(language, "cli.scheduler_invalid_arguments", nil))
	}
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
		if configDir == "" {
			configDir = paths.GetConfigDir("zipcodes")
		}
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
		if dataDir == "" {
			dataDir = paths.GetDataDir("zipcodes")
		}
	}
	cfg, err := config.LoadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return schedulerOperationFailure(language, err)
	}
	if err := authorizeSecurityMaintenance(cfg); err != nil {
		return err
	}
	if args[0] == "enable" || args[0] == "disable" {
		if len(args) != 2 {
			return errors.New(i18n.T(language, "cli.scheduler_invalid_arguments", nil))
		}
		if _, exists := cfg.Server.Scheduler.Tasks[args[1]]; !exists {
			return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": args[1]}))
		}
		if args[0] == "disable" && !schedulerTaskCanBeDisabled(args[1], cfg) {
			return errors.New(i18n.T(language, "cli.scheduler_task_cannot_disable", map[string]any{"task": args[1]}))
		}
		return schedulerOperationResult(language, setSchedulerTaskEnabled(configDir, dataDir, cfg, args[1], args[0] == "enable", language))
	}
	if args[0] == "run" {
		if len(args) != 2 {
			return errors.New(i18n.T(language, "cli.scheduler_invalid_arguments", nil))
		}
		if _, exists := cfg.Server.Scheduler.Tasks[args[1]]; !exists {
			return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": args[1]}))
		}
		if runTask == nil {
			return errors.New(i18n.T(language, "cli.scheduler_runtime_required", nil))
		}
		if err := runTask(args[1]); err != nil {
			return schedulerOperationFailure(language, err)
		}
		return nil
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return schedulerOperationFailure(language, err)
	}
	defer func() { _ = db.Close() }()
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return errors.New(i18n.T(language, "cli.scheduler_invalid_arguments", nil))
		}
		return schedulerOperationResult(language, printSchedulerTaskList(db, cfg, language))
	case "show":
		if len(args) != 2 {
			return errors.New(i18n.T(language, "cli.scheduler_invalid_arguments", nil))
		}
		if _, exists := cfg.Server.Scheduler.Tasks[args[1]]; !exists {
			return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": args[1]}))
		}
		return schedulerOperationResult(language, printSchedulerTaskDetails(db, cfg, args[1], language))
	case "history":
		if len(args) != 2 {
			return errors.New(i18n.T(language, "cli.scheduler_invalid_arguments", nil))
		}
		if _, exists := cfg.Server.Scheduler.Tasks[args[1]]; !exists {
			return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": args[1]}))
		}
		return schedulerOperationResult(language, printSchedulerTaskHistory(db, cfg, args[1], language))
	default:
		return errors.New(i18n.T(language, "cli.scheduler_unknown_action", map[string]any{"action": args[0]}))
	}
}

func schedulerOperationResult(language string, err error) error {
	if err == nil {
		return nil
	}
	return schedulerOperationFailure(language, err)
}

func schedulerOperationFailure(language string, cause error) error {
	return localizedSchedulerOperationError{
		message: i18n.T(language, "client.messages.system_error", nil),
		cause:   cause,
	}
}

type localizedSchedulerOperationError struct {
	message string
	cause   error
}

func (err localizedSchedulerOperationError) Error() string { return err.message }

func (err localizedSchedulerOperationError) Unwrap() error { return err.cause }

func printSchedulerMaintenanceHelp(languages ...string) {
	language := schedulerLanguage(languages)
	fmt.Println(i18n.T(language, "cli.scheduler_help", nil))
}

func printSchedulerTaskList(db *database.DB, cfg *config.ServerConfig, languages ...string) error {
	language := schedulerLanguage(languages)
	states, err := db.ListScheduledTasks()
	if err != nil {
		return err
	}
	byName := make(map[string]database.ScheduledTaskState, len(states))
	for _, state := range states {
		byName[state.Name] = state
	}
	names := make([]string, 0, len(cfg.Server.Scheduler.Tasks))
	for name := range cfg.Server.Scheduler.Tasks {
		names = append(names, name)
	}
	sort.Strings(names)
	fmt.Printf("%-22s %-20s %-20s %-20s %s\n", i18n.T(language, "cli.scheduler_task", nil), i18n.T(language, "cli.scheduler_schedule", nil), i18n.T(language, "cli.scheduler_last_run", nil), i18n.T(language, "cli.scheduler_next_run", nil), i18n.T(language, "cli.scheduler_status", nil))
	for _, name := range names {
		configured := cfg.Server.Scheduler.Tasks[name]
		state, exists := byName[name]
		status := i18n.T(language, "cli.scheduler_pending", nil)
		lastRun, nextRun := "-", "-"
		enabled := configured.Enabled
		if exists {
			if !state.Enabled {
				enabled = false
			}
			if state.LastStatus != "" {
				status = schedulerStatus(language, state.LastStatus)
			}
			if !state.LastRun.IsZero() {
				lastRun = i18n.FormatTimeInZone(state.LastRun, language, i18n.LocalTimeZone())
			}
			if !state.NextRun.IsZero() {
				nextRun = i18n.FormatTimeInZone(state.NextRun, language, i18n.LocalTimeZone())
			}
		}
		if !enabled {
			status = i18n.T(language, "cli.scheduler_disabled", nil)
		}
		fmt.Printf("%-22s %-20s %-20s %-20s %s\n", name, configured.Schedule, lastRun, nextRun, status)
	}
	return nil
}

func printSchedulerTaskDetails(db *database.DB, cfg *config.ServerConfig, name string, languages ...string) error {
	language := schedulerLanguage(languages)
	task, exists := cfg.Server.Scheduler.Tasks[name]
	if !exists {
		return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": name}))
	}
	state, found, err := db.GetScheduledTask(name)
	if err != nil {
		return err
	}
	if found {
		task.Enabled = state.Enabled
	}
	fmt.Printf("%s: %s\n%s: %s\n%s: %s\n", i18n.T(language, "cli.scheduler_task", nil), name, i18n.T(language, "cli.scheduler_status", nil), enabledStatus(task.Enabled, language), i18n.T(language, "cli.scheduler_schedule", nil), task.Schedule)
	if found {
		if !state.LastRun.IsZero() {
			fmt.Printf("%s: %s\n", i18n.T(language, "cli.scheduler_last_run", nil), i18n.FormatTimeInZone(state.LastRun, language, i18n.LocalTimeZone()))
		}
		if !state.NextRun.IsZero() {
			fmt.Printf("%s: %s\n", i18n.T(language, "cli.scheduler_next_run", nil), i18n.FormatTimeInZone(state.NextRun, language, i18n.LocalTimeZone()))
		}
		fmt.Printf("%s\n%s: %s\n", i18n.T(language, "cli.scheduler_run_count", map[string]any{"successful": state.RunCount - state.FailCount, "failed": state.FailCount}), i18n.T(language, "cli.scheduler_last_status", nil), schedulerStatus(language, state.LastStatus))
		if state.LastError != "" {
			fmt.Printf("%s: %s\n", i18n.T(language, "cli.scheduler_last_error", nil), localizedSchedulerError(language, state.LastError))
		}
	}
	history, err := db.ListScheduledTaskHistory(name, 10)
	if err != nil {
		return err
	}
	if len(history) > 0 {
		fmt.Println(i18n.T(language, "cli.scheduler_recent_history", nil))
		for _, run := range history {
			fmt.Printf("  %s  %-10s  %s", i18n.FormatTimeInZone(run.StartedAt, language, i18n.LocalTimeZone()), schedulerStatus(language, run.Status), run.Duration)
			if run.Error != "" {
				fmt.Printf("  %s", localizedSchedulerError(language, run.Error))
			}
			fmt.Println()
		}
	}
	return nil
}

func printSchedulerTaskHistory(db *database.DB, cfg *config.ServerConfig, name string, languages ...string) error {
	language := schedulerLanguage(languages)
	if _, exists := cfg.Server.Scheduler.Tasks[name]; !exists {
		return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": name}))
	}
	history, err := db.ListScheduledTaskHistory(name, 100)
	if err != nil {
		return err
	}
	fmt.Println(i18n.T(language, "cli.scheduler_history_for", map[string]any{"task": name}))
	for _, run := range history {
		fmt.Printf("%s  %-10s  %s", i18n.FormatTimeInZone(run.StartedAt, language, i18n.LocalTimeZone()), schedulerStatus(language, run.Status), run.Duration)
		if run.Error != "" {
			fmt.Printf("  %s", localizedSchedulerError(language, run.Error))
		}
		fmt.Println()
	}
	return nil
}

func localizedSchedulerError(language, message string) string {
	return i18n.T(language, "cli.scheduler_error_detail", map[string]any{"error": message})
}

func enabledStatus(enabled bool, languages ...string) string {
	language := schedulerLanguage(languages)
	if enabled {
		return i18n.T(language, "cli.scheduler_enabled", nil)
	}
	return i18n.T(language, "cli.scheduler_disabled", nil)
}

func setSchedulerTaskEnabled(configDir, dataDir string, cfg *config.ServerConfig, name string, enabled bool, languages ...string) error {
	language := schedulerLanguage(languages)
	if _, exists := cfg.Server.Scheduler.Tasks[name]; !exists {
		return errors.New(i18n.T(language, "cli.scheduler_unknown_task", map[string]any{"task": name}))
	}
	if !enabled && !schedulerTaskCanBeDisabled(name, cfg) {
		return errors.New(i18n.T(language, "cli.scheduler_task_cannot_disable", map[string]any{"task": name}))
	}
	if err := config.PersistSetting(configDir, []string{"scheduler", name, "enabled"}, enabled); err != nil {
		return err
	}
	db, _, err := openMaintenanceDatabase(cfg, dataDir)
	if err != nil {
		return fmt.Errorf("open scheduler database for audit: %w", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.RecordAuditEventFromSource("scheduler", "scheduler.task_"+map[bool]string{true: "enabled", false: "disabled"}[enabled], "cli", "", "task", name, map[string]any{"enabled": enabled}, true); err != nil {
		return fmt.Errorf("audit scheduler configuration change: %w", err)
	}
	fmt.Println(i18n.T(language, "cli.scheduler_task_state_changed", map[string]any{"task": name, "status": enabledStatus(enabled, language)}))
	return nil
}

func schedulerTaskCanBeDisabled(name string, cfg *config.ServerConfig) bool {
	switch name {
	case "cookie_key_rotation", "ssl_renewal", "security_cleanup", "keyserver_retry", "token_cleanup", "ip_block_cleanup", "log_rotation", "healthcheck_self", "health_probe":
		return false
	case "tor_health":
		if !cfg.Tor.Enabled {
			return true
		}
		_, err := overlay.ResolveTorBinary(cfg.Tor.Binary)
		return err != nil
	case "i2p_health":
		return !cfg.I2P.Enabled
	}
	return true
}

func schedulerLanguage(languages []string) string {
	if len(languages) == 0 || strings.TrimSpace(languages[0]) == "" {
		return "en"
	}
	return languages[0]
}

func schedulerStatus(language, status string) string {
	key := map[string]string{"pending": "cli.scheduler_pending", "disabled": "cli.scheduler_disabled", "enabled": "cli.scheduler_enabled", "success": "cli.scheduler_success", "failed": "cli.scheduler_failed", "running": "cli.scheduler_running", "interrupted": "cli.scheduler_interrupted"}[strings.ToLower(status)]
	if key == "" {
		return status
	}
	return i18n.T(language, key, nil)
}
