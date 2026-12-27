package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

var (
	trackingScriptTagPattern = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
	trackingScriptSrcPattern = regexp.MustCompile(`(?i)(?:^|\s)src\s*=`)
)

func trackingRequest(t *testing.T, server *Server, target, host string, consent bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if host != "" {
		request.Host = host
	}
	if consent {
		request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Analytics: true})})
	}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	return response
}

func TestAnalyticsTrackingRequiresConsentAndUsesSameOriginScript(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Tracking = config.AnalyticsTrackingConfig{Type: "matomo", ID: "1", URL: "https://analytics.example.test"}
	})
	withoutConsent := trackingRequest(t, server, "https://zipcodes.example.test/server/about", "", false)
	if strings.Contains(withoutConsent.Body.String(), "analytics.example.test") || strings.Contains(withoutConsent.Body.String(), "/server/tracking.js") {
		t.Fatal("tracking tags were rendered without analytics consent")
	}
	if strings.Contains(withoutConsent.Header().Get("Content-Security-Policy"), "analytics.example.test") {
		t.Fatal("tracking host was added to CSP without analytics consent")
	}
	missingScript := trackingRequest(t, server, "https://zipcodes.example.test/server/tracking.js", "", false)
	if missingScript.Code != http.StatusNotFound {
		t.Fatalf("script without consent status = %d, want 404", missingScript.Code)
	}

	withConsent := trackingRequest(t, server, "https://zipcodes.example.test/server/about", "", true)
	markup := withConsent.Body.String()
	if !strings.Contains(markup, `src="/server/tracking.js"`) || strings.Contains(markup, "_paq.push") {
		t.Fatal("page did not use an external same-origin tracking script")
	}
	policy := withConsent.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"script-src", "connect-src"} {
		if !strings.Contains(policy, directive+" ") || !strings.Contains(policy, "https://analytics.example.test") {
			t.Errorf("CSP directive %s does not allow configured tracker: %s", directive, policy)
		}
	}
	if strings.Contains(policy, "script-src 'self' 'unsafe-inline'") {
		t.Fatal("tracking weakened script-src with unsafe-inline")
	}

	script := trackingRequest(t, server, "https://zipcodes.example.test/server/tracking.js", "", true)
	if script.Code != http.StatusOK || script.Header().Get("Content-Type") != "application/javascript; charset=utf-8" || script.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(script.Body.String(), "analytics.example.test/matomo.php") {
		t.Fatalf("tracking script response = status %d headers %#v body %q", script.Code, script.Header(), script.Body.String())
	}
}

