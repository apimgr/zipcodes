package config

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/paths"
)

type optionalBool struct {
	value    bool
	provided bool
}

func (value *optionalBool) String() string {
	if value.value {
		return "true"
	}
	return "false"
}

func (value *optionalBool) Set(input string) error {
	parsed, err := ParseBool(input, true)
	if err != nil {
		return err
	}
	value.value = parsed
	value.provided = true
	return nil
}

func (*optionalBool) IsBoolFlag() bool { return true }

// Load parses process arguments and environment-backed directory overrides.
// The server configuration file is loaded by app at startup step 13.
func Load(arguments []string) (ServerConfig, error) {
	paths.LockSystemMode()
	flags := flag.NewFlagSet("zipcodes", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var runtime RuntimeOptions
	runtime.Lang = processArgumentLanguage(arguments)
	var debug, i2p optionalBool
	flags.StringVar(&runtime.Port, "port", "", "Port to listen on")
	flags.StringVar(&runtime.Address, "address", "", "Address to bind to")
	flags.StringVar(&runtime.ConfigDir, "config", "", "Configuration directory")
	flags.StringVar(&runtime.DataDir, "data", "", "Data directory")
	flags.StringVar(&runtime.LogsDir, "logs", "", "Logs directory")
	flags.StringVar(&runtime.LogsDir, "log", "", "Log directory")
	flags.StringVar(&runtime.CacheDir, "cache", "", "Cache directory")
	flags.StringVar(&runtime.PIDFile, "pid", "", "PID file path")
	flags.StringVar(&runtime.BackupDir, "backup", "", "Backup directory")
	flags.StringVar(&runtime.Service, "service", "", "Service command")
	flags.StringVar(&runtime.Maintenance, "maintenance", "", "Maintenance operation")
	flags.StringVar(&runtime.Mode, "mode", "", "Application mode")
	flags.StringVar(&runtime.BaseURL, "baseurl", "", "URL path prefix")
	flags.StringVar(&runtime.Lang, "lang", runtime.Lang, "Output language")
	colorDefault := os.Getenv("ZIPCODES_OUTPUT_COLOR")
	if colorDefault == "" {
		colorDefault = "auto"
	}
	flags.StringVar(&runtime.Color, "color", colorDefault, "Color output")
	flags.StringVar(&runtime.Update, "update", "", "Update command")
	flags.StringVar(&runtime.ShellCommand, "shell", "", "Shell integration command")
	flags.BoolVar(&runtime.Help, "help", false, "Show help")
	flags.BoolVar(&runtime.Help, "h", false, "Show help")
	flags.BoolVar(&runtime.ShowVersion, "version", false, "Show version")
	flags.BoolVar(&runtime.ShowVersion, "v", false, "Show version")
	flags.BoolVar(&runtime.ShowStatus, "status", false, "Show server status")
	flags.BoolVar(&runtime.Daemonize, "daemon", false, "Run as a daemon")
	flags.BoolVar(&runtime.IncludeSSL, "include-ssl", false, "Include SSL files in backups")
	flags.BoolVar(&runtime.IncludeData, "include-data", false, "Include data files in backups")
	flags.Var(&debug, "debug", "Enable debug logging")
	flags.Var(&i2p, "i2p", "Enable the I2P eepsite")
	runtime.RawArguments = append([]string(nil), arguments...)
	if err := flags.Parse(normalizeProcessArguments(arguments)); err != nil {
		return ServerConfig{Runtime: runtime}, err
	}
	flags.Visit(func(item *flag.Flag) {
		if item.Name == "update" {
			runtime.UpdateProvided = true
		}
		if item.Name == "config" {
			runtime.ConfigDirProvided = true
		}
		if item.Name == "data" {
			runtime.DataDirProvided = true
		}
		if item.Name == "log" || item.Name == "logs" {
			runtime.LogsDirProvided = true
		}
		if item.Name == "cache" {
			runtime.CacheDirProvided = true
		}
		if item.Name == "backup" {
			runtime.BackupDirProvided = true
		}
		if item.Name == "pid" {
			runtime.PIDFileProvided = true
		}
		if item.Name == "baseurl" {
			runtime.BaseURLProvided = true
		}
	})
	immediateExit := immediateExitRequested(runtime)
	if runtime.BaseURLProvided && !immediateExit {
		baseURL, err := NormalizeBaseURL(runtime.BaseURL)
		if err != nil {
			return ServerConfig{Runtime: runtime}, fmt.Errorf("invalid --baseurl: %w", err)
		}
		runtime.BaseURL = baseURL
	}
	runtime.DebugProvided, runtime.Debug = debug.provided, debug.value
	runtime.I2PProvided, runtime.I2P = i2p.provided, i2p.value
	runtime.Arguments = append([]string(nil), flags.Args()...)
	if runtime.ConfigDir == "" {
		runtime.ConfigDir = paths.GetConfigDir("zipcodes")
	}
	if runtime.DataDir == "" {
		runtime.DataDir = paths.GetDataDir("zipcodes")
	}
	if runtime.LogsDir == "" {
		runtime.LogsDir = paths.GetLogsDir("zipcodes")
	}
	if runtime.CacheDir == "" {
		runtime.CacheDir = paths.GetCacheDir("zipcodes")
	}
	for _, entry := range []struct {
		name      string
		directory *string
	}{
		{name: "--config", directory: &runtime.ConfigDir},
		{name: "--data", directory: &runtime.DataDir},
		{name: "--log", directory: &runtime.LogsDir},
		{name: "--cache", directory: &runtime.CacheDir},
		{name: "--backup", directory: &runtime.BackupDir},
	} {
		if immediateExit {
			continue
		}
		directory := entry.directory
		if *directory == "" {
			continue
		}
		safe, err := paths.SafeDirPath(*directory)
		if err != nil {
			return ServerConfig{Runtime: runtime}, fmt.Errorf("invalid %s path: %w", entry.name, err)
		}
		*directory = safe
	}
	runtime.ConfigPath = filepath.Join(runtime.ConfigDir, "server.yml")
	cfg := DefaultConfig()
	runtime.ConfigDir = filepath.Clean(runtime.ConfigDir)
	cfg.Runtime = runtime
	return *cfg, nil
}

func immediateExitRequested(runtime RuntimeOptions) bool {
	if runtime.Help || runtime.ShowVersion || runtime.ShowStatus || runtime.ShellCommand != "" {
		return true
	}
	if runtime.Service == "--help" {
		return true
	}
	if runtime.Maintenance == "--help" || runtime.Maintenance == "help" {
		return true
	}
	if runtime.Maintenance == "setup" {
		return true
	}
	return runtime.UpdateProvided && (runtime.Update == "--help" || runtime.Update == "help")
}

func processArgumentLanguage(arguments []string) string {
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if strings.HasPrefix(argument, "--lang=") {
			return strings.TrimPrefix(argument, "--lang=")
		}
		if argument == "--lang" && index+1 < len(arguments) {
			return arguments[index+1]
		}
	}
	return ""
}

func normalizeProcessArguments(arguments []string) []string {
	result := make([]string, 0, len(arguments))
	booleanNames := map[string]bool{"--debug": true, "--i2p": true, "--include-ssl": true, "--include-data": true}
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if argument == "--update" && (index+1 == len(arguments) || len(arguments[index+1]) > 0 && arguments[index+1][0] == '-') {
			result = append(result, "--update=yes")
			continue
		}
		if booleanNames[argument] && index+1 < len(arguments) {
			if _, err := ParseBool(arguments[index+1], false); err == nil {
				result = append(result, argument+"="+arguments[index+1])
				index++
				continue
			}
		}
		result = append(result, argument)
	}
	return result
}
