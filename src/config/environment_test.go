package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigEnvironmentExpansionCoversMergedStringsAndSecrets(t *testing.T) {
	t.Setenv("ZIPCODES_TEST_CONFIG_VALUE", "configured")
	t.Setenv("ZIPCODES_TEST_SECRET_VALUE", "secret-value")
	t.Setenv("ZIPCODES_TEST_EMPTY_VALUE", "")
	values := map[string]any{
		"branding": map[string]any{
			"title":       "${ZIPCODES_TEST_CONFIG_VALUE}",
			"description": "${ZIPCODES_TEST_EMPTY_VALUE:-fallback}",
		},
	}
	got := expandConfigEnvironmentValues(values).(map[string]any)
	branding := got["branding"].(map[string]any)
	if branding["title"] != "configured" || branding["description"] != "fallback" {
		t.Fatalf("expanded ordinary strings = %#v", branding)
	}
	secrets := expandSecretsEnvironment(SecretsConfig{Server: SecretServerConfig{Token: "${ZIPCODES_TEST_SECRET_VALUE}"}})
	if secrets.Server.Token != "secret-value" {
		t.Fatalf("expanded secret = %q", secrets.Server.Token)
	}
}

func TestLoadReadOnlyExpandsMergedValuesWithoutWritingReferences(t *testing.T) {
	t.Setenv("ZIPCODES_TEST_TITLE", "runtime title")
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	original := "branding:\n  title: ${ZIPCODES_TEST_TITLE}\n  description: ${ZIPCODES_TEST_MISSING:-fallback}\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Branding.Title != "runtime title" || cfg.Server.Branding.Description != "fallback" {
		t.Fatalf("effective branding = %#v", cfg.Server.Branding)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != original {
		t.Fatalf("read-only load changed raw config: %q, %v", after, err)
	}
}

func TestLoadAppResetReadOnlyUsesInitEnvironmentWithoutWritingFiles(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	t.Setenv("DATABASE_URL", "libsql://db.example.test?authToken=runtime-token")
	t.Setenv("DB_TYPE", "")
	t.Setenv("DB_HOST", "")
	t.Setenv("DB_TOKEN", "")
	t.Setenv("CACHE_URL", "rediss://cache-user:cache-pass@cache.example.test:6379/2")
	t.Setenv("CACHE_TYPE", "")
	t.Setenv("CACHE_HOST", "")
	t.Setenv("CACHE_PORT", "")
	t.Setenv("CACHE_DB", "")
	t.Setenv("CACHE_USER", "")
	t.Setenv("CACHE_PASSWORD", "")

	cfg, err := LoadAppResetReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "libsql://db.example.test" || cfg.Secrets.Server.Database.Token != "runtime-token" {
		t.Fatalf("effective database settings = driver %q URL %q token %q", cfg.Server.Database.Driver, cfg.Server.Database.URL, cfg.Secrets.Server.Database.Token)
	}
	if cfg.Server.Cache.Type != "redis" || cfg.Secrets.Server.Cache.URL != "rediss://cache-user:cache-pass@cache.example.test:6379/2" {
		t.Fatalf("effective cache settings = type %q URL %q", cfg.Server.Cache.Type, cfg.Secrets.Server.Cache.URL)
	}
	for _, path := range []string{configPath, filepath.Join(directory, "secrets.yml")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("read-only reset load created %s: stat error = %v", filepath.Base(path), err)
		}
	}
}

