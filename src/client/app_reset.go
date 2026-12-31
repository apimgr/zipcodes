package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/specversion"
	"gopkg.in/yaml.v3"
)

func prepareClientSpecVersion() error {
	configRoot, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	cacheRoot, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	profileRoot := filepath.Join(configRoot, internalOrg, projectName)
	cacheDir := filepath.Join(cacheRoot, internalOrg, projectName, "cache")
	dataDir := filepath.Join(home, ".local", "share", internalOrg, projectName)
	logDir := filepath.Join(home, ".local", "log", internalOrg, projectName)
	if runtime.GOOS == "windows" {
		dataDir = filepath.Join(cacheRoot, internalOrg, projectName, "data")
		logDir = filepath.Join(cacheRoot, internalOrg, projectName, "log")
	}
	markerPath := filepath.Join(profileRoot, "cli.yml")
	return resetClientState(markerPath, profileRoot, dataDir, cacheDir, logDir, filepath.Join(cacheRoot, projectName, "update-completion.json"), time.Now())
}

func resetClientState(markerPath, configDir, dataDir, cacheDir, logDir, updateMarker string, now time.Time) error {
	cfg := *defaultCLIConfig()
	data, err := os.ReadFile(markerPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read client specification record: %w", err)
	}
	markerExists := err == nil
	if markerExists {
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return fmt.Errorf("parse client specification record: %w", err)
		}
	}
	threshold := specversion.ResetThreshold(now)
	version := strings.TrimSpace(cfg.App.SpecVersion)
	stale := version != "" && !clientVersionAtLeast(version, threshold)
	if version == "" && clientPriorDataExists(configDir, dataDir, cacheDir, logDir, updateMarker) {
		stale = true
	}
	if stale {
		if err := resetClientDirectory(configDir, nil, "cli.yml", "ssl", "tor", "i2p", "audit.log", "audit.log.anchor", "audit"); err != nil {
			return fmt.Errorf("reset client configuration: %w", err)
		}
		for _, directory := range []string{dataDir, cacheDir} {
			if err := resetClientDirectory(directory, nil, "ssl", "tor", "i2p", "audit.log", "audit.log.anchor", "audit"); err != nil {
				return fmt.Errorf("reset client data: %w", err)
			}
		}
		if err := resetClientDirectory(logDir, nil, "ssl", "tor", "i2p", "audit.log", "audit.log.anchor", "audit"); err != nil {
			return fmt.Errorf("reset client logs: %w", err)
		}
		if err := removeClientResetEntry(updateMarker); err != nil {
			return fmt.Errorf("remove client update state: %w", err)
		}
		if err := removeClientResetEntry(markerPath); err != nil {
			return fmt.Errorf("remove client specification record: %w", err)
		}
		return nil
	}
	if !markerExists || version == "" {
		cfg.App.SpecVersion = specversion.RecordedVersion(now)
		if err := saveConfig(&cfg, markerPath); err != nil {
			return fmt.Errorf("record client specification version: %w", err)
		}
	}
	return nil
}

func clientVersionAtLeast(recorded, required string) bool {
	if len(recorded) != 12 || len(required) != 12 {
		return false
	}
	for _, value := range recorded + required {
		if value < '0' || value > '9' {
			return false
		}
	}
	return recorded >= required
}

func clientPriorDataExists(configDir, dataDir, cacheDir, logDir, updateMarker string) bool {
	if _, err := os.Lstat(updateMarker); err == nil {
		return true
	}
	for _, path := range []string{dataDir, cacheDir, logDir} {
		entries, err := os.ReadDir(path)
		if err == nil && len(entries) > 0 {
			return true
		}
	}
	entries, err := os.ReadDir(configDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "cli.yml", "ssl", "tor", "i2p", "audit":
			continue
		default:
			return true
		}
	}
	return false
}

func resetClientDirectory(path string, owned map[string]struct{}, preserved ...string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root := path
	if info.Mode()&os.ModeSymlink != 0 {
		root, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		info, err = os.Stat(root)
		if err != nil {
			return err
		}
	}
	if !info.IsDir() {
		return fmt.Errorf("client reset path is not a directory")
	}
	keep := make(map[string]struct{}, len(preserved))
	for _, name := range preserved {
		keep[name] = struct{}{}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, ok := keep[entry.Name()]; ok {
			continue
		}
		if owned != nil {
			if _, ok := owned[entry.Name()]; !ok {
				continue
			}
		}
		if err := removeClientResetEntry(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func removeClientResetEntry(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := removeClientResetEntry(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
	}
	return os.Remove(path)
}
