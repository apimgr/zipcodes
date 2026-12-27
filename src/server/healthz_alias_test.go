package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestRootHealthAliasDisabledByDefault(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Healthz.Root.Enabled = false
	})

	rootResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(rootResponse, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rootResponse.Code != http.StatusNotFound {
		t.Fatalf("disabled root health alias status = %d, want %d", rootResponse.Code, http.StatusNotFound)
	}
	if location := rootResponse.Header().Get("Location"); location != "" {
		t.Fatalf("disabled root health alias redirected to %q", location)
	}

	canonicalResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(canonicalResponse, httptest.NewRequest(http.MethodGet, "/server/healthz", nil))
	if canonicalResponse.Code != http.StatusOK {
		t.Fatalf("canonical health route status = %d, want %d", canonicalResponse.Code, http.StatusOK)
	}
}
