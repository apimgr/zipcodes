//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func setStartAtLogin(enabled bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("open per-user login startup key: %w", err)
	}
	defer key.Close()
	const valueName = "zipcodes-cli"
	if !enabled {
		if err := key.DeleteValue(valueName); err != nil && err != registry.ErrNotExist {
			return fmt.Errorf("remove login startup entry: %w", err)
		}
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve CLI executable: %w", err)
	}
	if !filepath.IsAbs(executable) {
		return fmt.Errorf("CLI executable path is not absolute")
	}
	if err := key.SetStringValue(valueName, `"`+strings.ReplaceAll(executable, `"`, `\"`)+`"`); err != nil {
		return fmt.Errorf("write login startup entry: %w", err)
	}
	return nil
}

func startAtLoginEnabled() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.QUERY_VALUE)
	if err == registry.ErrNotExist {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open per-user login startup key: %w", err)
	}
	defer key.Close()
	_, _, err = key.GetStringValue("zipcodes-cli")
	if err == registry.ErrNotExist {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read per-user login startup value: %w", err)
	}
	return true, nil
}
