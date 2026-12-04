package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseBoolValues(t *testing.T) {
	for _, value := range []string{"1", "y", "t", "YES", "true", "on", "ok", "enable", "enabled", "yep", "yup", "yeah", "aye", "si", "oui", "da", "hai", "affirmative", "accept", "allow", "grant", "sure", "totally"} {
		if got, err := ParseBool(value, false); err != nil || !got {
			t.Errorf("ParseBool(%q) = %t, %v; want true, nil", value, got, err)
		}
	}
	for _, value := range []string{"0", "n", "f", "NO", "false", "off", "disable", "disabled", "nope", "nah", "nay", "nein", "non", "niet", "iie", "lie", "negative", "reject", "block", "revoke", "deny", "never", "noway", "none"} {
		if got, err := ParseBool(value, true); err != nil || got {
			t.Errorf("ParseBool(%q) = %t, %v; want false, nil", value, got, err)
		}
	}
	if got, err := ParseBool("  ", true); err != nil || !got {
		t.Fatalf("empty ParseBool = %t, %v; want true, nil", got, err)
	}
	if _, err := ParseBool("sometimes", false); err == nil {
		t.Fatal("invalid ParseBool value accepted")
	}
}

func TestInvalidBooleanWarningIncludesSourceLocation(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  ssl:\n    enabled: perhaps\nweb:\n  announcements:\n    messages:\n      - id: notice\n        dismissible: maybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	if _, err := LoadReadOnly(path); err != nil {
		t.Fatal(err)
	}
	warning := output.String()
	for _, want := range []string{"server.yml:3", "server.ssl.enabled", "server.yml:8", "web.announcements.messages[0].dismissible", "using default"} {
		if !strings.Contains(warning, want) {
			t.Fatalf("invalid boolean warning lacks %q: %s", want, warning)
		}
	}
}

func TestParseBoolOrDefault(t *testing.T) {
	if got := ParseBoolOrDefault("test.boolean.invalid", "invalid", true); !got {
		t.Fatalf("invalid config boolean default = %t, want true", got)
	}
	if got := ParseBoolOrDefault("test.boolean.valid", "oui", false); !got {
		t.Fatal("truthy config boolean parsed as false")
	}
}

func TestIsTruthyAndIsFalsy(t *testing.T) {
	if !IsTruthy(" Yep ") || IsTruthy("invalid") || IsTruthy("") {
		t.Fatal("IsTruthy did not classify values as expected")
	}
	if !IsFalsy(" NEIN ") || IsFalsy("invalid") || IsFalsy("") {
		t.Fatal("IsFalsy did not classify values as expected")
	}
}

func TestYAMLConfigurationBooleanAliases(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  ssl:\n    enabled: totally\n  i2p:\n    enabled: nein\n  scheduler:\n    tasks:\n      backup_daily:\n        enabled: yep\nweb:\n  announcements:\n    messages:\n      - id: notice\n        dismissible: nay\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.SSL.Enabled || cfg.Server.I2P.Enabled || !cfg.Server.Scheduler.Tasks["backup_daily"].Enabled || cfg.Web.Announcements.Messages[0].Dismissible {
		t.Fatalf("configuration booleans = ssl:%t i2p:%t backup_daily:%t dismissible:%t", cfg.Server.SSL.Enabled, cfg.Server.I2P.Enabled, cfg.Server.Scheduler.Tasks["backup_daily"].Enabled, cfg.Web.Announcements.Messages[0].Dismissible)
	}
	readOnly, err := LoadReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if !readOnly.Server.SSL.Enabled || readOnly.Server.I2P.Enabled || !readOnly.Server.Scheduler.Tasks["backup_daily"].Enabled || readOnly.Web.Announcements.Messages[0].Dismissible {
		t.Fatalf("read-only configuration booleans = ssl:%t i2p:%t backup_daily:%t dismissible:%t", readOnly.Server.SSL.Enabled, readOnly.Server.I2P.Enabled, readOnly.Server.Scheduler.Tasks["backup_daily"].Enabled, readOnly.Web.Announcements.Messages[0].Dismissible)
	}
}
