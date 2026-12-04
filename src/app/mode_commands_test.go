package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"gopkg.in/yaml.v3"
)

func TestRootModeMaintenancePersistsConfiguredModeAndWarns(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  fqdn: api.example.test\n  mode: production\n  port: '8080'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := handleModeMaintenanceWithOutput([]string{"debug"}, configDir, "fr", true, "root", func(*config.ServerConfig, ...string) error {
		t.Fatal("root should not be asked for the operator token")
		return nil
	}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "Avertissement") || !strings.Contains(strings.ToLower(stdout.String()), "mode serveur configuré") || !strings.Contains(stdout.String(), "Redémarrez") {
		t.Fatalf("French mode output: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	server := values["server"].(map[string]any)
	if server["mode"] != "debug" || server["fqdn"] != "api.example.test" || server["port"] != "8080" {
		t.Fatalf("server.yml after mode update = %#v", server)
	}
}

func TestServiceUserModeMaintenanceRequiresOperatorAuthorization(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  mode: production\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	authorized := false
	err := handleModeMaintenanceWithOutput([]string{"development"}, configDir, "en", false, "zipcodes", func(cfg *config.ServerConfig, languages ...string) error {
		authorized = true
		if cfg == nil || len(languages) != 1 || languages[0] != "en" {
			t.Fatalf("authorization inputs = cfg:%v languages:%v", cfg != nil, languages)
		}
		return nil
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if !authorized {
		t.Fatal("service account did not require operator authorization")
	}
}

func TestRandomUserCannotChangeConfiguredMode(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  mode: production\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := handleModeMaintenanceWithOutput([]string{"debug"}, configDir, "en", false, "random-user", nil, &bytes.Buffer{}, &bytes.Buffer{})
	var authorizationErr modeMaintenanceAuthorizationError
	if !errors.As(err, &authorizationErr) {
		t.Fatalf("random-user error = %v, want authorization denial", err)
	}
	data, readErr := os.ReadFile(configPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(data), "mode: production") {
		t.Fatalf("unauthorized mode change modified server.yml: %s", data)
	}
}

func TestModeMaintenanceRejectsMissingAndUnsupportedModes(t *testing.T) {
	for _, arguments := range [][]string{nil, {"dev"}, {"debug", "extra"}} {
		err := handleModeMaintenanceWithOutput(arguments, t.TempDir(), "en", true, "root", nil, &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil || err.Error() != "Usage: --maintenance mode <production|development|debug>" {
			t.Errorf("arguments %q error = %v", arguments, err)
		}
	}
}
