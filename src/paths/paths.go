package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	// OrgName is the organization name used for directory structure
	OrgName = "apimgr"
	// ProjectName is the name of this project
	ProjectName = "zipcodes"
)

var systemModeMu sync.RWMutex
var systemModeLocked bool
var systemModeValue bool

// LockSystemMode captures the process startup privilege mode before a service
// drops privileges. Repeated calls return the original mode.
func LockSystemMode() bool {
	systemModeMu.Lock()
	defer systemModeMu.Unlock()
	if !systemModeLocked {
		systemModeValue = isSystemMode()
		systemModeLocked = true
	}
	return systemModeValue
}

// IsSystemMode reports the process startup privilege mode after it is locked.
func IsSystemMode() bool {
	systemModeMu.RLock()
	if systemModeLocked {
		value := systemModeValue
		systemModeMu.RUnlock()
		return value
	}
	systemModeMu.RUnlock()
	return isSystemMode()
}

// GetConfigDir returns the OS-specific configuration directory
func GetConfigDir(appName string) string {
	// Check environment variable first
	if configDir := os.Getenv("CONFIG_DIR"); configDir != "" {
		return configDir
	}
	return defaultConfigDir(appName, IsSystemMode())
}

func defaultConfigDir(appName string, systemMode bool) string {
	var baseDir string
	if IsContainer() {
		return filepath.Join("/config", appName)
	}

	switch runtime.GOOS {
	case "windows":
		if systemMode {
			return windowsSystemConfigDir(os.Getenv("PROGRAMDATA"), OrgName, appName)
		}
		baseDir = os.Getenv("APPDATA")
		if baseDir == "" {
			baseDir = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Roaming")
		}
		return filepath.Join(baseDir, OrgName, appName)

	case "darwin":
		if IsSystemMode() {
			return filepath.Join(string(filepath.Separator), "Library", "Application Support", OrgName, appName)
		}
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, "Library", "Application Support", OrgName, appName)
	case "freebsd", "openbsd", "netbsd":
		if systemMode {
			return filepath.Join("/usr/local/etc", OrgName, appName)
		}
		return userConfigDir(appName)

	default:
		// Linux/Unix: Check if running as root
		if systemMode {
			// Root user: /etc/orgname/appname
			return filepath.Join("/etc", OrgName, appName)
		}
		// Regular user: ~/.config/orgname/appname
		return userConfigDir(appName)
	}
}

func windowsSystemConfigDir(programData, orgName, appName string) string {
	return filepath.Join(programData, orgName, appName, "config")
}

// GetDataDir returns the OS-specific data directory
func GetDataDir(appName string) string {
	// Check environment variable first
	if dataDir := os.Getenv("DATA_DIR"); dataDir != "" {
		return dataDir
	}
	return defaultDataDir(appName, IsSystemMode())
}

func defaultDataDir(appName string, systemMode bool) string {
	var baseDir string
	if IsContainer() {
		return filepath.Join("/data", appName)
	}

	switch runtime.GOOS {
	case "windows":
		if systemMode {
			return filepath.Join(os.Getenv("PROGRAMDATA"), OrgName, appName, "data")
		}
		// Windows: %LOCALAPPDATA%\OrgName\AppName
		baseDir = os.Getenv("LOCALAPPDATA")
		if baseDir == "" {
			baseDir = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		return filepath.Join(baseDir, OrgName, appName)

	case "darwin":
		if systemMode {
			return filepath.Join(string(filepath.Separator), "Library", "Application Support", OrgName, appName, "data")
		}
		// macOS: ~/Library/Application Support/OrgName/AppName
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, "Library", "Application Support", OrgName, appName)

	case "freebsd", "openbsd", "netbsd":
		if systemMode {
			return filepath.Join("/var/db", OrgName, appName)
		}
		return userDataDir(appName)
	default:
		// Linux/Unix: Check if running as root
		if systemMode {
			// Root user: /var/lib/orgname/appname
			return filepath.Join("/var/lib", OrgName, appName)
		}
		// Regular user: ~/.local/share/orgname/appname
		return userDataDir(appName)
	}
}

