package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// CreateDefaultConfigFile creates only server.yml and never replaces an
// existing file. It is used by the explicit first-run setup command.
func CreateDefaultConfigFile(path string) (bool, error) {
	if path == "" {
		return false, fmt.Errorf("configuration path is required")
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return false, fmt.Errorf("create configuration directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("create configuration file: %w", err)
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(path)
		}
	}()
	if _, err := file.WriteString(generateConfigYAML(DefaultConfig())); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("write configuration file: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return false, fmt.Errorf("sync configuration file: %w", err)
	}
	if err := file.Close(); err != nil {
		return false, fmt.Errorf("close configuration file: %w", err)
	}
	complete = true
	return true, nil
}
