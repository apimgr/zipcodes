package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCollectConfigOverridesReportsWinningFileWithoutValues(t *testing.T) {
	root := t.TempDir()
	serverPath := filepath.Join(root, "server.yml")
	dropinDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		serverPath:                               "server:\n  port: 8080\n  operator_token: sensitive-token\nbranding:\n  title: Main title\n",
		filepath.Join(dropinDir, "10-first.yml"): "server:\n  port: 8081\nbranding:\n  title: First title\n",
		filepath.Join(dropinDir, "20-last.yaml"): "server:\n  port: 8082\n",
		filepath.Join(root, "secrets.yml"):       "server:\n  operator_token: another-sensitive-token\n",
	}
	for path, contents := range files {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	winners := collectConfigOverrides(serverPath)
	want := []string{
		"key=branding.title source=10-first.yml",
		"key=server.port source=10-first.yml",
		"key=server.port source=20-last.yaml",
		"key=server.operator_token source=secrets.yml",
	}
	if !reflect.DeepEqual(winners, want) {
		t.Fatalf("config override logs = %#v, want %#v", winners, want)
	}
	for _, winner := range winners {
		if winner == "" || containsSensitiveConfigValue(winner) {
			t.Fatalf("override log contains a config value: %q", winner)
		}
	}
}

func TestConfigOverrideViewIgnoresInvalidAndDuplicateValues(t *testing.T) {
	view := configOverrideView(map[string]any{
		"explicit_null": nil,
		"duplicate":     duplicateConfigValue{},
		"nested": map[string]any{
			"valid": "value",
			"null":  nil,
		},
	})
	want := map[string]any{"nested": map[string]any{"valid": "value"}}
	if !reflect.DeepEqual(view, want) {
		t.Fatalf("override view = %#v, want %#v", view, want)
	}
}

func containsSensitiveConfigValue(value string) bool {
	return value == "sensitive-token" || value == "another-sensitive-token" || value == "Main title" || value == "First title"
}
