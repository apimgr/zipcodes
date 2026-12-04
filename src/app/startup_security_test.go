package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecureStartupPathsEnforcesPrivateModes(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	yamlDir := filepath.Join(configDir, "yaml.d")
	serverDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(yamlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "secrets.yml"), filepath.Join(yamlDir, "security.yaml"),
		filepath.Join(configDir, "assets", "logo.png"), filepath.Join(configDir, "ssl", "private.key"), filepath.Join(dataDir, "security", "report.db"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("private"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := secureStartupPaths(configDir, dataDir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		serverDir, filepath.Join(configDir, "assets"), filepath.Join(configDir, "ssl"), filepath.Join(dataDir, "security"),
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Errorf("%s mode = %04o, want 0700", path, got)
		}
	}
	for _, path := range []string{
		filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "secrets.yml"), filepath.Join(serverDir, "security.yaml"),
		filepath.Join(configDir, "assets", "logo.png"), filepath.Join(configDir, "ssl", "private.key"), filepath.Join(dataDir, "security", "report.db"),
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %04o, want 0600", path, got)
		}
	}
}

func TestSecureStartupPathsRepairsConfigSymlinkTarget(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "external.yml")
	if err := os.WriteFile(outside, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatal(err)
	}
	if err := secureStartupPaths(configDir, dataDir); err != nil {
		t.Fatalf("secureStartupPaths rejected a symlinked server.yml: %v", err)
	}
	info, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("symlink target mode = %04o, want 0600", got)
	}
}
