package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

type localizedCLIOperationError struct {
	message string
	cause   error
}

func (err localizedCLIOperationError) Error() string { return err.message }

func (err localizedCLIOperationError) Unwrap() error { return err.cause }

func localizedCLIOperationFailure(language, key string, cause error) error {
	if cause == nil {
		return nil
	}
	var localized localizedCLIOperationError
	if errors.As(cause, &localized) {
		return cause
	}
	message := i18n.T(language, "cli."+key, map[string]any{
		"error": i18n.T(language, "client.messages.system_error", nil),
	})
	return localizedCLIOperationError{message: message, cause: cause}
}

func printCLICommandError(language, key string, err error) {
	message := i18n.T(language, "cli."+key, map[string]any{"error": err})
	fmt.Fprintln(os.Stderr, message)
}

func printCLIUsageError(language, key string, values map[string]any) {
	message := i18n.T(language, "common.error", nil) + ": " + i18n.T(language, "cli."+key, values)
	fmt.Fprintln(os.Stderr, message)
	fmt.Fprintln(os.Stderr, i18n.T(language, "cli.usage_hint", map[string]any{"command": filepath.Base(os.Args[0])}))
}
