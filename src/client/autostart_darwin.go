//go:build darwin

package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func setStartAtLogin(enabled bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve user home directory: %w", err)
	}
	path := filepath.Join(home, "Library", "LaunchAgents", "org.apimgr.zipcodes-cli.plist")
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
	var escaped bytes.Buffer
	if err := xml.EscapeText(&escaped, []byte(executable)); err != nil {
		return fmt.Errorf("escape CLI executable path: %w", err)
	}
	entry := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\"><dict><key>Label</key><string>org.apimgr.zipcodes-cli</string><key>ProgramArguments</key><array><string>" + escaped.String() + "</string></array><key>RunAtLoad</key><true/></dict></plist>\n"
	if err := writePrivateStartupFile(path, []byte(entry)); err != nil {
		return err
	}
	return nil
}

func startAtLoginEnabled() (bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, fmt.Errorf("resolve user home directory: %w", err)
	}
	path := filepath.Join(home, "Library", "LaunchAgents", "org.apimgr.zipcodes-cli.plist")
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
	return strings.Contains(content, "<string>org.apimgr.zipcodes-cli</string>") && strings.Contains(content, "<key>RunAtLoad</key><true/>") && strings.Contains(content, "<key>ProgramArguments</key>"), nil
}
