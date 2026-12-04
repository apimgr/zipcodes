//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func setStartAtLogin(enabled bool) error {
	configDirectory, err := os.UserConfigDir()
	if err != nil {
		return fmt.Errorf("resolve user config directory: %w", err)
	}
	path := filepath.Join(configDirectory, "autostart", "zipcodes-cli.desktop")
	if !enabled {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create autostart directory: %w", err)
	}
	entry := "[Desktop Entry]\nType=Application\nName=Zipcodes CLI\nExec=\"" + escapeDesktopExec(executable) + "\"\nTerminal=false\nX-GNOME-Autostart-enabled=true\n"
	if err := writePrivateStartupFile(path, []byte(entry)); err != nil {
		return err
	}
	return nil
}

func startAtLoginEnabled() (bool, error) {
	configDirectory, err := os.UserConfigDir()
	if err != nil {
		return false, fmt.Errorf("resolve user config directory: %w", err)
	}
	path := filepath.Join(configDirectory, "autostart", "zipcodes-cli.desktop")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect login startup entry: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return false, fmt.Errorf("login startup entry %s is not a private regular file", path)
	}
	entry, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read login startup entry: %w", err)
	}
	content := string(entry)
	return strings.Contains(content, "[Desktop Entry]") && strings.Contains(content, "Exec=\"") && strings.Contains(content, "X-GNOME-Autostart-enabled=true"), nil
}

func escapeDesktopExec(value string) string {
	value = strings.ReplaceAll(value, "%", "%%")
	value = strings.ReplaceAll(value, "\\", "\\\\")
	return strings.ReplaceAll(value, `"`, `\"`)
}
