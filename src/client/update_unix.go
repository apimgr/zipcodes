//go:build !windows

package main

import (
	"fmt"
	"os"
	"syscall"
)

func replaceBinary(currentPath, newBinaryPath string) error {
	info, err := os.Stat(currentPath)
	if err != nil {
		return fmt.Errorf("stat current CLI binary: %w", err)
	}
	if err := os.Rename(newBinaryPath, currentPath); err != nil {
		return fmt.Errorf("replace CLI binary: %w", err)
	}
	if err := os.Chmod(currentPath, info.Mode()); err != nil {
		return fmt.Errorf("restore CLI binary permissions: %w", err)
	}
	return nil
}

func restartUpdatedCLI(oldVersion, language string) error {
	if err := writeCLIUpdateCompletionMarker(oldVersion); err != nil {
		return cliRestartFailure(language, err)
	}
	executable, err := os.Executable()
	if err != nil {
		_ = removeCLIUpdateCompletionMarker()
		return cliRestartFailure(language, err)
	}
	if err := syscall.Exec(executable, os.Args, os.Environ()); err != nil {
		_ = removeCLIUpdateCompletionMarker()
		return cliRestartFailure(language, err)
	}
	return nil
}
