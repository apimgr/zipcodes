package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestSecFetchSiteRejectsCrossSiteFrontendWrites(t *testing.T) {
	server, _ := newTestServer(t)
	tests := []struct {
		name       string
		path       string
		authorize  string
		site       string
		wantStatus int
	}{
		{name: "frontend cross-site", path: "/server/contact", site: "cross-site", wantStatus: http.StatusForbidden},
		{name: "frontend same-origin", path: "/server/contact", site: "same-origin", wantStatus: http.StatusNoContent},
		{name: "frontend missing header", path: "/server/contact", wantStatus: http.StatusNoContent},
		{name: "frontend bearer", path: "/server/contact", authorize: "Bearer token", site: "cross-site", wantStatus: http.StatusNoContent},
		{name: "API route", path: "/api/v1/server/contact", site: "cross-site", wantStatus: http.StatusNoContent},
		{name: "compatibility route", path: "/mcp", site: "cross-site", wantStatus: http.StatusNoContent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, test.path, nil)
			request.Header.Set("Sec-Fetch-Site", test.site)
			if test.authorize != "" {
				request.Header.Set("Authorization", test.authorize)
			}
			response := httptest.NewRecorder()
			nextCalled := false
			server.secFetchValidationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalled = true
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}
			if nextCalled != (test.wantStatus == http.StatusNoContent) {
				t.Fatalf("next handler called = %t for status %d", nextCalled, response.Code)
			}
		})
	}
}

func TestSecFetchSiteHonorsConfiguredExemptPaths(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.CSRF.ExemptPaths = []string{"/server/contact"}
	})
	request := httptest.NewRequest(http.MethodPost, "/server/contact", nil)
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	response := httptest.NewRecorder()
	server.secFetchValidationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("exempt frontend write status = %d, want %d", response.Code, http.StatusNoContent)
	}
}

func TestSecFetchSiteHonorsValidationSetting(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Headers.SecFetchValidation = false
	})
	request := httptest.NewRequest(http.MethodPost, "/server/contact", nil)
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	response := httptest.NewRecorder()
	server.secFetchValidationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("disabled Sec-Fetch validation status = %d, want %d", response.Code, http.StatusNoContent)
	}
}

func TestSecFetchDestinationRejectsFramesOnlyWhenCSPDisallowsThem(t *testing.T) {
	server, _ := newTestServer(t)
	tests := []struct {
		name        string
		destination string
		policy      string
		wantStatus  int
	}{
		{name: "iframe blocked by enforced policy", destination: "iframe", policy: "default-src 'self'; frame-ancestors 'none'", wantStatus: http.StatusForbidden},
		{name: "frame blocked by enforced policy", destination: "frame", policy: "frame-ancestors 'none'", wantStatus: http.StatusForbidden},
		{name: "iframe allowed by another policy", destination: "iframe", policy: "frame-ancestors 'self'", wantStatus: http.StatusNoContent},
		{name: "iframe allowed without enforced policy", destination: "iframe", wantStatus: http.StatusNoContent},
		{name: "document allowed", destination: "document", policy: "frame-ancestors 'none'", wantStatus: http.StatusNoContent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
			request.Header.Set("Sec-Fetch-Dest", test.destination)
			response := httptest.NewRecorder()
			if test.policy != "" {
				response.Header().Set("Content-Security-Policy", test.policy)
			}
			server.secFetchValidationMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}
		})
	}
}
