//go:build windows

package app

import (
	"fmt"
	"os"
)

func StartDaemon(languages ...string) (bool, error) {
	language := ""
	if len(languages) > 0 {
		language = languages[0]
	}
	warning, installHint := windowsDaemonMessages(language)
	fmt.Fprintln(os.Stderr, warning)
	fmt.Fprintln(os.Stderr, installHint)
	return false, nil
}
