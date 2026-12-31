package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/svcmgr"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

func checkServerStatus(portOverride ...string) int {
	language := resolveServerCommandLanguage("", "")
	port := ""
	if len(portOverride) > 0 {
		port = portOverride[0]
	}
	if len(portOverride) > 1 {
		language = portOverride[1]
	}
	if port == "" {
		port = os.Getenv("PORT")
	}
	if port == "" {
		fmt.Println(i18n.T(language, "cli.status_unknown_port", nil))
		fmt.Fprintln(os.Stderr, i18n.T(language, "cli.status_port_hint", nil))
		return 1
	}

	// Try to connect to health endpoint
	client := &http.Client{
		Timeout: 3 * time.Second,
	}

	baseURL := fmt.Sprintf("http://127.0.0.1:%s", port)
	discoveryResponse, err := client.Get(baseURL + "/api/autodiscover")
	if err != nil {
		printUnhealthyStatus(language, i18n.T(language, "cli.status_discovery_unreachable", map[string]any{"url": baseURL + "/api/autodiscover"}))
		return 1
	}
	var discovery struct {
		OK   bool `json:"ok"`
		Data struct {
			API struct {
				CurrentVersion string `json:"current_version"`
			} `json:"api"`
		} `json:"data"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(discoveryResponse.Body, 1<<20)).Decode(&discovery)
	_ = discoveryResponse.Body.Close()
	if discoveryResponse.StatusCode != http.StatusOK || decodeErr != nil || !discovery.OK || !regexp.MustCompile(`^v[1-9][0-9]*$`).MatchString(discovery.Data.API.CurrentVersion) {
		printUnhealthyStatus(language, i18n.T(language, "cli.status_discovery_failed", nil))
		return 1
	}
	healthURL := baseURL + "/api/" + discovery.Data.API.CurrentVersion + "/server/healthz"
	resp, err := client.Get(healthURL)
	if err != nil {
		printUnhealthyStatus(language, i18n.T(language, "cli.status_health_unreachable", map[string]any{"url": healthURL}))
		return 1
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		var health struct {
			Status         string   `json:"status"`
			PendingRestart bool     `json:"pending_restart"`
			RestartReason  []string `json:"restart_reason"`
			Features       struct {
				I2P struct {
					State    string `json:"state"`
					Status   string `json:"status"`
					Provider string `json:"provider"`
					Hostname string `json:"hostname"`
				} `json:"i2p"`
			} `json:"features"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&health); err != nil {
			printUnhealthyStatus(language, i18n.T(language, "cli.status_health_decode_failed", nil))
			return 1
		}
		if health.PendingRestart {
			fmt.Println(i18n.T(language, "cli.status_restart_required", nil))
			if len(health.RestartReason) > 0 {
				fmt.Println(i18n.T(language, "cli.status_restart_settings", map[string]any{"settings": strings.Join(health.RestartReason, ", ")}))
			}
		} else {
			fmt.Println(i18n.T(language, "cli.status_value", map[string]any{"status": localizedCLIHealthStatus(language, health.Status)}))
		}
		fmt.Println(i18n.T(language, "cli.status_running_port", map[string]any{"port": port}))
		fmt.Println(i18n.T(language, "cli.status_i2p", map[string]any{"status": localizedCLII2PStatus(language, health.Features.I2P.State, health.Features.I2P.Status, health.Features.I2P.Provider)}))
		if health.Features.I2P.Hostname != "" {
			fmt.Println(i18n.T(language, "cli.status_i2p_address", map[string]any{"address": health.Features.I2P.Hostname}))
		}
		return 0
	}

	printUnhealthyStatus(language, i18n.T(language, "cli.status_http_error", map[string]any{"status": resp.StatusCode}))
	return 1
}

func printUnhealthyStatus(language, reason string) {
	fmt.Println(i18n.T(language, "cli.status_value", map[string]any{"status": localizedCLIHealthStatus(language, "unhealthy")}))
	fmt.Fprintln(os.Stderr, reason)
}

func CheckServerStatus(portOverride ...string) int { return checkServerStatus(portOverride...) }