// GetLogsDir returns the OS-specific logs directory
func GetLogsDir(appName string) string {
	// Check environment variable first
	if logsDir := os.Getenv("LOG_DIR"); logsDir != "" {
		return logsDir
	}

	if IsContainer() {
		return filepath.Join("/data", "log", appName)
	}
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if IsSystemMode() {
			base = os.Getenv("PROGRAMDATA")
		}
		return filepath.Join(base, OrgName, appName, "logs")

	case "darwin":
		if IsSystemMode() {
			return filepath.Join(string(filepath.Separator), "Library", "Logs", OrgName, appName)
		}
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, "Library", "Logs", OrgName, appName)
	case "freebsd", "openbsd", "netbsd":
		if IsSystemMode() {
			return filepath.Join("/var/log", OrgName, appName)
		}
		return userLogDir(appName)

	default:
		if IsSystemMode() {
			// Root user: /var/log/orgname/appname
			return filepath.Join("/var/log", OrgName, appName)
		}
		return userLogDir(appName)
	}
}

// GetCacheDir returns the OS-specific cache directory.
func GetCacheDir(appName string) string {
	if cacheDir := os.Getenv("CACHE_DIR"); cacheDir != "" {
		return cacheDir
	}
	if IsContainer() {
		return filepath.Join("/data", appName, "cache")
	}
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if IsSystemMode() {
			base = os.Getenv("PROGRAMDATA")
		}
		if base == "" && !IsSystemMode() {
			base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		return filepath.Join(base, OrgName, appName, "cache")
	}
	if runtime.GOOS == "darwin" {
		if IsSystemMode() {
			return filepath.Join(string(filepath.Separator), "Library", "Caches", OrgName, appName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Caches", OrgName, appName)
	}
	if (runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd") && IsSystemMode() {
		return filepath.Join("/var/cache", OrgName, appName)
	}
	if IsSystemMode() {
		return filepath.Join(string(filepath.Separator), "var", "cache", OrgName, appName)
	}
	if cacheHome := os.Getenv("XDG_CACHE_HOME"); cacheHome != "" {
		return filepath.Join(cacheHome, OrgName, appName)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", OrgName, appName)
}

// GetDatabaseDir returns the SQLite database directory for the current startup.
func GetDatabaseDir(dataDir string) string {
	if directory := strings.TrimSpace(os.Getenv("DATABASE_DIR")); directory != "" {
		return directory
	}
	return defaultDatabaseDir(dataDir, IsContainer())
}

func defaultDatabaseDir(dataDir string, inContainer bool) string {
	if inContainer {
		return filepath.Join(string(filepath.Separator), "data", "db", "sqlite")
	}
	return filepath.Join(dataDir, "db")
}

// EnsureDir creates a directory if it doesn't exist
func EnsureDir(path string) error {
	_, err := EnsureDirWithCreated(path)
	return err
}

// EnsureDirWithCreated reports whether the requested directory was created.
func EnsureDirWithCreated(path string) (bool, error) {
	_, statErr := os.Stat(path)
	if statErr != nil && !os.IsNotExist(statErr) {
		return false, statErr
	}
	created := os.IsNotExist(statErr)
	if err := os.MkdirAll(path, 0o755); err != nil {
		return false, err
	}
	return created, nil
}

func userConfigDir(appName string) string {
	if base := os.Getenv("XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, OrgName, appName)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", OrgName, appName)
}

func userDataDir(appName string) string {
	if base := os.Getenv("XDG_DATA_HOME"); base != "" {
		return filepath.Join(base, OrgName, appName)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", OrgName, appName)
}

func userLogDir(appName string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "log", OrgName, appName)
}

// capitalize returns the string with first letter capitalized
func capitalize(s string) string {
	if len(s) == 0 {
		return s
	}
	return string(s[0]-32) + s[1:]
}
