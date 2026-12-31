package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/specversion"
	"gopkg.in/yaml.v3"
)

func TestClientSpecResetRemovesOwnedStateAndPreservesRequiredEntries(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	logDir := filepath.Join(root, "logs")
	for _, dir := range []string{configDir, dataDir, cacheDir, logDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	markerPath := filepath.Join(configDir, "cli.yml")
	if err := os.WriteFile(markerPath, []byte("app:\n  spec_version: '202601010000'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		filepath.Join(configDir, "profile.yml"), filepath.Join(dataDir, "state.json"),
		filepath.Join(cacheDir, "response.json"), filepath.Join(logDir, "client.log"),
		filepath.Join(logDir, "audit.log"), filepath.Join(configDir, "ssl"),
		filepath.Join(configDir, "tor"), filepath.Join(configDir, "i2p"),
	}
	for _, path := range paths {
		if filepath.Ext(path) == "" {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(path, []byte("state"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	updateMarker := filepath.Join(root, "update-completion.json")
	if err := os.WriteFile(updateMarker, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := resetClientState(markerPath, configDir, dataDir, cacheDir, logDir, updateMarker, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{markerPath, filepath.Join(configDir, "profile.yml"), filepath.Join(dataDir, "state.json"), filepath.Join(cacheDir, "response.json"), filepath.Join(logDir, "client.log"), updateMarker} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("client reset retained owned state %q: %v", path, err)
		}
	}
	for _, path := range []string{filepath.Join(logDir, "audit.log"), filepath.Join(configDir, "ssl"), filepath.Join(configDir, "tor"), filepath.Join(configDir, "i2p")} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("client reset removed required retained entry %q: %v", path, err)
		}
	}
}

func TestClientFirstRunRecordsVersionWithoutResettingHandWrittenConfig(t *testing.T) {
	root := t.TempDir()
	markerPath := filepath.Join(root, "config", "cli.yml")
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte("server:\n  primary: https://example.test\n")
	if err := os.WriteFile(markerPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := resetClientState(markerPath, filepath.Dir(markerPath), filepath.Join(root, "data"), filepath.Join(root, "cache"), filepath.Join(root, "logs"), filepath.Join(root, "update.json"), time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg := defaultCLIConfig()
	contents, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(contents, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Primary != "https://example.test" || cfg.App.SpecVersion != specversion.RecordedVersion(time.Now()) {
		t.Fatalf("first-run config = %#v", cfg)
	}
}
