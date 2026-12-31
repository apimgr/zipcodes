package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLoadReadOnlyDoesNotCreateFirstRunConfiguration(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	cfg, err := LoadReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tor.Enabled {
		t.Fatal("read-only default Tor configuration is not enabled")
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
	base := []byte("logging:\n  dir: /var/log/base\ntor:\n  enabled: false\n  publish_address: true\n")
	dropin := []byte("logging:\n  dir: /var/log/dropin\ntor:\n  binary: /custom/tor\n")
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
	if cfg.Tor.Enabled || !cfg.Tor.PublishAddress || cfg.Tor.Binary != "/custom/tor" || cfg.Server.Logs.Dir != "/var/log/dropin" {
		t.Fatalf("read-only merged config = %+v", cfg)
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

func TestCanonicalRootHealthAndLoggingKeysLoadWithoutServerAliases(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "server.yml")
	contents := "server:\n  base_path: /zip\n  pid_file: false\nhealthz:\n  root_alias: true\nlogging:\n  access_log:\n    file: requests.log\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.BaseURL != "/zip" || cfg.Server.PIDFile || !cfg.Server.Healthz.RootAlias || cfg.Server.Logs.Access.Filename != "requests.log" {
		t.Fatalf("canonical settings did not reach runtime aliases: %+v", cfg.Server)
	}
	encoded, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "server:\n  healthz:") || !strings.Contains(string(encoded), "healthz:\n    root_alias: true") {
		t.Fatalf("healthz was not serialized at its canonical root:\n%s", encoded)
	}
}

