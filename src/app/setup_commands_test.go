package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/database"
)

func TestSetupCreatesOnlyMissingConfigForEmptyFirstRun(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	configDir := filepath.Join(directory, "config")
	dataDir := filepath.Join(directory, "data")
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db", "sqlite"))
	output := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, configDir, dataDir, "en", false, nil, database.IsSQLiteFileEmpty); err != nil {
			t.Errorf("setup first run: %v", err)
		}
	})
	if !strings.Contains(output, "Created default configuration") {
		t.Fatalf("setup output = %q", output)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server.d", "secrets.yml"} {
		if _, err := os.Stat(filepath.Join(configDir, name)); !os.IsNotExist(err) {
			t.Fatalf("setup created %s: %v", name, err)
		}
	}
}

func TestSetupRejectsNonemptyDatabaseAndDoesNotCreateConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	configDir := filepath.Join(directory, "config")
	dataDir := filepath.Join(directory, "data")
	output := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, configDir, dataDir, "en", false, nil, func(string) (bool, error) {
			return false, nil
		}); err != nil {
			t.Errorf("nonempty database setup response: %v", err)
		}
	})
	if !strings.Contains(output, "Setup is complete") {
		t.Fatalf("nonempty database response = %q", output)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("setup created config for a nonempty database: %v", err)
	}
}

func TestSetupRejectsRemoteDatabaseWithoutChangingConfiguration(t *testing.T) {
	t.Setenv("DATABASE_URL", "libsql://db.example.test")
	directory := t.TempDir()
	configDir := filepath.Join(directory, "config")
	output := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, configDir, filepath.Join(directory, "data"), "es", false, nil, database.IsSQLiteFileEmpty); err != nil {
			t.Errorf("remote setup response: %v", err)
		}
	})
	if !strings.Contains(output, "La configuración está completa") {
		t.Fatalf("remote setup response = %q", output)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("remote setup created config: %v", err)
	}
}

func TestSetupReadOnlyCheckUsesMergedDatabaseConfiguration(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	configDir := filepath.Join(directory, "config")
	dataDir := filepath.Join(directory, "data")
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db", "sqlite"))
	dropins := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropins, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropins, "database.yml"), []byte("server:\n  database:\n    driver: libsql\n    url: libsql://db.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, configDir, dataDir, "en", false, nil, database.IsSQLiteFileEmpty); err != nil {
			t.Errorf("setup response: %v", err)
		}
	})
	if !strings.Contains(output, "Setup is complete") {
		t.Fatalf("remote drop-in setup response = %q", output)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("setup created config for remote drop-in database: %v", err)
	}
}

func TestSetupReadOnlyCheckHonorsSecretDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	directory := t.TempDir()
	configDir := filepath.Join(directory, "config")
	dataDir := filepath.Join(directory, "data")
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db", "sqlite"))
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  database:\n    url: libsql://db.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, configDir, dataDir, "en", false, nil, database.IsSQLiteFileEmpty); err != nil {
			t.Errorf("setup response: %v", err)
		}
	})
	if !strings.Contains(output, "Setup is complete") {
		t.Fatalf("remote secrets setup response = %q", output)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("setup created config for remote secret database: %v", err)
	}
}

func TestSetupRootRecoveryIsReadOnlyAndCreationNeedsConfirmation(t *testing.T) {
	directory := t.TempDir()
	configDir := filepath.Join(directory, "config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("operator-owned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, configDir, filepath.Join(directory, "data"), "en", true, nil, nil); err != nil {
			t.Errorf("root recovery guidance: %v", err)
		}
	})
	if !strings.Contains(output, "Read-only operator recovery") {
		t.Fatalf("root guidance = %q", output)
	}
	data, err := os.ReadFile(configPath)
	if err != nil || string(data) != "operator-owned\n" {
		t.Fatalf("root recovery changed config: %q, %v", data, err)
	}
	validDir := filepath.Join(directory, "valid-config")
	if err := os.Mkdir(validDir, 0o700); err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(validDir, "server.yml")
	validContents := "server:\n  port: \"8080\"\n"
	if err := os.WriteFile(validPath, []byte(validContents), 0o600); err != nil {
		t.Fatal(err)
	}
	validOutput := captureStdout(t, func() {
		if err := handleSetupMaintenance(nil, validDir, filepath.Join(directory, "data"), "en", true, nil, nil); err != nil {
			t.Errorf("valid root recovery guidance: %v", err)
		}
	})
	if !strings.Contains(validOutput, "repair configuration manually") {
		t.Fatalf("valid root guidance = %q", validOutput)
	}
	data, err = os.ReadFile(validPath)
	if err != nil || string(data) != validContents {
		t.Fatalf("read-only validation changed config: %q, %v", data, err)
	}

	missingDir := filepath.Join(directory, "missing-config")
	err = handleSetupMaintenance(nil, missingDir, filepath.Join(directory, "data"), "en", true, func(string) bool { return false }, nil)
	if err == nil {
		t.Fatal("root setup without confirmation succeeded")
	}
	if _, err := os.Stat(filepath.Join(missingDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("unconfirmed root setup created config: %v", err)
	}

	err = handleSetupMaintenance(nil, missingDir, filepath.Join(directory, "data"), "en", true, func(string) bool { return true }, nil)
	if err != nil {
		t.Fatalf("confirmed root setup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(missingDir, "server.yml")); err != nil {
		t.Fatal(err)
	}
}
