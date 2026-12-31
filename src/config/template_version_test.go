package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetConfigForOutdatedTemplateResetsConfigSecretsAndDropIns(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  template_version: 202601010000\n  mode: debug\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("server:\n  operator_token: secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(dropInDir, "branding.yml")
	if err := os.WriteFile(dropInPath, []byte("branding:\n  title: Old title\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonConfigPath := filepath.Join(dropInDir, "notes.txt")
	if err := os.WriteFile(nonConfigPath, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	recorded, reset, err := resetConfigForTemplateVersion(configPath)
	if err != nil || !reset || recorded != "202601010000" {
		t.Fatalf("reset result = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	if _, err := os.Stat(secretPath); !os.IsNotExist(err) {
		t.Fatalf("old secrets file remains or stat failed: %v", err)
	}
	if _, err := os.Stat(dropInPath); !os.IsNotExist(err) {
		t.Fatalf("old YAML drop-in remains or stat failed: %v", err)
	}
	if contents, err := os.ReadFile(nonConfigPath); err != nil || string(contents) != "keep" {
		t.Fatalf("non-configuration drop-in neighbor changed: %q, %v", contents, err)
	}
	contents, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(contents), `template_version: "`+TemplateVersion+`"`) || strings.Contains(string(contents), "mode: debug") {
		t.Fatalf("reset configuration contents = %q, error = %v", contents, err)
	}
}

func TestResetConfigForMissingTemplateVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  mode: debug\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := resetConfigForTemplateVersion(path)
	if err != nil || !reset || recorded != "missing" {
		t.Fatalf("reset result = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	contents, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(contents), `template_version: "`+TemplateVersion+`"`) || strings.Contains(string(contents), "mode: debug") {
		t.Fatalf("reset configuration contents = %q, error = %v", contents, err)
	}
}

func TestLoadFileReportsConfigurationTemplateReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  template_version: 202601010000\n  mode: debug\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Runtime.TemplateReset || cfg.Runtime.TemplateResetRecorded != "202601010000" {
		t.Fatalf("runtime template reset = %t recorded=%q", cfg.Runtime.TemplateReset, cfg.Runtime.TemplateResetRecorded)
	}
	if cfg.Server.Mode == "debug" {
		t.Fatal("outdated configuration value survived template reset")
	}
}

func TestResetConfigForCurrentOrNewerTemplatePreservesSettings(t *testing.T) {
	for _, version := range []string{TemplateVersion, "202701010000"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "server.yml")
			contents := "server:\n  template_version: " + version + "\n  mode: debug\n"
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			recorded, reset, err := resetConfigForTemplateVersion(path)
			if err != nil || reset || recorded != version {
				t.Fatalf("reset result = recorded %q, reset %t, error %v", recorded, reset, err)
			}
			actual, err := os.ReadFile(path)
			if err != nil || string(actual) != contents {
				t.Fatalf("current configuration changed: %q, %v", actual, err)
			}
		})
	}
}

func TestResetConfigDoesNotRewriteMalformedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	original := []byte("server: [broken\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	recorded, reset, err := resetConfigForTemplateVersion(path)
	if err != nil || reset || recorded != "unparseable" {
		t.Fatalf("reset result = recorded %q, reset %t, error %v", recorded, reset, err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != string(original) {
		t.Fatalf("malformed configuration changed: %q, %v", actual, err)
	}
}