func TestAnalyticsTrackerBuildsProviderTagsAndCSPSources(t *testing.T) {
	tests := []struct {
		name               string
		config             config.AnalyticsTrackingConfig
		body               bool
		wantScriptSources  []string
		wantConnectSources []string
		wantImageSources   []string
	}{
		{
			name:               "Google Analytics 4",
			config:             config.AnalyticsTrackingConfig{Type: "google", ID: "G-ABC123"},
			body:               true,
			wantScriptSources:  []string{"https://www.googletagmanager.com"},
			wantConnectSources: []string{"https://www.google-analytics.com"},
		},
		{
			name:               "Universal Analytics",
			config:             config.AnalyticsTrackingConfig{Type: "google", ID: "UA-123-4"},
			body:               true,
			wantScriptSources:  []string{"https://www.google-analytics.com"},
			wantConnectSources: []string{"https://www.google-analytics.com"},
		},
		{
			name:               "Matomo",
			config:             config.AnalyticsTrackingConfig{Type: "matomo", ID: "1", URL: "https://analytics.example.test"},
			body:               true,
			wantScriptSources:  []string{"https://analytics.example.test"},
			wantConnectSources: []string{"https://analytics.example.test"},
		},
		{
			name:               "Piwik",
			config:             config.AnalyticsTrackingConfig{Type: "piwik", ID: "1", URL: "https://piwik.example.test"},
			body:               true,
			wantScriptSources:  []string{"https://piwik.example.test"},
			wantConnectSources: []string{"https://piwik.example.test"},
		},
		{
			name:               "OWA",
			config:             config.AnalyticsTrackingConfig{Type: "owa", ID: "site", URL: "https://owa.example.test"},
			body:               true,
			wantScriptSources:  []string{"https://owa.example.test"},
			wantConnectSources: []string{"https://owa.example.test"},
		},
		{
			name:               "Fathom cloud",
			config:             config.AnalyticsTrackingConfig{Type: "fathom", ID: "ABCDEFGH"},
			wantScriptSources:  []string{"https://cdn.usefathom.com"},
			wantConnectSources: []string{"https://cdn.usefathom.com"},
		},
		{
			name:               "Fathom self-hosted",
			config:             config.AnalyticsTrackingConfig{Type: "fathom", ID: "ABCDEFGH", URL: "https://fathom.example.test"},
			wantScriptSources:  []string{"https://fathom.example.test"},
			wantConnectSources: []string{"https://fathom.example.test"},
		},
		{
			name:               "Plausible cloud",
			config:             config.AnalyticsTrackingConfig{Type: "plausible", ID: "example.test"},
			wantScriptSources:  []string{"https://plausible.io"},
			wantConnectSources: []string{"https://plausible.io"},
		},
		{
			name:               "Plausible self-hosted",
			config:             config.AnalyticsTrackingConfig{Type: "plausible", ID: "example.test", URL: "https://plausible.example.test"},
			wantScriptSources:  []string{"https://plausible.example.test"},
			wantConnectSources: []string{"https://plausible.example.test"},
		},
		{
			name:               "Umami",
			config:             config.AnalyticsTrackingConfig{Type: "umami", ID: "123e4567-e89b-42d3-a456-426614174000", URL: "https://umami.example.test"},
			wantScriptSources:  []string{"https://umami.example.test"},
			wantConnectSources: []string{"https://umami.example.test"},
		},
		{
			name:               "Simple Analytics",
			config:             config.AnalyticsTrackingConfig{Type: "simple"},
			wantScriptSources:  []string{"https://scripts.simpleanalyticscdn.com"},
			wantConnectSources: []string{"https://scripts.simpleanalyticscdn.com"},
			wantImageSources:   []string{"https://queue.simpleanalyticscdn.com"},
		},
		{
			name:               "Cloudflare",
			config:             config.AnalyticsTrackingConfig{Type: "cloudflare", ID: "beacon"},
			wantScriptSources:  []string{"https://static.cloudflareinsights.com"},
			wantConnectSources: []string{"https://cloudflareinsights.com"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tracker, ok := analyticsTrackerFor(test.config, "/server/tracking.js")
			if !ok || tracker.tags == "" {
				t.Fatal("configured tracker did not produce script tags")
			}
			if (tracker.body != "") != test.body {
				t.Fatalf("same-origin script body presence = %t, want %t", tracker.body != "", test.body)
			}
			if !reflect.DeepEqual(tracker.scriptSources, test.wantScriptSources) {
				t.Fatalf("script CSP sources = %v, want %v", tracker.scriptSources, test.wantScriptSources)
			}
			if !reflect.DeepEqual(tracker.connectSources, test.wantConnectSources) {
				t.Fatalf("connect CSP sources = %v, want %v", tracker.connectSources, test.wantConnectSources)
			}
			if !reflect.DeepEqual(tracker.imageSources, test.wantImageSources) {
				t.Fatalf("image CSP sources = %v, want %v", tracker.imageSources, test.wantImageSources)
			}
			tags := trackingScriptTagPattern.FindAllStringSubmatch(string(tracker.tags), -1)
			if len(tags) == 0 {
				t.Fatalf("tracker emitted no script elements: %s", tracker.tags)
			}
			for _, tag := range tags {
				if !trackingScriptSrcPattern.MatchString(tag[1]) || strings.TrimSpace(tag[2]) != "" {
					t.Fatalf("tracker emitted inline or source-less JavaScript: %s", tag[0])
				}
			}
			if test.body != strings.Contains(string(tracker.tags), `src="/server/tracking.js"`) {
				t.Fatalf("same-origin script tag presence does not match body: %s", tracker.tags)
			}
		})
	}
}

