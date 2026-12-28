package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestBrowserReportAcceptsAndSanitizesCSPReports(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/csp", strings.NewReader(`{"csp-report":{"blocked-uri":"https://evil.example/path?token=secret#fragment","violated-directive":"script-src"}}`))
	request.Header.Set("Content-Type", "application/csp-report")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("legacy report response = %d %q", response.Code, response.Body.String())
	}
	var payload = []byte(`{"csp-report":{"blocked-uri":"https://evil.example/path?token=secret#fragment","violated-directive":"script-src"}}`)
	blocked, directive := cspReportFields(payload, "application/csp-report")
	if blocked != "https://evil.example" || directive != "script-src" || strings.Contains(blocked, "path") || strings.Contains(blocked, "secret") || strings.Contains(blocked, "fragment") {
		t.Fatalf("CSP fields = %q, %q", blocked, directive)
	}
	modern := []byte(`[{"type":"csp-violation","body":{"blockedURL":"https://evil.example/modern?token=secret","effectiveDirective":"img-src"}}]`)
	blocked, directive = cspReportFields(modern, "application/reports+json")
	if blocked != "https://evil.example" || directive != "img-src" {
		t.Fatalf("modern CSP fields = %q, %q", blocked, directive)
	}
	credentialedBlockedURL := (&url.URL{
		Scheme:   "https",
		User:     url.UserPassword("user", "pass"),
		Host:     "evil.example:8443",
		Path:     "/path",
		RawQuery: "q=secret",
		Fragment: "fragment",
	}).String()
	for _, test := range []struct {
		value string
		want  string
	}{
		{credentialedBlockedURL, "https://evil.example:8443"},
		{"http://evil.example:80/path", "http://evil.example"},
		{"https://[2606:4700:4700::1111]:8443/path", "https://[2606:4700:4700::1111]:8443"},
		{"data:text/html,private-content", "data:"},
		{"blob:https://example.test/uuid", "blob:"},
		{"inline", "inline"},
		{"eval", "eval"},
		{"javascript:alert(1)", "other"},
		{"file:///etc/passwd", "[redacted]"},
		{"/var/lib/private/server.db", "[redacted]"},
		{"http://127.0.0.1/private", "[redacted]"},
		{"not a directive", ""},
	} {
		isURL := test.value != "not a directive"
		key := "blocked-uri"
		if !isURL {
			key = "violated-directive"
		}
		got := safeReportValue(map[string]any{key: test.value}, key, isURL)
		if got != test.want {
			t.Errorf("safeReportValue(%q, isURL=%t) = %q, want %q", test.value, isURL, got, test.want)
		}
	}
}

func TestBrowserReportRateLimitIdentityIsHMACDerived(t *testing.T) {
	_, db := newTestServer(t)
	clientIP := "198.51.100.42"
	identity := browserReportRateLimitIdentity(clientIP)
	if strings.HasPrefix(identity, "ip:") {
		t.Fatalf("browser report identity uses the visible network identity namespace: %q", identity)
	}
	key, err := db.RateLimitKey(identity, "reports")
	if err != nil {
		t.Fatal(err)
	}
	group, err := db.RateLimitIdentityKey(identity)
	if err != nil {
		t.Fatal(err)
	}
	if key == "" || group == "" || strings.Contains(key, clientIP) || strings.Contains(group, clientIP) {
		t.Fatalf("browser report rate-limit state exposes its IP: key=%q group=%q", key, group)
	}
	sameKey, err := db.RateLimitKey(browserReportRateLimitIdentity(clientIP), "reports")
	if err != nil {
		t.Fatal(err)
	}
	if key != sameKey {
		t.Fatal("browser report rate-limit identity is not stable for the same IP")
	}
}

