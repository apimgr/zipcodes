package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDisplayEntriesShowWinningSourcesAndMaskSecrets(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropInDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		serverPath:                               "server:\n  port: '8080'\nbranding:\n  title: Main\ndb:\n  url: 'libsql://user:private@example.test'\nbackup:\n  retention:\n    max_backups: 3\n",
		filepath.Join(dropInDir, "20-last.yaml"): "server:\n  port: '9090'\nbranding:\n  title: Drop-in\n",
		filepath.Join(root, "secrets.yml"):       "db:\n  token: private-token\nbackup:\n  encryption:\n    password: private-backup\n",
	}
	for path, value := range files {
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := DisplayEntries(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	found := make(map[string]DisplayEntry, len(entries))
	for _, entry := range entries {
		found[entry.Key] = entry
	}
	for key, want := range map[string]DisplayEntry{
		"server.port":                  {Key: "server.port", Value: `"9090"`, Source: "20-last.yaml"},
		"branding.title":               {Key: "branding.title", Value: `"Drop-in"`, Source: "20-last.yaml"},
		"db.url":                       {Key: "db.url", Value: `"********"`, Source: "server.yml"},
		"db.token":                     {Key: "db.token", Value: `"********"`, Source: "secrets.yml"},
		"db.driver":                    {Key: "db.driver", Value: `"sqlite"`, Source: "default"},
		"backup.retention.max_backups": {Key: "backup.retention.max_backups", Value: `3`, Source: "server.yml"},
		"backup.encryption.password":   {Key: "backup.encryption.password", Value: `"********"`, Source: "secrets.yml"},
		"backup.encryption.enabled":    {Key: "backup.encryption.enabled", Value: "true", Source: "derived"},
	} {
		if got := found[key]; got != want {
			t.Errorf("entry %s = %+v, want %+v", key, got, want)
		}
	}
	output := strings.Join([]string{found["db.url"].Value, found["db.token"].Value}, " ")
	if strings.Contains(output, "private") {
		t.Fatal("display entries exposed a secret value")
	}
}

func TestDisplayNormalizesDatabaseDriverAliasAndRedactsNativePassword(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	writeConfigTestFile(t, configPath, "db:\n  driver: pgsql\n  url: \"host=db.example.test user=zipcodes password='private pass'\"\n")
	entries, err := DisplayEntries(configPath)
	if err != nil {
		t.Fatal(err)
	}
	found := make(map[string]DisplayEntry, len(entries))
	for _, entry := range entries {
		found[entry.Key] = entry
	}
	if found["db.driver"].Value != `"postgres"` {
		t.Fatalf("displayed PostgreSQL alias = %s, want canonical postgres", found["db.driver"].Value)
	}
	if found["db.url"].Value != `"********"` {
		t.Fatalf("displayed native PostgreSQL connection = %s, want redacted", found["db.url"].Value)
	}
}
