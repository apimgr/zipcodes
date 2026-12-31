package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFileDoesNotResetOlderConfiguration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	original := "server:\n  spec_version: \"202601010000\"\n  mode: debug\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	secret := "server:\n  operator_token: adm_abcdefghijklmnopqrstuvwxyz123456\n"
	if err := os.WriteFile(secretPath, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDir, "custom.yml")
	dropIn := "branding:\n  title: Operator title\n"
	if err := os.WriteFile(dropInPath, []byte(dropIn), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Mode != "debug" {
		t.Fatalf("older configuration mode = %q, want debug", cfg.Server.Mode)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(actual), `spec_version: "202601010000"`) || !strings.Contains(string(actual), "mode: debug") {
		t.Fatalf("older configuration values changed during load: %q, %v", actual, err)
	}
	secretContents, err := os.ReadFile(secretPath)
	if err != nil || !strings.Contains(string(secretContents), "operator_token: adm_abcdefghijklmnopqrstuvwxyz123456") {
		t.Fatalf("operator token was lost during config load: %v", err)
	}
	actual, err = os.ReadFile(dropInPath)
	if err != nil || string(actual) != dropIn {
		t.Fatalf("configuration drop-in changed during load: %q, %v", actual, err)
	}
}

func TestLoadFileStillPreservesCurrentAndNewerVersions(t *testing.T) {
	for _, version := range []string{SpecVersion, "202701010000"} {
		t.Run(version, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "server.yml")
			original := "server:\n  spec_version: \"" + version + "\"\n  mode: debug\n"
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadFile(path); err != nil {
				t.Fatal(err)
			}
			actual, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(actual), `spec_version: "`+version+`"`) || !strings.Contains(string(actual), "mode: debug") {
				t.Fatalf("configuration changed during load: %q, %v", actual, err)
			}
		})
	}
}
