package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestPathSecurityRejectsDecodedAndEncodedTraversal(t *testing.T) {
	server, _ := newTestServer(t)
	tests := []struct {
		name string
		path string
	}{
		{name: "decoded traversal", path: "/static/../server/about"},
		{name: "encoded traversal", path: "/api/v1/files/..%2F..%2Fetc/passwd"},
		{name: "encoded dot segment", path: "/server/%2e/about"},
		{name: "dot run", path: "/server/admin/....//secret"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", "application/json")
			request.Header.Set("Accept-Language", "es")
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body=%s", response.Code, http.StatusBadRequest, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), `"error": "BAD_REQUEST"`) || strings.Contains(response.Body.String(), `"request_id"`) {
				t.Fatalf("response is not a canonical localized error: %s", response.Body.String())
			}
			if !validRequestUUID(response.Header().Get("X-Request-ID")) || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("missing request or cache error headers: %#v", response.Header())
			}
		})
	}
}

func TestRequestPathSecurityCollapsesSlashesBeforeRedirect(t *testing.T) {
	server, _ := newTestServer(t)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api///v1//zipcodes/stats", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "total") {
		t.Fatalf("normalized API path = %d %s", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api///v1//", nil))
	if response.Code != http.StatusMovedPermanently || response.Header().Get("Location") != "/api/v1" {
		t.Fatalf("normalized trailing slash = %d %q", response.Code, response.Header().Get("Location"))
	}
}
