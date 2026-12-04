//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func writePrivateStartupFile(path string, content []byte) (returnErr error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create startup directory: %w", err)
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".zipcodes-cli-startup-*.tmp")
	if err != nil {
		return fmt.Errorf("create startup entry: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() {
		if err := os.Remove(temporaryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, fmt.Errorf("remove temporary startup entry: %w", err))
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("secure startup entry: %w", err)
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write startup entry: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync startup entry: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close startup entry: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("install startup entry: %w", err)
	}
	return nil
}