func TestLoadReadOnlyValidationWarningIncludesSourceLocation(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	contents := []byte("limit:\n  rate:\n    read:\n      requests: 0\n")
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
	if !strings.Contains(output.String(), `server.yml:4: "limit.rate.read.requests"`) {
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
	contents := []byte("limit:\n  rate:\n    read:\n      requests: invalid\n")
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
	if cfg.Server.RateLimit.Read.Requests != DefaultConfig().Server.RateLimit.Read.Requests {
		t.Fatalf("read-only rate requests = %d, want default %d", cfg.Server.RateLimit.Read.Requests, DefaultConfig().Server.RateLimit.Read.Requests)
	}
	if !strings.Contains(output.String(), "server.yml:4: limit.rate.read.requests") {
		t.Fatalf("read-only type warning lacks source location: %s", output.String())
	}
	actual, err := os.ReadFile(configPath)
	if err != nil || string(actual) != string(contents) {
		t.Fatalf("read-only load changed configuration: %q err=%v", actual, err)
	}
}

func TestLoadReadOnlyInvalidDropinTypeFallsBackToBaseLayer(t *testing.T) {
	for _, test := range []struct {
		name     string
		base     string
		dropin   string
		wantPath string
		wantLine string
		verify   func(*testing.T, *ServerConfig)
	}{
		{
			name:     "wrong scalar type",
			base:     "server:\n  port: '8080'\n",
			dropin:   "server:\n  port: 9090\n",
			wantPath: "server.port",
			wantLine: "10-port.yml:2:",
			verify: func(t *testing.T, cfg *ServerConfig) {
				t.Helper()
				if cfg.Server.Port != "8080" {
					t.Fatalf("invalid drop-in port = %q, want lower-layer server.yml value 8080", cfg.Server.Port)
				}
			},
		},
		{
			name:     "wrong rate-limit request type",
			base:     "limit:\n  rate:\n    read:\n      requests: 30\n",
			dropin:   "limit:\n  rate:\n    read:\n      requests: invalid\n",
			wantPath: "limit.rate.read.requests",
			wantLine: "10-port.yml:4:",
			verify: func(t *testing.T, cfg *ServerConfig) {
				t.Helper()
				if cfg.Server.RateLimit.Read.Requests != 30 {
					t.Fatalf("invalid drop-in request count = %d, want lower-layer value 30", cfg.Server.RateLimit.Read.Requests)
				}
			},
		},
		{
			name:     "semantic string validation",
			base:     "server:\n  api_version: v2\n",
			dropin:   "server:\n  api_version: invalid\n",
			wantPath: "server.api_version",
			wantLine: "10-port.yml:2:",
			verify: func(t *testing.T, cfg *ServerConfig) {
				t.Helper()
				if cfg.Server.APIVersion != "v2" {
					t.Fatalf("invalid drop-in API version = %q, want lower-layer value v2", cfg.Server.APIVersion)
				}
			},
		},
		{
			name:     "structured list type",
			base:     "security:\n  allowlist:\n    - cidr: 192.0.2.0/24\n      description: trusted\n",
			dropin:   "security:\n  allowlist: invalid\n",
			wantPath: "security.allowlist",
			wantLine: "10-port.yml:2:",
			verify: func(t *testing.T, cfg *ServerConfig) {
				t.Helper()
				if len(cfg.Server.Security.Allowlist) != 1 || cfg.Server.Security.Allowlist[0].CIDR != "192.0.2.0/24" {
					t.Fatalf("invalid drop-in allowlist = %#v, want lower-layer server.yml value", cfg.Server.Security.Allowlist)
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			configPath := filepath.Join(directory, "server.yml")
			dropinDirectory := filepath.Join(directory, "server.d")
			if err := os.Mkdir(dropinDirectory, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(configPath, []byte(test.base), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dropinDirectory, "10-port.yml"), []byte(test.dropin), 0o600); err != nil {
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
			test.verify(t, cfg)
			if !strings.Contains(output.String(), test.wantLine) || !strings.Contains(output.String(), test.wantPath) {
				t.Fatalf("invalid drop-in warning lacks source %s and key %s: %s", test.wantLine, test.wantPath, output.String())
			}
		})
	}
}

func TestLoadReadOnlyShadowedInvalidTypeDoesNotWarn(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	dropinDirectory := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  port: 9090\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDirectory, "10-port.yml"), []byte("server:\n  port: '8080'\n"), 0o600); err != nil {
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
	if cfg.Server.Port != "8080" {
		t.Fatalf("effective drop-in port = %q, want 8080", cfg.Server.Port)
	}
	if strings.Contains(output.String(), "server.port") {
		t.Fatalf("shadowed invalid base value emitted a warning: %s", output.String())
	}
}

func TestLoadStartupSettingsMergesOnlyStartupKeysAndSkipsMalformedFiles(t *testing.T) {
	directory := t.TempDir()
	configPath := filepath.Join(directory, "server.yml")
	dropinDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropinDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("logging:\n  dir: /var/log/base\n  audit_log:\n    file: base-audit.log\nbackup:\n  dir: /backup/base\nserver:\n  port: '8080'\n  address: '127.0.0.1'\n  daemonize: false\n  pid_file: true\n  unrelated: [invalid-for-this-reader]\nssl:\n  letsencrypt:\n    dns:\n      credentials:\n        DNSUPDATE_TSIG_FILE: base.key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "10.yml"), []byte("logging:\n  dir: /var/log/dropin\n  audit_log:\n    file: dropin-audit.log\nbackup:\n  dir: /backup/dropin\nserver:\n  port: '9090'\n  daemonize: true\nssl:\n  letsencrypt:\n    dns:\n      credentials:\n        RFC2136_TSIG_FILE: dropin.key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "20.yaml"), []byte("server:\n  address: '::1'\n  pid_file: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "30.yml"), []byte("server: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := LoadStartupSettings(configPath)
	if settings.LogDir != "/var/log/dropin" || settings.AuditFile != "dropin-audit.log" || settings.BackupDir != "/backup/dropin" || settings.DNSCredentialFile != "dropin.key" || settings.Port != "9090" || settings.Address != "::1" || !settings.Daemonize || settings.PIDFile {
		t.Fatalf("startup settings = %+v", settings)
	}
	if info, err := os.Stat(filepath.Join(dropinDir, "10.yml")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("early read changed drop-in mode: info=%v err=%v", info, err)
	}
}

func TestLoadStartupSettingsReadsOnlyCanonicalPID(t *testing.T) {
	for _, test := range []struct {
		name     string
		contents string
		want     bool
	}{
		{name: "canonical key", contents: "server:\n  pid_file: false\n", want: false},
		{name: "unknown alias is ignored", contents: "server:\n  pid: false\n", want: true},
		{name: "canonical key alone wins", contents: "server:\n  pid_file: true\n", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "server.yml")
			if err := os.WriteFile(configPath, []byte(test.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			settings := LoadStartupSettings(configPath)
			if settings.PIDFile != test.want {
				t.Fatalf("startup PID setting = %t, want %t", settings.PIDFile, test.want)
			}
		})
	}
}

func TestLoadStartupSettingsUsesSafeDefaults(t *testing.T) {
	settings := LoadStartupSettings(filepath.Join(t.TempDir(), "server.yml"))
	if settings.LogDir != "" || settings.AuditFile != "audit.log" || settings.Port != "" || settings.Address != "[::]" || settings.Daemonize || !settings.PIDFile {
		t.Fatalf("startup defaults = %+v", settings)
	}
}

func TestLoadStartupSettingsUsesSharedBooleanParsingPerKey(t *testing.T) {
	t.Run("extended truthy and falsy values", func(t *testing.T) {
		configPath := filepath.Join(t.TempDir(), "server.yml")
		contents := "server:\n  port: '8080'\n  address: '127.0.0.1'\n  daemonize: yep\n  pid_file: nope\n"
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
		if err := os.WriteFile(configPath, []byte("server:\n  port: '8080'\n  address: '127.0.0.1'\n  daemonize: true\n  pid_file: false\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dropinDir, "10-startup.yml"), []byte("server:\n  port: '9090'\n  address: '::1'\n  daemonize: invalid\n  pid_file: invalid\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		settings := LoadStartupSettings(configPath)
		if settings.Port != "9090" || settings.Address != "::1" || settings.Daemonize || !settings.PIDFile {
			t.Fatalf("startup settings = %+v, want per-key boolean defaults and drop-in bind fields", settings)
		}
	})
}