func TestBrowserReportValidatesNameMediaTypeAndJSON(t *testing.T) {
	server, _ := newTestServer(t)
	for index, test := range []struct {
		name        string
		contentType string
		body        string
		want        int
	}{
		{"unknown", "application/reports+json", `[]`, http.StatusNotFound},
		{"CSP", "application/csp-report", `{"csp-report":{}}`, http.StatusNotFound},
		{"nel", "application/json", `[]`, http.StatusUnsupportedMediaType},
		{"nel", "application/csp-report", `{"csp-report":{}}`, http.StatusUnsupportedMediaType},
		{"csp", "application/reports+json", `[]`, http.StatusNoContent},
		{"csp", "application/reports+json", `[{"type":"csp-violation","body":{}}]`, http.StatusNoContent},
		{"csp", "application/reports+json", `[{"type":"deprecation","body":{}}]`, http.StatusNoContent},
		{"default", "application/reports+json", `not-json`, http.StatusNoContent},
		{"nel", "application/reports+json", `[{"type":"network-error","body":{}}]`, http.StatusNoContent},
		{"deprecation", "application/reports+json", `[{"type":"deprecation","body":{}}]`, http.StatusNoContent},
		{"intervention", "application/reports+json", `[{"type":"intervention","body":{}}]`, http.StatusNoContent},
		{"crash", "application/reports+json", `[{"type":"crash","body":{}}]`, http.StatusNoContent},
		{"error", "application/json", `{"message":"client error"}`, http.StatusNoContent},
		{"error", "application/json", `[]`, http.StatusNoContent},
		{"error", "application/json", `not-json`, http.StatusNoContent},
		{"error", "application/reports+json", `[]`, http.StatusUnsupportedMediaType},
	} {
		t.Run(test.name+"/"+test.contentType, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/"+test.name, strings.NewReader(test.body))
			request.RemoteAddr = fmt.Sprintf("192.0.2.%d:1000", index+1)
			request.Header.Set("Content-Type", test.contentType)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatalf("response = %d %s, want %d", response.Code, response.Body.String(), test.want)
			}
			if response.Code == http.StatusNoContent && response.Body.Len() != 0 {
				t.Fatalf("204 report response body = %q", response.Body.String())
			}
		})
	}
}

func TestBrowserReportsUseConfiguredPerIPMinuteLimit(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Reports.RateLimitPerMinute = 1
		cfg.Web.Reports.RateLimitPerIPBurst = 1
	})
	requestReport := func(remote string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/nel", strings.NewReader(`[]`))
		request.RemoteAddr = remote
		request.Header.Set("Content-Type", "application/reports+json")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		return response
	}
	if response := requestReport("192.0.2.10:1000"); response.Code != http.StatusNoContent {
		t.Fatalf("first report status = %d %s", response.Code, response.Body.String())
	}
	if response := requestReport("192.0.2.10:1001"); response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" || response.Body.Len() != 0 {
		t.Fatalf("second report status = %d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	if response := requestReport("192.0.2.11:1000"); response.Code != http.StatusNoContent {
		t.Fatalf("different IP shared browser-report limit: %d %s", response.Code, response.Body.String())
	}
}

func TestBrowserReportErrorsUseCanonicalJSONEnvelope(t *testing.T) {
	server, _ := newTestServer(t)
	for _, test := range []struct {
		method      string
		path        string
		contentType string
		status      int
		code        string
	}{
		{http.MethodPost, "/api/v1/server/reports/unknown", "application/reports+json", http.StatusNotFound, "NOT_FOUND"},
		{http.MethodPost, "/api/v1/server/reports/nel", "application/json", http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE"},
		{http.MethodGet, "/api/v1/server/reports/nel", "", http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED"},
	} {
		request := httptest.NewRequest(test.method, test.path, nil)
		request.Header.Set("Accept", "application/json")
		if test.contentType != "" {
			request.Header.Set("Content-Type", test.contentType)
		}
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		var envelope map[string]any
		if response.Code != test.status || json.Unmarshal(response.Body.Bytes(), &envelope) != nil {
			t.Fatalf("%s %s response = %d %q", test.method, test.path, response.Code, response.Body.String())
		}
		if envelope["ok"] != false || envelope["error"] != test.code || envelope["message"] == nil {
			t.Fatalf("%s %s error envelope = %#v", test.method, test.path, envelope)
		}
		if _, hasDetails := envelope["details"]; hasDetails {
			t.Fatalf("%s %s error envelope has empty details: %#v", test.method, test.path, envelope)
		}
		if _, hasStatus := envelope["status"]; hasStatus {
			t.Fatalf("%s %s error envelope contains forbidden status field: %#v", test.method, test.path, envelope)
		}
	}
}

func TestBrowserReportsUseSharedBurstLimitAcrossTypesAndCountRejectedAttempts(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Reports.RateLimitPerMinute = 1
		cfg.Web.Reports.RateLimitPerIPBurst = 1
	})
	request := func(path, body, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.20:1000"
		req.Header.Set("Content-Type", contentType)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, req)
		return response
	}
	first := request("/api/v1/server/reports/nel", `malformed`, "application/reports+json")
	if first.Code != http.StatusNoContent || first.Body.Len() != 0 {
		t.Fatalf("malformed report response = %d %q", first.Code, first.Body.String())
	}
	second := request("/api/v1/server/reports/csp", `{}`, "application/csp-report")
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") == "" || second.Body.Len() != 0 {
		t.Fatalf("cross-type burst response = %d headers=%v body=%q", second.Code, second.Header(), second.Body.String())
	}
	third := request("/api/v1/server/reports/default", `[]`, "application/reports+json")
	if third.Code != http.StatusTooManyRequests || third.Body.Len() != 0 {
		t.Fatalf("rejected report attempt was not counted: %d %q", third.Code, third.Body.String())
	}
}

