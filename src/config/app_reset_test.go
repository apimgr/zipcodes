package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestResetFilesForAppResetKeepsOnlyMergedConnectionSettings(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	mainConfig := "server:\n  mode: debug\n  spec_version: 202601010000\ndb:\n  driver: postgres\n  url: postgres://db.example.test/app\n  ssl_ca: ${DB_CA}\n  pool:\n    max_open: 8\n"
	if err := os.WriteFile(configPath, []byte(mainConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropIn := "db:\n  url: postgres://db-user:db-password@db.example.test/app\n  cache:\n    url: redis://cache.example.test:6379/3\n"
	if err := os.WriteFile(filepath.Join(dropInDir, "10-connection.yml"), []byte(dropIn), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(directory, "secrets.yml")
	secret := "server:\n  operator_token: adm_abcdefghijklmnopqrstuvwxyz123456\ndb:\n  token: ${DB_TOKEN}\n  cache:\n    password: ${CACHE_PASSWORD}\n    url: ${CACHE_URL}\n"
	if err := os.WriteFile(secretPath, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ResetFilesForAppReset(configPath); err != nil {
		t.Fatal(err)
	}
	configData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var writtenConfig map[string]any
	if err := yaml.Unmarshal(configData, &writtenConfig); err != nil {
		t.Fatal(err)
	}
	server := writtenConfig["server"].(map[string]any)
	if server["spec_version"] != "0" || len(server) != 1 {
		t.Fatalf("reset server section = %#v, want only stale spec_version", server)
	}
	db := writtenConfig["db"].(map[string]any)
	if db["driver"] != "postgres" || db["ssl_ca"] != "${DB_CA}" || db["url"] != nil {
		t.Fatalf("reset public database settings = %#v", db)
	}
	cache := db["cache"].(map[string]any)
	if cache["url"] != "redis://cache.example.test:6379/3" || cache["password"] != nil {
		t.Fatalf("reset public cache settings = %#v", cache)
	}
	if strings.Contains(string(configData), "db-password") || strings.Contains(string(configData), "operator_token") {
		t.Fatal("reset server.yml contains a secret or non-connection setting")
	}
	secretData, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	var writtenSecrets map[string]any
	if err := yaml.Unmarshal(secretData, &writtenSecrets); err != nil {
		t.Fatal(err)
	}
	secretDB := writtenSecrets["db"].(map[string]any)
	if secretDB["url"] != "postgres://db-user:db-password@db.example.test/app" || secretDB["token"] != "${DB_TOKEN}" {
		t.Fatalf("reset database secrets = %#v", secretDB)
	}
	secretCache := secretDB["cache"].(map[string]any)
	if secretCache["password"] != "${CACHE_PASSWORD}" || secretCache["url"] != "${CACHE_URL}" {
		t.Fatalf("reset cache secrets = %#v", secretCache)
	}
	if len(writtenSecrets) != 1 || strings.Contains(string(secretData), "operator_token") {
		t.Fatal("reset secrets.yml retained non-connection configuration")
	}
}

func TestRemoveResetSpecVersionClearsOnlyTheMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	contents := "server:\n  spec_version: '0'\n  title: operator title\ndb:\n  driver: sqlite\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveResetSpecVersion(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	server := got["server"].(map[string]any)
	if _, exists := server["spec_version"]; exists || server["title"] != "operator title" {
		t.Fatalf("server settings after marker removal = %#v", server)
	}
}

func TestRecordSpecVersionPreservesHandWrittenConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	original := "server:\n  title: Operator title\ndb:\n  driver: sqlite\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecordSpecVersion(path, SpecVersion); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	server := got["server"].(map[string]any)
	if server["title"] != "Operator title" || server["spec_version"] != SpecVersion {
		t.Fatalf("server settings after version record = %#v", server)
	}
	db := got["db"].(map[string]any)
	if db["driver"] != "sqlite" {
		t.Fatalf("database settings after version record = %#v", db)
	}
}
