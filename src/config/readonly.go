package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"gopkg.in/yaml.v3"
)

// LoadReadOnly resolves the main configuration and drop-ins without migrating,
// creating, scrubbing, or persisting any configuration or secret files.
func LoadReadOnly(path string) (*ServerConfig, error) {
	finishWarnings := beginInvalidTypeWarningScope()
	defer finishWarnings()
	defaults := DefaultConfig()
	defaultData, err := yaml.Marshal(defaults)
	if err != nil {
		return nil, fmt.Errorf("encode default config: %w", err)
	}
	var defaultValues map[string]any
	if err := yaml.Unmarshal(defaultData, &defaultValues); err != nil {
		return nil, fmt.Errorf("decode default config: %w", err)
	}
	values := cloneYAMLMap(defaultValues)
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read configuration: %w", err)
	}
	if err == nil {
		mainValues, err := decodeYAMLMap(data)
		if err != nil {
			log.Printf("Warning: ignoring invalid config file %s", filepath.Base(path))
		} else {
			if err := migrateLegacyKeys(mainValues); err != nil {
				return nil, fmt.Errorf("normalize configuration: %w", err)
			}
			normalizeLegacyWebConfig(mainValues)
			mergeConfigMap(values, mainValues, defaultValues)
		}
	}
	dropInDir := projectpaths.ResolveConfigDropInDir(filepath.Dir(path), false)
	if err := mergeDropInConfig(values, defaultValues, dropInDir); err != nil {
		return nil, err
	}
	values = expandConfigEnvironmentValues(values).(map[string]any)
	normalizeInvalidConfigTypes(values, defaultValues, reflect.TypeOf(ServerConfig{}), path, dropInDir)
	normalizeSMTPPort(values, configValidationSources(path))
	values = NormalizeBooleanValuesWithSources(values, ServerConfig{}, DefaultConfig(), configValidationSources(path))
	mergedData, err := yaml.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("encode merged config: %w", err)
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(mergedData, cfg); err != nil {
		return nil, fmt.Errorf("decode merged configuration")
	}
	syncConfigAliases(cfg)
	validateConfigWithSources(cfg, path)
	return cfg, nil
}
