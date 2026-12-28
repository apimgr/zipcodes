package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadParsesProcessArgumentsWithoutReadingServerConfig(t *testing.T) {
	base := filepath.Join(os.TempDir(), OrgName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	configDir, err := os.MkdirTemp(base, "zipcodes-loader-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(configDir) })
	t.Setenv("CONFIG_DIR", "")
	t.Setenv("DATA_DIR", "")
	configuration, err := Load([]string{"--config", configDir, "--data", configDir, "--port", "8123", "--baseurl", "/api", "--debug", "--mode", "production", "--lang", "es", "scheduler", "list"})
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Runtime.ConfigPath != filepath.Join(configDir, "server.yml") || configuration.Runtime.Port != "8123" || configuration.Runtime.ConfigDir != configDir || !configuration.Runtime.ConfigDirProvided || configuration.Runtime.DataDir != configDir || !configuration.Runtime.DataDirProvided || configuration.Runtime.BaseURL != "/api" || !configuration.Runtime.BaseURLProvided {
		t.Fatalf("resolved process configuration = %#v", configuration.Runtime)
	}
	if !configuration.Runtime.DebugProvided || !configuration.Runtime.Debug {
		t.Fatalf("optional boolean arguments = %#v", configuration.Runtime)
	}
	if configuration.Runtime.Mode != "production" || configuration.Runtime.Lang != "es" || len(configuration.Runtime.Arguments) != 2 || configuration.Runtime.Arguments[0] != "scheduler" {
		t.Fatalf("parsed command arguments = %#v", configuration.Runtime)
	}
	if _, err := os.Stat(configuration.Runtime.ConfigPath); !os.IsNotExist(err) {
		t.Fatalf("Load unexpectedly read or initialized server configuration: %v", err)
	}
}

func TestLoadRejectsRemovedI2PFlag(t *testing.T) {
	_, err := Load([]string{"--i2p=false"})
	if err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -i2p") {
		t.Fatalf("Load(--i2p=false) error = %v, want removed flag error", err)
	}
}

func TestLoadMarksDefaultConfigDirectoryAsImplicit(t *testing.T) {
	t.Setenv("CONFIG_DIR", "")
	configuration, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Runtime.ConfigDirProvided {
		t.Fatal("default config directory is marked as explicitly provided")
	}
}

func TestLoadSkipsStartupConfigForUpdateCommand(t *testing.T) {
	base := filepath.Join(os.TempDir(), OrgName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	configDir, err := os.MkdirTemp(base, "zipcodes-update-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(configDir) })
	configuration, err := Load([]string{"--config", configDir, "--update", "check"})
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Runtime.Update != "check" || !configuration.Runtime.UpdateProvided {
		t.Fatalf("update arguments = %#v", configuration.Runtime)
	}
	if _, err := os.Stat(configuration.Runtime.ConfigPath); !os.IsNotExist(err) {
		t.Fatalf("update command unexpectedly initialized server configuration: %v", err)
	}
}

func TestLoadRejectsUnknownArguments(t *testing.T) {
	if _, err := Load([]string{"--unknown-option"}); err == nil {
		t.Fatal("Load accepted an unknown option")
	}
}

func TestLoadPreservesLanguageForArgumentErrors(t *testing.T) {
	for _, arguments := range [][]string{
		{"--unknown-option", "--lang=es"},
		{"--unknown-option", "--lang", "fr"},
		{"--baseurl", "invalid", "--lang=de"},
	} {
		configuration, err := Load(arguments)
		if err == nil {
			t.Fatalf("Load(%v) unexpectedly succeeded", arguments)
		}
		want := ""
		for index, argument := range arguments {
			if strings.HasPrefix(argument, "--lang=") {
				want = strings.TrimPrefix(argument, "--lang=")
			} else if argument == "--lang" && index+1 < len(arguments) {
				want = arguments[index+1]
			}
		}
		if configuration.Runtime.Lang != want {
			t.Errorf("Load(%v) language = %q, want %q", arguments, configuration.Runtime.Lang, want)
		}
	}
}

func TestLoadRejectsTraversalInDirectoryOverrides(t *testing.T) {
	for _, flag := range []string{"--config", "--data", "--cache", "--log", "--backup"} {
		if _, err := Load([]string{flag, "../outside"}); err == nil {
			t.Errorf("Load accepted traversal in %s", flag)
		}
	}
}

func TestLoadDefersStartupValidationForImmediateCommands(t *testing.T) {
	for _, arguments := range [][]string{
		{"--config", "../outside", "--help"},
		{"--data", "../outside", "--version"},
		{"--cache", "../outside", "--status"},
		{"--config", "../outside", "--service=--help"},
		{"--config", "../outside", "--maintenance=--help"},
		{"--config", "../outside", "--maintenance", "setup"},
		{"--baseurl", "invalid", "--maintenance", "setup"},
		{"--baseurl", "invalid", "--help"},
		{"--config", "../outside", "--update", "help"},
	} {
		if _, err := Load(arguments); err != nil {
			t.Errorf("Load(%v) returned %v", arguments, err)
		}
	}
	if _, err := Load([]string{"--config", "../outside"}); err == nil {
		t.Fatal("Load accepted an unsafe config path for normal startup")
	}
}

func TestLoadColorPriorityUsesProjectEnvironmentBeforeFlagDefault(t *testing.T) {
	t.Setenv("ZIPCODES_OUTPUT_COLOR", "no")
	configuration, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Runtime.Color != "no" {
		t.Fatalf("environment color = %q, want no", configuration.Runtime.Color)
	}
	configuration, err = Load([]string{"--color=yes"})
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Runtime.Color != "yes" {
		t.Fatalf("flag color = %q, want yes", configuration.Runtime.Color)
	}
}
