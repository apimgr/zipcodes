package mode

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/apimgr/zipcodes/src/config"
)

// Mode represents the application mode
type Mode string

const (
	// Production mode - optimized for production deployment
	Production Mode = "production"
	// Development mode - optimized for development
	Development Mode = "development"
	// Debug mode enables detailed diagnostics but remains an explicit choice.
	Debug Mode = "debug"
)

var (
	currentMode  Mode = Production // Default mode
	debugEnabled bool
	mu           sync.RWMutex
)

// Get returns the current application mode
func Get() Mode {
	mu.RLock()
	defer mu.RUnlock()
	return currentMode
}

// Set sets the application mode
func Set(mode string) error {
	parsed, err := ParseMode(mode)
	if err != nil {
		return err
	}

	mu.Lock()
	currentMode = parsed
	debugEnabled = parsed == Debug
	mu.Unlock()
	updateProfilingSettings(parsed == Debug)

	return nil
}

// SetAppMode sets a recognized mode and falls back to production for invalid input.
func SetAppMode(value string) {
	if err := Set(value); err != nil {
		_ = Set("production")
	}
}

// ParseMode parses a mode string and returns the corresponding Mode
// Accepts: "dev", "development", "prod", "production"
func ParseMode(s string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "dev", "devel", "development":
		return Development, nil
	case "prod", "production":
		return Production, nil
	case "debug":
		return Debug, nil
	default:
		return "", fmt.Errorf("invalid mode: %s (valid options: production, development, debug)", s)
	}
}

// IsDevelopment returns true if the current mode is development
func IsDevelopment() bool {
	return Get() == Development
}

// IsAppModeDev reports whether development mode is selected.
func IsAppModeDev() bool {
	return IsDevelopment()
}

// IsProduction returns true if the current mode is production
func IsProduction() bool {
	return Get() == Production
}

// IsAppModeProd reports whether production mode is selected.
func IsAppModeProd() bool {
	return IsProduction()
}

// IsDebugMode reports whether the selected operational mode is debug.
func IsDebugMode() bool {
	return Get() == Debug
}

// IsDebugEnabled reports whether debug endpoints and profiling are enabled.
func IsDebugEnabled() bool {
	mu.RLock()
	defer mu.RUnlock()
	return debugEnabled
}

// SetDebugEnabled applies the per-run debug flag independently of the mode.
func SetDebugEnabled(enabled bool) {
	mu.Lock()
	debugEnabled = enabled
	mu.Unlock()
	updateProfilingSettings(enabled)
}

// Initialize initializes the mode from CLI flag or environment variable
// Priority: CLI flag > MODE env var > default (production)
func Initialize(cliMode string, configMode ...string) error {
	var modeStr string

	// Priority 1: CLI flag (if provided)
	if cliMode != "" {
		modeStr = cliMode
	} else {
		// Priority 2: MODE environment variable
		envMode := os.Getenv("MODE")
		if envMode != "" {
			modeStr = envMode
		} else {
			if len(configMode) > 0 && strings.TrimSpace(configMode[0]) != "" {
				modeStr = configMode[0]
			} else {
				modeStr = "production"
			}
		}
	}
	if err := Set(modeStr); err != nil {
		return err
	}
	if debugValue, explicitlySet := os.LookupEnv("DEBUG"); explicitlySet {
		SetDebugEnabled(config.ParseBoolOrDefault("DEBUG", debugValue, IsDebugMode()))
	}
	return nil
}

// FromEnv initializes mode and debug state from the process environment.
func FromEnv() {
	if err := Initialize(""); err != nil {
		_ = Set("production")
	}
}

// GetAppModeString returns the selected mode with its debug-flag state.
func GetAppModeString() string {
	name := Get().String()
	if IsDebugEnabled() {
		name += " [debugging]"
	}
	return name
}

// GetErrorDetail returns error details based on the current mode
// In development mode: returns full error details with stack trace
// In production mode: returns generic error message
func GetErrorDetail(err error) string {
	if err == nil {
		return ""
	}

	if IsDevelopment() || IsDebugMode() || IsDebugEnabled() {
		// Return detailed error with stack trace
		stack := debug.Stack()
		return fmt.Sprintf("Error: %v\n\nStack trace:\n%s", err, string(stack))
	}

	// Return generic error message in production
	return "An internal error occurred. Please try again later."
}

// ShouldShowDebugEndpoints returns true if debug endpoints should be enabled
func ShouldShowDebugEndpoints() bool {
	return IsDebugEnabled()
}

// GetCacheHeaders returns appropriate cache headers based on the current mode
// Development: no-cache headers to ensure fresh content
// Production: cache headers for optimization
func GetCacheHeaders() map[string]string {
	if IsDevelopment() || IsDebugMode() || IsDebugEnabled() {
		return map[string]string{
			"Cache-Control": "no-cache, no-store, must-revalidate",
			"Pragma":        "no-cache",
			"Expires":       "0",
		}
	}

	// Production: cache for 1 year for static assets
	return map[string]string{
		"Cache-Control": "public, max-age=31536000, immutable",
	}
}

// GetLogLevel returns the appropriate log level for the current mode
func GetLogLevel() string {
	if IsDevelopment() || IsDebugMode() || IsDebugEnabled() {
		return "debug"
	}
	return "info"
}

// ShouldCacheTemplates returns true if templates should be cached
func ShouldCacheTemplates() bool {
	return IsProduction()
}

// ShouldCacheStaticFiles returns true if static files should be cached
func ShouldCacheStaticFiles() bool {
	return IsProduction()
}

// ShouldEnableAutoReload returns true if auto-reload should be enabled
func ShouldEnableAutoReload() bool {
	return IsDevelopment() || IsDebugMode()
}

// ShouldEnableProfiling returns true if profiling should be enabled
func ShouldEnableProfiling() bool {
	return IsDebugEnabled()
}

// GetPanicRecoveryDetail returns panic recovery details based on mode
// Development: full stack trace
// Production: generic error message
func GetPanicRecoveryDetail(recovered interface{}) string {
	if IsDevelopment() || IsDebugMode() {
		stack := debug.Stack()
		return fmt.Sprintf("Panic: %v\n\nStack trace:\n%s", recovered, string(stack))
	}

	return "Internal Server Error"
}

// String returns the string representation of the mode
func (m Mode) String() string {
	return string(m)
}

func updateProfilingSettings(enabled bool) {
	if enabled {
		runtime.SetBlockProfileRate(1)
		runtime.SetMutexProfileFraction(1)
		return
	}
	runtime.SetBlockProfileRate(0)
	runtime.SetMutexProfileFraction(0)
}
