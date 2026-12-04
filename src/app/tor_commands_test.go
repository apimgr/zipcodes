package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
)

func TestTorDiskStatusUsesOnDiskHostname(t *testing.T) {
	dataDir := t.TempDir()
	address := strings.Repeat("a", 56) + ".onion"
	hostnamePath := filepath.Join(dataDir, "tor", "site", "hostname")
	if err := os.MkdirAll(filepath.Dir(hostnamePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostnamePath, []byte(address+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := torDiskStatus("status", config.DefaultConfig().Server.Tor, t.TempDir(), dataDir); err != nil {
			t.Error(err)
		}
	})
	var status map[string]any
	if err := json.Unmarshal([]byte(output), &status); err != nil {
		t.Fatal(err)
	}
	if status["running"] != false || status["onion_address"] != address {
		t.Fatalf("disk Tor status = %v", status)
	}
}

func TestTorDiskValidateReportsMissingTorrc(t *testing.T) {
	output := captureStdout(t, func() {
		if err := torDiskStatus("validate", config.DefaultConfig().Server.Tor, t.TempDir(), t.TempDir()); err != nil {
			t.Error(err)
		}
	})
	var result struct {
		Valid  bool                `json:"valid"`
		Errors []map[string]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if result.Valid || len(result.Errors) != 1 || result.Errors[0]["field"] != "torrc" {
		t.Fatalf("disk Tor validation = %+v", result)
	}
}

func TestTorDiskValidationUsesSelectedLanguage(t *testing.T) {
	output := captureStdout(t, func() {
		if err := torDiskStatus("validate", config.DefaultConfig().Server.Tor, t.TempDir(), t.TempDir(), "es"); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(output, "El archivo de configuración de Tor no está presente.") {
		t.Fatalf("Spanish Tor validation output = %s", output)
	}
}

func TestTorCommandErrorsUseSelectedLanguage(t *testing.T) {
	if _, _, _, err := torMaintenanceRequest("unknown", nil, "es"); err == nil || !strings.Contains(err.Error(), "Operación de Tor desconocida") {
		t.Fatalf("Spanish unknown Tor operation error = %v", err)
	}
	if _, _, _, err := torMaintenanceRequest("status", []string{"extra"}, "es"); err == nil || err.Error() != i18n.T("es", "cli.tor_invalid_arguments", nil) {
		t.Fatalf("Spanish invalid Tor arguments error = %v", err)
	}
}

func TestTorMaintenanceRequestMapsVanityOperations(t *testing.T) {
	path, method, body, err := torMaintenanceRequest("vanity", []string{"start", "--prefix", "a", "--workers", "2"})
	if err != nil || path != "/server/tor/vanity/start" || method != "POST" {
		t.Fatalf("vanity start request = %s %s %s, %v", method, path, body, err)
	}
	var start map[string]any
	if err := json.Unmarshal(body, &start); err != nil || start["prefix"] != "a" || start["workers"] != float64(2) {
		t.Fatalf("vanity start body = %s, %v", body, err)
	}
	path, method, body, err = torMaintenanceRequest("vanity", []string{"stop"})
	if err != nil || path != "/server/tor/vanity/stop" || method != "POST" || string(body) != "{}" {
		t.Fatalf("vanity stop request = %s %s %s, %v", method, path, body, err)
	}
}

func TestTorMaintenanceRequestMapsReadAndImportOperations(t *testing.T) {
	for _, test := range []struct {
		operation string
		args      []string
		path      string
		method    string
	}{
		{"status", nil, "/server/tor/status", http.MethodGet},
		{"validate", nil, "/server/tor/validate", http.MethodPost},
		{"restart", nil, "/server/tor/restart", http.MethodPost},
		{"import-keys", []string{"/tmp/tor-keys", "--yes"}, "/server/tor/import-keys", http.MethodPost},
		{"vanity-apply", []string{"abc", "--yes"}, "/server/tor/vanity/apply", http.MethodPost},
	} {
		path, method, _, err := torMaintenanceRequest(test.operation, test.args)
		if err != nil || path != test.path || method != test.method {
			t.Errorf("torMaintenanceRequest(%q, %v) = %s %s, %v", test.operation, test.args, method, path, err)
		}
	}
	for _, test := range []struct {
		operation string
		args      []string
	}{
		{"status", []string{"extra"}},
		{"validate", []string{"extra"}},
		{"restart", []string{"extra"}},
		{"import-keys", []string{"relative/path", "--yes"}},
		{"vanity", []string{"stop", "extra"}},
		{"vanity", []string{"start", "--workers", "invalid"}},
	} {
		if _, _, _, err := torMaintenanceRequest(test.operation, test.args); err == nil {
			t.Errorf("torMaintenanceRequest(%q, %v) unexpectedly succeeded", test.operation, test.args)
		}
	}
}

func TestTorMaintenanceRequestRequiresConfirmationForMutation(t *testing.T) {
	path, method, body, err := torMaintenanceRequest("regenerate", []string{"--yes"})
	if err != nil || path != "/server/tor/regenerate" || method != "POST" || string(body) != `{"confirm":true}` {
		t.Fatalf("confirmed regeneration request = %s %s %s, %v", method, path, body, err)
	}
}

func TestTorConfirmationUsesSelectedLanguage(t *testing.T) {
	previous := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteString("n\n"); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	os.Stdin = reader
	t.Cleanup(func() { os.Stdin = previous; _ = reader.Close() })
	var confirmed bool
	output := captureStdout(t, func() {
		confirmed, err = confirmTorOperation("cli.tor_action_regenerate", nil, "es")
	})
	if err != nil || confirmed || !strings.Contains(output, "Regenerar la dirección onion de Tor") || !strings.Contains(output, "¿Continuar?") {
		t.Fatalf("Spanish Tor confirmation = %t, %v, %q", confirmed, err, output)
	}
}

func TestTorControlRequestTimeoutAllowsManagedRestart(t *testing.T) {
	cfg := config.DefaultConfig().Server.Tor
	longTimeout := time.Duration(cfg.StartupTimeout+cfg.BootstrapTimeout+30) * time.Second
	for _, endpoint := range []string{"/server/tor/restart", "/server/tor/regenerate", "/server/tor/vanity/apply", "/server/tor/import-keys"} {
		if got := torControlRequestTimeout(endpoint, cfg); got != longTimeout {
			t.Errorf("torControlRequestTimeout(%q) = %s, want %s", endpoint, got, longTimeout)
		}
	}
	for _, endpoint := range []string{"/server/tor/status", "/server/tor/validate", "/server/tor/vanity/start", "/server/tor/vanity/stop"} {
		if got := torControlRequestTimeout(endpoint, cfg); got != 5*time.Second {
			t.Errorf("torControlRequestTimeout(%q) = %s, want 5s", endpoint, got)
		}
	}
}

func TestTorMaintenanceStatusUsesLoopbackControlEndpoint(t *testing.T) {
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/server/tor/status" {
			t.Errorf("Tor status request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Accept-Language"); got != "es" {
			t.Errorf("Tor status Accept-Language = %q, want es", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"running":true,"version":"0.4.8.1","bootstrap_percent":100,"circuit_established":true}}`))
	}))
	defer control.Close()
	address := strings.TrimPrefix(control.URL, "http://")
	output := captureStdout(t, func() {
		if err := handleTorMaintenance([]string{"status"}, t.TempDir(), t.TempDir(), address, "es"); err != nil {
			t.Error(err)
		}
	})
	var status map[string]any
	if err := json.Unmarshal([]byte(output), &status); err != nil {
		t.Fatal(err)
	}
	if status["running"] != true || status["version"] != "0.4.8.1" {
		t.Fatalf("server Tor status = %v", status)
	}
}

func TestTorControlDecodeFailureUsesSelectedLanguage(t *testing.T) {
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`not-json`))
	}))
	defer control.Close()
	address := strings.TrimPrefix(control.URL, "http://")
	err := handleTorMaintenance([]string{"status"}, t.TempDir(), t.TempDir(), address, "es")
	if err == nil || err.Error() != "No se pudo decodificar la respuesta de control de Tor." {
		t.Fatalf("Spanish Tor response decode error = %v", err)
	}
}