func TestAnalyticsProviderHTMLAndCSPMatrix(t *testing.T) {
	tests := []struct {
		name             string
		config           config.AnalyticsTrackingConfig
		scriptSource     string
		connectSource    string
		imageSource      string
		pageScriptMarker string
		localBodyMarker  string
	}{
		{
			name:             "Google Analytics 4",
			config:           config.AnalyticsTrackingConfig{Type: "google", ID: "G-ABC123"},
			scriptSource:     "https://www.googletagmanager.com",
			connectSource:    "https://www.google-analytics.com",
			pageScriptMarker: "https://www.googletagmanager.com/gtag/js?id=G-ABC123",
			localBodyMarker:  "gtag('config',\"G-ABC123\")",
		},
		{
			name:             "Universal Analytics",
			config:           config.AnalyticsTrackingConfig{Type: "google", ID: "UA-123-4"},
			scriptSource:     "https://www.google-analytics.com",
			connectSource:    "https://www.google-analytics.com",
			pageScriptMarker: "https://www.google-analytics.com/analytics.js",
			localBodyMarker:  "ga('create',\"UA-123-4\"",
		},
		{
			name:             "Matomo",
			config:           config.AnalyticsTrackingConfig{Type: "matomo", ID: "1", URL: "https://analytics.example.test"},
			scriptSource:     "https://analytics.example.test",
			connectSource:    "https://analytics.example.test",
			pageScriptMarker: `src="/server/tracking.js"`,
			localBodyMarker:  "https://analytics.example.test/matomo.js",
		},
		{
			name:             "Piwik",
			config:           config.AnalyticsTrackingConfig{Type: "piwik", ID: "2", URL: "https://piwik.example.test"},
			scriptSource:     "https://piwik.example.test",
			connectSource:    "https://piwik.example.test",
			pageScriptMarker: `src="/server/tracking.js"`,
			localBodyMarker:  "https://piwik.example.test/matomo.js",
		},
		{
			name:             "Open Web Analytics",
			config:           config.AnalyticsTrackingConfig{Type: "owa", ID: "site", URL: "https://owa.example.test"},
			scriptSource:     "https://owa.example.test",
			connectSource:    "https://owa.example.test",
			pageScriptMarker: `src="/server/tracking.js"`,
			localBodyMarker:  "owa_baseUrl+'modules/base/js/owa.tracker-combined-min.js'",
		},
		{
			name:             "Fathom cloud",
			config:           config.AnalyticsTrackingConfig{Type: "fathom", ID: "ABCDEFGH"},
			scriptSource:     "https://cdn.usefathom.com",
			connectSource:    "https://cdn.usefathom.com",
			pageScriptMarker: "https://cdn.usefathom.com/script.js",
		},
		{
			name:             "Fathom self-hosted",
			config:           config.AnalyticsTrackingConfig{Type: "fathom", ID: "ABCDEFGH", URL: "https://fathom.example.test"},
			scriptSource:     "https://fathom.example.test",
			connectSource:    "https://fathom.example.test",
			pageScriptMarker: "https://fathom.example.test/tracker.js",
		},
		{
			name:             "Plausible cloud",
			config:           config.AnalyticsTrackingConfig{Type: "plausible", ID: "example.test"},
			scriptSource:     "https://plausible.io",
			connectSource:    "https://plausible.io",
			pageScriptMarker: "https://plausible.io/js/script.js",
		},
		{
			name:             "Plausible self-hosted",
			config:           config.AnalyticsTrackingConfig{Type: "plausible", ID: "example.test", URL: "https://plausible.example.test"},
			scriptSource:     "https://plausible.example.test",
			connectSource:    "https://plausible.example.test",
			pageScriptMarker: "https://plausible.example.test/js/script.js",
		},
		{
			name:             "Umami",
			config:           config.AnalyticsTrackingConfig{Type: "umami", ID: "123e4567-e89b-42d3-a456-426614174000", URL: "https://umami.example.test"},
			scriptSource:     "https://umami.example.test",
			connectSource:    "https://umami.example.test",
			pageScriptMarker: "https://umami.example.test/script.js",
		},
		{
			name:             "Simple Analytics",
			config:           config.AnalyticsTrackingConfig{Type: "simple"},
			scriptSource:     "https://scripts.simpleanalyticscdn.com",
			connectSource:    "https://scripts.simpleanalyticscdn.com",
			imageSource:      "https://queue.simpleanalyticscdn.com",
			pageScriptMarker: "https://scripts.simpleanalyticscdn.com/latest.js",
		},
		{
			name:             "Cloudflare",
			config:           config.AnalyticsTrackingConfig{Type: "cloudflare", ID: "beacon"},
			scriptSource:     "https://static.cloudflareinsights.com",
			connectSource:    "https://cloudflareinsights.com",
			pageScriptMarker: "https://static.cloudflareinsights.com/beacon.min.js",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
				cfg.Server.Tracking = test.config
			})
			pageURL := "https://zipcodes.example.test/server/about"
			withConsent := trackingRequest(t, server, pageURL, "", true)
			markup := withConsent.Body.String()
			policy := withConsent.Header().Get("Content-Security-Policy")
			if withConsent.Code != http.StatusOK || !strings.Contains(markup, test.pageScriptMarker) {
				t.Fatalf("consented page status=%d marker=%q body=%s", withConsent.Code, test.pageScriptMarker, markup)
			}
			for _, source := range []struct{ directive, value string }{
				{"script-src", test.scriptSource},
				{"connect-src", test.connectSource},
				{"img-src", test.imageSource},
			} {
				if source.value != "" && !cspDirectiveContains(policy, source.directive, source.value) {
					t.Errorf("consented CSP %s omits %s: %s", source.directive, source.value, policy)
				}
			}
			if cspDirectiveContains(policy, "script-src", "'unsafe-inline'") {
				t.Fatalf("tracking weakened script-src: %s", policy)
			}

			script := trackingRequest(t, server, "https://zipcodes.example.test/server/tracking.js", "", true)
			if test.localBodyMarker == "" {
				if script.Code != http.StatusNotFound {
					t.Fatalf("provider without local script body returned %d, want 404", script.Code)
				}
			} else if script.Code != http.StatusOK || !strings.Contains(script.Body.String(), test.localBodyMarker) {
				t.Fatalf("local provider script status=%d body=%s", script.Code, script.Body.String())
			}

			withoutConsent := trackingRequest(t, server, pageURL, "", false)
			withoutPolicy := withoutConsent.Header().Get("Content-Security-Policy")
			for _, source := range []struct{ directive, value string }{
				{"script-src", test.scriptSource},
				{"connect-src", test.connectSource},
				{"img-src", test.imageSource},
			} {
				if source.value != "" && cspDirectiveContains(withoutPolicy, source.directive, source.value) {
					t.Errorf("unconsented CSP %s includes %s: %s", source.directive, source.value, withoutPolicy)
				}
			}
			if strings.Contains(withoutConsent.Body.String(), test.pageScriptMarker) || strings.Contains(withoutConsent.Body.String(), `src="/server/tracking.js"`) {
				t.Fatalf("provider markup rendered without consent: %s", withoutConsent.Body.String())
			}
		})
	}
}

