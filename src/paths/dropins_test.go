package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveConfigDropInDirMigratesLegacyLayout(t *testing.T) {
	configDir := t.TempDir()
	legacy := filepath.Join(configDir, "yaml.d")
	if err := os.Mkdir(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("server:\n  port: 8123\n")
	if err := os.WriteFile(filepath.Join(legacy, "operator.yml"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolveConfigDropInDir(configDir, true); got != filepath.Join(configDir, "server.d") {
		t.Fatalf("resolved directory = %q", got)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy directory remains after migration: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(configDir, "server.d", "operator.yml"))
	if err != nil || string(got) != string(content) {
		t.Fatalf("renamed drop-in = %q, %v", got, err)
	}
}

func TestResolveConfigDropInDirPrefersCanonicalAndDoesNotCreate(t *testing.T) {
	configDir := t.TempDir()
	if got := ResolveConfigDropInDir(configDir, true); got != filepath.Join(configDir, "server.d") {
		t.Fatalf("missing directory resolved to %q", got)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("resolver created server.d: %v", err)
	}
	for _, name := range []string{"yaml.d", "server.d"} {
		if err := os.Mkdir(filepath.Join(configDir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if got := ResolveConfigDropInDir(configDir, true); got != filepath.Join(configDir, "server.d") {
		t.Fatalf("canonical directory lost precedence: %q", got)
	}
	if _, err := os.Stat(filepath.Join(configDir, "yaml.d")); err != nil {
		t.Fatalf("ignored legacy directory was modified: %v", err)
	}
}

func TestResolveConfigDropInDirReadOnlyFallbackDoesNotRename(t *testing.T) {
	configDir := t.TempDir()
	legacy := filepath.Join(configDir, "yaml.d")
	if err := os.Mkdir(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := ResolveConfigDropInDir(configDir, false); got != legacy {
		t.Fatalf("read-only fallback = %q, want %q", got, legacy)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("read-only fallback moved the legacy directory: %v", err)
	}
}
