package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type DisplayEntry struct {
	Key    string
	Value  string
	Source string
}

func DisplayEntries(serverPath string) ([]DisplayEntry, error) {
	cfg, err := LoadReadOnly(serverPath)
	if err != nil {
		return nil, err
	}
	effective, err := configMapFromValue(cfg)
	if err != nil {
		return nil, err
	}
	values := make(map[string]any)
	flattenConfigDisplayValues(effective, "", values)
	entries := make(map[string]DisplayEntry, len(values))
	for key, value := range values {
		entries[key] = DisplayEntry{Key: key, Value: displayConfigValue(value), Source: "default"}
	}
	secretEntries := make(map[string]DisplayEntry)
	directoryEntries := make(map[string]DisplayEntry)
	for _, source := range configValidationSources(serverPath) {
		data, readErr := os.ReadFile(source)
		if readErr != nil {
			continue
		}
		sourceValues, decodeErr := decodeConfigMap(data, source, false)
		if decodeErr != nil {
			continue
		}
		if migrateErr := migrateLegacyKeys(sourceValues); migrateErr != nil {
			return nil, fmt.Errorf("normalize display configuration %s: %w", filepath.Base(source), migrateErr)
		}
		normalizeLegacyWebConfig(sourceValues)
		flat := make(map[string]any)
		flattenConfigDisplayValues(sourceValues, "", flat)
		name := filepath.Base(source)
		if name == "secrets.yml" {
			for key := range flat {
				secretEntries[key] = DisplayEntry{Key: key, Value: `"********"`, Source: name}
			}
			continue
		}
		normalizeLegacyWebConfig(sourceValues)
		expanded, ok := expandConfigEnvironmentValues(sourceValues).(map[string]any)
		if !ok {
			continue
		}
		flat = make(map[string]any)
		flattenConfigDisplayValues(expanded, "", flat)
		for key, value := range flat {
			if sensitiveConfigDisplayKey(key) {
				if !displayValueIsPresent(value) {
					continue
				}
				secretEntries[key] = DisplayEntry{Key: key, Value: `"********"`, Source: name}
				continue
			}
			if _, ok := directoryConfigDisplayKeys[key]; ok {
				text, isText := value.(string)
				if !isText || text == "" {
					continue
				}
				directoryEntries[key] = DisplayEntry{Key: key, Value: displayConfigValue(value), Source: name}
				continue
			}
			if effectiveValue, exists := values[key]; exists && reflect.DeepEqual(value, effectiveValue) {
				entries[key] = DisplayEntry{Key: key, Value: displayConfigValue(effectiveValue), Source: name}
			}
		}
	}
	for key, entry := range directoryEntries {
		entries[key] = entry
	}
	for key, entry := range secretEntries {
		entries[key] = entry
	}
	backupEncryptionEnabled := false
	if password, exists := secretEntries["backup.encryption.password"]; exists && password.Value != `""` {
		backupEncryptionEnabled = true
	}
	entries["backup.encryption.enabled"] = DisplayEntry{
		Key:    "backup.encryption.enabled",
		Value:  displayConfigValue(backupEncryptionEnabled),
		Source: "derived",
	}
	result := make([]DisplayEntry, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].Key < result[right].Key })
	return result, nil
}

func displayValueIsPresent(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case string:
		return typed != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

var directoryConfigDisplayKeys = map[string]struct{}{
	"config.dir": {},
	"data.dir":   {},
	"log.dir":    {},
	"cache.dir":  {},
	"backup.dir": {},
}

func configMapFromValue(value any) (map[string]any, error) {
	data, err := yaml.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode configuration for display: %w", err)
	}
	var result map[string]any
	if err := yaml.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode configuration for display: %w", err)
	}
	return result, nil
}

func flattenConfigDisplayValues(values map[string]any, prefix string, result map[string]any) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if nested, ok := values[key].(map[string]any); ok && len(nested) > 0 {
			flattenConfigDisplayValues(nested, path, result)
			continue
		}
		if _, duplicate := values[key].(duplicateConfigValue); duplicate {
			continue
		}
		result[path] = values[key]
	}
}

func displayConfigValue(value any) string {
	encoded, err := json.Marshal(value)
	if err == nil {
		return string(encoded)
	}
	return fmt.Sprintf("%q", fmt.Sprint(value))
}

func sensitiveConfigDisplayKey(key string) bool {
	lower := strings.ToLower(key)
	if strings.HasSuffix(lower, ".url") || lower == "url" {
		return true
	}
	for _, part := range strings.Split(lower, ".") {
		if strings.Contains(part, "password") || strings.Contains(part, "token") || strings.Contains(part, "secret") || strings.Contains(part, "credential") || strings.HasSuffix(part, "_key") {
			return true
		}
	}
	return false
}