func TestBrowserReportUnsupportedMediaTypeConsumesSharedBurstToken(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Reports.RateLimitPerMinute = 1
		cfg.Web.Reports.RateLimitPerIPBurst = 1
	})
	request := func(path, contentType string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.RemoteAddr = "192.0.2.21:1000"
		req.Header.Set("Content-Type", contentType)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, req)
		return response
	}
	unsupported := request("/api/v1/server/reports/nel", "application/json")
	if unsupported.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported media response = %d %s", unsupported.Code, unsupported.Body.String())
	}
	rateLimited := request("/api/v1/server/reports/nel", "application/reports+json")
	if rateLimited.Code != http.StatusTooManyRequests || rateLimited.Header().Get("Retry-After") == "" || rateLimited.Body.Len() != 0 {
		t.Fatalf("following valid report response = %d headers=%v body=%q; unsupported attempt was not charged", rateLimited.Code, rateLimited.Header(), rateLimited.Body.String())
	}
}

func TestBrowserReportAuditClassificationDoesNotEchoPayload(t *testing.T) {
	csp := json.RawMessage(`[{"type":"csp-violation","body":{"blockedURL":"https://attacker.example/path?token=secret"}}]`)
	if !browserReportIsCSP("default", csp, "application/reports+json") {
		t.Fatal("modern CSP report sent to default group was not classified as CSP")
	}
	other := json.RawMessage(`[{"type":"deprecation","body":{"id":"old-api"}},{"type":"intervention","body":{}}]`)
	if browserReportIsCSP("default", other, "application/reports+json") || browserReportCount(other) != 2 {
		t.Fatalf("non-CSP report classification/count incorrect: isCSP=%t count=%d", browserReportIsCSP("default", other, "application/reports+json"), browserReportCount(other))
	}
	mixed := json.RawMessage(`[{"type":"csp-violation","body":{"blockedURL":"https://attacker.example/path?token=secret","effectiveDirective":"script-src"}},{"type":"deprecation","body":{"id":"old-api"}},{"type":"intervention","body":{}}]`)
	violations, otherCount := browserReportAuditSummary("default", mixed, "application/reports+json")
	if len(violations) != 1 || violations[0].BlockedURI != "https://attacker.example" || violations[0].ViolatedDirective != "script-src" || otherCount != 2 {
		t.Fatalf("mixed report audit summary = %#v, %d; want one sanitized CSP event and two other reports", violations, otherCount)
	}
	otherViolations, otherCount := browserReportAuditSummary("default", other, "application/reports+json")
	if len(otherViolations) != 0 || otherCount != 2 {
		t.Fatalf("non-CSP audit summary = %#v, %d; want zero CSP events and two other reports", otherViolations, otherCount)
	}
}

func TestBrowserReportPayloadShapeValidation(t *testing.T) {
	for _, test := range []struct {
		name      string
		payload   string
		mediaType string
		valid     bool
	}{
		{"csp", `{"csp-report":{"blocked-uri":"https://example.test"}}`, "application/csp-report", true},
		{"csp", `{}`, "application/csp-report", false},
		{"csp", `[{"type":"csp-violation","body":{}}]`, "application/reports+json", true},
		{"csp", `[{"type":"deprecation","body":{}}]`, "application/reports+json", false},
		{"nel", `[]`, "application/reports+json", true},
		{"nel", `null`, "application/reports+json", false},
		{"nel", `[{"type":"network-error","body":{}}]`, "application/reports+json", true},
		{"nel", `[{"type":"deprecation","body":{}}]`, "application/reports+json", false},
		{"default", `[{"type":"deprecation","body":{}}]`, "application/reports+json", true},
		{"default", `{}`, "application/reports+json", false},
		{"default", `[{"type":"intervention"}]`, "application/reports+json", false},
		{"error", `{"message":"client error"}`, "application/json", true},
		{"error", `[]`, "application/json", false},
	} {
		t.Run(test.name+"/"+test.payload, func(t *testing.T) {
			if valid := validBrowserReportPayload(test.name, json.RawMessage(test.payload), test.mediaType); valid != test.valid {
				t.Fatalf("validBrowserReportPayload() = %t, want %t", valid, test.valid)
			}
		})
	}
}