func TestLoadAppResetReadOnlySkipsResetWhenSecretsAreUnparseable(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	secretPath := filepath.Join(directory, "secrets.yml")
	if err := os.WriteFile(configPath, []byte("db:\n  driver: sqlite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretContents := []byte("server:\n  operator_token: [broken\n")
	if err := os.WriteFile(secretPath, secretContents, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadAppResetReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Secrets.Unavailable {
		t.Fatalf("unparseable secrets state = %#v, want unavailable", cfg.Secrets)
	}
	after, err := os.ReadFile(secretPath)
	if err != nil || string(after) != string(secretContents) {
		t.Fatalf("read-only reset load changed unparseable secrets: data=%q error=%v", after, err)
	}
}

func TestLoadFileExpandsConfigAndSecretsWithoutPersistingValues(t *testing.T) {
	t.Setenv("ZIPCODES_LOAD_TITLE", "v1")
	t.Setenv("ZIPCODES_LOAD_TOKEN", "runtime-token")
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	originalConfig := "server:\n  api_version: ${ZIPCODES_LOAD_TITLE}\n"
	writeConfigTestFile(t, path, originalConfig)
	secretPath := filepath.Join(directory, "secrets.yml")
	originalSecrets := "server:\n  operator_token: ${ZIPCODES_LOAD_TOKEN}\n"
	if err := os.WriteFile(secretPath, []byte(originalSecrets), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.APIVersion != "v1" || cfg.Secrets.Server.Token != "runtime-token" {
		t.Fatalf("loaded api_version/token = %q/%q", cfg.Server.APIVersion, cfg.Secrets.Server.Token)
	}
	for file, want := range map[string]string{path: originalConfig, secretPath: originalSecrets} {
		data, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(data), want[strings.Index(want, "${"):]) {
			t.Fatalf("load changed interpolation in %s: %q, %v", filepath.Base(file), data, err)
		}
	}
}

func TestSaveConfigPreservesRawEnvironmentReference(t *testing.T) {
	t.Setenv("ZIPCODES_SAVE_API_VERSION", "v1")
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	original := "server:\n  api_version: ${ZIPCODES_SAVE_API_VERSION}\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Server.APIVersion = "v1"
	if err := saveConfig(cfg, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "api_version: ${ZIPCODES_SAVE_API_VERSION}") || strings.Contains(string(data), "api_version: v1") {
		t.Fatalf("saveConfig did not preserve the raw environment reference: %q, %v", data, err)
	}
}

func TestReadSecretsReadOnlyExpandsWithoutWritingReferences(t *testing.T) {
	t.Setenv("ZIPCODES_TEST_SECRET", "runtime-secret")
	directory := t.TempDir()
	path := filepath.Join(directory, "secrets.yml")
	original := "server:\n  operator_token: ${ZIPCODES_TEST_SECRET}\nbackup:\n  encryption:\n    password: ${ZIPCODES_TEST_UNSET:-backup-default}\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets, err := ReadSecretsReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if secrets.Server.Token != "runtime-secret" || secrets.Backup.Encryption.Password != "backup-default" {
		t.Fatalf("effective secrets = %#v", secrets)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != original {
		t.Fatalf("read-only secret load changed raw file: %q, %v", after, err)
	}
}

func TestConfigReloadReexpandsEnvironmentEachTime(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	original := "branding:\n  title: ${ZIPCODES_RELOAD_TITLE}\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(directory, "secrets.yml")
	secretOriginal := "server:\n  operator_token: ${ZIPCODES_RELOAD_SECRET}\n"
	if err := os.WriteFile(secretPath, []byte(secretOriginal), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZIPCODES_RELOAD_TITLE", "first")
	t.Setenv("ZIPCODES_RELOAD_SECRET", "secret-first")
	manager := NewConfigReloadManager(path, DefaultConfig(), nil)
	first, err := manager.loadMerged()
	if err != nil {
		t.Fatal(err)
	}
	if first.Server.Branding.Title != "first" || first.Secrets.Server.Token != "secret-first" {
		t.Fatalf("first load title/token = %q/%q", first.Server.Branding.Title, first.Secrets.Server.Token)
	}
	t.Setenv("ZIPCODES_RELOAD_TITLE", "second")
	t.Setenv("ZIPCODES_RELOAD_SECRET", "secret-second")
	second, err := manager.loadMerged()
	if err != nil {
		t.Fatal(err)
	}
	if second.Server.Branding.Title != "second" || second.Secrets.Server.Token != "secret-second" {
		t.Fatalf("second load title/token = %q/%q", second.Server.Branding.Title, second.Secrets.Server.Token)
	}
	for path, want := range map[string]string{path: original, secretPath: secretOriginal} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want || !strings.Contains(string(data), "${") {
			t.Fatalf("reload changed raw %s: %q, %v", filepath.Base(path), data, err)
		}
	}
}
