package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistSettingUsesOwningFileAndDoesNotCreateDropIns(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	server := "server:\n  update:\n    branch: stable\n  scheduler:\n    tasks:\n      cleanup:\n        enabled: true\n"
	if err := os.WriteFile(serverPath, []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PersistSetting(configDir, []string{"server", "update", "branch"}, "devel"); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "branch: devel") || !strings.Contains(string(updated), "enabled: true") {
		t.Fatalf("server.yml update lost data: %s", updated)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("persist created server.d: %v", err)
	}
}

func TestPersistSettingUsesHighestPrecedenceDropIn(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  update:\n    branch: stable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dropInDir, "10-update.yml")
	last := filepath.Join(dropInDir, "20-update.yml")
	if err := os.WriteFile(first, []byte("server:\n  update:\n    branch: beta\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(last, []byte("server:\n  update:\n    branch: stable\n    note: keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PersistSetting(configDir, []string{"server", "update", "branch"}, "devel"); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(last)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "branch: devel") || !strings.Contains(string(updated), "note: keep") {
		t.Fatalf("winning drop-in was not updated in place: %s", updated)
	}
	unchanged, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unchanged), "branch: stable") {
		t.Fatalf("lower-precedence server.yml changed: %s", unchanged)
	}
}