func cspDirectiveContains(policy, directive, source string) bool {
	for _, part := range strings.Split(policy, ";") {
		fields := strings.Fields(part)
		if len(fields) == 0 || fields[0] != directive {
			continue
		}
		for _, value := range fields[1:] {
			if value == source {
				return true
			}
		}
	}
	return false
}

func TestSimpleAnalyticsNoscriptFollowsToastAndDialogsAndSkipsOverlay(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Tracking = config.AnalyticsTrackingConfig{Type: "simple"}
	})
	server.SetTorState(true, "healthy", "service.onion")
	response := trackingRequest(t, server, "https://zipcodes.example.test/server/about", "", true)
	markup := response.Body.String()
	toast := strings.Index(markup, `id="toast-container"`)
	noscript := strings.Index(markup, "queue.simpleanalyticscdn.com/noscript.gif")
	appScript := strings.Index(markup, "/static/js/app.js")
	if toast < 0 || noscript < toast || appScript < noscript {
		t.Fatalf("Simple Analytics noscript order is invalid: toast=%d pixel=%d app-script=%d", toast, noscript, appScript)
	}
	if strings.Contains(markup, "<script") && strings.Contains(markup, "window.dataLayer") {
		t.Fatal("Simple Analytics generated an inline script body")
	}

	overlay := trackingRequest(t, server, "http://service.onion/server/about", "", true)
	if strings.Contains(overlay.Body.String(), "simpleanalyticscdn.com") {
		t.Fatal("Simple Analytics tags were rendered on an overlay host")
	}
	blockedScript := trackingRequest(t, server, "http://service.onion/server/tracking.js", "", true)
	if blockedScript.Code != http.StatusNotFound {
		t.Fatalf("overlay script status = %d, want 404", blockedScript.Code)
	}
}

func TestPrivacyAPIReportsConfiguredAnalyticsProvider(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Tracking = config.AnalyticsTrackingConfig{Type: "plausible", ID: "example.test"}
	})
	response := trackingRequest(t, server, "https://zipcodes.example.test/api/v1/server/privacy", "", false)
	var payload struct {
		Data struct {
			Tracking struct {
				Enabled  bool   `json:"enabled"`
				Type     string `json:"type"`
				TypeName string `json:"type_name"`
			} `json:"tracking"`
		} `json:"data"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &payload) != nil || !payload.Data.Tracking.Enabled || payload.Data.Tracking.Type != "plausible" || payload.Data.Tracking.TypeName != "Plausible" {
		t.Fatalf("privacy tracking summary = status %d body %s", response.Code, response.Body.String())
	}
}
