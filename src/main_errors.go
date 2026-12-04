package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/apimgr/zipcodes/src/app"
	"github.com/apimgr/zipcodes/src/common/i18n"
)

func mainErrorMessage(language, key string, err error) string {
	return i18n.T(language, "cli."+key, map[string]any{"error": err.Error()})
}

func mainUsageHint(language string) string {
	return i18n.T(language, "cli.usage_hint", map[string]any{"command": filepath.Base(os.Args[0])})
}

func mainConfigurationError(language string, err error) int {
	fmt.Fprintln(os.Stderr, mainErrorMessage(language, "configuration_failed", err))
	fmt.Fprintln(os.Stderr, mainUsageHint(language))
	return 2
}

func mainApplicationError(language string, err error) int {
	var commandError app.CommandError
	if errors.As(err, &commandError) {
		return commandError.Code
	}
	fmt.Fprintln(os.Stderr, mainErrorMessage(language, "application_failed", err))
	return 1
}
