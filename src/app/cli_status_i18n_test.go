package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerStatusOutputUsesSelectedLanguage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/autodiscover":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"api":{"current_version":"v1"}}}`))
		case "/api/v1/server/healthz":
			_, _ = w.Write([]byte(`{"status":"healthy","features":{"i2p":{"state":"disabled","status":"disabled","provider":"none"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	port := strings.TrimPrefix(server.Listener.Addr().String(), "127.0.0.1:")

	output := captureStdout(t, func() {
		if code := checkServerStatus(port, "es"); code != 0 {
			t.Fatalf("checkServerStatus returned %d", code)
		}
	})
	for _, expected := range []string{"Estado: Saludable", "Servidor: En ejecución", "Sitio I2P: Desactivado"} {
		if !strings.Contains(output, expected) {
			t.Errorf("Spanish status output is missing %q: %q", expected, output)
		}
	}
}
