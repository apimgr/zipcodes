package output

import (
	"io"
	"os"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"golang.org/x/term"
)

func ColorEnabled(forceColor *bool) bool {
	return ColorEnabledFor(forceColor, os.Stdout, os.Getenv("NO_COLOR"), os.Getenv("TERM"))
}

// ColorEnabledWithSetting applies the project environment and config settings
// after any explicit command-line choice.
func ColorEnabledWithSetting(forceColor *bool, environment, configured string, writer io.Writer, noColor, terminalType string) bool {
	file, ok := writer.(*os.File)
	return ColorEnabledSettingFor(forceColor, environment, configured, noColor, terminalType, ok && term.IsTerminal(int(file.Fd())))
}

// ColorEnabledSettingFor evaluates color precedence against an explicit TTY state.
func ColorEnabledSettingFor(forceColor *bool, environment, configured, noColor, terminalType string, terminal bool) bool {
	if !terminal {
		return false
	}
	if noColor != "" {
		return false
	}
	if forceColor != nil {
		return *forceColor
	}
	if terminalType == "dumb" {
		return false
	}
	for _, candidate := range []string{environment, configured} {
		candidate = strings.TrimSpace(candidate)
		if strings.EqualFold(candidate, "auto") || candidate == "" {
			continue
		}
		if enabled, err := config.ParseBool(candidate, false); err == nil {
			return enabled
		}
	}
	return true
}

// EmojiEnabled reports whether emoji output is allowed by the current display
// environment. TERM=dumb and non-terminal output always disable it.
func EmojiEnabled() bool {
	return EmojiEnabledWithSetting(nil)
}

// EmojiEnabledWithSetting applies an explicit application setting and the
// project environment override to the shared terminal emoji policy.
func EmojiEnabledWithSetting(configured *bool) bool {
	explicit := configured
	if environment := emojiOverride(os.Getenv("ZIPCODES_OUTPUT_EMOJI")); environment != nil {
		explicit = environment
	}
	return EmojiEnabledFor(os.Getenv("NO_COLOR"), os.Getenv("TERM"), explicit, term.IsTerminal(int(os.Stdout.Fd())))
}

func emojiOverride(value string) *bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parsed, err := config.ParseBool(value, false)
	if err != nil {
		return nil
	}
	return &parsed
}

// EmojiEnabledFor applies the shared emoji policy to explicit environment values.
func EmojiEnabledFor(noColor, terminalType string, explicit *bool, terminal bool) bool {
	if !terminal || terminalType == "dumb" {
		return false
	}
	if noColor != "" {
		return false
	}
	if explicit != nil {
		return *explicit
	}
	return true
}

func ColorEnabledFor(forceColor *bool, writer io.Writer, noColor, terminalType string) bool {
	file, ok := writer.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return false
	}
	if noColor != "" {
		return false
	}
	if forceColor != nil {
		return *forceColor
	}
	if terminalType == "dumb" {
		return false
	}
	return true
}

func ANSIColor(colorIndex string, value string) string {
	if strings.TrimSpace(colorIndex) == "" {
		return value
	}
	return "\x1b[38;5;" + colorIndex + "m" + value + "\x1b[0m"
}
