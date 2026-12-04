package server

import "testing"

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