func formatI2PStatus(state, status, provider string) string {
	switch state {
	case "running":
		if provider != "" && provider != "none" {
			return "Running (" + provider + ")"
		}
		return "Running"
	case "no_provider":
		return "No Provider"
	case "starting", "building":
		return "Starting"
	case "error":
		return "Error"
	case "disabled":
		return "Disabled"
	}
	switch status {
	case "healthy":
		if provider != "" && provider != "none" {
			return "Running (" + provider + ")"
		}
		return "Running"
	case "starting":
		return "Starting"
	case "unavailable":
		return "Error"
	default:
		return "Disabled"
	}
}

func FormatI2PStatus(state, status, provider string) string {
	return formatI2PStatus(state, status, provider)
}

func titleStatus(status string) string {
	if status == "" {
		return "Healthy"
	}
	return strings.ToUpper(status[:1]) + status[1:]
}

func TitleStatus(status string) string { return titleStatus(status) }

// handleServiceCommand handles service management commands
func handleServiceCommand(cmd string) error {
	return handleServiceCommandWithPaths(cmd, svcmgr.DefaultUninstallPaths())
}

func HandleServiceCommand(cmd string) error { return handleServiceCommand(cmd) }

func handleServiceCommandWithPaths(cmd string, uninstallPaths svcmgr.UninstallPaths, languages ...string) error {
	return handleServiceCommandWithInstallConfig(cmd, uninstallPaths, nil, languages...)
}

func handleServiceCommandWithInstallConfig(cmd string, uninstallPaths svcmgr.UninstallPaths, installConfig *config.ServerConfig, languages ...string) error {
	language := ""
	if len(languages) > 0 {
		language = languages[0]
	}
	if handled, err := svcmgr.HandleServiceElevation(cmd, language, os.Args); handled {
		return err
	}
	switch cmd {
	case "--install":
		if installConfig != nil && os.Geteuid() == 0 {
			switch svcmgr.DetectServiceManager() {
			case svcmgr.ServiceSystemd:
				writablePaths, err := resolveSystemdInstallPaths(*installConfig)
				if err != nil {
					return fmt.Errorf("resolve effective service paths: %w", err)
				}
				return svcmgr.InstallWithSystemdPaths(writablePaths, languages...)
			case svcmgr.ServiceOpenRC:
				dataDir, err := resolveServiceDataDir(*installConfig)
				if err != nil {
					return fmt.Errorf("resolve effective service data directory: %w", err)
				}
				return svcmgr.InstallWithSystemdPaths(svcmgr.SystemdInstallPaths{DataDir: dataDir}, languages...)
			}
		}
		return svcmgr.Install(languages...)
	case "--uninstall":
		return svcmgr.UninstallWithPaths(uninstallPaths, languages...)
	case "start":
		return svcmgr.Start()
	case "stop":
		return svcmgr.Stop()
	case "restart":
		return svcmgr.Restart()
	case "--disable":
		return svcmgr.Disable()
	case "reload":
		return svcmgr.Reload()
	case "--help":
		language := ""
		if len(languages) > 0 {
			language = languages[0]
		}
		language = i18n.ResolveCLI(language, "")
		status := svcmgr.CurrentServiceStatus(uninstallPaths.PID)
		installedKey := "cli.service_not_installed"
		if status.Installed {
			installedKey = "cli.service_installed"
		}
		stateKey := "cli.service_stopped"
		switch status.State {
		case "running":
			stateKey = "cli.service_running"
		case "disabled":
			stateKey = "cli.service_disabled"
		}
		pid := i18n.T(language, "cli.service_pid_unavailable", nil)
		if status.PID > 0 {
			pid = strconv.Itoa(status.PID)
		}
		fmt.Println(i18n.T(language, "cli.service_help", map[string]any{
			"installed":  i18n.T(language, installedKey, nil),
			"state":      i18n.T(language, stateKey, nil),
			"auto_start": i18n.T(language, map[bool]string{true: "common.enabled", false: "common.disabled"}[status.AutoStart], nil),
			"pid":        pid,
		}))
		return nil
	default:
		return fmt.Errorf("unknown service command %q (available: start, restart, stop, reload, --install, --disable, --uninstall, --help)", cmd)
	}
}

// handleMaintenanceMode handles maintenance mode toggle
func handleMaintenanceMode(m string, languages ...string) {
	language := ""
	if len(languages) > 0 {
		language = languages[0]
	}
	switch m {
	case "on":
		fmt.Println(i18n.T(language, "cli.maintenance_mode_on", nil))
		fmt.Println(i18n.T(language, "cli.maintenance_mode_note", nil))
	case "off":
		fmt.Println(i18n.T(language, "cli.maintenance_mode_off", nil))
	default:
		fmt.Println(i18n.T(language, "cli.maintenance_mode_invalid", map[string]any{"mode": m}))
	}
}

