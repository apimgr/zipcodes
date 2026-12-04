package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFileDuplicateScalarConfigValueUsesDefault(t *testing.T) {
	tests := []struct {
		name       string
		writeFiles func(*testing.T, string)
		wantRadius float64
		wantFQDN   string
		wantFile   string
	}{
		{
			name: "server file",
			writeFiles: func(t *testing.T, directory string) {
				t.Helper()
				writeConfigTestFile(t, filepath.Join(directory, "server.yml"), "server:\n  fqdn: server.example.test\n  max_radius_miles: 10\n  max_radius_miles: 20\n")
			},
			wantRadius: DefaultConfig().Server.MaxRadiusMiles,
			wantFQDN:   "server.example.test",
			wantFile:   "server.yml:4: server.max_radius_miles",
		},
		{
			name: "drop-in file",
			writeFiles: func(t *testing.T, directory string) {
				t.Helper()
				dropins := filepath.Join(directory, "server.d")
				if err := os.Mkdir(dropins, 0o700); err != nil {
					t.Fatal(err)
				}
				writeConfigTestFile(t, filepath.Join(directory, "server.yml"), "server:\n  fqdn: server.example.test\n  max_radius_miles: 15\n")
				writeConfigTestFile(t, filepath.Join(dropins, "security.yml"), "server:\n  max_radius_miles: 10\n  max_radius_miles: 20\n")
			},
			wantRadius: DefaultConfig().Server.MaxRadiusMiles,
			wantFQDN:   "server.example.test",
			wantFile:   "security.yml:3: server.max_radius_miles",
		},
		{
			name: "later valid drop-in overrides invalid duplicate",
			writeFiles: func(t *testing.T, directory string) {
				t.Helper()
				writeConfigTestFile(t, filepath.Join(directory, "server.yml"), "server:\n  port: '8080'\n")
				dropins := filepath.Join(directory, "server.d")
				if err := os.Mkdir(dropins, 0o700); err != nil {
					t.Fatal(err)
				}
				writeConfigTestFile(t, filepath.Join(dropins, "10-invalid.yml"), "server:\n  max_radius_miles: 10\n  max_radius_miles: 20\n")
				writeConfigTestFile(t, filepath.Join(dropins, "20-valid.yml"), "server:\n  max_radius_miles: 40\n")
			},
			wantRadius: 40,
			wantFQDN:   "",
			wantFile:   "10-invalid.yml:3: server.max_radius_miles",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			test.writeFiles(t, directory)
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

			cfg, err := LoadFile(filepath.Join(directory, "server.yml"))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.MaxRadiusMiles != test.wantRadius {
				t.Fatalf("duplicate value = %v, want %v", cfg.Server.MaxRadiusMiles, test.wantRadius)
			}
			if cfg.Server.FQDN != test.wantFQDN {
				t.Fatalf("valid sibling FQDN = %q, want %q", cfg.Server.FQDN, test.wantFQDN)
			}
			if got := strings.Count(output.String(), test.wantFile); got != 1 {
				t.Fatalf("duplicate warning count for %q = %d, want 1: %s", test.wantFile, got, output.String())
			}
			if got := strings.Count(output.String(), "server.max_radius_miles"); got != 1 {
				t.Fatalf("all warnings for the invalid duplicate = %d, want 1: %s", got, output.String())
			}
		})
	}
}

func TestLoadFileNullValueWarningsAreLimitedToConfiguredKeys(t *testing.T) {
	for _, test := range []struct {
		name       string
		contents   string
		wantWarn   bool
		wantOrigin string
	}{
		{
			name:     "unset defaults remain quiet",
			contents: "server:\n  port: '8080'\n",
		},
		{
			name:       "explicit null resets with provenance",
			contents:   "server:\n  port: '8080'\n  branding:\n    content:\n      header:\n        body: null\n",
			wantWarn:   true,
			wantOrigin: "server.yml:6: server.branding.content.header.body",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			serverPath := filepath.Join(directory, "server.yml")
			writeConfigTestFile(t, serverPath, test.contents)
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
			warning := output.String()
			containsNullWarning := strings.Contains(warning, "server.branding.content.header.body")
			if containsNullWarning != test.wantWarn {
				t.Fatalf("explicit-null warning=%t, want %t: %s", containsNullWarning, test.wantWarn, warning)
			}
			if test.wantWarn && !strings.Contains(warning, test.wantOrigin) {
				t.Fatalf("explicit-null warning lacks source %q: %s", test.wantOrigin, warning)
			}
		})
	}
}

func writeConfigTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
