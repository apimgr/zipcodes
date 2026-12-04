package config

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDefaultMaxActiveRequestsUsesCappedCPUFormula(t *testing.T) {
	want := max(32, min(4096, runtime.NumCPU()*64))
	if got := DefaultConfig().Server.Limits.MaxActiveRequests; got != want {
		t.Fatalf("default max_active_requests = %d, want %d", got, want)
	}
}

func TestInvalidMaxActiveRequestsUsesDefaultWithOneSourceWarning(t *testing.T) {
	for _, test := range []struct {
		name  string
		value string
	}{
		{name: "malformed", value: `"many"`},
		{name: "zero", value: "0"},
		{name: "too large", value: "65537"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			serverPath := filepath.Join(directory, "server.yml")
			if err := os.WriteFile(serverPath, []byte("server:\n  limits:\n    max_active_requests: "+test.value+"\n"), 0o600); err != nil {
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

			cfg, err := LoadFile(serverPath)
			if err != nil {
				t.Fatal(err)
			}
			want := DefaultConfig().Server.Limits.MaxActiveRequests
			if cfg.Server.Limits.MaxActiveRequests != want {
				t.Fatalf("max_active_requests = %d, want default %d", cfg.Server.Limits.MaxActiveRequests, want)
			}
			warning := output.String()
			warningCount := 0
			for _, line := range strings.Split(warning, "\n") {
				if strings.HasPrefix(line, "Warning:") && strings.Contains(line, "server.limits.max_active_requests") {
					warningCount++
				}
			}
			if warningCount != 1 {
				t.Fatalf("warning count for max_active_requests = %d, want one: %s", warningCount, warning)
			}
			if !strings.Contains(warning, "server.yml:") || !strings.Contains(warning, "using default") {
				t.Fatalf("warning lacks effective source and fallback: %s", warning)
			}
		})
	}
}

func TestInvalidSliceElementEmitsOneFallbackWarning(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  geoip:\n    deny_countries: [42]\n"), 0o600); err != nil {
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

	cfg, err := LoadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Server.GeoIP.DenyCountries) != 0 {
		t.Fatalf("deny_countries = %v, want invalid element omitted", cfg.Server.GeoIP.DenyCountries)
	}
	warning := output.String()
	if strings.Count(warning, "server.geoip.deny_countries[0]") != 1 {
		t.Fatalf("invalid slice element warning count = %d, want one: %s", strings.Count(warning, "server.geoip.deny_countries[0]"), warning)
	}
}

func TestInvalidSMTPPortWarnsOnceForEachLoad(t *testing.T) {
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "notifications.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  notifications:\n    email:\n      smtp:\n        port: invalid\n"), 0o600); err != nil {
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

	for range 2 {
		values := map[string]any{
			"server": map[string]any{
				"notifications": map[string]any{
					"email": map[string]any{
						"smtp": map[string]any{"port": "invalid"},
					},
				},
			},
		}
		normalizeSMTPPort(values, []string{serverPath})
	}
	if count := strings.Count(output.String(), "Warning: invalid server.notifications.email.smtp.port"); count != 2 {
		t.Fatalf("invalid SMTP port warning count across two loads = %d, want two: %s", count, output.String())
	}
}

func TestInvalidSMTPPortWarnsAgainOnEachReload(t *testing.T) {
	t.Setenv("SMTP_PORT", "587")
	directory := t.TempDir()
	serverPath := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(serverPath, []byte("server:\n  notifications:\n    email:\n      smtp:\n        port: invalid\n"), 0o600); err != nil {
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

	manager := NewConfigReloadManager(serverPath, DefaultConfig(), nil)
	for range 2 {
		if _, err := manager.loadMerged(); err != nil {
			t.Fatal(err)
		}
	}
	if count := strings.Count(output.String(), "Warning: invalid server.notifications.email.smtp.port"); count != 2 {
		t.Fatalf("invalid SMTP port warning count across two reloads = %d, want two: %s", count, output.String())
	}
}