func HandleMaintenanceMode(mode string) { handleMaintenanceMode(mode) }

// fatalExit prints a formatted error to stderr and exits with the given sysexits code.
func fatalExit(code int, format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(code)
}

func printHelp(languages ...string) {
	commandName := filepath.Base(os.Args[0])
	if commandName == "" || commandName == "." {
		commandName = "zipcodes"
	}
	flagLanguage := ""
	if len(languages) > 0 {
		flagLanguage = languages[0]
	}
	configDir := ""
	if len(languages) > 1 {
		configDir = languages[1]
	}
	lang := resolveServerCommandLanguage(flagLanguage, configDir)
	fmt.Println(i18n.T(lang, "cli.server_help", map[string]any{
		"version": RuntimeVersion,
		"command": commandName,
		"docs":    "https://zipcodes.apimgr.us",
	}))
}

func resolveServerCommandLanguage(flagLanguage, configDir string) string {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	safeConfigDir, err := paths.SafeDirPath(configDir)
	if err != nil {
		return i18n.ResolveCLI(flagLanguage, "")
	}
	if cfg, err := config.LoadReadOnly(filepath.Join(safeConfigDir, "server.yml")); err == nil {
		configuredLanguage := cfg.Lang
		if configuredLanguage == "" {
			configuredLanguage = cfg.I18N.DefaultLanguage
		}
		return i18n.ResolveCLI(flagLanguage, configuredLanguage)
	}
	return i18n.ResolveCLI(flagLanguage, "")
}

func handleUpdateCommand(command string, args []string, configDir, dataDir string, elevated bool, languages ...string) int {
	flagLanguage := ""
	if len(languages) > 0 {
		flagLanguage = languages[0]
	}
	lang := i18n.ResolveCLI(flagLanguage, "")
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
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_config_load_failed", map[string]any{"error": err}))
		return 1
	}
	lang = i18n.ResolveCLI(flagLanguage, cfg.Lang)
	parts := strings.Fields(strings.TrimSpace(strings.Join(append([]string{command}, args...), " ")))
	if len(parts) == 0 {
		parts = []string{"yes"}
	}
	if parts[0] == "branch" {
		if len(parts) != 2 {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_branch_usage", nil))
			return 1
		}
		branch := updatepkg.NormalizeBranch(parts[1])
		if branch == "" {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_branch_invalid", map[string]any{"branch": parts[1]}))
			return 1
		}
		if err := config.WriteUpdateBranch(configDir, branch); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_branch_save_failed", map[string]any{"error": err}))
			return 1
		}
		if _, err := fmt.Fprintln(os.Stdout, i18n.T(lang, "cli.update_branch_saved", map[string]any{"branch": branch})); err != nil {
			return 1
		}
		return 0
	}
	installer := updatepkg.Installer{DataDir: dataDir, ConfigDir: configDir, CurrentVersion: RuntimeVersion, BuildEpoch: runtimeBuildEpoch(), StartedElevated: elevated}
	if parts[0] == "yes" || parts[0] == "rollback" {
		resolved, resolveErr := installer.ResolvePaths()
		if resolveErr != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_stage_failed", map[string]any{"error": resolveErr}))
			return 1
		}
		installer = resolved
	}
	if parts[0] == "rollback" {
		if len(parts) != 1 {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_rollback_usage", nil))
			return 2
		}
		if err := installer.Rollback(); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_rollback_failed", nil))
			return 1
		}
		if _, err := fmt.Fprintln(os.Stdout, i18n.T(lang, "cli.update_rollback_started", nil)); err != nil {
			return 1
		}
		if err := updatepkg.RestartSelfAfterManualUpdateWithoutAttempt(); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_restart_failed", map[string]any{"error": err}))
			return 1
		}
		return 0
	}
	if parts[0] != "yes" && parts[0] != "check" {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_command_unknown", map[string]any{"command": parts[0]}))
		return 1
	}
	if parts[0] == "yes" {
		if err := installer.ValidateCurrentInstall(); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_install_path_rejected", nil))
			return 1
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	release, err := installer.Check(ctx, cfg.Server.Update.Branch, 0, false, time.Now())
	if err != nil {
		if parts[0] == "check" {
			err = persistManualUpdateCheck(cfg, dataDir, nil, err)
		}
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_check_failed", map[string]any{"error": err}))
		return 1
	}
	if parts[0] == "check" {
		if err := persistManualUpdateCheck(cfg, dataDir, release, nil); err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_check_state_save_failed", nil))
			return 1
		}
		if release == nil {
			if _, err := fmt.Fprintln(os.Stdout, i18n.T(lang, "cli.update_none", nil)); err != nil {
				return 1
			}
			return 0
		}
		if _, err := fmt.Fprintln(os.Stdout, i18n.T(lang, "cli.update_available", map[string]any{"version": release.Tag})); err != nil {
			return 1
		}
		return 0
	}
	if release == nil {
		if _, err := fmt.Fprintln(os.Stdout, i18n.T(lang, "cli.update_none", nil)); err != nil {
			return 1
		}
		return 0
	}
	if installer.FailedVersion() == release.Tag {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_previous_failed", map[string]any{"version": release.Tag}))
		return 1
	}
	if err := installer.Stage(ctx, *release); err != nil {
		if markErr := installer.MarkFailure(release.Tag); markErr != nil {
			err = errors.Join(err, fmt.Errorf("persist failed update version: %w", markErr))
		}
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_stage_failed", map[string]any{"error": err}))
		return 1
	}
	applied, err := installer.ApplyStaged()
	if err != nil && !applied {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_apply_failed", map[string]any{"error": err}))
		return 1
	}
	if !applied {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_not_applied", nil))
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_apply_failed", map[string]any{"error": err}))
	}
	version, err := installer.PendingAttemptVersion()
	if err != nil {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_restart_failed", map[string]any{"error": err}))
		return 1
	}
	if !elevated && runtime.GOOS != "windows" {
		supervised, err := superviseUserUpdate(installer, version)
		if err != nil {
			fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_restart_failed", map[string]any{"error": err}))
			return 1
		}
		messageKey := "cli.update_pending_restart"
		if supervised {
			messageKey = "cli.update_ready"
		}
		if _, err := fmt.Fprintln(os.Stdout, i18n.T(lang, messageKey, map[string]any{"version": version})); err != nil {
			return 1
		}
		return 0
	}
	if err := updatepkg.RestartSelfAfterManualUpdateAttempt(version); err != nil {
		fmt.Fprintln(os.Stderr, i18n.T(lang, "cli.update_restart_failed", map[string]any{"error": err}))
		return 1
	}
	return 0
}

