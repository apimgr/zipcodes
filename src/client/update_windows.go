//go:build windows

package main

import (
	"os"

	updatepkg "github.com/apimgr/zipcodes/src/update"
)

func replaceBinary(currentPath, newBinaryPath string) error {
	return updatepkg.ScheduleWindowsReplacement(currentPath, newBinaryPath)
}

func restartUpdatedCLI(oldVersion, language string) error {
	if err := writeCLIUpdateCompletionMarker(oldVersion); err != nil {
		return cliRestartFailure(language, err)
	}
	environment := os.Environ()
	if err := updatepkg.RestartWindowsReplacement(os.Args[1:], environment); err != nil {
		_ = removeCLIUpdateCompletionMarker()
		return cliRestartFailure(language, err)
	}
	return nil
}
