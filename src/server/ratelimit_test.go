package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestHealthRateLimitUsesOnlyHealthEndpoints(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{path: "/server/healthz", want: true},
		{path: "/healthz", want: true},
		{path: "/api/healthz", want: true},
		{path: "/api/v1/server/healthz", want: true},
		{path: "/api/v1/server/healthz.txt", want: true},
		{path: "/status"},
		{path: "/server/status"},
		{path: "/server/tor/status"},
		{path: "/server/health"},
		{path: "/api/v1/server/tor/status"},
	}

	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			if got := isHealthPath(test.path); got != test.want {
				t.Fatalf("isHealthPath(%q) = %t, want %t", test.path, got, test.want)
			}
		})
	}
}

func TestStrictRateLimitAllowsTrustedAllowlistedRequests(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Strict = config.RateLimitRule{Requests: 1, Window: 900}
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", nil)
	request.RemoteAddr = "192.0.2.55:1234"
	if !server.enforceStrictRateLimitWithIdentity(httptest.NewRecorder(), request, "ip:192.0.2.55") {
		t.Fatal("first strict-rate-limit attempt was rejected")
	}
	if server.enforceStrictRateLimitWithIdentity(httptest.NewRecorder(), request, "ip:192.0.2.55") {
		t.Fatal("second strict-rate-limit attempt was not rejected")
	}

	allowlisted := request.WithContext(context.WithValue(request.Context(), allowlistedContextKey{}, true))
	if !server.enforceStrictRateLimitWithIdentity(httptest.NewRecorder(), allowlisted, "ip:192.0.2.55") {
		t.Fatal("trusted allowlisted request was rejected by the strict rate limiter")
	}
}