func HandleUpdateCommand(command string, args []string, configDir, dataDir string, elevated bool, languages ...string) int {
	return handleUpdateCommand(command, args, configDir, dataDir, elevated, languages...)
}

func printUpdateHelp(languages ...string) {
	flagLanguage := ""
	if len(languages) > 0 {
		flagLanguage = languages[0]
	}
	configDir := paths.GetConfigDir("zipcodes")
	if len(languages) > 1 && languages[1] != "" {
		configDir = languages[1]
	}
	if safeConfigDir, err := paths.SafeDirPath(configDir); err == nil {
		configDir = safeConfigDir
	} else {
		configDir = paths.GetConfigDir("zipcodes")
	}
	branch := "stable"
	configuredLanguage := ""
	if cfg, err := config.LoadReadOnly(filepath.Join(configDir, "server.yml")); err == nil {
		configuredLanguage = cfg.Lang
		if configured := updatepkg.NormalizeBranch(cfg.Server.Update.Branch); configured != "" {
			branch = configured
		}
	}
	lang := i18n.ResolveCLI(flagLanguage, configuredLanguage)
	fmt.Println(i18n.T(lang, "cli.update_help", map[string]any{"version": RuntimeVersion, "branch": branch}))
}

func PrintUpdateHelp() { printUpdateHelp() }

func normalizeServerBooleanArgs(args []string) []string {
	booleanNames := map[string]struct{}{"--debug": {}, "--include-ssl": {}, "--include-data": {}}
	result := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if _, ok := booleanNames[argument]; ok && index+1 < len(args) {
			if _, err := config.ParseBool(args[index+1], false); err == nil {
				result = append(result, argument+"="+args[index+1])
				index++
				continue
			}
		}
		result = append(result, argument)
	}
	return result
}

func NormalizeServerBooleanArgs(args []string) []string { return normalizeServerBooleanArgs(args) }

func PrintHelp() { printHelp() }
