package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/common/templateversion"
	"gopkg.in/yaml.v3"
)

const TemplateVersion = templateversion.Current

func resetConfigForTemplateVersion(path string) (string, bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "missing", false, nil
	}
	if err != nil {
		return "unknown", false, fmt.Errorf("inspect configuration for template version: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "unknown", false, fmt.Errorf("configuration path is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "unknown", false, fmt.Errorf("read configuration template version: %w", err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return "unparseable", false, nil
	}
	server, _ := values["server"].(map[string]any)
	recorded := strings.TrimSpace(fmt.Sprint(server["template_version"]))
	recordedNumber, parseErr := strconv.ParseUint(recorded, 10, 64)
	requiredNumber, _ := strconv.ParseUint(TemplateVersion, 10, 64)
	if parseErr != nil || len(recorded) != len(TemplateVersion) || recordedNumber < requiredNumber {
		if err := resetConfigFiles(path); err != nil {
			return recorded, false, err
		}
		if recorded == "<nil>" || recorded == "" {
			recorded = "missing"
		}
		return recorded, true, nil
	}
	return recorded, false, nil
}

func resetConfigFiles(path string) error {
	configDir := filepath.Dir(path)
	dropInDir := filepath.Join(configDir, "server.d")
	if info, err := os.Lstat(dropInDir); err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return fmt.Errorf("configuration drop-in path is not a regular directory")
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect configuration drop-in directory: %w", err)
	}
	for _, name := range []string{"secrets.yml", "secrets.yaml"} {
		secretPath := filepath.Join(configDir, name)
		if err := os.Remove(secretPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("reset configuration secret file: %w", err)
		}
	}
	entries, err := os.ReadDir(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read configuration drop-in directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Ext(entry.Name()), ".yml") || strings.EqualFold(filepath.Ext(entry.Name()), ".yaml") {
			if err := os.Remove(filepath.Join(dropInDir, entry.Name())); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("reset configuration drop-in %s: %w", filepath.Base(entry.Name()), err)
			}
		}
	}
	if err := saveConfig(DefaultConfig(), path); err != nil {
		return fmt.Errorf("write default configuration after template reset: %w", err)
	}
	return nil
}
