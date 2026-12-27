package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
)

func writeConfigShow(output io.Writer, serverPath string, options config.RuntimeOptions) error {
	entries, err := config.DisplayEntries(serverPath)
	if err != nil {
		return err
	}
	values := make(map[string]config.DisplayEntry, len(entries))
	for _, entry := range entries {
		values[entry.Key] = entry
	}
	for _, key := range []struct{ name, value string }{
		{"data.dir", options.DataDir},
		{"log.dir", options.LogsDir},
		{"cache.dir", options.CacheDir},
	} {
		if key.value != "" {
			if _, exists := values[key.name]; !exists {
				setDisplayEntry(values, key.name, key.value, "default")
			}
		}
	}
	backupDir := options.BackupDir
	if backupDir == "" {
		backupDir = ResolveBackupDir(options.DataDir)
	}
	if _, exists := values["backup.dir"]; !exists && backupDir != "" {
		setDisplayEntry(values, "backup.dir", backupDir, "default")
	}
	applyConfigShowOverrides(values, options)
	applyDirectoryConfigShow(values, options)
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		entry := values[key]
		if _, err := fmt.Fprintf(output, "%s = %s (source: %s)\n", entry.Key, entry.Value, entry.Source); err != nil {
			return err
		}
	}
	return nil
}

func applyConfigShowOverrides(values map[string]config.DisplayEntry, options config.RuntimeOptions) {
	apply := func(key, flagName, environmentName, effectiveValue string) {
		if flagWasProvided(options.RawArguments, flagName) {
			setDisplayEntry(values, key, effectiveValue, flagName)
			return
		}
		if environmentName != "" {
			if value := strings.TrimSpace(os.Getenv(environmentName)); value != "" {
				setDisplayEntry(values, key, value, environmentName)
			}
		}
	}
	apply("server.port", "--port", "PORT", options.Port)
	apply("server.address", "--address", "LISTEN", options.Address)
	apply("server.mode", "--mode", "MODE", options.Mode)
	if options.BaseURLProvided {
		setDisplayEntry(values, "server.baseurl", options.BaseURL, "--baseurl")
	}
	if flagWasProvided(options.RawArguments, "--lang") {
		setDisplayEntry(values, "lang", options.Lang, "--lang")
	}
	if flagWasProvided(options.RawArguments, "--color") {
		setDisplayEntry(values, "output.color", options.Color, "--color")
	} else if value := strings.TrimSpace(os.Getenv("ZIPCODES_OUTPUT_COLOR")); value != "" {
		setDisplayEntry(values, "output.color", value, "ZIPCODES_OUTPUT_COLOR")
	}
	if value := strings.TrimSpace(os.Getenv("ZIPCODES_OUTPUT_EMOJI")); value != "" {
		setDisplayEntry(values, "output.emoji", value, "ZIPCODES_OUTPUT_EMOJI")
	}
	if options.I2PProvided {
		setDisplayEntry(values, "server.i2p.enabled", strconv.FormatBool(options.I2P), "--i2p")
	}
}

func applyDirectoryConfigShow(values map[string]config.DisplayEntry, options config.RuntimeOptions) {
	configPathSource := "default"
	if options.ConfigDirProvided {
		configPathSource = "--config"
	} else if strings.TrimSpace(os.Getenv("CONFIG_DIR")) != "" {
		configPathSource = "CONFIG_DIR"
	}
	addEnvironmentDisplayValue(values, "CONFIG_DIR", options.ConfigDir, configPathSource)
	addEnvironmentDisplayValue(values, "DATABASE_DIR", strings.TrimSpace(os.Getenv("DATABASE_DIR")), "environment")
	addEnvironmentDisplayValue(values, "DOMAIN", strings.TrimSpace(os.Getenv("DOMAIN")), "environment")
	addEnvironmentDisplayValue(values, "HOSTNAME", strings.TrimSpace(os.Getenv("HOSTNAME")), "environment")
	addEnvironmentDisplayValue(values, "TZ", strings.TrimSpace(os.Getenv("TZ")), "environment")
	addEnvironmentDisplayValue(values, "NO_COLOR", os.Getenv("NO_COLOR"), "environment")
	addEnvironmentDisplayValue(values, "TERM", os.Getenv("TERM"), "environment")
	for _, item := range []struct {
		key, flagName, environmentName, value string
		provided                              bool
	}{
		{"data.dir", "--data", "DATA_DIR", options.DataDir, options.DataDirProvided},
		{"log.dir", "--log", "LOG_DIR", options.LogsDir, options.LogsDirProvided || flagWasProvided(options.RawArguments, "--logs")},
		{"cache.dir", "--cache", "CACHE_DIR", options.CacheDir, options.CacheDirProvided},
		{"backup.dir", "--backup", "BACKUP_DIR", options.BackupDir, options.BackupDirProvided},
	} {
		if item.provided {
			flagName := item.flagName
			if item.key == "log.dir" && flagWasProvided(options.RawArguments, "--logs") && !flagWasProvided(options.RawArguments, "--log") {
				flagName = "--logs"
			}
			setDisplayEntry(values, item.key, item.value, flagName)
			continue
		}
		if os.Getenv(item.environmentName) != "" {
			setDisplayEntry(values, item.key, item.value, item.environmentName)
		}
	}
}

func addEnvironmentDisplayValue(values map[string]config.DisplayEntry, name, value, source string) {
	if value == "" {
		return
	}
	key := "environment." + name
	setDisplayEntry(values, key, value, source)
}

func setDisplayEntry(values map[string]config.DisplayEntry, key, value, source string) {
	encoded := strconv.Quote(value)
	values[key] = config.DisplayEntry{Key: key, Value: encoded, Source: source}
}

func flagWasProvided(arguments []string, name string) bool {
	for _, argument := range arguments {
		if argument == name || strings.HasPrefix(argument, name+"=") {
			return true
		}
	}
	return false
}

func configShowPath(options config.RuntimeOptions) string {
	if options.ConfigPath != "" {
		return options.ConfigPath
	}
	return filepath.Join(options.ConfigDir, "server.yml")
}
