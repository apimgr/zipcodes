package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	projectpaths "github.com/apimgr/zipcodes/src/paths"
	"gopkg.in/yaml.v3"
)

// LoadReadOnly resolves the main configuration and drop-ins without writing,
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
			normalizeEmailEventsSource(mainValues, path)
			mergeConfigMap(values, mainValues, defaultValues)
		}
	}
	dropInDir := projectpaths.ResolveConfigDropInDir(filepath.Dir(path))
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

// LoadAppResetReadOnly resolves connection settings without writing config,
// creating defaults, or generating secrets.
func LoadAppResetReadOnly(path string) (*ServerConfig, error) {
	cfg, err := LoadReadOnly(path)
	if err != nil {
		return nil, err
	}
	version, found, err := readStoredSpecVersion(path)
	if err != nil {
		return nil, err
	}
	if found {
		cfg.Server.SpecVersion = version
	} else {
		cfg.Server.SpecVersion = ""
	}
	secrets, err := ReadSecretsReadOnly(filepath.Join(filepath.Dir(path), "secrets.yml"))
	if err != nil {
		log.Printf("ERROR: secrets.yml is unavailable; startup reset preflight is skipped")
		cfg.Secrets = SecretsConfig{Unavailable: true}
		return cfg, nil
	}
	cfg.Secrets = secrets
	if secrets.Server.Database.URL != "" {
		cfg.Server.Database.URL = secrets.Server.Database.URL
	}
	if secrets.Server.Cache.URL != "" {
		cfg.Server.Cache.URL = secrets.Server.Cache.URL
	}
	if secrets.Server.Cache.Password != "" {
		cfg.Server.Cache.Password = secrets.Server.Cache.Password
	}
	applySecretDNSCredentials(cfg)

	if strings.TrimSpace(cfg.Server.Database.URL) == "" {
		if environmentURL := strings.TrimSpace(os.Getenv("DATABASE_URL")); environmentURL != "" {
			environmentURL, token, tokenFound, _, _ := normalizeLibSQLURLToken(environmentURL)
			cfg.Server.Database.URL = environmentURL
			if inferred := databaseDriverFromURL(environmentURL); inferred != "" {
				cfg.Server.Database.Driver = inferred
			}
			if tokenFound && cfg.Secrets.Server.Database.Token == "" {
				cfg.Secrets.Server.Database.Token = token
			}
		} else {
			environment := readDatabaseEnvironment()
			if len(environment.separate) > 0 {
				driver := strings.ToLower(strings.TrimSpace(environment.typeValue))
				if driver == "" && databaseHostImpliesSQLite(environment.host) {
					driver = "sqlite"
				}
				if driver == "" {
					driver = strings.ToLower(strings.TrimSpace(DefaultConfig().Server.Database.Driver))
				}
				cfg.Server.Database.Driver = NormalizeDatabaseDriver(driver)
				if environment.host != "" {
					cfg.Server.Database.URL = databaseURLFromHost(cfg.Server.Database.Driver, environment.host)
				}
				if cfg.Server.Database.Driver == "libsql" && environment.token != "" && cfg.Secrets.Server.Database.Token == "" {
					cfg.Secrets.Server.Database.Token = environment.token
				}
			}
		}
	}
	if strings.TrimSpace(cfg.Server.Cache.URL) == "" {
		cacheEnvironment := readCacheEnvironment()
		if cacheEnvironment.URL != "" {
			if inferred := cacheTypeFromURL(cacheEnvironment.URL); inferred != "" {
				cfg.Server.Cache.Type = inferred
			}
			if databaseURLHasCredential(cacheEnvironment.URL) {
				cfg.Secrets.Server.Cache.URL = cacheEnvironment.URL
			} else {
				cfg.Server.Cache.URL = cacheEnvironment.URL
			}
		} else if len(cacheEnvironment.SeparateNames) > 0 {
			applyCacheEnvironment(cfg, &cfg.Secrets, cacheEnvironment, DefaultConfig().Server.Cache)
		}
	}
	return cfg, nil
}

func readStoredSpecVersion(path string) (string, bool, error) {
	sources := []string{path}
	dropins, err := configDropins(projectpaths.ResolveConfigDropInDir(filepath.Dir(path)))
	if err != nil {
		return "", false, fmt.Errorf("list configuration drop-ins for specification record: %w", err)
	}
	sources = append(sources, dropins...)
	var version string
	found := false
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", false, fmt.Errorf("read configuration specification record: %w", err)
		}
		values, err := decodeYAMLMap(data)
		if err != nil {
			continue
		}
		server, ok := values["server"].(map[string]any)
		if !ok {
			continue
		}
		value, ok := server["spec_version"]
		if !ok {
			continue
		}
		found = true
		version, _ = value.(string)
	}
	return strings.TrimSpace(version), found, nil
}
