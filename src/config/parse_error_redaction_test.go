package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInvalidConfigParseWarningDoesNotExposeValues(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	secret := "private-config-value-9f8a7b"
	if err := os.WriteFile(serverPath, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	previousConfig, previousPath := current, configPath
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		current, configPath = previousConfig, previousPath
		mu.Unlock()
	})

	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	if _, err := LoadFile(serverPath); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), secret) {
		t.Fatalf("invalid-config warning exposed file content: %s", output.String())
	}
	if !strings.Contains(output.String(), "server.yml") || !strings.Contains(output.String(), "invalid config") {
		t.Fatalf("invalid-config warning lacks safe file context: %s", output.String())
	}
}

func TestInvalidReadOnlyConfigParseErrorDoesNotExposeValues(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	secret := "private-readonly-config-value-3d1c5e"
	contents := []byte(secret + ": [\n")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousWriter := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousWriter)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})
	cfg, err := LoadReadOnly(path)
	if err != nil {
		t.Fatalf("LoadReadOnly rejected malformed YAML: %v", err)
	}
	if cfg.Server.Port != DefaultConfig().Server.Port {
		t.Fatalf("malformed file did not use default port: %q", cfg.Server.Port)
	}
	if strings.Contains(output.String(), secret) || !strings.Contains(output.String(), "server.yml") {
		t.Fatalf("invalid-config warning leaked contents or omitted filename: %s", output.String())
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, contents) {
		t.Fatalf("read-only load changed malformed config: %q err=%v", actual, err)
	}
}
