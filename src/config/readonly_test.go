package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadReadOnlyDoesNotCreateFirstRunConfiguration(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	cfg, err := LoadReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Tor.StartupTimeout != DefaultConfig().Server.Tor.StartupTimeout {
		t.Fatalf("default Tor startup timeout = %d", cfg.Server.Tor.StartupTimeout)
	}
	for _, name := range []string{"server.yml", "secrets.yml", "server.d"} {
		if _, err := os.Lstat(filepath.Join(directory, name)); !os.IsNotExist(err) {
			t.Errorf("read-only load created %s: %v", name, err)
		}
	}
}

func TestLoadReadOnlyMergesExistingConfigurationAndDropins(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := []byte("server:\n  tor:\n    startup_timeout: 75\n")
	dropin := []byte("server:\n  tor:\n    max_circuits: 48\n")
	if err := os.WriteFile(configPath, base, 0o600); err != nil {
		t.Fatal(err)
	}
	dropinPath := filepath.Join(dropinDir, "tor.yml")
	if err := os.WriteFile(dropinPath, dropin, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Tor.StartupTimeout != 75 || cfg.Server.Tor.MaxCircuits != 48 {
		t.Fatalf("read-only merged Tor config = %+v", cfg.Server.Tor)
	}
	for path, expected := range map[string][]byte{configPath: base, dropinPath: dropin} {
		actual, err := os.ReadFile(path)
		if err != nil || string(actual) != string(expected) {
			t.Errorf("read-only load changed %s: %q err=%v", path, actual, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(directory, "secrets.yml")); !os.IsNotExist(err) {
		t.Errorf("read-only load created secrets.yml: %v", err)
	}
}

func TestLoadReadOnlyValidationWarningIncludesSourceLocation(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	contents := []byte("server:\n  max_radius_miles: 200\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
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

	if _, err := LoadReadOnly(configPath); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "server.yml:2: server.max_radius_miles") {
		t.Fatalf("read-only validation warning lacks source location: %s", output.String())
	}
	actual, err := os.ReadFile(configPath)
	if err != nil || string(actual) != string(contents) {
		t.Fatalf("read-only validation changed configuration: %q err=%v", actual, err)
	}
}

func TestLoadReadOnlyInvalidTypeUsesDefaultWithSourceWarning(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	contents := []byte("server:\n  max_radius_miles: invalid\n")
	if err := os.WriteFile(configPath, contents, 0o600); err != nil {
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

	cfg, err := LoadReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.MaxRadiusMiles != DefaultConfig().Server.MaxRadiusMiles {
		t.Fatalf("read-only max radius = %v, want default %v", cfg.Server.MaxRadiusMiles, DefaultConfig().Server.MaxRadiusMiles)
	}
	if !strings.Contains(output.String(), "server.yml:2: server.max_radius_miles") {
		t.Fatalf("read-only type warning lacks source location: %s", output.String())
	}
	actual, err := os.ReadFile(configPath)
	if err != nil || string(actual) != string(contents) {
		t.Fatalf("read-only load changed configuration: %q err=%v", actual, err)
	}
}

func TestLoadStartupSettingsMergesOnlyStartupKeysAndSkipsMalformedFiles(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  port: '8080'\n  address: '127.0.0.1'\n  daemonize: false\n  pidfile: true\n  unrelated: [invalid-for-this-reader]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "10.yml"), []byte("server:\n  port: '9090'\n  daemonize: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "20.yaml"), []byte("server:\n  address: '::1'\n  pidfile: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "30.yml"), []byte("server: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := LoadStartupSettings(configPath)
	if settings.Port != "9090" || settings.Address != "::1" || !settings.Daemonize || settings.PIDFile {
		t.Fatalf("startup settings = %+v", settings)
	}
	if info, err := os.Stat(filepath.Join(dropinDir, "10.yml")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("early read changed drop-in mode: info=%v err=%v", info, err)
	}
}

func TestLoadStartupSettingsUsesSafeDefaults(t *testing.T) {
	settings := LoadStartupSettings(filepath.Join(t.TempDir(), "server.yml"))
	if settings.Port != "" || settings.Address != "[::]" || settings.Daemonize || !settings.PIDFile {
		t.Fatalf("startup defaults = %+v", settings)
	}
}

func TestLoadStartupSettingsUsesSharedBooleanParsingPerKey(t *testing.T) {
	t.Run("extended truthy and falsy values", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "server.yml")
		contents := "server:\n  port: '8080'\n  address: '127.0.0.1'\n  daemonize: yep\n  pidfile: nope\n"
		if err := os.WriteFile(configPath, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}

		settings := LoadStartupSettings(configPath)
		if settings.Port != "8080" || settings.Address != "127.0.0.1" || !settings.Daemonize || settings.PIDFile {
			t.Fatalf("startup settings = %+v, want extended booleans and bind fields", settings)
		}
	})

	t.Run("invalid booleans default without dropping other drop-in fields", func(t *testing.T) {
		directory := t.TempDir()
		configPath := filepath.Join(directory, "server.yml")
		dropinDir := filepath.Join(directory, "server.d")
		if err := os.Mkdir(dropinDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configPath, []byte("server:\n  port: '8080'\n  address: '127.0.0.1'\n  daemonize: true\n  pidfile: false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dropinDir, "10-startup.yml"), []byte("server:\n  port: '9090'\n  address: '::1'\n  daemonize: invalid\n  pidfile: invalid\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		settings := LoadStartupSettings(configPath)
		if settings.Port != "9090" || settings.Address != "::1" || settings.Daemonize || !settings.PIDFile {
			t.Fatalf("startup settings = %+v, want per-key boolean defaults and drop-in bind fields", settings)
		}
	})
}
