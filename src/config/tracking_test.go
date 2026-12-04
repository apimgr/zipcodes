package config

import "testing"

func TestNormalizeAnalyticsTracking(t *testing.T) {
	tests := []struct {
		name        string
		config      AnalyticsTrackingConfig
		wantType    string
		wantID      string
		wantURL     string
		wantInvalid string
	}{
		{name: "disabled default", config: AnalyticsTrackingConfig{}},
		{name: "none clears unused values", config: AnalyticsTrackingConfig{Type: "none", ID: "unused", URL: "unused"}},
		{name: "Google Analytics 4", config: AnalyticsTrackingConfig{Type: " GOOGLE ", ID: "G-ABC123"}, wantType: "google", wantID: "G-ABC123"},
		{name: "Universal Analytics", config: AnalyticsTrackingConfig{Type: "google", ID: "UA-123-4"}, wantType: "google", wantID: "UA-123-4"},
		{name: "Matomo", config: AnalyticsTrackingConfig{Type: "matomo", ID: "12", URL: "https://analytics.example.test/"}, wantType: "matomo", wantID: "12", wantURL: "https://analytics.example.test"},
		{name: "Piwik", config: AnalyticsTrackingConfig{Type: "piwik", ID: "2", URL: "https://piwik.example.test"}, wantType: "piwik", wantID: "2", wantURL: "https://piwik.example.test"},
		{name: "OWA", config: AnalyticsTrackingConfig{Type: "owa", ID: "site", URL: "https://owa.example.test"}, wantType: "owa", wantID: "site", wantURL: "https://owa.example.test"},
		{name: "Fathom cloud", config: AnalyticsTrackingConfig{Type: "fathom", ID: "ABCDEFGH"}, wantType: "fathom", wantID: "ABCDEFGH"},
		{name: "Plausible cloud", config: AnalyticsTrackingConfig{Type: "plausible", ID: "example.test"}, wantType: "plausible", wantID: "example.test"},
		{name: "Umami", config: AnalyticsTrackingConfig{Type: "umami", ID: "123e4567-e89b-42d3-a456-426614174000", URL: "https://umami.example.test"}, wantType: "umami", wantID: "123e4567-e89b-42d3-a456-426614174000", wantURL: "https://umami.example.test"},
		{name: "Simple Analytics ignores unused values", config: AnalyticsTrackingConfig{Type: "simple", ID: "unused", URL: "unused"}, wantType: "simple"},
		{name: "Cloudflare ignores URL", config: AnalyticsTrackingConfig{Type: "cloudflare", ID: "beacon", URL: "unused"}, wantType: "cloudflare", wantID: "beacon"},
		{name: "unknown type", config: AnalyticsTrackingConfig{Type: "unknown", ID: "x"}, wantInvalid: "type"},
		{name: "invalid Google ID", config: AnalyticsTrackingConfig{Type: "google", ID: "G-x"}, wantInvalid: "id"},
		{name: "Matomo URL required", config: AnalyticsTrackingConfig{Type: "matomo", ID: "1"}, wantInvalid: "url"},
		{name: "OWA ID required", config: AnalyticsTrackingConfig{Type: "owa", URL: "https://owa.example.test"}, wantInvalid: "id"},
		{name: "Fathom URL scheme", config: AnalyticsTrackingConfig{Type: "fathom", ID: "site", URL: "javascript:alert(1)"}, wantInvalid: "url"},
		{name: "Plausible domain", config: AnalyticsTrackingConfig{Type: "plausible", ID: "not a domain"}, wantInvalid: "id"},
		{name: "Umami UUID", config: AnalyticsTrackingConfig{Type: "umami", ID: "not-a-uuid", URL: "https://umami.example.test"}, wantInvalid: "id"},
		{name: "Cloudflare ID required", config: AnalyticsTrackingConfig{Type: "cloudflare"}, wantInvalid: "id"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := test.config
			invalidField := normalizeAnalyticsTracking(&got)
			if invalidField != test.wantInvalid {
				t.Fatalf("invalid field = %q, want %q", invalidField, test.wantInvalid)
			}
			if got.Type != test.wantType || got.ID != test.wantID || got.URL != test.wantURL {
				t.Fatalf("normalized config = %#v", got)
			}
		})
	}
}
