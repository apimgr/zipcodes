package config

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func collectConfigOverrides(serverPath string) []string {
	sources := configValidationSources(serverPath)
	effective := map[string]any{}
	overrides := make([]string, 0)
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			continue
		}
		values, err := decodeConfigMap(data, source, false)
		if err != nil {
			continue
		}
		values = configOverrideView(values)
		for _, key := range overriddenConfigPaths(effective, values, "") {
			overrides = append(overrides, "key="+sanitizeConfigLogField(key)+" source="+sanitizeConfigLogField(filepath.Base(source)))
		}
		mergeConfigMap(effective, values, nil)
	}
	return overrides
}

func configOverrideView(values map[string]any) map[string]any {
	view := cloneYAMLMap(values)
	for key, value := range view {
		switch typed := value.(type) {
		case nil, duplicateConfigValue:
			delete(view, key)
		case map[string]any:
			view[key] = configOverrideView(typed)
		}
	}
	return view
}

func overriddenConfigPaths(previous, next map[string]any, prefix string) []string {
	keys := make([]string, 0, len(next))
	for key := range next {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var overrides []string
	for _, key := range keys {
		nextValue := next[key]
		if _, duplicate := nextValue.(duplicateConfigValue); duplicate {
			continue
		}
		previousValue, exists := previous[key]
		if !exists {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		nextMap, nextIsMap := nextValue.(map[string]any)
		previousMap, previousIsMap := previousValue.(map[string]any)
		if nextIsMap && previousIsMap {
			overrides = append(overrides, overriddenConfigPaths(previousMap, nextMap, path)...)
			continue
		}
		overrides = append(overrides, path)
	}
	return overrides
}

func sanitizeConfigLogField(value string) string {
	return strings.Map(func(char rune) rune {
		if char < 0x20 || char == 0x7f {
			return '?'
		}
		return char
	}, value)
}
