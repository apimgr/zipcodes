package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/mode"
	projectpaths "github.com/apimgr/zipcodes/src/paths"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/go-chi/chi/v5"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func newTestServer(t *testing.T, configure ...func(*config.ServerConfig)) (*Server, *database.DB) {
	t.Helper()
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(`[{"state":"CA","city":"Beverly Hills","county":"Los Angeles","zip_code":90210,"latitude":34.0901,"longitude":-118.4065},{"state":"CA","city":"Los Angeles","county":"Los Angeles","zip_code":90001,"latitude":33.9731,"longitude":-118.2479}]`)
	if err := db.LoadFromJSON(data); err != nil {
		t.Fatal(err)
	}
	projectSecrets, err := db.InitializeProjectSecrets()
	if err != nil {
		t.Fatal(err)
	}
	ConfigureCSRFSecrets(projectSecrets["csrf_token_secret"], nil, time.Time{})
	configPath := filepath.Join(t.TempDir(), "server.yml")
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, configure := range configure {
		configure(cfg)
	}
	server := New(db, cfg, "127.0.0.1", "8080", "test", "2024-01-10T10:00:00Z", "abc123", data)
	server.SetConfigDir(filepath.Dir(configPath))
	server.SetDataDir(t.TempDir())
	server.RefreshHealth()
	contactCaptcha, captchaIssuer := NewSimpleContactCaptcha(db)
	server.SetContactWorkflow(&ContactWorkflow{
		DB: db, InstallationSecret: []byte("test-installation-secret-0123456789"),
		EncryptionKey: make([]byte, 32), FQDN: cfg.Server.FQDN, AppName: cfg.Server.Branding.Title,
		Captcha: contactCaptcha, IssueCaptcha: captchaIssuer,
		EmailEnabled: func() bool { return true }, ResolveRecipient: func(string) string { return "reports@example.test" },
	})
	t.Cleanup(func() {
		ConfigureCSRFSecrets(testCSRFSecret, nil, time.Time{})
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return server, db
}

func TestSecurityHeadersMatchConfiguredReportingAndBrowserPolicy(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.FQDN = "zipcodes.example.test"
		cfg.Server.SSL.Enabled = true
		cfg.Web.HSTS.MaxAgeSeconds = 31536000
		cfg.Web.HSTS.Preload = false
		cfg.Web.Headers.COOP = "same-origin"
		cfg.Web.Headers.DNSPrefetchControl = "off"
		cfg.Web.Headers.NEL.SampleRate = 0.25
		cfg.Web.Headers.NEL.IncludeSubdomains = false
		cfg.Server.CORS.AllowedOrigins = []string{"https://api.example.test"}
		cfg.Web.CSP.ScriptSrcExtra = "https://cdn.example.test"
		cfg.Web.CSP.StyleSrcOverride = "'self' 'nonce-test'"
	})
	request := httptest.NewRequest(http.MethodGet, "https://zipcodes.example.test/", nil)
	request.Header.Set("Origin", "https://api.example.test")
	request.TLS = &tls.ConnectionState{}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	header := response.Header()
	for name, expected := range map[string]string{
		"X-Content-Type-Options":            "nosniff",
		"X-Frame-Options":                   "SAMEORIGIN",
		"X-XSS-Protection":                  "1; mode=block",
		"Referrer-Policy":                   "strict-origin-when-cross-origin",
		"X-Permitted-Cross-Domain-Policies": "none",
		"Origin-Agent-Cluster":              "?1",
		"Cross-Origin-Opener-Policy":        "same-origin",
		"Cross-Origin-Embedder-Policy":      "unsafe-none",
		"Cross-Origin-Resource-Policy":      "cross-origin",
		"X-DNS-Prefetch-Control":            "off",
		"Strict-Transport-Security":         "max-age=31536000; includeSubDomains",
	} {
		if got := header.Get(name); got != expected {
			t.Errorf("%s = %q, want %q", name, got, expected)
		}
	}
	for _, required := range []string{"accelerometer=()", "autoplay=(self)", "camera=()", "geolocation=()", "publickey-credentials-get=(self)", "storage-access=(self)"} {
		if !strings.Contains(header.Get("Permissions-Policy"), required) {
			t.Errorf("Permissions-Policy missing %q: %s", required, header.Get("Permissions-Policy"))
		}
	}
	if got := header.Get("Reporting-Endpoints"); !strings.Contains(got, `default="https://zipcodes.example.test:8080/api/v1/server/reports/default"`) || !strings.Contains(got, `nel="https://zipcodes.example.test:8080/api/v1/server/reports/nel"`) {
		t.Errorf("Reporting-Endpoints = %q", got)
	}
	if got := header.Get("Report-To"); !strings.Contains(got, `"group":"default"`) || !strings.Contains(got, `"group":"nel"`) {
		t.Errorf("Report-To = %q", got)
	}
	if got := header.Get("NEL"); !strings.Contains(got, `"failure_fraction":0.25`) || !strings.Contains(got, `"max_age":2592000`) || !strings.Contains(got, `"include_subdomains":false`) {
		t.Errorf("NEL = %q", got)
	}
	if got := header.Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self' https://cdn.example.test") || !strings.Contains(got, "style-src 'self' 'nonce-test'") || !strings.Contains(got, "upgrade-insecure-requests") {
		t.Errorf("Content-Security-Policy = %q", got)
	}
	csp := header.Get("Content-Security-Policy")
	for _, directive := range []string{"connect-src", "frame-ancestors", "form-action"} {
		if !strings.Contains(csp, directive+" 'self' https://api.example.test") {
			t.Errorf("CSP auto-detected CORS origin missing from %s: %s", directive, csp)
		}
	}
	if requestID := header.Get("X-Request-ID"); !validRequestUUID(requestID) {
		t.Errorf("X-Request-ID is not a UUID: %q", requestID)
	}
}

func TestOriginAgentClusterCannotBeDisabledByLegacySetting(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	legacy := []byte("web:\n  headers:\n    origin_agent_cluster: false\n")
	if err := os.WriteFile(configPath, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "https://zipcodes.example.test/", nil)
	response := httptest.NewRecorder()
	ApplySecurityHeaders(response, request, cfg, "v1")
	if got := response.Header().Get("Origin-Agent-Cluster"); got != "?1" {
		t.Fatalf("Origin-Agent-Cluster = %q, want unconditional ?1", got)
	}
}

func TestReportingEndpointsAndCSPUseTrustedProxyBasePath(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Web.CSP.ReportsEnabled = true
	request := httptest.NewRequest(http.MethodGet, "https://zipcodes.example.test/tenant/", nil)
	request.TLS = &tls.ConnectionState{}
	request.Header.Set("X-Forwarded-Prefix", "/tenant")
	request = request.WithContext(context.WithValue(request.Context(), trustedPeerKey{}, true))
	response := httptest.NewRecorder()
	ApplySecurityHeaders(response, request, cfg, "v1")

	for _, header := range []string{"Reporting-Endpoints", "Report-To"} {
		if got := response.Header().Get(header); !strings.Contains(got, "/tenant/api/v1/server/reports/default") || !strings.Contains(got, "/tenant/api/v1/server/reports/nel") {
			t.Errorf("%s did not include the trusted proxy base path: %q", header, got)
		}
	}
	if got := response.Header().Get("Content-Security-Policy"); !strings.Contains(got, "report-uri /tenant/api/v1/server/reports/csp") {
		t.Errorf("CSP report-uri did not include the trusted proxy base path: %q", got)
	}
}

func TestCSPAutoDetectsDOMAINHostsForNavigationDirectives(t *testing.T) {
	t.Setenv("DOMAIN", "zipcodes.example.test,api.zipcodes.example.test")
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.CORS.AllowedOrigins = []string{"*"}
	})
	request := httptest.NewRequest(http.MethodGet, "https://zipcodes.example.test/", nil)
	request.TLS = &tls.ConnectionState{}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	policy := response.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"connect-src", "frame-ancestors", "form-action"} {
		for _, origin := range []string{"https://zipcodes.example.test", "https://api.zipcodes.example.test"} {
			if !strings.Contains(policy, directive+" 'self' https://zipcodes.example.test") || !strings.Contains(policy, origin) {
				t.Errorf("DOMAIN origin %q missing from CSP %s: %s", origin, directive, policy)
			}
		}
	}
}

func TestCaptchaCSPSourcesAreScopedToContactPage(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Pages.Contact.Captcha = "hcaptcha"

	for _, test := range []struct {
		path string
		want bool
	}{
		{path: "/server/contact", want: true},
		{path: "/server/about", want: false},
		{path: "/api/v1/server/contact", want: false},
	} {
		t.Run(test.path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			response := httptest.NewRecorder()
			ApplySecurityHeaders(response, request, cfg, "v1")
			policy := response.Header().Get("Content-Security-Policy")
			got := strings.Contains(policy, "hcaptcha.com")
			if got != test.want {
				t.Fatalf("CSP hCaptcha source presence = %t, want %t: %s", got, test.want, policy)
			}
		})
	}
}

func TestCSPNonceMatchesRenderedScriptTags(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.CSP.ScriptSrcOverride = "'self' 'nonce-{request_nonce}'"
		cfg.Web.CSP.StyleSrcOverride = "'self' 'nonce-{request_nonce}'"
	})
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.Header.Set("Accept", "text/html")
	request = requestWithCSPNonce(request, server.configSnapshot())
	var direct bytes.Buffer
	if err := searchPageTemplate.ExecuteTemplate(&direct, "base", pageTemplateData(request, searchPageData{Lang: "en", Dir: "ltr"})); err != nil {
		t.Fatalf("direct CSP nonce template render failed: %v", err)
	}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	policy := response.Header().Get("Content-Security-Policy")
	match := regexp.MustCompile(`'nonce-([^']+)'`).FindStringSubmatch(policy)
	if len(match) != 2 || strings.Contains(policy, "{request_nonce}") {
		t.Fatalf("CSP nonce was not resolved: %q", policy)
	}
	document, err := html.Parse(strings.NewReader(response.Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode && (node.Data == "script" || node.Data == "style") {
			checked++
			found := false
			for _, attribute := range node.Attr {
				if attribute.Key == "nonce" && attribute.Val == match[1] {
					found = true
				}
			}
			if !found {
				t.Errorf("<%s> did not carry response CSP nonce", node.Data)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(document)
	if checked == 0 {
		t.Fatalf("rendered page contained no script or style tags to verify (status %d): %s", response.Code, response.Body.String())
	}
}

func TestSecurityHeadersOmitHSTSOnOverlayHosts(t *testing.T) {
	for _, host := range []string{"example.onion", strings.Repeat("e", 52) + ".b32.i2p"} {
		t.Run(host, func(t *testing.T) {
			server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
				cfg.Server.SSL.Enabled = true
				cfg.Server.FQDN = "zipcodes.example.test"
			})
			if strings.HasSuffix(host, ".onion") {
				server.SetTorState(true, "healthy", host)
			} else {
				server.SetI2PState(true, "sam", "running", host)
			}
			request := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
			request.Host = host
			request.TLS = &tls.ConnectionState{}
			response := httptest.NewRecorder()
			handler := http.Handler(server.Router())
			if strings.HasSuffix(host, ".b32.i2p") {
				handler = I2PBackendHandler(handler)
			}
			handler.ServeHTTP(response, request)
			if response.Header().Get("Strict-Transport-Security") != "" {
				t.Fatalf("HSTS must be omitted on overlay hosts: %q", response.Header().Get("Strict-Transport-Security"))
			}
			for name, endpoint := range map[string]string{
				"default": "http://" + host + "/api/v1/server/reports/default",
				"nel":     "http://" + host + "/api/v1/server/reports/nel",
			} {
				if got := response.Header().Get("Reporting-Endpoints"); !strings.Contains(got, name+`="`+endpoint+`"`) {
					t.Errorf("Reporting-Endpoints = %q, missing overlay endpoint %s", got, endpoint)
				}
				if got := response.Header().Get("Report-To"); !strings.Contains(got, `"url":"`+endpoint+`"`) {
					t.Errorf("Report-To = %q, missing overlay endpoint %s", got, endpoint)
				}
			}
		})
	}
}

func TestOverlayHostRequiresResolvedOverlayContext(t *testing.T) {
	for _, test := range []struct {
		name    string
		host    string
		context context.Context
		want    bool
	}{
		{name: "unmatched onion host", host: "unknown.onion", context: context.Background()},
		{name: "unmatched I2P host", host: strings.Repeat("f", 52) + ".b32.i2p", context: context.Background()},
		{name: "matched Tor request", host: "active.onion", context: context.WithValue(context.Background(), torRequestKey{}, "active.onion"), want: true},
		{name: "matched I2P request", host: strings.Repeat("a", 52) + ".b32.i2p", context: context.WithValue(context.Background(), i2pRequestKey{}, strings.Repeat("a", 52)+".b32.i2p"), want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "https://"+test.host+"/", nil).WithContext(test.context)
			if got := isOverlayHost(request); got != test.want {
				t.Fatalf("isOverlayHost(%q) = %t, want %t", test.host, got, test.want)
			}
		})
	}
}

func TestRequestIDHeaderPrecedenceAndErrorHeaderOnly(t *testing.T) {
	if !validRequestUUID("550e8400-e29b-41d4-a716-446655440000") {
		t.Fatal("valid version 4 UUID was rejected")
	}
	for _, invalid := range []string{"550e8400-e29b-11d4-a716-446655440000", "550e8400-e29b-41d4-c166-446655440000", "not-a-uuid"} {
		if validRequestUUID(invalid) {
			t.Errorf("invalid UUID was accepted: %q", invalid)
		}
	}
	server, _ := newTestServer(t)
	requestID := "550e8400-e29b-41d4-a716-446655440000"
	request := httptest.NewRequest(http.MethodGet, "/api/v1/missing", nil)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Trace-ID", "11111111-1111-4111-8111-111111111111")
	request.Header.Set("X-Correlation-ID", "22222222-2222-4222-8222-222222222222")
	request.Header.Set("X-Request-ID", requestID)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Header().Get("X-Request-ID") != requestID {
		t.Fatalf("request ID = %q, want %q", response.Header().Get("X-Request-ID"), requestID)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("API error Cache-Control = %q, want no-store", got)
	}
	textError := httptest.NewRecorder()
	writeAPITextFailure(textError, http.StatusNotFound, "NOT_FOUND", "missing")
	if got := textError.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("text API error Cache-Control = %q, want no-store", got)
	}
	var payload struct {
		RequestID string         `json:"request_id"`
		Details   map[string]any `json:"details"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RequestID != "" || payload.Details["request_id"] != nil {
		t.Fatalf("error envelope contains request ID outside the response header: %s", response.Body.String())
	}
	writeJSONResponse := httptest.NewRecorder()
	writeJSONResponse.Header().Set("X-Request-ID", requestID)
	writeJSON(writeJSONResponse, http.StatusBadRequest, map[string]any{"ok": false, "error": "BAD_REQUEST", "message": "invalid request"})
	var helperPayload struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(writeJSONResponse.Body.Bytes(), &helperPayload); err != nil || helperPayload.Details["request_id"] != nil {
		t.Fatalf("writeJSON error envelope contains request ID, error=%v, body=%s", err, writeJSONResponse.Body.String())
	}

	for _, test := range []struct{ name, want string }{
		{name: "correlation", want: "22222222-2222-4222-8222-222222222222"},
		{name: "trace", want: "11111111-1111-4111-8111-111111111111"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.name == "correlation" {
				request.Header.Set("X-Correlation-ID", test.want)
			} else {
				request.Header.Set("X-Trace-ID", test.want)
			}
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Header().Get("X-Request-ID") != test.want {
				t.Fatalf("request ID = %q, want %q", response.Header().Get("X-Request-ID"), test.want)
			}
			if request.Header.Get("X-Request-ID") != test.want {
				t.Fatalf("validated request ID was not propagated into request context: %q", request.Header.Get("X-Request-ID"))
			}
		})
	}
}

func TestRequestIDRandomnessFailureStillProducesDistinctUUIDs(t *testing.T) {
	first := generateRequestUUIDFrom(bytes.NewReader(nil))
	second := generateRequestUUIDFrom(bytes.NewReader(nil))
	if !validRequestUUID(first) || !validRequestUUID(second) {
		t.Fatalf("fallback request IDs are invalid UUIDs: %q, %q", first, second)
	}
	if first == second {
		t.Fatalf("fallback request ID was reused: %q", first)
	}
}

func TestCanonicalErrorJSONOmitsOnlyEmptyDetails(t *testing.T) {
	for _, test := range []struct {
		name       string
		details    map[string]any
		wantDetail bool
	}{
		{name: "empty details omitted", details: map[string]any{}},
		{name: "structured details retained", details: map[string]any{"field": "email"}, wantDetail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			respondJSON(response, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "VALIDATION_FAILED", "message": "Invalid value", "details": test.details,
			})
			var payload map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			details, exists := payload["details"]
			if exists != test.wantDetail {
				t.Fatalf("details presence = %t, want %t: %s", exists, test.wantDetail, response.Body.String())
			}
			if test.wantDetail && details.(map[string]any)["field"] != "email" {
				t.Fatalf("structured details changed: %#v", details)
			}
		})
	}
}

func TestConsentCookieUsesCookieSafeJSONEncoding(t *testing.T) {
	consent := cookieConsent{Essential: true, Preferences: true, Analytics: false, Timestamp: 1704067200}
	value := encodeCookieConsent(consent)
	encoded, err := json.Marshal(consent)
	if err != nil {
		t.Fatal(err)
	}
	if want := url.PathEscape(string(encoded)); value != want {
		t.Fatalf("encoded consent = %q, want path-escaped JSON %q", value, want)
	}
	if strings.ContainsAny(value, `",;\\`) {
		t.Fatalf("encoded consent contains cookie-delimiter characters: %q", value)
	}
	cookie := (&http.Cookie{Name: "cookie_consent", Value: value}).String()
	if strings.ContainsAny(cookie, `",`) {
		t.Fatalf("Set-Cookie header contains unescaped JSON delimiters: %q", cookie)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Cookie", "cookie_consent="+value)
	if got := readCookieConsent(request); got != consent {
		t.Fatalf("consent cookie round trip = %#v, want %#v", got, consent)
	}
	if !validConsentCookie(value) {
		t.Fatal("encoded consent cookie was rejected")
	}
	if _, ok := decodeCookieConsent(strings.ReplaceAll(string(encoded), ",", "+,")); ok {
		t.Fatal("unescaped plus sign was treated as cookie whitespace")
	}
}

func TestPreferenceRequestBooleansUseSharedParser(t *testing.T) {
	if err := validatePreferenceBooleans(url.Values{"consent_preferences": {"oui"}, "consent_analytics": {"non"}, "consent_form": {"1"}}); err != nil {
		t.Fatalf("accepted boolean values rejected: %v", err)
	}
	if err := validatePreferenceBooleans(url.Values{"consent_preferences": {"sometimes"}}); err == nil {
		t.Fatal("invalid request boolean was accepted")
	}
}

func TestPreferenceConsentNoticeAppearsAfterBlockedPreferenceWrite(t *testing.T) {
	server, _ := newTestServer(t)
	for _, test := range []struct {
		path       string
		statusCode int
	}{
		{path: "/?consent_required=1", statusCode: http.StatusOK},
		{path: "/missing?consent_required=1", statusCode: http.StatusNotFound},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != test.statusCode {
			t.Fatalf("GET %s status = %d, want %d", test.path, response.Code, test.statusCode)
		}
		body := response.Body.String()
		if !strings.Contains(body, `id="preference-consent-notice"`) || !strings.Contains(body, "Your preference was not saved") || !strings.Contains(body, `href="/server/preferences#preferences-consent"`) {
			t.Errorf("GET %s missing localized consent notice and preferences link: %s", test.path, body)
		}
	}
}

func TestWellKnownPGPKeyRequiresFeatureAndExistingKey(t *testing.T) {
	server, db := newTestServer(t)
	securityDir := filepath.Join(t.TempDir(), "resolved-security")
	server.SetSecurityDir(securityDir)
	keyPath := filepath.Join(securityDir, "pgp.pub.asc")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	key := []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nkey\n-----END PGP PUBLIC KEY BLOCK-----\n")
	if err := os.WriteFile(keyPath, key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := db.SavePGPKeyMetadata(context.Background(), database.PGPKeyMetadata{Fingerprint: "0123456789ABCDEF0123456789ABCDEF01234567", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(2 * 365 * 24 * time.Hour), KeyserversPublished: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/.well-known/pgp-key.asc", nil)
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != string(key) || response.Header().Get("Content-Type") != "application/pgp-keys" {
		t.Fatalf("published key response = status %d, type %q, body %q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	securityTxt := httptest.NewRecorder()
	server.router.ServeHTTP(securityTxt, httptest.NewRequest(http.MethodGet, "/.well-known/security.txt", nil))
	if !strings.Contains(securityTxt.Body.String(), "Encryption: http://example.com:8080/.well-known/pgp-key.asc") {
		t.Fatalf("security.txt does not publish key URL: %q", securityTxt.Body.String())
	}
	securityAPI := httptest.NewRecorder()
	server.router.ServeHTTP(securityAPI, httptest.NewRequest(http.MethodGet, "/api/v1/server/security", nil))
	if securityAPI.Code != http.StatusOK || !strings.Contains(securityAPI.Body.String(), `"available": true`) || !strings.Contains(securityAPI.Body.String(), "0123456789ABCDEF0123456789ABCDEF01234567") {
		t.Fatalf("security API PGP metadata = %d %s", securityAPI.Code, securityAPI.Body.String())
	}
	server.config.Web.Security.PublishPGPKey = false
	response = httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/.well-known/pgp-key.asc", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("disabled PGP key status = %d, want 404", response.Code)
	}
}

func TestWellKnownOperatorFilesOverrideOnlyClearnetBodies(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Tor.ContactEmail = "tor-reports@example.onion"
	})
	server.SetTorState(true, "healthy", "exampleonionaddress.onion")
	directory := filepath.Join(server.dataDir, "web", ".well-known")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	overrides := map[string]string{
		"security.txt": "Contact: https://security.example.test/report\nExpires: 2030-01-01T00:00:00Z\n",
		"llms.txt":     "# Operator managed discovery document\n",
	}
	for name, body := range overrides {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range overrides {
		path := "/.well-known/" + name
		if name == "llms.txt" {
			path = "/llms.txt"
		}
		request := httptest.NewRequest(http.MethodGet, "https://public.example.test"+path, nil)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/plain; charset=utf-8" || response.Body.String() != want {
			t.Errorf("clearnet %s response = (%d, %q, %q), want exact operator body", path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
		}
	}

	torRequest := httptest.NewRequest(http.MethodGet, "http://exampleonionaddress.onion/.well-known/security.txt", nil)
	torRequest = torRequest.WithContext(context.WithValue(torRequest.Context(), torRequestKey{}, "test-circuit"))
	torResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(torResponse, torRequest)
	if torResponse.Code != http.StatusOK || strings.Contains(torResponse.Body.String(), "security.example.test") || !strings.Contains(torResponse.Body.String(), "tor-reports@example.onion") {
		t.Fatalf("Tor security.txt response = (%d, %q), want generated onion-safe body", torResponse.Code, torResponse.Body.String())
	}
	for _, route := range []string{"/.well-known/llms.txt", "/llms.txt"} {
		overlayRequest := httptest.NewRequest(http.MethodGet, "http://exampleonionaddress.onion"+route, nil)
		overlayResponse := httptest.NewRecorder()
		server.Router().ServeHTTP(overlayResponse, overlayRequest)
		if overlayResponse.Code != http.StatusOK || strings.Contains(overlayResponse.Body.String(), "Operator managed discovery document") {
			t.Errorf("overlay %s response = (%d, %q), want generated content", route, overlayResponse.Code, overlayResponse.Body.String())
		}
	}
}

func TestOpenGraphBrandingImageAndPublicAddressPolicy(t *testing.T) {
	server, _ := newTestServer(t)
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/branding/og-image", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unconfigured Open Graph image status = %d, want 404", response.Code)
	}
	for _, test := range []struct {
		address string
		want    bool
	}{
		{"8.8.8.8", true},
		{"192.168.1.1", false},
		{"127.0.0.1", false},
		{"100.64.0.1", false},
		{"invalid", false},
	} {
		address, err := netip.ParseAddr(test.address)
		if test.address == "invalid" {
			address = netip.Addr{}
			err = nil
		}
		if err != nil || publicBrandingIP(address) != test.want {
			t.Errorf("publicBrandingIP(%q) = %t, %v; want %t", test.address, publicBrandingIP(address), err, test.want)
		}
	}
}

func TestRenderedFormsShareRequestCSRFToken(t *testing.T) {
	server, db := newTestServer(t)
	t.Cleanup(func() { _ = db.Close() })
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/search", nil)
	request.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	tokens := regexp.MustCompile(`name="csrf_token" value="([A-Za-z0-9_-]{86})"`).FindAllStringSubmatch(body, -1)
	if len(tokens) < 2 {
		t.Fatalf("expected multiple rendered forms to share a CSRF token; found %d", len(tokens))
	}
	for _, token := range tokens[1:] {
		if token[1] != tokens[0][1] {
			t.Fatal("forms in one response rendered different CSRF tokens")
		}
	}
	if strings.Contains(body, `name="submit_id"`) {
		t.Fatal("rendered forms include a submit_id field")
	}
	csrfCookieCount := 0
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookieCount++
			if cookie.Value != tokens[0][1] {
				t.Fatal("CSRF cookie does not match the rendered form token")
			}
		}
	}
	if csrfCookieCount != 1 {
		t.Fatalf("CSRF cookie count = %d, want 1", csrfCookieCount)
	}
}

func TestDPOPageUsesPublicContactFallbackWithoutExposingAdmin(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Contact.Admin.Email = "private-admin@example.test"
		cfg.Server.Contact.DPO.Name = "Privacy <Officer>"
	})
	request := httptest.NewRequest(http.MethodGet, "/server/dpo", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Privacy &lt;Officer&gt;") || strings.Contains(response.Body.String(), "private-admin@example.test") || strings.Contains(response.Body.String(), "mailto:") {
		t.Fatalf("unconfigured DPO page = %d %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `href="/server/security"`) || !strings.Contains(response.Body.String(), `href="/server/privacy"`) {
		t.Fatalf("unconfigured DPO page is missing safe links: %s", response.Body.String())
	}

	fallbackServer, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Contact.Admin.Email = "private-admin@example.test"
		cfg.Server.Contact.General.Email = "privacy@example.test"
	})
	fallbackRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/dpo", nil)
	fallbackResponse := httptest.NewRecorder()
	fallbackServer.Router().ServeHTTP(fallbackResponse, fallbackRequest)
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(fallbackResponse.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode DPO JSON fallback: %v", err)
	}
	if fallbackResponse.Code != http.StatusOK || payload.Data["email"] != "privacy@example.test" || payload.Data["privacy_url"] == "" || strings.Contains(fallbackResponse.Body.String(), "private-admin@example.test") {
		t.Fatalf("DPO JSON fallback = %d %s", fallbackResponse.Code, fallbackResponse.Body.String())
	}

	configuredServer, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Contact.DPO.Name = "Data Officer"
		cfg.Server.Contact.DPO.Email = "dpo@example.test"
		cfg.Server.Contact.General.Email = "general@example.test"
	})
	configuredRequest := httptest.NewRequest(http.MethodGet, "/server/dpo", nil)
	configuredRequest.Header.Set("Accept", "text/html")
	configuredResponse := httptest.NewRecorder()
	configuredServer.Router().ServeHTTP(configuredResponse, configuredRequest)
	if configuredResponse.Code != http.StatusOK || !strings.Contains(configuredResponse.Body.String(), `href="mailto:dpo@example.test"`) || strings.Contains(configuredResponse.Body.String(), "general@example.test") {
		t.Fatalf("configured DPO page = %d %s", configuredResponse.Code, configuredResponse.Body.String())
	}
}

func TestPrivacyPageAndCCPAActionFollowConfiguredSaleState(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Privacy.Data.Sold = true
	})
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	pageRequest.Header.Set("Accept", "text/html")
	page := httptest.NewRecorder()
	server.Router().ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `action="/server/ccpa"`) || !strings.Contains(page.Body.String(), `id="data-retention"`) || !strings.Contains(page.Body.String(), `class="table-wrapper"`) {
		t.Fatalf("privacy page missing configured policy content: status=%d body=%s", page.Code, page.Body.String())
	}
	assertPageConformance(t, "/server/privacy", page.Body.String())
	csrf := extractFormValue(page.Body.String(), "csrf_token")
	if csrf == "" {
		t.Fatal("CCPA form omitted CSRF token")
	}
	post := httptest.NewRequest(http.MethodPost, "/server/ccpa", strings.NewReader(url.Values{"csrf_token": {csrf}, "choice": {"opt-out"}}.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrf})
	post.Header.Set("Referer", "http://example.test/server/privacy#ccpa-opt-out")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, post)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/privacy#ccpa-opt-out" {
		t.Fatalf("CCPA opt-out response = %d location=%q", response.Code, response.Header().Get("Location"))
	}
	cookie := response.Result().Cookies()
	if len(cookie) == 0 || cookie[0].Name != "ccpa_opt_out" || cookie[0].Value != "true" || cookie[0].Path != "/" || !cookie[0].HttpOnly || cookie[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("CCPA opt-out cookie = %#v", cookie)
	}
	api := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/privacy", nil)
	server.Router().ServeHTTP(api, apiRequest)
	var payload map[string]any
	if err := json.Unmarshal(api.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	data, _ := payload["data"].(map[string]any)
	ccpa, _ := data["ccpa"].(map[string]any)
	summary, _ := data["summary"].(map[string]any)
	if api.Code != http.StatusOK || ccpa["applicable"] != true || summary["data_sold"] != true {
		t.Fatalf("privacy API missing configured policy shape: %d %s", api.Code, api.Body.String())
	}
}

func TestPrivacyRetentionPeriodUsesLanguageThenDefault(t *testing.T) {
	translations := map[string]any{"es": "texto español", "default": "default text"}
	if got := localizedRetentionPeriod(translations, "es"); got != "texto español" {
		t.Fatalf("localized retention period = %q, want selected language", got)
	}
	if got := localizedRetentionPeriod(translations, "fr"); got != "default text" {
		t.Fatalf("localized retention fallback = %q, want default", got)
	}
	if got := localizedRetentionPeriod("operator text", "fr"); got != "operator text" {
		t.Fatalf("plain retention period = %q, want operator text", got)
	}
}

func TestPrivacyRetentionDefaultUsesRequestLanguageInPageAndAPI(t *testing.T) {
	server, _ := newTestServer(t, func(*config.ServerConfig) {})
	for _, test := range []struct {
		language string
		want     string
	}{
		{"en", "Resources you create are kept until they expire or you delete them with your owner token."},
		{"es", "Los recursos que creas se conservan hasta que caduquen o los elimines con tu token de propietario."},
	} {
		pageRequest := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
		pageRequest.Header.Set("Accept-Language", test.language)
		pageRequest.Header.Set("Accept", "text/html")
		page := httptest.NewRecorder()
		server.Router().ServeHTTP(page, pageRequest)
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), test.want) {
			t.Fatalf("%s privacy page did not show localized retention text: status=%d body=%s", test.language, page.Code, page.Body.String())
		}

		apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/privacy", nil)
		apiRequest.Header.Set("Accept-Language", test.language)
		api := httptest.NewRecorder()
		server.Router().ServeHTTP(api, apiRequest)
		var payload struct {
			Data struct {
				Retention struct {
					Period string `json:"period"`
				} `json:"retention"`
			} `json:"data"`
		}
		if err := json.Unmarshal(api.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if api.Code != http.StatusOK || !strings.Contains(payload.Data.Retention.Period, test.want) {
			t.Fatalf("%s privacy API retention period = %q, status=%d", test.language, payload.Data.Retention.Period, api.Code)
		}
	}
}

func TestConsentBannerUsesConfiguredCopyOnEveryPageShell(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Privacy.Consent.Message = "configured consent notice"
		cfg.Server.Privacy.Consent.Policy.Text = "Privacy details"
		cfg.Server.Privacy.Consent.Buttons.Accept = "Allow"
		cfg.Server.Privacy.Consent.Buttons.Decline = "No thanks"
		cfg.Server.Privacy.Consent.PreferencesText = "Choose settings"
	})
	for _, path := range []string{"/", "/search", "/server/about", "/server/privacy", "/server/terms", "/server/help", "/server/docs/swagger", "/server/docs/graphql"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		body := response.Body.String()
		for _, text := range []string{"configured consent notice", "Privacy details", "Allow", "No thanks", "Choose settings"} {
			if response.Code != http.StatusOK || !strings.Contains(body, text) {
				t.Errorf("%s consent banner missing %q (status %d)", path, text, response.Code)
			}
		}
	}
}

func TestContactPageRendersExactTypeSpecificForms(t *testing.T) {
	server, _ := newTestServer(t)
	chooserRequest := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	chooserRequest.Header.Set("Accept", "text/html")
	chooser := httptest.NewRecorder()
	server.Router().ServeHTTP(chooser, chooserRequest)
	chooserDoc, err := html.Parse(strings.NewReader(chooser.Body.String()))
	if err != nil || chooser.Code != http.StatusOK {
		t.Fatalf("contact chooser parse/status = %v/%d", err, chooser.Code)
	}
	main := findElement(chooserDoc, "main")
	if main == nil || hasDescendant(main, "form") || hasDescendant(main, "input") || hasDescendant(main, "select") || hasDescendant(main, "textarea") {
		t.Fatal("contact chooser must render no form controls inside main")
	}
	cases := []struct {
		typ      string
		want     []string
		required []string
	}{
		{"abuse", []string{"type", "form_token", "csrf_token", "name", "email", "reported_url", "reason", "subject", "message", "website", "captcha_id", "captcha_answer"}, []string{"name", "email", "reported_url", "reason", "subject", "message", "captcha_answer"}},
		{"dmca", []string{"type", "form_token", "csrf_token", "name", "email", "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature", "subject", "message", "website", "captcha_id", "captcha_answer"}, []string{"name", "email", "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature", "subject", "message", "captcha_answer"}},
		{"privacy", []string{"type", "form_token", "csrf_token", "name", "email", "request_kind", "subject", "message", "website", "captcha_id", "captcha_answer"}, []string{"name", "email", "request_kind", "subject", "message", "captcha_answer"}},
		{"security", []string{"security_id", "form_token", "csrf_token", "name", "email", "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure", "website", "captcha_id", "captcha_answer"}, []string{"name", "email", "component", "severity", "summary", "steps", "impact", "credit_preference", "coordinated_disclosure", "captcha_answer"}},
	}
	for _, tc := range cases {
		t.Run(tc.typ, func(t *testing.T) {
			path := "/server/contact?type=" + tc.typ
			if tc.typ == "security" {
				workflow := server.contactWorkflow
				path = "/server/contact?security_id=" + workflow.SecurityID(time.Now())
			}
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Accept", "text/html")
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET contact form status = %d", response.Code)
			}
			doc, err := html.Parse(strings.NewReader(response.Body.String()))
			if err != nil {
				t.Fatal(err)
			}
			var form *html.Node
			var findForm func(*html.Node)
			findForm = func(node *html.Node) {
				if node.Type == html.ElementNode && node.Data == "form" && attrValue(node, "action") == "/server/contact" {
					form = node
					return
				}
				for child := node.FirstChild; child != nil && form == nil; child = child.NextSibling {
					findForm(child)
				}
			}
			findForm(doc)
			if form == nil {
				t.Fatal("contact page has no report form")
			}
			got := []string{}
			controls := map[string]*html.Node{}
			var findControls func(*html.Node)
			findControls = func(node *html.Node) {
				if node.Type == html.ElementNode && (node.Data == "input" || node.Data == "select" || node.Data == "textarea") {
					if name := attrValue(node, "name"); name != "" {
						got = append(got, name)
						controls[name] = node
					}
				}
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					findControls(child)
				}
			}
			findControls(form)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("form fields = %v, want %v", got, tc.want)
			}
			for _, name := range tc.required {
				control := controls[name]
				if control == nil || !hasAttr(control, "required") || nearestLabelText(form, control) == "" {
					t.Errorf("required field %q lacks required attribute or visible label", name)
				}
			}
			honeypot := controls["website"]
			if honeypot == nil || attrValue(honeypot, "tabindex") != "-1" || attrValue(honeypot, "autocomplete") != "off" || hasAttr(honeypot, "disabled") || !hasAncestorNamed(honeypot, "label") || strings.TrimSpace(nodeText(honeypot.Parent)) != "Leave this field empty" {
				t.Fatal("honeypot must remain enabled and outside keyboard tab order")
			}
			container := honeypot.Parent
			for container != nil && (container.Type != html.ElementNode || !strings.Contains(" "+attrValue(container, "class")+" ", " honeypot ")) {
				container = container.Parent
			}
			if container == nil || attrValue(container, "aria-hidden") != "true" {
				t.Fatal("honeypot must use the sanctioned aria-hidden container")
			}
			var otherFocusable []string
			var findOtherFocusable func(*html.Node)
			findOtherFocusable = func(node *html.Node) {
				if node != honeypot && node.Type == html.ElementNode {
					if isPotentiallyFocusable(node) {
						otherFocusable = append(otherFocusable, node.Data)
					}
				}
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					findOtherFocusable(child)
				}
			}
			findOtherFocusable(container)
			if len(otherFocusable) > 0 {
				t.Fatalf("aria-hidden honeypot container contains other focusable elements: %v", otherFocusable)
			}
			if tc.typ == "security" && (attrValue(controls["cve_requested"], "type") != "checkbox" || attrValue(controls["cve_requested"], "value") != "true") {
				t.Error("CVE request checkbox must submit the canonical true value")
			}
			assertPageConformance(t, "/server/contact", response.Body.String())
		})
	}
}

func TestPotentiallyFocusableHTMLDetection(t *testing.T) {
	for _, markup := range []string{
		`<summary>Details</summary>`, `<iframe></iframe>`, `<audio controls></audio>`, `<video controls></video>`,
		`<div contenteditable></div>`, `<div contenteditable="true"></div>`, `<div tabindex="-1"></div>`,
	} {
		nodes, err := html.ParseFragment(strings.NewReader(markup), &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"})
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 1 || !isPotentiallyFocusable(nodes[0]) {
			t.Errorf("focusable markup was not detected: %s", markup)
		}
	}
	for _, markup := range []string{
		`<div></div>`, `<div contenteditable="false"></div>`, `<input type="hidden">`, `<button disabled>Submit</button>`,
	} {
		nodes, err := html.ParseFragment(strings.NewReader(markup), &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"})
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 1 || isPotentiallyFocusable(nodes[0]) {
			t.Errorf("non-focusable markup was detected: %s", markup)
		}
	}
}

func TestContactPageUsesAcceptLanguageForSharedFields(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/contact?type=privacy", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Accept-Language", "fr")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("contact form status = %d", response.Code)
	}
	for _, translated := range []string{"Nom", "Adresse e-mail", "Objet", "Message", "Envoyer le message"} {
		if !strings.Contains(response.Body.String(), translated) {
			t.Errorf("French contact form omitted %q", translated)
		}
	}
}

func TestSecurityReportStoresEncryptedBodyAndContactFallback(t *testing.T) {
	server, db := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/contact", nil)
	response := httptest.NewRecorder()
	workflow := server.contactWorkflow
	workflow.defaults()
	fields := contactPayload{
		"security_id": workflow.SecurityID(time.Now()), "name": "Researcher Name", "email": "researcher@example.test",
		"component": "API", "endpoint": "/api/v1/zipcodes/90210", "severity": "high",
		"summary": "Encrypted security report", "steps": "Reproduction details that are private.",
		"impact": "Private vulnerability impact.", "cve_requested": "true", "credit_preference": "no", "coordinated_disclosure": "true",
	}
	workflow.submitSecurity(response, request, fields)
	if response.Code != http.StatusOK {
		t.Fatalf("security report response = %d %s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			TrackingID string `json:"tracking_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload.Data.TrackingID == "" {
		t.Fatalf("security report tracking response = %s (error %v)", response.Body.String(), err)
	}
	report, err := db.GetSecurityReport(context.Background(), payload.Data.TrackingID)
	if err != nil {
		t.Fatal(err)
	}
	if report.BodyAlgorithm != "aes-256-gcm" || len(report.BodyEncrypted) == 0 || len(report.ContactEncrypted) == 0 || !report.CVERequested {
		err = fmt.Errorf("stored report encryption = %q, body=%d, contact=%d, cve_requested=%t", report.BodyAlgorithm, len(report.BodyEncrypted), len(report.ContactEncrypted), report.CVERequested)
	} else {
		for _, secret := range [][]byte{[]byte("Reproduction details that are private."), []byte("researcher@example.test"), []byte("Researcher Name")} {
			if bytes.Contains(report.BodyEncrypted, secret) || bytes.Contains(report.ContactEncrypted, secret) {
				err = fmt.Errorf("stored report contains plaintext %q", secret)
				break
			}
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSecurityReportStatusUsesOneShotLinkHeaders(t *testing.T) {
	server, db := newTestServer(t)
	token := strings.Repeat("ab", 32)
	tokenBytes, err := hex.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	tokenHash := sha256.Sum256(tokenBytes)
	trackingID := "sec_0123456789abcdef"
	if err := db.CreateSecurityReport(context.Background(), database.SecurityReport{
		TrackingID: trackingID, Severity: "high", Component: "server", Status: "received",
		BodyEncrypted: []byte("ciphertext"), BodyAlgorithm: "aes-256-gcm", ContactEncrypted: []byte("contact"),
		CreditPreference: "no", TokenHash: hex.EncodeToString(tokenHash[:]),
	}); err != nil {
		t.Fatal(err)
	}
	statusPath := "/server/security/report/" + trackingID + "?token=" + token
	headRequest := httptest.NewRequest(http.MethodHead, statusPath, nil)
	headResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(headResponse, headRequest)
	if headResponse.Code != http.StatusOK || headResponse.Body.Len() != 0 || headResponse.Header().Get("Set-Cookie") != "" {
		t.Fatalf("status HEAD response = %d body=%q cookies=%q", headResponse.Code, headResponse.Body.String(), headResponse.Header().Values("Set-Cookie"))
	}
	request := httptest.NewRequest(http.MethodGet, statusPath, nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status page response = %d: %s", response.Code, response.Body.String())
	}
	assertPageConformance(t, "/server/security/report/"+trackingID, response.Body.String())
	if !hasBreadcrumbLink(response.Body.String(), "/server/security") {
		t.Fatal("security report status page is missing its single security breadcrumb")
	}
	if response.Header().Get("Referrer-Policy") != "no-referrer" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("one-shot status headers = referrer %q, cache %q", response.Header().Get("Referrer-Policy"), response.Header().Get("Cache-Control"))
	}
}

func hasBreadcrumbLink(source, href string) bool {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return false
	}
	count := 0
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "nav" && hasClass(node, "breadcrumb") {
			for _, child := range elementChildren(node) {
				if child.Data == "a" && attrValue(child, "href") == href {
					count++
				}
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	return count == 1
}

func TestSecurityReportUsesProjectPGPKeyWhenAvailable(t *testing.T) {
	server, db := newTestServer(t)
	_, _, publicKey, err := projectsecurity.GenerateProjectKey("Zipcodes Security <security@example.test>", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	workflow := server.contactWorkflow
	workflow.defaults()
	workflow.PGPPublicKey = func() []byte { return publicKey }
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/contact", nil)
	fields := contactPayload{
		"security_id": workflow.SecurityID(time.Now()), "name": "Researcher Name", "email": "researcher@example.test",
		"component": "API", "severity": "high", "summary": "Encrypted security report",
		"steps": "Private reproduction steps", "impact": "Private impact", "credit_preference": "no", "coordinated_disclosure": "true",
	}
	workflow.submitSecurity(response, request, fields)
	if response.Code != http.StatusOK {
		t.Fatalf("security report response = %d %s", response.Code, response.Body.String())
	}
	var trackingID string
	reports, err := db.ListSecurityReports(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) == 0 {
		t.Fatal("security report was not stored")
	}
	trackingID = reports[0].TrackingID
	storedReport, err := db.GetSecurityReport(context.Background(), trackingID)
	if err != nil {
		t.Fatal(err)
	}
	if storedReport.BodyAlgorithm != "pgp" || !bytes.Contains(storedReport.BodyEncrypted, []byte("BEGIN PGP MESSAGE")) || bytes.Contains(storedReport.BodyEncrypted, []byte("Private reproduction steps")) {
		err = fmt.Errorf("stored report encryption = %q, body=%q", storedReport.BodyAlgorithm, storedReport.BodyEncrypted)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSecurityReportFailsClosedWhenPGPLockIsUnavailable(t *testing.T) {
	server, db := newTestServer(t)
	workflow := server.contactWorkflow
	workflow.defaults()
	workflow.PGPLock = func() (func(), error) {
		return nil, fmt.Errorf("PGP state unavailable")
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/contact", nil)
	fields := contactPayload{
		"security_id": workflow.SecurityID(time.Now()), "name": "Researcher Name", "email": "researcher@example.test",
		"component": "API", "severity": "high", "summary": "Encrypted security report",
		"steps": "Private reproduction steps", "impact": "Private impact", "credit_preference": "no", "coordinated_disclosure": "true",
	}
	response := httptest.NewRecorder()
	workflow.submitSecurity(response, request, fields)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("security report response = %d %s, want %d", response.Code, response.Body.String(), http.StatusServiceUnavailable)
	}
	reports, err := db.ListSecurityReports(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 0 {
		t.Fatalf("stored %d report(s) despite unavailable PGP state", len(reports))
	}
}

func TestSecurityReportFailsClosedWithInvalidAtRestEncryptionKey(t *testing.T) {
	server, db := newTestServer(t)
	workflow := server.contactWorkflow
	workflow.defaults()
	workflow.EncryptionKey = make([]byte, 31)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/contact", nil)
	fields := contactPayload{
		"security_id": workflow.SecurityID(time.Now()), "name": "Researcher Name", "email": "researcher@example.test",
		"component": "API", "severity": "high", "summary": "Encrypted security report",
		"steps": "Private reproduction steps", "impact": "Private impact", "credit_preference": "no", "coordinated_disclosure": "true",
	}
	response := httptest.NewRecorder()
	workflow.submitSecurity(response, request, fields)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("security report response = %d %s, want %d", response.Code, response.Body.String(), http.StatusServiceUnavailable)
	}
	reports, err := db.ListSecurityReports(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 0 {
		t.Fatalf("stored %d report(s) with an invalid at-rest encryption key", len(reports))
	}
}

func TestDebugErrorRouteIsOnlyEnabledInDebugMode(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Secrets.Server.Token = "adm_0123456789abcdefghijklmnopqrstuv"
	})
	request := httptest.NewRequest(http.MethodGet, "/debug/error500", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "<main") {
		t.Fatalf("production debug route = %d %s", response.Code, response.Body.String())
	}

	debugServer, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Secrets.Server.Token = "adm_0123456789abcdefghijklmnopqrstuv"
	})
	debugServer.SetDebug(true)
	response = httptest.NewRecorder()
	debugServer.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated debug error route = %d %s", response.Code, response.Body.String())
	}
	request.Header.Set("Authorization", "Bearer adm_0123456789abcdefghijklmnopqrstuv")
	response = httptest.NewRecorder()
	debugServer.Router().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "<main") || strings.Contains(response.Body.String(), "runtime/debug") {
		t.Fatalf("debug error route = %d %s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodGet, "/debug/components", nil)
	request.Header.Set("Accept", "text/html")
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("production component gallery route = %d", response.Code)
	}
	response = httptest.NewRecorder()
	debugServer.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated component gallery route = %d", response.Code)
	}
	request.Header.Set("Authorization", "Bearer adm_0123456789abcdefghijklmnopqrstuv")
	response = httptest.NewRecorder()
	debugServer.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data-gallery-theme=\"light\"") || !strings.Contains(response.Body.String(), `data-gallery-dir="rtl"`) {
		t.Fatalf("authenticated component gallery = %d %s", response.Code, response.Body.String())
	}
}

func TestDebugPprofSymbolPOSTRequiresOperatorToken(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Secrets.Server.Token = "adm_0123456789abcdefghijklmnopqrstuv"
	})
	server.SetDebug(true)

	request := httptest.NewRequest(http.MethodPost, "/debug/pprof/symbol", strings.NewReader(""))
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated pprof symbol POST = %d %s", response.Code, response.Body.String())
	}

	request.Header.Set("Authorization", "Bearer adm_0123456789abcdefghijklmnopqrstuv")
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("authenticated pprof symbol POST = %d %s", response.Code, response.Body.String())
	}
}

func TestComponentGalleryUsesEverySupportedLocale(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Secrets.Server.Token = "adm_0123456789abcdefghijklmnopqrstuv"
	})
	server.SetDebug(true)
	for _, lang := range []string{"en", "es", "fr", "de", "it", "ar"} {
		t.Run(lang, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/debug/components?lang="+lang, nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Authorization", "Bearer adm_0123456789abcdefghijklmnopqrstuv")
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			body := response.Body.String()
			if response.Code != http.StatusOK {
				t.Fatalf("gallery response status = %d", response.Code)
			}
			if !strings.Contains(body, "<html lang=\""+lang+"\"") {
				t.Errorf("gallery document language does not match %q", lang)
			}
			if lang == "ar" && !strings.Contains(body, `dir="rtl"`) {
				t.Error("Arabic gallery does not set right-to-left direction")
			}
			if label := i18n.T(lang, "web.shell.gallery.buttons", nil); !strings.Contains(body, label) {
				t.Errorf("gallery omits translated component label %q", label)
			}
			for _, size := range []string{"sm", "lg"} {
				for _, fixture := range []string{
					`data-select-size="` + size + `"`,
					`data-textarea-size="` + size + `"`,
					`<select class="input input-` + size + ` gallery-hover gallery-focus">`,
					`<textarea class="input input-` + size + ` gallery-hover gallery-focus">`,
				} {
					if !strings.Contains(body, fixture) {
						t.Errorf("gallery %s fixture omits %q", lang, fixture)
					}
				}
			}
			for _, fixture := range []string{`class="status status-info"`, `class="status status-neutral"`} {
				if !strings.Contains(body, fixture) {
					t.Errorf("gallery %s fixture omits %q", lang, fixture)
				}
			}
		})
	}
}

func TestRecoverMiddlewareAlwaysRendersFailure(t *testing.T) {
	server, _ := newTestServer(t)
	t.Run("browser", func(t *testing.T) {
		handler := server.recoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("partial response"))
			panic("test panic")
		}))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Header().Get("Content-Type"), "text/html") || !strings.Contains(response.Body.String(), ">Home</a>") || strings.Contains(response.Body.String(), "test panic") || strings.Contains(response.Body.String(), "partial response") {
			t.Fatalf("browser panic response = %d %q", response.Code, response.Body.String())
		}
	})
	t.Run("api", func(t *testing.T) {
		handler := server.recoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("partial response"))
			panic("test panic")
		}))
		request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes", nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Header().Get("Content-Type"), "application/json") || !strings.Contains(response.Body.String(), `"ok":false`) || !strings.Contains(response.Body.String(), `"error":"SERVER_ERROR"`) || strings.Contains(response.Body.String(), "partial response") {
			t.Fatalf("API panic response = %d %q", response.Code, response.Body.String())
		}
	})
}

func TestOperatorMarkdownIsRenderedAndSanitized(t *testing.T) {
	markup := renderOperatorMarkdown("# Operators\n\nUse **bold** text and `<script>` literally.\n\n- First item\n- Second item")
	sanitized := sanitizeOperatorHTML(markup, true)
	for _, required := range []string{"<h3>Operators</h3>", "<strong>bold</strong>", "&lt;script&gt;", "<li>First item</li>", "<li>Second item</li>"} {
		if !strings.Contains(sanitized, required) {
			t.Fatalf("sanitized operator Markdown is missing %q: %s", required, sanitized)
		}
	}
	if !strings.Contains(sanitized, "<ul>") || !strings.Contains(sanitized, "</ul>") {
		t.Fatalf("operator Markdown list was not rendered: %s", sanitized)
	}
	if strings.Contains(sanitized, "<script>") {
		t.Fatalf("operator Markdown emitted executable HTML: %s", sanitized)
	}
	if table := string(renderMarkdownHTML("| Name | Value |\n| --- | --- |\n| ZIP | 94102 |")); !strings.Contains(table, "<table>") || !strings.Contains(table, "94102") {
		t.Fatalf("operator Markdown table was not rendered: %s", table)
	}
	if link := string(renderMarkdownHTML("[External](https://example.test)")); !strings.Contains(link, `rel="noopener noreferrer nofollow ugc"`) {
		t.Fatalf("external Markdown link lacks safe rel values: %s", link)
	}
	rawHTML := sanitizeOperatorHTML(`<a href="javascript:alert(1)">unsafe</a><a href="//evil.test/path">protocol relative</a><img src="data:image/svg+xml,evil"><img src="//evil.test/image.png">`, true)
	if strings.Contains(rawHTML, "javascript:") || strings.Contains(rawHTML, "data:image") || strings.Contains(rawHTML, "//evil.test") {
		t.Fatalf("operator HTML retained unsafe URL schemes: %s", rawHTML)
	}
}

func TestOperatorHeadingSanitizerShiftsDocumentHeadingsAndRejectsH1InChrome(t *testing.T) {
	document := sanitizeOperatorHTML(`<h1>Page</h1><h2>Section</h2><h5>Detail</h5><h6>Deep</h6>`, true)
	if document != `<h3>Page</h3><h4>Section</h4><h6>Detail</h6><h6>Deep</h6>` {
		t.Fatalf("document headings = %s", document)
	}
	chrome := sanitizeOperatorHTML(`<h1>Page</h1><h2>Footer</h2>`, false)
	if strings.Contains(chrome, "<h1") || chrome != `<h3>Page</h3><h4>Footer</h4>` {
		t.Fatalf("chrome headings = %s", chrome)
	}
}

func TestOperatorHeaderContentIsSanitizedAndLast(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Branding.Content.Header = config.OperatorContent{Format: "html", Body: `<p>Local service <a href="https://example.test" target="_blank" onclick="alert(1)">status</a><script>alert(2)</script></p>`}
		cfg.Server.Branding.Content.Privacy = config.OperatorContent{Format: "html", Body: map[string]any{"es": `<p>Contenido localizado</p>`, "default": `<p>Default content</p>`}}
	})
	paths := []string{"/", "/search", "/server/about", "/server/help", "/server/healthz", "/server/privacy", "/server/terms", "/server/security", "/server/security/policy", "/server/security/thanks", "/server/contact", "/server/dpo", "/server/preferences", "/server/preferences/sync", "/server/preferences/tokens", "/server/docs/swagger", "/server/docs/graphql"}
	for _, page := range serverPageRegistry {
		paths = append(paths, page.Path)
	}
	for _, path := range paths {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept", "text/html")
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("operator content page %s status=%d", path, response.Code)
		}
		assertPageConformance(t, path, response.Body.String())
		if strings.Contains(response.Body.String(), "onclick") || strings.Contains(response.Body.String(), "alert(1)") || strings.Contains(response.Body.String(), "alert(2)") || !strings.Contains(response.Body.String(), `rel="noopener noreferrer"`) {
			t.Fatalf("operator header content was not safely sanitized on %s", path)
		}
	}
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{{http.MethodGet, "/missing-with-branding", http.StatusNotFound}, {http.MethodPost, "/server/about", http.StatusMethodNotAllowed}} {
		request := httptest.NewRequest(tc.method, tc.path, nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("branded error page %s %s status=%d", tc.method, tc.path, response.Code)
		}
		assertPageConformance(t, tc.path, response.Body.String())
	}
	privacyRequest := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	privacyRequest.Header.Set("Accept-Language", "es")
	privacyRequest.Header.Set("Accept", "text/html")
	privacyResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(privacyResponse, privacyRequest)
	if privacyResponse.Code != http.StatusOK || !strings.Contains(privacyResponse.Body.String(), "Contenido localizado") {
		t.Fatalf("localized operator privacy content missing: %d %s", privacyResponse.Code, privacyResponse.Body.String())
	}
}

func TestOperatorContentRemovesExternalClearnetLinksOnOverlayHosts(t *testing.T) {
	host := strings.Repeat("d", 52) + ".b32.i2p"
	request := httptest.NewRequest(http.MethodGet, "http://"+host+"/server/about", nil)
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Branding.Content.About = config.OperatorContent{
			Format: "html",
			Body:   `<p><a href="https://clearnet.example.test/policy">Clearnet policy</a> <a href="/server/privacy">Relative policy</a> <a href="http://same.b32.i2p/policy">Overlay policy</a></p>`,
		}
	})
	server.SetI2PState(true, "sam", "running", host)
	var got string
	I2PBackendHandler(server.i2pRequestMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = string(operatorHTML(r, server.configSnapshot(), "about"))
	}))).ServeHTTP(httptest.NewRecorder(), request)
	if strings.Contains(got, `href="https://clearnet.example.test/policy"`) || strings.Contains(got, "clearnet.example.test") || !strings.Contains(got, "Clearnet policy") || !strings.Contains(got, `href="/server/privacy"`) || !strings.Contains(got, `href="http://same.b32.i2p/policy"`) {
		t.Fatalf("I2P operator content = %q; external clearnet link should be plain text while relative and same-overlay links remain", got)
	}
}

func TestI2PBuildURLUsesTheInstanceAddressForAliases(t *testing.T) {
	server, _ := newTestServer(t)
	address := strings.Repeat("e", 52) + ".b32.i2p"
	server.SetI2PState(true, "sam", "running", address)
	request := httptest.NewRequest(http.MethodGet, "http://visitor-alias.i2p:8080/path", nil)
	response := httptest.NewRecorder()
	I2PBackendHandler(server.i2pRequestMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, BuildURL(r, "/server/contact"))
	}))).ServeHTTP(response, request)
	if got, want := response.Body.String(), "http://"+address+"/server/contact"; got != want {
		t.Fatalf("I2P alias URL = %q, want instance address %q", got, want)
	}
}

func TestI2PBackendHandlerMarksListenerAndStripsIdentityHeaders(t *testing.T) {
	server, _ := newTestServer(t)
	address := strings.Repeat("f", 52) + ".b32.i2p"
	server.SetI2PState(true, "sam", "running", address)
	request := httptest.NewRequest(http.MethodGet, "http://clearnet.example.test/path", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	request.Header.Set("X-I2P-DestHash", "spoofed")
	request.Header.Set("X-I2P-Other", "untrusted")
	request.Header.Set("X-Forwarded-For", "192.0.2.10")
	var gotIdentity string
	var gotHeaders http.Header
	handler := I2PBackendHandler(server.i2pRequestMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		gotIdentity = rateLimitIdentity(nil, nil, r)
		gotHeaders = r.Header.Clone()
	})))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if gotIdentity != "i2p" {
		t.Fatalf("I2P backend rate-limit identity = %q, want the shared I2P bucket", gotIdentity)
	}
	if gotHeaders.Get("X-I2P-DestHash") != "" || gotHeaders.Get("X-I2P-Other") != "" {
		t.Fatalf("I2P identity headers reached the application: %#v", gotHeaders)
	}
	if gotHeaders.Get("X-Forwarded-For") != "192.0.2.10" {
		t.Fatalf("non-I2P forwarding header was unexpectedly removed: %#v", gotHeaders)
	}

	spoofed := httptest.NewRequest(http.MethodGet, "http://visitor.i2p/path", nil)
	if got := rateLimitIdentity(nil, nil, spoofed); got == "i2p" {
		t.Fatal("a request-controlled .i2p Host was trusted as the dedicated listener")
	}
}

func TestI2PBackendIgnoresLoopbackIPBlocks(t *testing.T) {
	server, db := newTestServer(t)
	now := time.Now()
	if _, err := db.AddTemporaryIPBlock("127.0.0.1", "clearnet test block", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "http://site.b32.i2p/", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	reached := false
	handler := I2PBackendHandler(server.ipBlockMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached = true
	})))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if !reached {
		t.Fatal("loopback IP block rejected a request from the dedicated I2P listener")
	}
}

func TestBreadcrumbLabelsUseWholeLocalizedStrings(t *testing.T) {
	server, _ := newTestServer(t)
	for _, tc := range []struct {
		path, acceptLanguage, want string
	}{
		{"/server/preferences/sync", "en", "Back to Preferences"},
		{"/server/help/mcp", "fr", "Retour à l’aide"},
		{"/server/security/policy", "de", "Zurück zu Sicherheit"},
	} {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.Header.Set("Accept", "text/html")
		request.Header.Set("Accept-Language", tc.acceptLanguage)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), tc.want) {
			t.Errorf("breadcrumb %s in %s response = %d %s", tc.path, tc.acceptLanguage, response.Code, response.Body.String())
		}
	}
}

func TestFallbackErrorPageIsMinimalAndNegotiatesJSON(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/fallback-error", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.renderFallbackError(response, request, http.StatusInternalServerError)
	if response.Code != http.StatusInternalServerError || response.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("fallback error response = %d, X-Robots-Tag=%q", response.Code, response.Header().Get("X-Robots-Tag"))
	}
	body := response.Body.String()
	for _, required := range []string{"<!doctype html>", "<main>", "<h1>500 Internal Server Error</h1>", `<a href="/">Home</a>`} {
		if !strings.Contains(body, required) {
			t.Errorf("fallback response missing %q: %s", required, body)
		}
	}
	for _, forbidden := range []string{"site-header", "theme-dark", "stylesheet", "<script", "web.error."} {
		if strings.Contains(body, forbidden) {
			t.Errorf("fallback response depends on normal page machinery %q: %s", forbidden, body)
		}
	}
	jsonResponse := httptest.NewRecorder()
	jsonRequest := httptest.NewRequest(http.MethodGet, "/api/fallback-error", nil)
	jsonRequest.Header.Set("Accept", "application/json")
	server.renderFallbackError(jsonResponse, jsonRequest, http.StatusInternalServerError)
	if jsonResponse.Code != http.StatusInternalServerError || jsonResponse.Header().Get("Content-Type") != "application/json; charset=utf-8" || !strings.Contains(jsonResponse.Body.String(), `"error":"SERVER_ERROR"`) {
		t.Fatalf("JSON fallback response = %d %q %s", jsonResponse.Code, jsonResponse.Header().Get("Content-Type"), jsonResponse.Body.String())
	}
}

func TestFallbackErrorsUseRequestLanguage(t *testing.T) {
	server, _ := newTestServer(t)
	for _, test := range []struct {
		name            string
		path            string
		accept          string
		wantContentType string
	}{
		{name: "JSON", path: "/api/fallback-error", accept: "application/json", wantContentType: "application/json; charset=utf-8"},
		{name: "HTML", path: "/fallback-error", accept: "text/html", wantContentType: "text/html; charset=utf-8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", test.accept)
			request.Header.Set("Accept-Language", "es")
			response := httptest.NewRecorder()
			i18n.LanguageContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				server.renderFallbackError(w, r, http.StatusInternalServerError)
			})).ServeHTTP(response, request)
			if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Type") != test.wantContentType {
				t.Fatalf("Spanish fallback response = %d %q %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
			if !strings.Contains(response.Body.String(), i18n.T("es", "errors.service_unavailable", nil)) {
				t.Fatalf("fallback error was not translated: %s", response.Body.String())
			}
			if test.name == "HTML" && !strings.Contains(response.Body.String(), `<html lang="es" dir="ltr">`) {
				t.Fatalf("fallback page language metadata is incorrect: %s", response.Body.String())
			}
		})
	}
}

func TestRegisteredServerPagesConformToSharedPageContract(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Secrets.Server.Token = "adm_0123456789abcdefghijklmnopqrstuv" })
	server.SetDebug(true)
	pages := []struct {
		path       string
		statusCode int
	}{
		{path: "/", statusCode: http.StatusOK},
		{path: "/search", statusCode: http.StatusOK},
		{path: "/server/about", statusCode: http.StatusOK},
		{path: "/server/help", statusCode: http.StatusOK},
		{path: "/server/healthz", statusCode: http.StatusOK},
		{path: "/server/privacy", statusCode: http.StatusOK},
		{path: "/server/terms", statusCode: http.StatusOK},
		{path: "/server/security", statusCode: http.StatusOK},
		{path: "/server/security/policy", statusCode: http.StatusOK},
		{path: "/server/security/thanks", statusCode: http.StatusOK},
		{path: "/server/dpo", statusCode: http.StatusOK},
		{path: "/server/contact", statusCode: http.StatusOK},
		{path: "/server/help/mcp", statusCode: http.StatusOK},
		{path: "/server/preferences", statusCode: http.StatusOK},
		{path: "/server/preferences/tokens", statusCode: http.StatusOK},
		{path: "/server/preferences/sync", statusCode: http.StatusOK},
		{path: "/server/docs/swagger", statusCode: http.StatusOK},
		{path: "/server/docs/graphql", statusCode: http.StatusOK},
		{path: "/debug/components", statusCode: http.StatusOK},
	}
	for _, page := range pages {
		t.Run(page.path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, page.path, nil)
			request.Header.Set("Accept", "text/html")
			if page.path == "/debug/components" {
				server.SetDebug(true)
				request.Header.Set("Authorization", "Bearer adm_0123456789abcdefghijklmnopqrstuv")
			}
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != page.statusCode {
				t.Fatalf("GET %s status = %d, want %d, body: %s", page.path, response.Code, page.statusCode, response.Body.String())
			}
			assertPageConformance(t, page.path, response.Body.String())
		})
	}
}

func TestLocaleJSONRouteIsNotRegistered(t *testing.T) {
	server, _ := newTestServer(t)

	request := httptest.NewRequest(http.MethodGet, "/locales/en.json", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("GET /locales/en.json status = %d, want 404", response.Code)
	}

	registered := registeredRouteSet(t, server.Router())
	for key := range registered {
		if strings.HasPrefix(routePath(key), "/locales/") {
			t.Errorf("locale JSON route remains registered: %s", key)
		}
	}
	for _, path := range serverPageRouteRegistry {
		if strings.HasPrefix(path, "/locales/") {
			t.Errorf("locale JSON route remains in server page registry: %s", path)
		}
	}
}

func TestOwnedTokenManagementPageConformsToSharedPageContract(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: token})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("owned token management page status = %d: %s", response.Code, response.Body.String())
	}
	assertPageConformance(t, "/server/preferences/tokens", response.Body.String())
}

func TestGeneratedSEOHeadAndRobotsDirectives(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.SEO.Canonical = "https://canonical.example"
		cfg.Server.SEO.Keywords = []string{"zip", "lookup"}
		cfg.Server.SEO.Author = "Zipcodes Team"
		cfg.Server.SEO.MetaTags = map[string]string{"application-name": "Zipcodes", "robots": "index"}
		cfg.Server.SEO.Verification.Google = "AbCd_123"
		cfg.Server.SEO.Verification.Bing = "bad-verification"
		cfg.Server.SEO.Verification.Custom = []config.SEOVerificationTag{{Name: "norton-safeweb-site-verification", Content: "code-123"}}
	})
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	body := response.Body.String()
	for _, required := range []string{
		`<title>Zipcodes API - United States ZIP code lookup</title>`,
		`name="keywords" content="zip, lookup"`,
		`name="author" content="Zipcodes Team"`,
		`name="application-name" content="Zipcodes"`,
		`name="google-site-verification" content="AbCd_123"`,
		`name="norton-safeweb-site-verification" content="code-123"`,
		`property="og:url" content="https://canonical.example/server/about"`,
		`"@type":"WebSite"`,
		`name="robots" content="index,follow"`,
	} {
		if !strings.Contains(body, required) {
			t.Errorf("SEO head missing %q", required)
		}
	}
	if strings.Contains(body, "bad-verification") || response.Header().Get("X-Robots-Tag") == "noindex, nofollow" {
		t.Fatalf("invalid verification tag or incorrect public-route robots header: %q", response.Header().Get("X-Robots-Tag"))
	}
	private := httptest.NewRecorder()
	privateRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	privateRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(private, privateRequest)
	if private.Code != http.StatusOK || private.Header().Get("X-Robots-Tag") != "noindex, nofollow" || !strings.Contains(private.Body.String(), `name="robots" content="noindex,nofollow"`) {
		t.Fatalf("private route robots directive = status %d header %q", private.Code, private.Header().Get("X-Robots-Tag"))
	}
	api := httptest.NewRecorder()
	server.Router().ServeHTTP(api, httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/90210", nil))
	if api.Code != http.StatusOK || api.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("API robots directive = status %d header %q", api.Code, api.Header().Get("X-Robots-Tag"))
	}
	privateInstance, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.SEO.NoIndex = true })
	public := httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	privateInstance.Router().ServeHTTP(public, request)
	if public.Header().Get("X-Robots-Tag") != "noindex, nofollow" || !strings.Contains(public.Body.String(), `name="robots" content="noindex,nofollow"`) {
		t.Fatalf("private-instance robots directive = header %q", public.Header().Get("X-Robots-Tag"))
	}
}

func TestSiteAnnouncementsRenderAndDismissWithoutJavaScript(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Announcements.Enabled = true
		cfg.Web.Announcements.Messages = []config.WebAnnouncement{
			{ID: "maintenance", Type: "warning", Title: "Maintenance", Message: "Scheduled maintenance", Start: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), End: time.Now().UTC().Add(time.Hour).Format(time.RFC3339), Dismissible: true},
			{ID: "notice", Message: "Service notice", Dismissible: true},
			{ID: "expired", Type: "error", Message: "Expired notice", End: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)},
		}
	})
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html")
	page := httptest.NewRecorder()
	server.Router().ServeHTTP(page, request)
	body := page.Body.String()
	if page.Code != http.StatusOK || strings.Count(body, `class="site-banner site-banner-`) != 2 || !strings.Contains(body, `role="alert" data-announcement-id="maintenance"`) || !strings.Contains(body, `role="status" data-announcement-id="notice"`) || !strings.Contains(body, `action="/server/announcements/dismiss"`) || strings.Contains(body, "Expired notice") {
		t.Fatalf("announcement rendering = %d %s", page.Code, body)
	}
	assertPageConformance(t, "/", body)

	preferences := httptest.NewRecorder()
	server.Router().ServeHTTP(preferences, httptest.NewRequest(http.MethodGet, "/server/preferences", nil))
	if strings.Contains(preferences.Body.String(), "site-banner-dismiss") {
		t.Fatal("preferences page includes an announcement dismissal form")
	}

	var csrf *http.Cookie
	for _, cookie := range page.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrf = cookie
		}
	}
	if csrf == nil {
		t.Fatal("initial page did not set CSRF cookie")
	}
	form := url.Values{"id": {"maintenance"}, "return_to": {"/"}, "csrf_token": {csrf.Value}}
	dismiss := httptest.NewRequest(http.MethodPost, "/server/announcements/dismiss", strings.NewReader(form.Encode()))
	dismiss.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dismiss.AddCookie(csrf)
	dismissResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(dismissResponse, dismiss)
	if dismissResponse.Code != http.StatusSeeOther || dismissResponse.Header().Get("Location") != "/" {
		t.Fatalf("announcement dismissal response = %d Location=%q", dismissResponse.Code, dismissResponse.Header().Get("Location"))
	}
	var dismissed *http.Cookie
	for _, cookie := range dismissResponse.Result().Cookies() {
		if cookie.Name == dismissedAnnouncementsCookie {
			dismissed = cookie
		}
	}
	if dismissed == nil || dismissed.HttpOnly {
		t.Fatal("dismissed announcement cookie is missing or inaccessible to the JS enhancement")
	}
	afterDismiss := httptest.NewRequest(http.MethodGet, "/", nil)
	afterDismiss.Header.Set("Accept", "text/html")
	afterDismiss.AddCookie(dismissed)
	afterDismissResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(afterDismissResponse, afterDismiss)
	if strings.Contains(afterDismissResponse.Body.String(), `data-announcement-id="maintenance"`) {
		t.Fatal("dismissed announcement was rendered again")
	}
}

func TestMetricsEndpointsRequireDistinctServiceTokens(t *testing.T) {
	server, _ := newTestServer(t)
	request := func(path, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, r)
		return response
	}
	for _, path := range []string{"/server/metrics", "/api/v1/server/metrics", "/api/metrics", "/metrics"} {
		response := request(path, "")
		if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("unauthenticated Prometheus response for %s = %d", path, response.Code)
		}
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload["ok"] != false || payload["error"] != "UNAUTHORIZED" || payload["message"] == "" {
			t.Fatalf("unauthenticated Prometheus error envelope for %s = %#v, decode error = %v", path, payload, err)
		}
		if _, exists := payload["details"]; exists {
			t.Fatalf("unauthenticated Prometheus error included empty details for %s: %#v", path, payload)
		}
	}
	secrets := server.config.Secrets.Metrics
	prometheus := request("/server/metrics", secrets.Prometheus.Token)
	if prometheus.Code != http.StatusOK || !strings.Contains(prometheus.Header().Get("Content-Type"), "text/plain") || !strings.Contains(prometheus.Body.String(), "zipcodes_http_requests_total") {
		t.Fatalf("Prometheus response = %d %s", prometheus.Code, prometheus.Body.String())
	}
	if response := request("/server/metrics/grafana", secrets.Prometheus.Token); response.Code != http.StatusUnauthorized {
		t.Fatalf("Prometheus token authorized Grafana service: %d", response.Code)
	} else {
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload["ok"] != false || payload["error"] != "UNAUTHORIZED" {
			t.Fatalf("wrong-service token error envelope = %#v, decode error = %v", payload, err)
		}
	}
	grafana := request("/server/metrics/grafana", secrets.Grafana.Token)
	var dashboard map[string]any
	if grafana.Code != http.StatusOK || json.Unmarshal(grafana.Body.Bytes(), &dashboard) != nil || dashboard["title"] != "Zipcodes Metrics" || dashboard["schemaVersion"] != float64(42) {
		t.Fatalf("Grafana response = %d %s", grafana.Code, grafana.Body.String())
	}
	loki := request("/server/metrics/loki", secrets.Loki.Token.Pull)
	var status map[string]any
	if loki.Code != http.StatusOK || json.Unmarshal(loki.Body.Bytes(), &status) != nil {
		t.Fatalf("Loki response = %d %s", loki.Code, loki.Body.String())
	}
	if len(status) != 5 || status["enabled"] != false || status["state"] != "disabled" || status["queue_depth"] != float64(0) {
		t.Fatalf("Loki delivery status = %#v", status)
	}
	if status["last_success_at"] != nil || status["last_failure_code"] != nil {
		t.Fatalf("disabled Loki status should use null for absent values: %#v", status)
	}
	for _, forbidden := range []string{"streams", "url", "tenant_id", "credentials"} {
		if _, exists := status[forbidden]; exists {
			t.Errorf("Loki status exposed forbidden field %q", forbidden)
		}
	}
	for _, path := range []string{"/server/metrics", "/api/v1/server/metrics", "/api/metrics", "/metrics"} {
		response := request(path+"?token="+secrets.Prometheus.Token, "")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("query-string metrics token response for %s = %d", path, response.Code)
		}
		var payload map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil || payload["ok"] != false || payload["error"] != "BAD_REQUEST" || strings.Contains(response.Body.String(), secrets.Prometheus.Token) {
			t.Fatalf("query-string token error envelope for %s = %#v, decode error = %v", path, payload, err)
		}
	}
}

func TestMetricsRejectQueryTokenWhenUnauthenticatedAccessIsEnabled(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Metrics.Auth.AllowUnauthenticated = true
	})

	request := httptest.NewRequest(http.MethodGet, "/server/metrics?token=private-value", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("query-token response = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if strings.Contains(response.Body.String(), "private-value") {
		t.Fatal("query-token response exposed the rejected token")
	}

	request = httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("firewalled metrics response = %d, want %d", response.Code, http.StatusOK)
	}
}

func TestAPIResponsesUsePublicOrPrivateCachePolicies(t *testing.T) {
	server, _ := newTestServer(t)
	for _, test := range []struct {
		path       string
		cache      string
		varyHeader string
	}{
		{path: "/api/v1/server/about", cache: "public, max-age=60", varyHeader: "Accept-Language"},
		{path: "/api/v1/server/swagger", cache: "public, max-age=60", varyHeader: "Accept-Language"},
		{path: "/api/v1/server/healthz", cache: "public, max-age=60", varyHeader: "Accept"},
		{path: "/api/v1/server/preferences", cache: "no-store"},
		{path: "/api/v1/server/contact", cache: "no-store"},
		{path: "/api/v1/geoip?ip=192.0.2.1", cache: "no-store"},
	} {
		t.Run(test.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			if got := response.Header().Get("Cache-Control"); got != test.cache {
				t.Fatalf("Cache-Control = %q, want %q (status %d)", got, test.cache, response.Code)
			}
			if test.varyHeader != "" && !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), test.varyHeader) {
				t.Fatalf("Vary = %q, want %q", response.Header().Values("Vary"), test.varyHeader)
			}
		})
	}
}

func TestSecurityTxtPreferredLanguagesFollowI18NAndOverlayRules(t *testing.T) {
	t.Run("configured languages put the default first", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Server.I18N = config.InternationalizationConfig{
				DefaultLanguage: "fr", AvailableLanguages: []string{"en", "es", "fr"},
			}
		})
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://public.example.test/.well-known/security.txt", nil))
		if got := response.Body.String(); !strings.Contains(got, "Preferred-Languages: fr,en,es\n") {
			t.Fatalf("security.txt Preferred-Languages missing configured order: %s", got)
		}
	})
	t.Run("single language omits the field", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Server.I18N = config.InternationalizationConfig{
				DefaultLanguage: "fr", AvailableLanguages: []string{"fr"},
			}
		})
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://public.example.test/.well-known/security.txt", nil))
		if strings.Contains(response.Body.String(), "Preferred-Languages:") {
			t.Fatalf("single-language security.txt advertised languages: %s", response.Body.String())
		}
	})
	t.Run("I2P omits the field", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Server.I18N = config.InternationalizationConfig{
				DefaultLanguage: "fr", AvailableLanguages: []string{"en", "es", "fr"},
			}
		})
		host := strings.Repeat("b", 52) + ".b32.i2p"
		server.SetI2PState(true, "sam", "running", host)
		response := httptest.NewRecorder()
		I2PBackendHandler(server.Router()).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/.well-known/security.txt", nil))
		if strings.Contains(response.Body.String(), "Preferred-Languages:") {
			t.Fatalf("I2P security.txt advertised languages: %s", response.Body.String())
		}
	})
	t.Run("I2P omits clearnet contacts", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Web.Security.ReportURL = "https://clearnet.example.test/security"
			cfg.Server.Contact.Security.Email = "security@example.test"
			cfg.Server.Contact.Admin.Email = "admin@example.test"
			cfg.Tor.ContactEmail = "tor@example.onion"
		})
		host := strings.Repeat("b", 52) + ".b32.i2p"
		server.SetI2PState(true, "sam", "running", host)
		response := httptest.NewRecorder()
		I2PBackendHandler(server.Router()).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/.well-known/security.txt", nil))
		body := response.Body.String()
		if response.Code != http.StatusOK || strings.Contains(body, "@") || strings.Contains(body, "clearnet.example.test") || strings.Contains(body, "tor@example.onion") || !strings.Contains(body, "http://"+host+"/server/contact?security_id=") {
			t.Fatalf("I2P security.txt = (%d, %q), want an I2P form contact without email or clearnet URL", response.Code, body)
		}
	})
}

func TestPublicAndAPIEndpoints(t *testing.T) {
	server, _ := newTestServer(t)
	requestIndex := 1
	setRemote := func(request *http.Request) {
		request.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", requestIndex)
		requestIndex++
		if requestIndex > 254 {
			requestIndex = 1
		}
	}
	for _, tc := range []struct {
		method, path, body, contains string
		status                       int
	}{
		{http.MethodGet, "/", "", "Zipcodes", http.StatusOK},
		{http.MethodGet, "/healthz", "", "page you requested does not exist", http.StatusNotFound},
		{http.MethodGet, "/manifest.json", "", "Zipcodes API", http.StatusOK},
		{http.MethodGet, "/favicon.ico", "", "", http.StatusOK},
		{http.MethodGet, "/sitemap.xml", "", "<urlset", http.StatusOK},
		{http.MethodGet, "/feed.xml", "", "<feed", http.StatusOK},
		{http.MethodGet, "/rss.xml", "", "<rss", http.StatusOK},
		{http.MethodGet, "/sw.js", "", "CACHE_NAME", http.StatusOK},
		{http.MethodGet, "/robots.txt", "", "User-agent", http.StatusOK},
		{http.MethodGet, "/security.txt", "", "page you requested does not exist", http.StatusNotFound},
		{http.MethodGet, "/.well-known/security.txt", "", "Preferred-Languages", http.StatusOK},
		{http.MethodGet, "/.well-known/llms.txt", "", "api/v1/zipcodes/search", http.StatusOK},
		{http.MethodGet, "/llms.txt", "", "api/v1/zipcodes/search", http.StatusOK},
		{http.MethodGet, "/.well-known/pgp-key.asc", "", "Page not found", http.StatusNotFound},
		{http.MethodGet, "/server/about", "", "Zipcodes", http.StatusOK},
		{http.MethodGet, "/api/v1", "", "api_version", http.StatusOK},
		{http.MethodGet, "/server/help", "", "Help", http.StatusOK},
		{http.MethodGet, "/server/healthz", "", "Zipcodes API", http.StatusOK},
		{http.MethodGet, "/api/v1/server/healthz", "", "degraded", http.StatusOK},
		{http.MethodGet, "/api/v1/server/healthz.txt", "", "status: degraded", http.StatusOK},
		{http.MethodGet, "/server/privacy", "", "Privacy", http.StatusOK},
		{http.MethodGet, "/server/terms", "", "Terms of Use", http.StatusOK},
		{http.MethodGet, "/server/docs/swagger", "", "API Documentation", http.StatusOK},
		{http.MethodGet, "/server/docs/graphql", "", "GraphQL", http.StatusOK},
		{http.MethodGet, "/graphql", "", "page you requested does not exist", http.StatusNotFound},
		{http.MethodGet, "/api/v1/server/swagger", "", "openapi", http.StatusOK},
		{http.MethodGet, "/me", "", "Your connection", http.StatusOK},
		{http.MethodGet, "/api/v1/search?q=90210", "", "Beverly Hills", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/search?q=90210", "", "Beverly Hills", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/nearby?lat=34.09&lng=-118.40&radius=10", "", "Beverly Hills", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/autocomplete?q=Bev", "", "Beverly Hills", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/stats", "", "total_zipcodes", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/90210", "", "Beverly Hills", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/90210.txt", "", "90210", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/city/Beverly%20Hills", "", "Beverly Hills", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/state/CA", "", "90210", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/random", "", "zip_code", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/random.txt", "", "__bare_primary__", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes/stats.txt", "", "total_zipcodes:", http.StatusOK},
		{http.MethodGet, "/api/v1/zipcodes.json", "", "90210", http.StatusOK},
		{http.MethodGet, "/api/v1/geoip?ip=invalid", "", "GEOIP_LOOKUP_FAILED", http.StatusBadRequest},
		{http.MethodGet, "/api/v1/geoip.txt?ip=invalid", "", "GEOIP_LOOKUP_FAILED", http.StatusBadRequest},
		{http.MethodGet, "/api/v1/geoip?ip=192.0.2.1", "", `"ip": "192.0.2.1"`, http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ zipcodesStats { totalZipcodes } }"}`, "totalZipcodes", http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ apiRoot { name apiVersion links { about health } } }"}`, `"apiVersion": "v1"`, http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ zipcodesCode(code: \"90210\") { zip city state } }"}`, "Beverly Hills", http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ search(q: \"90210\") { results { zip city state } count } }"}`, "Beverly Hills", http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ homepage { title } }"}`, "United States ZIP code lookup", http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ serverAbout { title content format } }"}`, "About Zipcodes", http.StatusOK},
		{http.MethodPost, "/api/v1/server/graphql", `{"query":"{ health { status checks { name status message } stats { name value } } }"}`, `"checks"`, http.StatusOK},
	} {
		t.Run(tc.path, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if !strings.HasPrefix(tc.path, "/api/") {
				request.Header.Set("Accept", "text/html")
			}
			setRemote(request)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			body := response.Body.String()
			if response.Code != tc.status || tc.contains != "__bare_primary__" && !strings.Contains(strings.ToLower(body), strings.ToLower(tc.contains)) {
				t.Fatalf("response = %d %s", response.Code, response.Body.String())
			}
			if tc.contains == "__bare_primary__" && (strings.TrimSpace(body) == "" || strings.Contains(body, "zip:") || strings.Contains(body, "OK:")) {
				t.Fatalf("primary value was not serialized bare: %q", body)
			}
			if response.Header().Get("X-Frame-Options") != "SAMEORIGIN" || response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Content-Security-Policy") == "" || response.Header().Get("X-Request-ID") == "" || response.Header().Get("X-Build") != "test-abc123" {
				t.Fatal("security headers or request ID missing")
			}
			if response.Header().Get("Access-Control-Allow-Origin") == "" {
				t.Fatal("CORS header missing")
			}
		})
	}
	pagePaths := []string{"/", "/search", "/server/about", "/server/help", "/server/healthz", "/server/privacy", "/server/terms", "/server/security", "/server/security/policy", "/server/security/thanks", "/server/dpo", "/server/preferences", "/server/preferences/sync", "/server/preferences/tokens", "/server/docs/swagger", "/server/docs/graphql"}
	for _, page := range serverPageRegistry {
		pagePaths = append(pagePaths, page.Path)
	}
	for _, path := range pagePaths {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		setRemote(request)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		body := response.Body.String()
		assertPageConformance(t, path, body)
		mainMarkup := `<main id="main-content" class="site-main">`
		if path == "/" {
			mainMarkup = `<main id="main-content" class="site-main page-home">`
		}
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/html; charset=utf-8" || strings.Count(body, "<main") != 1 || strings.Count(body, "<h1") != 1 || !strings.Contains(body, mainMarkup) {
			t.Fatalf("page %s does not meet the document shell contract: status=%d", path, response.Code)
		}
		for _, label := range []string{`data-update-available="A new version is available."`, `data-update-now="Update Now"`, `data-update-later="Later"`, `data-update-reload="Reload"`} {
			if !strings.Contains(body, label) {
				t.Errorf("page %s is missing translated update-banner label %q", path, label)
			}
		}
		if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("ETag") != `"test-abc123"` || !strings.Contains(strings.Join(response.Header().Values("Set-Cookie"), "\n"), "zipcodes_build=test-abc123") {
			t.Fatalf("page %s is missing build-aware no-store headers", path)
		}
		if !strings.Contains(body, `rel="icon" href="/favicon.ico"`) {
			t.Fatalf("page %s does not link the favicon", path)
		}
		if strings.Contains(body, "<style") || strings.Contains(body, "style=") || strings.Contains(body, "<script>") || regexp.MustCompile(`\son[a-z]+=`).MatchString(strings.ToLower(body)) {
			t.Fatalf("page %s contains inline style or executable script", path)
		}
		for _, image := range regexp.MustCompile(`<img\b[^>]*>`).FindAllString(body, -1) {
			if !regexp.MustCompile(`\balt=`).MatchString(image) {
				t.Fatalf("page %s contains an image without alt text", path)
			}
		}
		if strings.Contains(body, `method="post"`) && !strings.Contains(body, `name="csrf_token"`) {
			t.Fatalf("page %s contains a POST form without a CSRF field", path)
		}
		if strings.Count(body, "class=\"skip-link\"") < 2 || !strings.Contains(body, "id=\"main-content\"") || !strings.Contains(body, "id=\"navigation\"") {
			t.Fatalf("page %s is missing skip links or shared landmarks", path)
		}
		bodyStart := strings.Index(body, "<body>")
		if bodyStart < 0 {
			t.Fatalf("page %s has no body element", path)
		}
		bodyMarkup := body[bodyStart:]
		bodyOrder := []string{`href="#main-content"`, `href="#navigation"`, `class="banner-dock"`, `class="nav-checkbox"`, `<header class="site-header"`, mainMarkup, `<footer class="site-footer"`, `<nav class="nav-panel"`, `id="toast-container"`, `<script`}
		previous := -1
		for _, marker := range bodyOrder {
			position := strings.Index(bodyMarkup, marker)
			if position <= previous {
				t.Fatalf("page %s violates body chrome order at %q", path, marker)
			}
			previous = position
		}
		if strings.Contains(bodyMarkup, "<body ") || !strings.Contains(bodyMarkup, `class="toast-container" data-toast-position="`) {
			t.Fatalf("page %s places page data on body or omits toast configuration", path)
		}
		mainStart := strings.Index(bodyMarkup, mainMarkup)
		footerStart := strings.Index(bodyMarkup, `<footer class="site-footer"`)
		toastStart := strings.Index(bodyMarkup, `id="toast-container"`)
		if mainStart < 0 || footerStart < 0 || toastStart < 0 || strings.Contains(bodyMarkup[mainStart:footerStart], "<dialog") {
			t.Fatalf("page %s places a dialog inside main or omits page chrome", path)
		}
		toastEnd := strings.Index(bodyMarkup[toastStart:], ">")
		if toastEnd < 0 {
			t.Fatalf("page %s has an incomplete toast region", path)
		}
		toastTag := bodyMarkup[toastStart : toastStart+toastEnd]
		for _, attribute := range []string{`data-toast-duration="`, `data-toast-warning-duration="`} {
			if !strings.Contains(toastTag, attribute) {
				t.Fatalf("page %s toast region is missing %s", path, attribute)
			}
		}
		if dialogStart := strings.Index(bodyMarkup, "<dialog"); dialogStart >= 0 && (dialogStart < toastStart || dialogStart > strings.Index(bodyMarkup, "<script")) {
			t.Fatalf("page %s places a dialog outside the post-toast dialog region", path)
		}
		if firstHeader := strings.Index(body, `<header class="site-header"`); firstHeader >= 0 && strings.Index(body, `class="skip-link"`) > firstHeader {
			t.Fatalf("page %s places skip links after the header", path)
		}
		for _, match := range regexp.MustCompile(`href="([^"]+)"`).FindAllStringSubmatch(body, -1) {
			target, err := url.Parse(match[1])
			if err != nil || target.Scheme != "" || target.Host != "" || !strings.HasPrefix(target.Path, "/") || strings.HasPrefix(target.Path, "//") {
				continue
			}
			linkResponse := httptest.NewRecorder()
			linkRequest := httptest.NewRequest(http.MethodGet, target.RequestURI(), nil)
			setRemote(linkRequest)
			server.Router().ServeHTTP(linkResponse, linkRequest)
			if linkResponse.Code == http.StatusNotFound || linkResponse.Code >= http.StatusInternalServerError {
				t.Fatalf("page %s has a broken internal link %q (status %d)", path, target.RequestURI(), linkResponse.Code)
			}
		}
	}
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{{http.MethodGet, "/this-page-does-not-exist", http.StatusNotFound}, {http.MethodPost, "/server/about", http.StatusMethodNotAllowed}} {
		request := httptest.NewRequest(tc.method, tc.path, nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("error page %s %s status=%d", tc.method, tc.path, response.Code)
		}
		assertPageConformance(t, tc.path, response.Body.String())
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/server/error", nil)
		request.Header.Set("Accept", "text/html")
		server.writeRequestError(response, request, status, http.StatusText(status))
		if response.Code != status {
			t.Fatalf("themed error status = %d, want %d", response.Code, status)
		}
		assertPageConformance(t, "/server/error", response.Body.String())
		if got := response.Header().Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Fatalf("error response X-Robots-Tag = %q, want noindex, nofollow", got)
		}
	}
	for _, page := range serverPageRegistry {
		request := httptest.NewRequest(http.MethodGet, page.Parent, nil)
		setRemote(request)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK || strings.Count(response.Body.String(), `href="`+page.Path+`"`) != 1 {
			t.Fatalf("registered page %s is not linked exactly once from %s", page.Path, page.Parent)
		}
		if page.Parent == "/server/help" {
			apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/help", nil)
			apiResponse := httptest.NewRecorder()
			server.Router().ServeHTTP(apiResponse, apiRequest)
			if apiResponse.Code != http.StatusOK || !strings.Contains(apiResponse.Body.String(), page.Path) {
				t.Fatalf("help JSON omits registered page %s", page.Path)
			}
		}
	}
	searchPage := httptest.NewRecorder()
	searchRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	searchRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(searchPage, searchRequest)
	var csrfCookie *http.Cookie
	for _, cookie := range searchPage.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrfCookie == nil {
		t.Fatal("server-rendered page did not set its CSRF cookie")
	}
	csrfValue := extractFormValue(searchPage.Body.String(), "csrf_token")
	if csrfValue == "" || csrfValue != csrfCookie.Value {
		t.Fatal("rendered CSRF field does not match its cookie")
	}
	themeForm := url.Values{"csrf_token": {csrfValue}, "theme": {"light"}, "consent_form": {"1"}, "consent_preferences": {"true"}}
	themeRequest := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(themeForm.Encode()))
	themeRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	themeRequest.AddCookie(csrfCookie)
	themeResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(themeResponse, themeRequest)
	if themeResponse.Code != http.StatusSeeOther || !strings.Contains(strings.Join(themeResponse.Header().Values("Set-Cookie"), "\n"), "theme=light") {
		t.Fatalf("theme update response = %d %s", themeResponse.Code, strings.Join(themeResponse.Header().Values("Set-Cookie"), "\n"))
	}
	graphqlForm := httptest.NewRecorder()
	graphqlValues := url.Values{"query": {"{ zipcodesStats { totalZipcodes } }"}, "csrf_token": {csrfValue}}
	graphqlRequest := httptest.NewRequest(http.MethodPost, "/server/docs/graphql", strings.NewReader(graphqlValues.Encode()))
	graphqlRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	graphqlRequest.Header.Set("Accept", "text/html")
	graphqlRequest.AddCookie(csrfCookie)
	server.Router().ServeHTTP(graphqlForm, graphqlRequest)
	if graphqlForm.Code != http.StatusOK || !strings.Contains(graphqlForm.Body.String(), "totalZipcodes") {
		t.Fatalf("GraphQL browser form response = %d %s", graphqlForm.Code, graphqlForm.Body.String())
	}
	options := httptest.NewRecorder()
	server.Router().ServeHTTP(options, httptest.NewRequest(http.MethodOptions, "/api/v1/zipcodes/stats", nil))
	if options.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d", options.Code)
	}
	batch := httptest.NewRecorder()
	server.Router().ServeHTTP(batch, httptest.NewRequest(http.MethodPost, "/api/v1/geoip/batch", bytes.NewBufferString(`{"ips":["invalid"]}`)))
	if batch.Code != http.StatusOK || !strings.Contains(batch.Body.String(), "results") {
		t.Fatalf("batch response = %d %s", batch.Code, batch.Body.String())
	}
}

func TestFrontendJSONUsesPairedAPIResponseAndGraphQLRead(t *testing.T) {
	server, _ := newTestServer(t)
	root := httptest.NewRecorder()
	rootRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	rootRequest.Header.Set("Accept", "application/json")
	server.Router().ServeHTTP(root, rootRequest)
	homepage := httptest.NewRecorder()
	server.Router().ServeHTTP(homepage, httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil))
	if root.Code != http.StatusOK || homepage.Code != root.Code || root.Body.String() != homepage.Body.String() {
		t.Fatalf("root JSON = %d %s; homepage API = %d %s", root.Code, root.Body.String(), homepage.Code, homepage.Body.String())
	}

	for _, rawQuery := range []string{"", "?ip=192.0.2.1", "?ip=invalid"} {
		pageResponse := httptest.NewRecorder()
		pageRequest := httptest.NewRequest(http.MethodGet, "/geoip"+rawQuery, nil)
		pageRequest.Header.Set("Accept", "application/json")
		pageRequest.RemoteAddr = "192.0.2.25:4321"
		server.Router().ServeHTTP(pageResponse, pageRequest)
		apiResponse := httptest.NewRecorder()
		apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/geoip"+rawQuery, nil)
		apiRequest.RemoteAddr = "192.0.2.25:4321"
		server.Router().ServeHTTP(apiResponse, apiRequest)
		if pageResponse.Code != apiResponse.Code || pageResponse.Body.String() != apiResponse.Body.String() {
			t.Fatalf("GeoIP page query %q = %d %s; API = %d %s", rawQuery, pageResponse.Code, pageResponse.Body.String(), apiResponse.Code, apiResponse.Body.String())
		}
	}
	for _, rawQuery := range []string{"", "?ip=192.0.2.1", "?ip=invalid"} {
		pageResponse := httptest.NewRecorder()
		pageRequest := httptest.NewRequest(http.MethodGet, "/me"+rawQuery, nil)
		pageRequest.Header.Set("Accept", "application/json")
		pageRequest.RemoteAddr = "192.0.2.25:4321"
		server.Router().ServeHTTP(pageResponse, pageRequest)
		apiResponse := httptest.NewRecorder()
		apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/me"+rawQuery, nil)
		apiRequest.RemoteAddr = "192.0.2.25:4321"
		server.Router().ServeHTTP(apiResponse, apiRequest)
		if pageResponse.Code != apiResponse.Code || pageResponse.Body.String() != apiResponse.Body.String() {
			t.Fatalf("me page query %q = %d %s; API = %d %s", rawQuery, pageResponse.Code, pageResponse.Body.String(), apiResponse.Code, apiResponse.Body.String())
		}
	}

	page := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/search?q=90210", nil)
	pageRequest.Header.Set("Accept", "application/json")
	server.Router().ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("search page JSON status = %d: %s", page.Code, page.Body.String())
	}

	api := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=90210", nil)
	server.Router().ServeHTTP(api, apiRequest)
	if api.Code != http.StatusOK || api.Body.String() != page.Body.String() {
		t.Fatalf("paired API response = %d %s; page response = %d %s", api.Code, api.Body.String(), page.Code, page.Body.String())
	}
	pageError := httptest.NewRecorder()
	pageErrorRequest := httptest.NewRequest(http.MethodGet, "/search?radius=invalid&lat=34.09&lng=-118.40", nil)
	pageErrorRequest.Header.Set("Accept", "application/json")
	server.Router().ServeHTTP(pageError, pageErrorRequest)
	apiError := httptest.NewRecorder()
	server.Router().ServeHTTP(apiError, httptest.NewRequest(http.MethodGet, "/api/v1/search?radius=invalid&lat=34.09&lng=-118.40", nil))
	if apiError.Code != pageError.Code || apiError.Body.String() != pageError.Body.String() {
		t.Fatalf("paired API error = %d %s; page error = %d %s", apiError.Code, apiError.Body.String(), pageError.Code, pageError.Body.String())
	}
	if strings.Contains(apiError.Body.String(), `"details"`) {
		t.Fatalf("unstructured search error unexpectedly contains details: %s", apiError.Body.String())
	}

	graphqlResponse := httptest.NewRecorder()
	graphqlRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ search(q: \"90210\") { results { zip city state } nearby { zipcode { zip } distanceMiles } count stats { totalZipcodes totalCities totalStates } } }"}`))
	graphqlRequest.Header.Set("Content-Type", "application/json")
	server.Router().ServeHTTP(graphqlResponse, graphqlRequest)
	if graphqlResponse.Code != http.StatusOK || !strings.Contains(graphqlResponse.Body.String(), `"city": "Beverly Hills"`) || !strings.Contains(graphqlResponse.Body.String(), `"count": 1`) {
		t.Fatalf("search GraphQL response = %d %s", graphqlResponse.Code, graphqlResponse.Body.String())
	}
	numericSearchResponse := httptest.NewRecorder()
	numericSearchRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ search(radius: 5.0, lat: 34.0901, lng: -118.4065) { results { zip } nearby { zipcode { zip } } count } }"}`))
	numericSearchRequest.Header.Set("Content-Type", "application/json")
	server.Router().ServeHTTP(numericSearchResponse, numericSearchRequest)
	if numericSearchResponse.Code != http.StatusOK || !strings.Contains(numericSearchResponse.Body.String(), `"zip": "90210"`) {
		t.Fatalf("numeric search GraphQL response = %d %s", numericSearchResponse.Code, numericSearchResponse.Body.String())
	}
}

func TestVersionedAPIRootRedirectsTrailingSlash(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusMovedPermanently {
		t.Fatalf("trailing slash status = %d, want %d", response.Code, http.StatusMovedPermanently)
	}
	if got := response.Header().Get("Location"); got != "/api/v1" {
		t.Fatalf("trailing slash redirect = %q, want /api/v1", got)
	}
}

func TestOpenAPIDescribesVersionedAPIRoot(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("OpenAPI status = %d", response.Code)
	}
	var document struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatalf("decode OpenAPI document: %v", err)
	}
	operation := document.Paths["/"]["get"]
	if operation == nil || operation["operationId"] != "getApiRoot" {
		t.Fatalf("OpenAPI API-root operation = %#v", operation)
	}
	responses := operation["responses"].(map[string]any)
	success := responses["200"].(map[string]any)
	content := success["content"].(map[string]any)
	jsonContent := content["application/json"].(map[string]any)
	schema := jsonContent["schema"].(map[string]any)
	if schema["$ref"] != "#/components/schemas/APIRootResponse" {
		t.Fatalf("OpenAPI API-root response schema = %#v", schema)
	}
}

func TestCORSResolutionAndCredentials(t *testing.T) {
	t.Run("wildcard never sends credentials", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Server.CORS.AllowedOrigins = []string{"*"}
			cfg.Server.CORS.AllowCredentials = true
		})
		request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/stats", nil)
		request.Header.Set("Origin", "https://unlisted.example.test")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Header().Get("Access-Control-Allow-Origin") != "*" || response.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("wildcard CORS headers = %#v", response.Header())
		}
	})
	t.Run("configured origin can use credentials", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Server.CORS.AllowedOrigins = []string{"https://app.example.test", "https://admin.example.test"}
			cfg.Server.CORS.AllowCredentials = true
		})
		request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/stats", nil)
		request.Header.Set("Origin", "https://admin.example.test")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Header().Get("Access-Control-Allow-Origin") != "https://admin.example.test" || response.Header().Get("Access-Control-Allow-Credentials") != "true" || !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "Origin") {
			t.Fatalf("explicit CORS headers = %#v", response.Header())
		}
	})
	t.Run("unlisted origin denied", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.CORS.AllowedOrigins = []string{"https://app.example.test"} })
		request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/stats", nil)
		request.Header.Set("Origin", "https://attacker.example.test")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Header().Get("Access-Control-Allow-Origin") != "" || response.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("unlisted origin received CORS headers = %#v", response.Header())
		}
	})
	t.Run("empty entry disables CORS", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.CORS.AllowedOrigins = []string{""} })
		request := httptest.NewRequest(http.MethodOptions, "/api/v1/zipcodes/stats", nil)
		request.Header.Set("Origin", "https://app.example.test")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("disabled CORS preflight = %d %#v", response.Code, response.Header())
		}
	})
}

func TestCORSLearnsOnlyTrustedProxyHosts(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.CORS.AllowedOrigins = nil })
	request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/stats", nil)
	request.RemoteAddr = "10.2.3.4:8080"
	request.Header.Set("X-Forwarded-Host", "api.example.test")
	request.Header.Set("Origin", "https://api.example.test")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	policy := response.Header().Get("Content-Security-Policy")
	if response.Header().Get("Access-Control-Allow-Origin") != "https://api.example.test" {
		t.Fatalf("trusted proxy origin was not learned: %#v", response.Header())
	}
	for _, directive := range []string{"connect-src", "frame-ancestors", "form-action"} {
		if !strings.Contains(policy, directive+" 'self' https://api.example.test") {
			t.Errorf("trusted proxy origin was not added to CSP %s: %s", directive, policy)
		}
	}

	untrusted := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/stats", nil)
	untrusted.RemoteAddr = "203.0.113.8:8080"
	untrusted.Header.Set("X-Forwarded-Host", "attacker.example.test")
	untrusted.Header.Set("Origin", "https://attacker.example.test")
	denied := httptest.NewRecorder()
	server.Router().ServeHTTP(denied, untrusted)
	if denied.Header().Get("Access-Control-Allow-Origin") != "" || strings.Contains(denied.Header().Get("Content-Security-Policy"), "https://attacker.example.test") {
		t.Fatalf("untrusted forwarded host was learned: %#v", denied.Header())
	}
}

func assertPageConformance(t *testing.T, path, source string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		t.Fatalf("page %s is not parseable HTML: %v", path, err)
	}
	var nodes []*html.Node
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		nodes = append(nodes, node)
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	for _, node := range nodes {
		if node.Type == html.TextNode && !hasUntranslatedAncestor(node) {
			assertHumanText(t, path, node.Data)
		}
	}
	count := func(tag string) int {
		n := 0
		for _, node := range nodes {
			if node.Type == html.ElementNode && node.Data == tag {
				n++
			}
		}
		return n
	}
	if count("main") != 1 || count("h1") != 1 {
		t.Fatalf("page %s must have exactly one main and h1", path)
	}
	containers := 0
	var mainNode *html.Node
	var bodyNode *html.Node
	for _, node := range nodes {
		if node.Type != html.ElementNode {
			continue
		}
		if node.Data == "main" {
			mainNode = node
		}
		if node.Data == "body" {
			bodyNode = node
		}
		if hasClass(node, "container") {
			containers++
			modifiers := 0
			for _, modifier := range []string{"container-sm", "container-md", "container-lg"} {
				if hasClass(node, modifier) {
					modifiers++
				}
			}
			if path == "/" && modifiers != 0 {
				t.Fatalf("homepage container must follow the exact Homepage Rendering markup without a width modifier")
			}
			if path != "/" && modifiers != 1 {
				t.Fatalf("page %s container must have exactly one shared width modifier", path)
			}
		}
		if path != "/debug/components" && node.Data == "section" && hasClass(node, "section-card") && countClassDescendants(node, "btn-primary") > 1 {
			t.Fatalf("page %s section card has more than one primary action", path)
		}
	}
	if containers != 1 || mainNode == nil || !hasDescendantClass(mainNode, "container") {
		t.Fatalf("page %s must use one shared container inside main", path)
	}
	if path == "/" {
		heroCount := 0
		for _, node := range nodes {
			if node.Type != html.ElementNode {
				continue
			}
			if node.Data == "header" && hasClass(node, "page-header") {
				if !hasClass(node, "page-header--hero") || !hasClass(node, "text-center") || !hasClass(node, "stack") {
					t.Fatal("homepage lead must use the hero, centered, and stack classes")
				}
				heroCount++
			}
			if node.Data == "section" && strings.HasPrefix(attrValue(node, "id"), "homepage-section-") {
				if !hasClass(node, "stack") || hasClass(node, "section-card") {
					t.Fatal("homepage sections must use the stack layout without a card")
				}
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					if child.Type == html.ElementNode && child.Data == "h2" && !hasClass(child, "text-center") {
						t.Fatal("homepage section headings must be centered")
					}
					if child.Type == html.ElementNode && child.Data == "p" && (!hasClass(child, "text-muted") || !hasClass(child, "text-center")) {
						t.Fatal("homepage section descriptions must use centered muted text")
					}
				}
			}
		}
		if heroCount != 1 {
			t.Fatalf("homepage must have exactly one hero lead, got %d", heroCount)
		}
	}
	canonicalCount := 0
	robotsCount := 0
	for _, node := range nodes {
		if node.Type == html.ElementNode && node.Data == "link" && attrValue(node, "rel") == "canonical" {
			canonicalCount++
			canonicalURL, err := url.Parse(attrValue(node, "href"))
			if err != nil || !canonicalURL.IsAbs() || canonicalURL.Host == "" {
				t.Fatalf("page %s has a non-absolute canonical URL %q", path, attrValue(node, "href"))
			}
		}
		if node.Type == html.ElementNode && node.Data == "meta" && attrValue(node, "name") == "robots" {
			robotsCount++
		}
	}
	if canonicalCount != 1 {
		t.Fatalf("page %s must have exactly one canonical URL", path)
	}
	if robotsCount != 1 {
		t.Fatalf("page %s must have exactly one robots directive", path)
	}
	labels := map[string]bool{}
	var mainHeader *html.Node
	focusables := make([]*html.Node, 0, 8)
	for _, node := range nodes {
		if node.Type != html.ElementNode {
			continue
		}
		attrs := make(map[string]string, len(node.Attr))
		for _, attr := range node.Attr {
			attrs[attr.Key] = attr.Val
			if strings.HasPrefix(strings.ToLower(attr.Key), "on") {
				t.Fatalf("page %s has executable event attribute %s", path, attr.Key)
			}
			if attr.Key == "style" {
				t.Fatalf("page %s has inline styles", path)
			}
			if attr.Key == "aria-label" || attr.Key == "title" {
				assertHumanText(t, path, attr.Val)
			}
		}
		if (node.Data == "a" || node.Data == "button") && strings.TrimSpace(nodeText(node)) == "" && !hasNamedImageDescendant(node) &&
			(strings.TrimSpace(attrs["aria-label"]) == "" || strings.TrimSpace(attrs["title"]) == "") {
			t.Fatalf("page %s has an icon-only %s without both an aria-label and title (class=%q href=%q)", path, node.Data, attrs["class"], attrs["href"])
		}
		if node.Data == "label" {
			if id := attrs["for"]; id != "" {
				labels[id] = true
			}
		}
		if node.Data == "header" && hasClass(node, "site-header") {
			mainHeader = node
		}
		if node.Data == "h1" && !hasClass(node, "page-title") {
			t.Fatalf("page %s h1 must use the shared page-title class", path)
		}
		if node.Data == "button" && !isSharedButtonComponent(node, attrs) {
			t.Fatalf("page %s button %q class=%q must use the shared .btn component", path, strings.TrimSpace(nodeText(node)), attrs["class"])
		}
		if path != "/debug/components" && node.Data == "section" && hasClass(node, "section-card") {
			labelID := attrs["aria-labelledby"]
			if labelID == "" || !hasDescendantWithID(node, "h2", labelID) || countDescendants(node, "h2") != 1 {
				t.Fatalf("page %s has a section card without a matching h2 label", path)
			}
			if hasClassAncestor(node, "section-card") {
				t.Fatalf("page %s nests a section card inside another card", path)
			}
		}
		if path != "/" && path != "/debug/components" && node.Data == "h2" && !hasClassAncestor(node, "section-card") {
			t.Fatalf("page %s has an h2 outside a section card", path)
		}
		if node.Data == "a" || node.Data == "button" || node.Data == "select" || node.Data == "textarea" || node.Data == "input" && attrs["type"] != "hidden" {
			if attrValue(node, "tabindex") != "-1" {
				focusables = append(focusables, node)
			}
		}
		if node.Data == "img" && !hasAttr(node, "alt") {
			t.Fatalf("page %s has an image without alt text", path)
		}
		if node.Data == "style" {
			t.Fatalf("page %s has a style element", path)
		}
		if node.Data == "script" && attrs["type"] != "application/ld+json" && node.FirstChild != nil && strings.TrimSpace(node.FirstChild.Data) != "" {
			t.Fatalf("page %s has an executable inline script", path)
		}
		if node.Data == "table" {
			if !hasDescendant(node, "thead") || !hasClassAncestor(node, "table-wrapper") || !hasScopedColumnHeader(node) {
				t.Fatalf("page %s has a table without a thead, scoped column header, or .table-wrapper", path)
			}
			if !hasAccessibleTableTitle(node) {
				t.Fatalf("page %s has a table without a caption or heading", path)
			}
		}
		if node.Data == "form" && strings.EqualFold(attrs["method"], "post") && !hasDescendantNamedInput(node, "csrf_token") {
			t.Fatalf("page %s has a POST form without csrf_token", path)
		}
	}
	if mainHeader == nil {
		t.Fatalf("page %s has no shared header", path)
	}
	bodyChildren := elementChildren(bodyNode)
	if bodyNode == nil || len(bodyChildren) < 2 || bodyChildren[0].Data != "a" || !hasClass(bodyChildren[0], "skip-link") || bodyChildren[1].Data != "a" || !hasClass(bodyChildren[1], "skip-link") {
		t.Fatalf("page %s skip links are not the first body elements", path)
	}
	children := elementChildren(mainHeader)
	if (len(children) != 4 && len(children) != 5) || children[0].Data != "a" || attrValue(children[0], "class") != "site-brand" || children[1].Data != "nav" || attrValue(children[1], "class") != "nav-links" || children[2].Data != "label" || attrValue(children[2], "class") != "nav-toggle" || children[3].Data != "div" || attrValue(children[3], "class") != "site-header-actions" {
		t.Fatalf("page %s does not follow the shared header element order", path)
	}
	if len(children) == 5 && (children[4].Data != "div" || attrValue(children[4], "class") != "site-banner") {
		t.Fatalf("page %s operator header content is not the final header child", path)
	}
	headerActions := elementChildren(children[3])
	if path == "/server/preferences" {
		if len(headerActions) != 1 || headerActions[0].Data != "a" {
			t.Fatalf("page %s must omit the header theme form", path)
		}
	} else if len(headerActions) != 2 || headerActions[0].Data != "a" || headerActions[1].Data != "form" {
		t.Fatalf("page %s header actions must contain preferences then theme form", path)
	}
	if len(focusables) < 2 || attrValue(focusables[0], "class") != "skip-link" || attrValue(focusables[1], "class") != "skip-link" {
		t.Fatalf("page %s skip links are not the first focusable elements", path)
	}
	breadcrumbLinks := 0
	for _, node := range nodes {
		if node.Type == html.ElementNode && node.Data == "nav" && hasClass(node, "breadcrumb") {
			for _, link := range elementChildren(node) {
				if link.Data == "a" {
					breadcrumbLinks++
				}
			}
		}
	}
	parent := ""
	for _, page := range serverPageRegistry {
		if page.Path == path {
			parent = page.Parent
			break
		}
	}
	if parent == "" && (path == "/server/security/policy" || path == "/server/security/thanks" || strings.HasPrefix(path, "/server/security/report/")) {
		parent = "/server/security"
	}
	if parent == "" && (path == "/server/preferences" || path == "/server/help") && breadcrumbLinks != 0 || parent != "" && breadcrumbLinks != 1 {
		t.Fatalf("page %s has %d breadcrumb links; expected hub %q", path, breadcrumbLinks, parent)
	}
	for _, node := range nodes {
		if node.Type != html.ElementNode || (node.Data != "input" && node.Data != "select" && node.Data != "textarea") {
			continue
		}
		if attrValue(node, "type") == "hidden" {
			continue
		}
		if hasClassAncestor(node, "visually-hidden") {
			continue
		}
		id := attrValue(node, "id")
		if attrValue(node, "aria-label") == "" && attrValue(node, "aria-labelledby") == "" && (id == "" || !labels[id]) && !hasAncestorNamed(node, "label") {
			t.Fatalf("page %s has an unlabeled %s control", path, node.Data)
		}
		controlType := strings.ToLower(attrValue(node, "type"))
		if node.Data == "input" && (controlType == "checkbox" || controlType == "radio") {
			if id != "nav-toggle" && !hasClassAncestor(node, "check") && !hasClassAncestor(node, "toggle") {
				t.Fatalf("page %s choice control %q must use the shared .check or .toggle component", path, attrValue(node, "name"))
			}
			continue
		}
		if !hasClass(node, "input") || !hasClassAncestor(node, "form-group") {
			t.Fatalf("page %s %s control %q must use .form-group and .input", path, node.Data, attrValue(node, "name"))
		}
	}
}

func isSharedButtonComponent(node *html.Node, attrs map[string]string) bool {
	return hasClass(node, "btn") || hasClass(node, "copy-btn") || attrs["role"] == "radio" && hasClass(node, "tile")
}

func hasDescendantWithID(node *html.Node, tag, id string) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == tag && attrValue(child, "id") == id {
			return true
		}
		if hasDescendantWithID(child, tag, id) {
			return true
		}
	}
	return false
}

func countDescendants(node *html.Node, tag string) int {
	count := 0
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == tag {
			count++
		}
		count += countDescendants(child, tag)
	}
	return count
}

func hasDescendantClass(node *html.Node, class string) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && hasClass(child, class) {
			return true
		}
		if hasDescendantClass(child, class) {
			return true
		}
	}
	return false
}

func countClassDescendants(node *html.Node, class string) int {
	count := 0
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && hasClass(child, class) {
			count++
		}
		count += countClassDescendants(child, class)
	}
	return count
}

func hasClass(node *html.Node, class string) bool {
	for _, attr := range node.Attr {
		if attr.Key != "class" {
			continue
		}
		for _, value := range strings.Fields(attr.Val) {
			if value == class {
				return true
			}
		}
	}
	return false
}

func elementChildren(node *html.Node) []*html.Node {
	var children []*html.Node
	if node == nil {
		return children
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode {
			children = append(children, child)
		}
	}
	return children
}

func hasAttr(node *html.Node, key string) bool {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return true
		}
	}
	return false
}

func isPotentiallyFocusable(node *html.Node) bool {
	if node == nil || node.Type != html.ElementNode {
		return false
	}
	if hasAttr(node, "disabled") && (node.Data == "button" || node.Data == "input" || node.Data == "select" || node.Data == "textarea") {
		return false
	}
	if node.Data == "input" && strings.EqualFold(attrValue(node, "type"), "hidden") {
		return false
	}
	if hasAttr(node, "tabindex") {
		return true
	}
	switch node.Data {
	case "a", "area":
		return hasAttr(node, "href")
	case "button", "input", "select", "textarea", "iframe", "object", "embed", "summary":
		return true
	case "audio", "video":
		return hasAttr(node, "controls")
	}
	if hasAttr(node, "contenteditable") {
		value := strings.ToLower(strings.TrimSpace(attrValue(node, "contenteditable")))
		return value == "" || value == "true" || value == "plaintext-only"
	}
	return false
}

func attrValue(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

var keyShapedVisibleText = regexp.MustCompile(`^(?:[a-z_][a-z0-9_]*\.)+[a-z_][a-z0-9_]*$`)
var sectionKeyPrefix = regexp.MustCompile(`^[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*`)
var placeholderText = regexp.MustCompile(`(?i)\b(?:undefined|null|nan)\b|\{\{|\[object`)

func hasUntranslatedAncestor(node *html.Node) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if parent.Type != html.ElementNode {
			continue
		}
		if parent.Data == "code" {
			return true
		}
		for _, attr := range parent.Attr {
			if attr.Key == "translate" && strings.EqualFold(strings.TrimSpace(attr.Val), "no") {
				return true
			}
		}
	}
	return false
}

func hasNamedImageDescendant(node *html.Node) bool {
	if node.Type == html.ElementNode && node.Data == "img" && strings.TrimSpace(attrValue(node, "alt")) != "" {
		return true
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if hasNamedImageDescendant(child) {
			return true
		}
	}
	return false
}

func assertHumanText(t *testing.T, page, value string) {
	t.Helper()
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	if keyShapedVisibleText.MatchString(value) || sectionKeyPrefix.MatchString(value) || placeholderText.MatchString(value) {
		t.Fatalf("page %s exposes untranslated or placeholder text %q", page, value)
	}
}

func hasDescendant(node *html.Node, tag string) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == tag || hasDescendant(child, tag) {
			return true
		}
	}
	return false
}

func findElement(node *html.Node, tag string) *html.Node {
	if node == nil {
		return nil
	}
	if node.Type == html.ElementNode && node.Data == tag {
		return node
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := findElement(child, tag); found != nil {
			return found
		}
	}
	return nil
}

func nearestLabelText(root, target *html.Node) string {
	var labelText string
	id := attrValue(target, "id")
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil || labelText != "" {
			return
		}
		if node.Type == html.ElementNode && node.Data == "label" && (containsNode(node, target) || id != "" && attrValue(node, "for") == id) {
			labelText = nodeText(node)
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	if strings.Contains(strings.ToLower(labelText), "required") {
		return labelText
	}
	return ""
}

func containsNode(root, target *html.Node) bool {
	if root == target {
		return true
	}
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if containsNode(child, target) {
			return true
		}
	}
	return false
}

func nodeText(node *html.Node) string {
	if node == nil {
		return ""
	}
	if node.Type == html.TextNode {
		return node.Data
	}
	var text strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		text.WriteString(nodeText(child))
	}
	return text.String()
}

func hasScopedColumnHeader(node *html.Node) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == "th" && attrValue(child, "scope") == "col" || hasScopedColumnHeader(child) {
			return true
		}
	}
	return false
}

func hasAccessibleTableTitle(table *html.Node) bool {
	if hasDescendant(table, "caption") {
		return true
	}
	for parent := table.Parent; parent != nil; parent = parent.Parent {
		for child := parent.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode && (child.Data == "h2" || child.Data == "h3" || child.Data == "h4") {
				return true
			}
		}
		if parent.Data == "section" || parent.Data == "main" {
			return false
		}
	}
	return false
}

func hasDescendantNamedInput(node *html.Node, name string) bool {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type == html.ElementNode && child.Data == "input" && attrValue(child, "name") == name || hasDescendantNamedInput(child, name) {
			return true
		}
	}
	return false
}

func hasClassAncestor(node *html.Node, class string) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		for _, value := range strings.Fields(attrValue(parent, "class")) {
			if value == class {
				return true
			}
		}
	}
	return false
}

func hasAncestorNamed(node *html.Node, name string) bool {
	for parent := node.Parent; parent != nil; parent = parent.Parent {
		if parent.Type == html.ElementNode && parent.Data == name {
			return true
		}
	}
	return false
}

func TestFaviconIsICO(t *testing.T) {
	server, _ := newTestServer(t)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	body := response.Body.Bytes()
	if response.Code != http.StatusOK || len(body) < 22 || !bytes.Equal(body[:4], []byte{0, 0, 1, 0}) {
		t.Fatalf("favicon response is not ICO: status=%d bytes=%d", response.Code, len(body))
	}
}

func TestSyndicationFeedsAreEmptyAndConditionallyCached(t *testing.T) {
	server, _ := newTestServer(t)
	server.buildDate = "2026-11-23T00:00:00Z"
	for _, tc := range []struct {
		path, contentType, root string
	}{
		{"/feed.xml", "application/atom+xml; charset=utf-8", "<feed"},
		{"/rss.xml", "application/rss+xml; charset=utf-8", "<rss"},
	} {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != tc.contentType || !strings.Contains(response.Body.String(), tc.root) || strings.Contains(response.Body.String(), "<entry>") || strings.Contains(response.Body.String(), "<item>") {
			t.Fatalf("unexpected %s response: %d %s", tc.path, response.Code, response.Body.String())
		}
		var document struct{ XMLName xml.Name }
		if err := xml.Unmarshal(response.Body.Bytes(), &document); err != nil {
			t.Fatalf("invalid XML in %s: %v", tc.path, err)
		}
		etag := response.Header().Get("ETag")
		lastModified := response.Header().Get("Last-Modified")
		if etag == "" || lastModified == "" || response.Header().Get("Cache-Control") != "public, max-age=300" {
			t.Fatalf("cache headers missing for %s", tc.path)
		}
		conditional := httptest.NewRequest(http.MethodGet, tc.path, nil)
		conditional.Header.Set("If-None-Match", etag)
		cached := httptest.NewRecorder()
		server.Router().ServeHTTP(cached, conditional)
		if cached.Code != http.StatusNotModified {
			t.Fatalf("conditional %s response = %d", tc.path, cached.Code)
		}
		modifiedRequest := httptest.NewRequest(http.MethodGet, tc.path, nil)
		modifiedRequest.Header.Set("If-Modified-Since", lastModified)
		modifiedResponse := httptest.NewRecorder()
		server.Router().ServeHTTP(modifiedResponse, modifiedRequest)
		if modifiedResponse.Code != http.StatusNotModified {
			t.Fatalf("Last-Modified conditional %s response = %d", tc.path, modifiedResponse.Code)
		}
		head := httptest.NewRecorder()
		server.Router().ServeHTTP(head, httptest.NewRequest(http.MethodHead, tc.path, nil))
		if head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Fatalf("HEAD %s response = %d body=%q", tc.path, head.Code, head.Body.String())
		}
	}
}

func TestSitemapContainsOnlyPublicFrontendPages(t *testing.T) {
	server, _ := newTestServer(t)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "/server/docs/swagger") || !strings.Contains(body, "/server/help/mcp") || strings.Contains(body, "/server/healthz") || strings.Contains(body, "/server/preferences/") || strings.Contains(body, "/api/") || strings.Contains(body, "/feed.xml") {
		t.Fatalf("sitemap contains non-public routes: status=%d body=%s", response.Code, body)
	}
}

func TestLargeSitemapUsesConfiguredChunks(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.SEO.Sitemap.MaxURLs = 2 })
	index := httptest.NewRecorder()
	server.Router().ServeHTTP(index, httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil))
	if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), "<sitemapindex") || !strings.Contains(index.Body.String(), "/sitemap-1.xml") {
		t.Fatalf("sitemap index = %d %s", index.Code, index.Body.String())
	}
	part := httptest.NewRecorder()
	server.Router().ServeHTTP(part, httptest.NewRequest(http.MethodGet, "/sitemap-1.xml", nil))
	if part.Code != http.StatusOK || strings.Count(part.Body.String(), "<url>") != 2 {
		t.Fatalf("sitemap part = %d %s", part.Code, part.Body.String())
	}
}

func TestURLResolutionAndSitemapUseConfiguredDomain(t *testing.T) {
	t.Setenv("DOMAIN", "zipcodes.test,api.zipcodes.test")
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "http://attacker.invalid/sitemap.xml", nil)
	if got := BuildURL(request, "/server/about"); got != "http://zipcodes.test/server/about" {
		t.Fatalf("BuildURL() = %q", got)
	}
	proxyRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	proxyRequest.RemoteAddr = "10.2.3.4:8080"
	proxyRequest.Header.Set("X-Forwarded-Host", "api.zipcodes.test")
	proxyRequest.Header.Set("X-Forwarded-Proto", "https")
	proxyRequest.Header.Set("X-Forwarded-Port", "443")
	proxyResponse := httptest.NewRecorder()
	server.trustedProxyMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, BuildURL(r, "/server/about"))
	})).ServeHTTP(proxyResponse, proxyRequest)
	if proxyResponse.Body.String() != "https://api.zipcodes.test/server/about" {
		t.Fatalf("trusted proxy URL = %q", proxyResponse.Body.String())
	}
	response := httptest.NewRecorder()
	withListenPort(server.Router(), server.port).ServeHTTP(response, request)
	body := response.Body.String()
	if !strings.Contains(body, "http://zipcodes.test:8080/") || strings.Contains(body, "attacker.invalid") || strings.Contains(body, "/api/") || strings.Contains(body, "<lastmod>") {
		t.Fatalf("unexpected sitemap URLs: %s", body)
	}
	response = httptest.NewRecorder()
	withListenPort(server.Router(), server.port).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil))
	if !strings.Contains(response.Body.String(), `http://zipcodes.test:8080/api/v1`) {
		t.Fatalf("OpenAPI server URL is not absolute and request-safe: %s", response.Body.String())
	}
}

func TestBaseURLMiddlewareAndTemplatePaths(t *testing.T) {
	oldBaseURL := config.Get().Server.BaseURL
	config.Get().Server.BaseURL = "/zipcodes"
	t.Cleanup(func() { config.Get().Server.BaseURL = oldBaseURL })
	if got := pagePath("/server/about"); got != "/zipcodes/server/about" {
		t.Fatalf("pagePath() = %q", got)
	}
	if got := assetURL("/static/css/common.css", "1-abc"); got != "/zipcodes/static/css/common.css?v=1-abc" {
		t.Fatalf("assetURL() = %q", got)
	}
	handler := baseURLMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	}), "/zipcodes")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/zipcodes/server/about", nil))
	if response.Code != http.StatusOK || response.Body.String() != "/server/about" {
		t.Fatalf("prefixed route = %d %q", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/about", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unprefixed route status = %d", response.Code)
	}
}

func TestThemeCycle(t *testing.T) {
	for current, want := range map[string]string{"dark": "light", "light": "auto", "auto": "dark", "": "dark"} {
		if got := nextTheme(current); got != want {
			t.Errorf("nextTheme(%q) = %q, want %q", current, got, want)
		}
	}
}

func TestURLNormalizationMiddleware(t *testing.T) {
	server, _ := newTestServer(t)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/about/?source=test", nil))
	if response.Code != http.StatusMovedPermanently || response.Header().Get("Location") != "/server/about?source=test" {
		t.Fatalf("trailing slash normalization = %d %q", response.Code, response.Header().Get("Location"))
	}
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("root request status = %d", response.Code)
	}
}

func TestThemePreferenceRequiresMatchingCSRFToken(t *testing.T) {
	server, _ := newTestServer(t)
	form := url.Values{"theme": {"light"}, "csrf_token": {"wrong"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.AddCookie(&http.Cookie{Name: "csrf_token", Value: "wrong"})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("CSRF failure status = %d", response.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode CSRF failure response: %v", err)
	}
	if body["error"] != "CSRF_FAILED" || body["message"] != "CSRF token validation failed" {
		t.Fatalf("CSRF failure response = %#v", body)
	}
}

func TestGraphQLPlaygroundBearerRequestBypassesBrowserCSRF(t *testing.T) {
	server, _ := newTestServer(t)
	form := url.Values{"query": {"{ zipcodesStats { totalZipcodes } }"}}
	request := httptest.NewRequest(http.MethodPost, "/server/docs/graphql", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Authorization", "Bearer client-token")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "totalZipcodes") {
		t.Fatalf("Bearer GraphQL browser request = %d %s", response.Code, response.Body.String())
	}
}

func extractFormValue(markup, name string) string {
	marker := `name="` + name + `" value="`
	start := strings.Index(markup, marker)
	if start < 0 {
		return ""
	}
	start += len(marker)
	end := strings.IndexByte(markup[start:], '"')
	if end < 0 {
		return ""
	}
	return markup[start : start+end]
}

func TestPreferencesLanguageSelectorRequiresConsentAndSupportsAutomatic(t *testing.T) {
	server, _ := newTestServer(t)
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(pageResponse, pageRequest)
	page := pageResponse.Body.String()
	if !strings.Contains(page, `<select class="input" id="lang" name="lang">`) || !strings.Contains(page, `value="auto"`) || !strings.Contains(page, `Automatic (English)`) || !strings.Contains(page, `value="fr" lang="fr">Français</option>`) {
		t.Fatalf("preferences page is missing the language selector or supported native names: %s", page)
	}
	csrf := extractFormValue(page, "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("preferences page did not provide a matching CSRF field and cookie")
	}
	postLanguage := func(value string, grantConsent bool) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"csrf_token": {csrf}, "lang": {value}}
		if grantConsent {
			form.Set("consent_form", "1")
			form.Set("consent_preferences", "true")
		}
		request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(csrfCookie)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		return response
	}
	blocked := postLanguage("fr", false)
	if blocked.Code != http.StatusSeeOther || !strings.Contains(blocked.Header().Get("Location"), "consent_required=1") {
		t.Fatalf("language change without consent = %d Location=%q", blocked.Code, blocked.Header().Get("Location"))
	}
	for _, cookie := range blocked.Result().Cookies() {
		if cookie.Name == "lang" {
			t.Fatalf("language was written without Preferences consent: %#v", cookie)
		}
	}
	selected := postLanguage("fr", true)
	if selected.Code != http.StatusSeeOther {
		t.Fatalf("language change status = %d, want %d", selected.Code, http.StatusSeeOther)
	}
	var languageCookie *http.Cookie
	for _, cookie := range selected.Result().Cookies() {
		if cookie.Name == "lang" {
			languageCookie = cookie
		}
	}
	if languageCookie == nil || languageCookie.Value != "fr" || !languageCookie.HttpOnly {
		t.Fatalf("selected language cookie = %#v, want HttpOnly lang=fr", languageCookie)
	}
	automatic := postLanguage("auto", true)
	for _, cookie := range automatic.Result().Cookies() {
		if cookie.Name == "lang" && cookie.MaxAge < 0 {
			return
		}
	}
	t.Fatal("selecting Automatic did not delete the language cookie")
}

func TestQueryLanguagePersistsOnlyAfterPreferencesConsent(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/about?lang=fr", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `<html lang="fr"`) {
		t.Fatalf("one-shot language request status=%d lang rendering missing", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" {
			t.Fatalf("language link persisted without consent: %#v", cookie)
		}
	}

	request = httptest.NewRequest(http.MethodGet, "/server/about?lang=fr", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	if !preferencesConsent(request) {
		t.Fatalf("test request did not carry valid Preferences consent: %q", request.Header.Get("Cookie"))
	}
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	var languageCookie *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" {
			languageCookie = cookie
		}
	}
	if languageCookie == nil || languageCookie.Value != "fr" || !languageCookie.HttpOnly {
		t.Fatalf("consented language cookie = %#v, headers=%#v, want HttpOnly lang=fr", languageCookie, response.Header())
	}

	request = httptest.NewRequest(http.MethodGet, "/server/about?lang=fr", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	request.Header.Set("Sec-GPC", "1")
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" {
			t.Fatalf("language link persisted with Global Privacy Control enabled: %#v", cookie)
		}
	}
}

func TestLanguagePreferenceCookieMiddlewareWritesWithConsent(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/server/about?lang=fr", nil)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	languagePreferenceCookieMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(response, request)
	if response.Header().Get("X-Language-Debug") != "" {
		t.Fatalf("middleware exposed an undocumented language debug header: %q", response.Header().Get("X-Language-Debug"))
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" && cookie.Value == "fr" && cookie.HttpOnly {
			return
		}
	}
	t.Fatalf("middleware did not set an HttpOnly lang cookie: %#v", response.Result().Cookies())
}

func TestRespondHelpersAndStaticAsset(t *testing.T) {
	server, _ := newTestServer(t)
	assets := []string{"/static/css/common.css", "/static/css/components.css", "/static/css/public.css", "/static/js/app.js", "/static/icons/favicon-16.png", "/static/icons/favicon-32.png", "/static/icons/icon-72.png", "/static/icons/icon-96.png", "/static/icons/icon-128.png", "/static/icons/icon-144.png", "/static/icons/icon-152.png", "/static/icons/icon-192.png", "/static/icons/icon-384.png", "/static/icons/icon-512.png", "/static/icons/icon-maskable-192.png", "/static/icons/icon-maskable-512.png", "/static/icons/icon-180.png", "/static/icons/shortcut-preferences.png", "/static/screenshots/desktop.png", "/static/screenshots/mobile.png"}
	for _, asset := range assets {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset, nil))
		if response.Code != http.StatusOK || response.Header().Get("ETag") == "" {
			t.Fatalf("static asset %s status = %d", asset, response.Code)
		}
		response = httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset+"?v=test-abc123", nil))
		if response.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("versioned asset %s cache policy = %q", asset, response.Header().Get("Cache-Control"))
		}
		response = httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, asset+"?v=stale", nil))
		if response.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("unversioned asset %s cache policy = %q", asset, response.Header().Get("Cache-Control"))
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "zipcodes_build", Value: "old-build"})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Header().Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("build mismatch purge header = %q", response.Header().Get("Clear-Site-Data"))
	}
	response = httptest.NewRecorder()
	respondError(response, http.StatusBadRequest, "bad request")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "bad request") {
		t.Fatalf("error response = %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	respondJSON(response, http.StatusCreated, map[string]string{"ok": "yes"})
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), "yes") {
		t.Fatalf("JSON response = %d %s", response.Code, response.Body.String())
	}
}

func TestPublicAssetsNeverPersistRawOwnerTokens(t *testing.T) {
	asset, err := staticFS.Open("js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := asset.Close(); err != nil {
			t.Errorf("close health.js asset: %v", err)
		}
	}()

	source, err := io.ReadAll(asset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "localStorage") || strings.Contains(string(source), "ownerTokenStorageKey") {
		t.Fatal("public app.js persists or reads a raw owner token from Web Storage")
	}
	if !strings.Contains(string(source), "sessionStorage") {
		t.Fatal("service-worker recovery guard no longer uses its one-time session marker")
	}
	for _, contract := range []string{"isInstalledApp", "showUpdateNotification", "data-update-banner", "dock.dataset.updateAvailable", "dock.dataset.updateNow", "dock.dataset.updateLater", "dock.dataset.updateReload", "updateAccepted", "function reloadOnce()", "response.headers.get('X-Build')", "function hasDirtyForm()", "zipcodes_recovered"} {
		if !strings.Contains(string(source), contract) {
			t.Errorf("public app.js is missing update contract %q", contract)
		}
	}
	for _, literal := range []string{"A new version is available", "Update Now", ">Later<"} {
		if strings.Contains(string(source), literal) {
			t.Errorf("public app.js contains untranslated update label %q", literal)
		}
	}
}

func TestCommonCSSUsesSemanticMainClass(t *testing.T) {
	asset, err := staticFS.Open("css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := asset.Close(); err != nil {
			t.Errorf("close common.css asset: %v", err)
		}
	}()
	source, err := io.ReadAll(asset)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), ".site-main { flex: 1 0 auto; }") || strings.Contains(string(source), "\nmain { flex: 1 0 auto; }") {
		t.Fatalf("common CSS does not use the required semantic main class")
	}
}

func TestBuildStampOnlyAppliesToSuccessfulTopLevelDocuments(t *testing.T) {
	server, _ := newTestServer(t)
	tests := []struct {
		name        string
		method      string
		status      int
		destination string
		mode        string
		wantCookie  bool
		wantPurge   bool
	}{
		{name: "legacy browser navigation", method: http.MethodGet, status: http.StatusOK, wantCookie: true, wantPurge: true},
		{name: "fetch navigation", method: http.MethodGet, status: http.StatusOK, destination: "document", mode: "navigate", wantCookie: true, wantPurge: true},
		{name: "iframe", method: http.MethodGet, status: http.StatusOK, destination: "iframe", mode: "navigate"},
		{name: "fetch request", method: http.MethodGet, status: http.StatusOK, destination: "empty", mode: "cors"},
		{name: "partial fetch metadata", method: http.MethodGet, status: http.StatusOK, mode: "navigate"},
		{name: "head request", method: http.MethodHead, status: http.StatusOK, destination: "document", mode: "navigate"},
		{name: "not found", method: http.MethodGet, status: http.StatusNotFound, destination: "document", mode: "navigate"},
		{name: "redirect", method: http.MethodGet, status: http.StatusSeeOther, destination: "document", mode: "navigate"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/server/about", nil)
			request.AddCookie(&http.Cookie{Name: "zipcodes_build", Value: "old-build"})
			if test.destination != "" {
				request.Header.Set("Sec-Fetch-Dest", test.destination)
			}
			if test.mode != "" {
				request.Header.Set("Sec-Fetch-Mode", test.mode)
			}
			response := httptest.NewRecorder()
			server.setHTMLResponseHeaders(response, request, test.status)
			if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("ETag") != `"test-abc123"` {
				t.Fatalf("HTML cache headers = %q / %q", response.Header().Get("Cache-Control"), response.Header().Get("ETag"))
			}
			hasCookie := strings.Contains(strings.Join(response.Header().Values("Set-Cookie"), "\n"), "zipcodes_build=test-abc123")
			if hasCookie != test.wantCookie {
				t.Errorf("build cookie present=%t, want %t", hasCookie, test.wantCookie)
			}
			hasPurge := response.Header().Get("Clear-Site-Data") != ""
			if hasPurge != test.wantPurge {
				t.Errorf("version purge present=%t, want %t", hasPurge, test.wantPurge)
			}
		})
	}
}

func TestHealthDatabaseFailure(t *testing.T) {
	server, db := newTestServer(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "database is closed") {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
}

func TestHealthReportsShutdownAcrossNegotiatedFormats(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.Healthz.RootAlias = true })
	server.BeginShutdown()
	for _, tc := range []struct {
		name, path, accept, userAgent, contentType, body string
	}{
		{"api_alias_json", "/api/healthz", "application/json", "", "application/json; charset=utf-8", `"status": "shutting_down"`},
		{"api_json", "/api/v1/server/healthz", "application/json", "", "application/json; charset=utf-8", `"status": "shutting_down"`},
		{"api_text", "/api/v1/server/healthz", "text/plain", "", "text/plain; charset=utf-8", "status: shutting_down"},
		{"frontend_json", "/server/healthz", "application/json", "Mozilla/5.0", "application/json; charset=utf-8", `"status": "shutting_down"`},
		{"frontend_text", "/server/healthz", "text/plain", "Mozilla/5.0", "text/plain; charset=utf-8", "Shutting down"},
		{"frontend_html", "/server/healthz", "text/html", "Mozilla/5.0", "text/html; charset=utf-8", "Shutting down"},
		{"root_alias_json", "/healthz", "application/json", "Mozilla/5.0", "application/json; charset=utf-8", `"status": "shutting_down"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			request.Header.Set("Accept", tc.accept)
			request.Header.Set("User-Agent", tc.userAgent)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusServiceUnavailable || response.Header().Get("Content-Type") != tc.contentType || !strings.Contains(response.Body.String(), tc.body) {
				t.Fatalf("response = status %d, content-type %q, body %q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
		})
	}
}

func TestHealthReportsEffectiveModeAndDebugState(t *testing.T) {
	oldMode, oldDebug := mode.Get(), mode.IsDebugEnabled()
	t.Cleanup(func() {
		_ = mode.Set(oldMode.String())
		mode.SetDebugEnabled(oldDebug)
	})
	if err := mode.Initialize("debug"); err != nil {
		t.Fatal(err)
	}
	mode.SetDebugEnabled(false)
	server, _ := newTestServer(t)
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"mode": "debug"`) {
		t.Fatalf("debug mode health = %d %s", response.Code, response.Body.String())
	}
	mode.SetDebugEnabled(true)
	server, _ = newTestServer(t)
	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"mode": "debug [debugging]"`) {
		t.Fatalf("debug-enabled health = %d %s", response.Code, response.Body.String())
	}
}

func TestHealthRootAliasIsConfigurableAndUsesTheFrontendHandler(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.Healthz.RootAlias = true })
	for _, path := range []string{"/server/healthz", "/healthz"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"go_version"`) || !strings.Contains(response.Body.String(), `"checks"`) || !strings.Contains(response.Body.String(), `"cache": "ok"`) || !strings.Contains(response.Body.String(), `"fallback": false`) {
			t.Fatalf("%s JSON health response = %d %s", path, response.Code, response.Body.String())
		}
	}
	textRequest := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	textRequest.Header.Set("Accept", "text/plain")
	textResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(textResponse, textRequest)
	if textResponse.Code != http.StatusOK || !strings.Contains(textResponse.Body.String(), "Database") || !strings.Contains(textResponse.Body.String(), "Rate-limit cache fallback") {
		t.Fatalf("health text response = %d %s", textResponse.Code, textResponse.Body.String())
	}
}

func TestHealthReportsExternalCacheFailureAsDegradedCheck(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Cache.Type = "redis"
		cfg.Secrets.Server.Cache.URL = "redis://127.0.0.1:1"
	})
	t.Cleanup(func() {
		server.cacheCounters.mu.Lock()
		client := server.cacheCounters.client
		server.cacheCounters.client = nil
		server.cacheCounters.mu.Unlock()
		if client != nil {
			_ = client.Close()
		}
	})
	server.RefreshHealth()
	response, _ := server.computeHealthResponse()
	if response.Checks.Cache != "error" || !response.Features.Cache.Fallback || response.Status != "degraded" {
		t.Fatalf("health status=%q cache=%q fallback=%v; want degraded/error/true", response.Status, response.Checks.Cache, response.Features.Cache.Fallback)
	}
	server.healthDataMu.Lock()
	server.healthData.Cache = "ok"
	server.healthData.CacheFallback = true
	server.healthDataMu.Unlock()
	response, _ = server.computeHealthResponse()
	if response.Checks.Cache != "ok" || !response.Features.Cache.Fallback || response.Status != "degraded" {
		t.Fatalf("recovered-cache health status=%q cache=%q fallback=%v; want degraded/ok/true", response.Status, response.Checks.Cache, response.Features.Cache.Fallback)
	}
}

func TestHealthReportsConfigurationDegraded(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Runtime.ConfigurationDegraded = true
	})
	server.RefreshHealth()
	response, _ := server.computeHealthResponse()
	if response.Status != "degraded" {
		t.Fatalf("overall health = %q, want degraded", response.Status)
	}
	found := false
	for _, check := range response.Checks.Datasets {
		if check.Key == "configuration" {
			found = true
			if check.Status != "degraded" {
				t.Fatalf("configuration check = %q, want degraded", check.Status)
			}
		}
	}
	if !found {
		t.Fatal("configuration health check was not reported")
	}
}

func TestHealthReportsDegradedDatabaseMirror(t *testing.T) {
	server, _ := newTestServer(t)
	server.healthDataMu.Lock()
	server.healthData = healthProbeSnapshot{Database: "degraded", DatabaseFallback: true, Cache: "ok", Disk: "ok", Scheduler: "ok", Datasets: []healthCheckResult{{Key: "data_zipcodes", Status: "ok", Critical: true}}}
	server.healthDataMu.Unlock()
	response, healthy := server.computeHealthResponse()
	if !healthy || response.Status != "degraded" || response.Checks.Database != "degraded" || !response.Features.Database.Fallback {
		t.Fatalf("health response status=%q database=%q fallback=%v healthy=%v; want degraded/degraded/true/true", response.Status, response.Checks.Database, response.Features.Database.Fallback, healthy)
	}
}

func TestSecuritySecretsStartupDegradationIsVisibleInHealth(t *testing.T) {
	server, _ := newTestServer(t)
	server.SetSecuritySecretsDegraded(true)
	for _, result := range server.healthRegistry.Results() {
		if result.Key == "security_secrets" {
			if result.Status != "degraded" {
				t.Fatalf("security secrets health status = %q, want degraded", result.Status)
			}
			if got := healthCheckLabel("en", result.Key); got != "Security secrets unavailable" {
				t.Fatalf("security secrets health label = %q", got)
			}
			return
		}
	}
	t.Fatal("security secrets health check was not registered")
}

func TestHealthRefreshCachesFailuresAndHTTPReadsDoNotRunChecks(t *testing.T) {
	server, _ := newTestServer(t)
	checkCalls := 0
	checkStatus := "degraded"
	server.RegisterDatasetHealthCheck("fixture_probe", func() string {
		checkCalls++
		return checkStatus
	})
	server.RefreshHealth()
	if checkCalls != 1 {
		t.Fatalf("health refresh ran dataset check %d times, want once", checkCalls)
	}
	checkStatus = "ok"
	for requestIndex := 0; requestIndex < 2; requestIndex++ {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"fixture_probe": "degraded"`) {
			t.Fatalf("cached health response = %d %s", response.Code, response.Body.String())
		}
	}
	if checkCalls != 1 {
		t.Fatalf("HTTP health requests executed dataset checks; call count = %d", checkCalls)
	}
	server.RefreshHealth()
	if checkCalls != 2 {
		t.Fatalf("second background refresh call count = %d, want 2", checkCalls)
	}
	response, _ := server.buildHealthResponse()
	for _, check := range response.Checks.Datasets {
		if check.Key == "fixture_probe" && check.Status != "ok" {
			t.Fatalf("refreshed dataset status = %q, want ok", check.Status)
		}
	}
}

func TestHealthResponseUsesOneSnapshotUntilRefresh(t *testing.T) {
	server, _ := newTestServer(t)
	server.RefreshHealth()
	getHealth := func() []byte {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("health response status = %d: %s", response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	first := getHealth()
	server.healthStats.mu.Lock()
	server.healthStats.total += 7
	server.healthStats.hourly[time.Now().Unix()/3600] += 7
	server.healthStats.active += 3
	server.healthStats.mu.Unlock()
	second := getHealth()
	var firstResponse, secondResponse healthResponse
	if err := json.Unmarshal(first, &firstResponse); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second, &secondResponse); err != nil {
		t.Fatal(err)
	}
	if secondResponse.Stats.ActiveConns != firstResponse.Stats.ActiveConns+3 {
		t.Fatalf("active connections did not sample per response: first=%d second=%d", firstResponse.Stats.ActiveConns, secondResponse.Stats.ActiveConns)
	}
	firstResponse.Stats.ActiveConns = secondResponse.Stats.ActiveConns
	if !reflect.DeepEqual(firstResponse, secondResponse) {
		t.Fatalf("health fields other than active connections changed before refresh:\nfirst: %s\nsecond: %s", first, second)
	}
	server.RefreshHealth()
	third := getHealth()
	if bytes.Equal(first, third) || !bytes.Contains(third, []byte(`"requests_total": 7`)) || !bytes.Contains(third, []byte(`"active_connections": 4`)) {
		t.Fatalf("health response did not change to the refreshed snapshot: %s", third)
	}
}

func TestHealthRefreshCachesDiskProbeFailureUntilNextRefresh(t *testing.T) {
	server, _ := newTestServer(t)
	server.SetDataDir(filepath.Join(t.TempDir(), "missing"))
	server.RefreshHealth()
	response, healthy := server.buildHealthResponse()
	if healthy || response.Checks.Disk != "error" || response.Status != "unhealthy" {
		t.Fatalf("failed disk probe response = healthy %t status %q disk %q", healthy, response.Status, response.Checks.Disk)
	}
	server.SetDataDir(t.TempDir())
	response, healthy = server.buildHealthResponse()
	if healthy || response.Checks.Disk != "error" {
		t.Fatalf("request unexpectedly reran failed disk probe: healthy %t disk %q", healthy, response.Checks.Disk)
	}
	server.RefreshHealth()
	response, healthy = server.buildHealthResponse()
	if !healthy || response.Checks.Disk != "ok" {
		t.Fatalf("disk recovery was not cached: healthy %t disk %q status %q", healthy, response.Checks.Disk, response.Status)
	}
}

func TestHealthFormatsKeepRequiredFieldsAndProjectStatOrder(t *testing.T) {
	server, _ := newTestServer(t)
	for _, tc := range []struct {
		name, path, accept, contentType string
		want                            []string
		forbid                          string
	}{
		{name: "api json", path: "/api/v1/server/healthz", accept: "application/json", contentType: "application/json; charset=utf-8", want: []string{`"project"`, `"status"`, `"version"`, `"go_version"`, `"build"`, `"uptime"`, `"mode"`, `"db_type": "sqlite"`, `"db_locality": "local"`, `"timestamp"`, `"features"`, `"geoip": "active"`, `"checks"`, `"stats"`, `"requests_total"`, `"requests_24h"`, `"active_connections"`, `"zipcodes_total"`, `"states_total"`}},
		{name: "api text", path: "/api/v1/server/healthz", accept: "text/plain", contentType: "text/plain; charset=utf-8", want: []string{"project.name:", "status:", "version:", "go_version:", "build.commit:", "uptime:", "mode:", "db_type: sqlite", "db_locality: local", "timestamp:", "features.tor:", "features.geoip: active", "checks.database:", "stats.requests_total:", "stats.zipcodes_total:", "stats.states_total:"}},
		{name: "frontend text", path: "/server/healthz", accept: "text/plain", contentType: "text/plain; charset=utf-8", want: []string{"Status", "Version", "Database type", "SQLite", "Database locality", "Local", "Features", "GeoIP", "Always active", "Checks", "Statistics", "ZIP records"}, forbid: "project.name:"},
		{name: "frontend html", path: "/server/healthz", accept: "text/html", contentType: "text/html; charset=utf-8", want: []string{"<h1", "Database type", "SQLite", "Database locality", "Local", "GeoIP", "Always active", "Component checks", "Service statistics", "ZIP records"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			request.Header.Set("Accept", tc.accept)
			request.Header.Set("User-Agent", "Mozilla/5.0")
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != tc.contentType {
				t.Fatalf("health response = %d %q %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
			body := response.Body.String()
			for _, expected := range tc.want {
				if !strings.Contains(body, expected) {
					t.Errorf("health response omitted %q: %s", expected, body)
				}
			}
			if tc.forbid != "" && strings.Contains(body, tc.forbid) {
				t.Errorf("frontend health response contains API field %q", tc.forbid)
			}
			if tc.name == "api json" {
				var payload map[string]json.RawMessage
				if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"project", "status", "version", "go_version", "build", "uptime", "mode", "db_type", "db_locality", "timestamp", "features", "checks", "stats"} {
					if _, exists := payload[key]; !exists {
						t.Errorf("required top-level health field %q is absent", key)
					}
				}
				jsonOrder := []string{`"project"`, `"status"`, `"version"`, `"go_version"`, `"build"`, `"uptime"`, `"mode"`, `"db_type"`, `"db_locality"`, `"timestamp"`, `"features"`, `"checks"`, `"stats"`}
				previous := -1
				for _, key := range jsonOrder {
					index := strings.Index(body, key)
					if index <= previous {
						t.Errorf("health JSON key %s is out of order", key)
					}
					previous = index
				}
				var features map[string]json.RawMessage
				if err := json.Unmarshal(payload["features"], &features); err != nil {
					t.Fatal(err)
				}
				for _, overlay := range []string{"tor", "i2p"} {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(features[overlay], &fields); err != nil {
						t.Fatalf("decode %s health: %v", overlay, err)
					}
					for _, key := range []string{"enabled", "running", "state", "status", "hostname"} {
						if _, exists := fields[key]; !exists {
							t.Errorf("%s health is missing %q", overlay, key)
						}
					}
					if overlay == "i2p" {
						if _, exists := fields["provider"]; !exists {
							t.Error("i2p health is missing provider")
						}
					}
				}
				var timestamp time.Time
				if err := json.Unmarshal(payload["timestamp"], &timestamp); err != nil || timestamp.Nanosecond() != 0 || timestamp.Location() != time.UTC {
					t.Errorf("timestamp = %s, err=%v", payload["timestamp"], err)
				}
				ordered := []string{`"requests_total"`, `"requests_24h"`, `"active_connections"`, `"zipcodes_total"`, `"states_total"`}
				previous = -1
				for _, key := range ordered {
					index := strings.Index(body, key)
					if index <= previous {
						t.Errorf("health stat key %s is out of registration order", key)
					}
					previous = index
				}
				if !regexp.MustCompile(`^(?:[0-9]+s|[0-9]+m|[0-9]+h(?: [0-9]+m)?|[0-9]+d(?: [0-9]+h)?(?: [0-9]+m)?)$`).MatchString(strings.Trim(string(payload["uptime"]), `"`)) {
					t.Errorf("noncanonical compact uptime %s", payload["uptime"])
				}
			}
			if tc.name == "api text" {
				ordered := []string{
					"project.name:", "project.tagline:", "project.description:", "status:", "version:",
					"go_version:", "build.commit:", "build.date:", "uptime:", "mode:", "db_type:", "db_locality:", "timestamp:",
					"features.tor:", "features.i2p:", "features.geoip:", "features.cache.fallback:", "features.zipcodes:",
					"checks.database:", "checks.cache:", "checks.disk:", "checks.scheduler:", "checks.data_zipcodes:",
					"stats.requests_total:", "stats.requests_24h:", "stats.active_connections:", "stats.zipcodes_total:", "stats.states_total:",
				}
				previous := -1
				for _, key := range ordered {
					index := strings.Index(body, key)
					if index <= previous {
						t.Errorf("health text key %s is out of order", key)
					}
					previous = index
				}
				fields := make(map[string]string)
				for _, line := range strings.Split(body, "\n") {
					parts := strings.SplitN(line, ":", 2)
					if len(parts) == 2 {
						fields[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
					}
				}
				if !regexp.MustCompile(`^(?:[0-9]+s|[0-9]+m|[0-9]+h(?: [0-9]+m)?|[0-9]+d(?: [0-9]+h)?(?: [0-9]+m)?)$`).MatchString(fields["uptime"]) {
					t.Errorf("noncanonical API text uptime %q", fields["uptime"])
				}
				for _, key := range []string{"timestamp", "build.date"} {
					parsed, err := time.Parse(time.RFC3339, fields[key])
					if err != nil || parsed.Nanosecond() != 0 || parsed.Location() != time.UTC {
						t.Errorf("noncanonical API text %s %q (err=%v)", key, fields[key], err)
					}
				}
			}
			if tc.name == "frontend text" {
				linePosition := func(label string, after int) int {
					position := 0
					for _, line := range strings.Split(body, "\n") {
						colon := strings.Index(line, ":")
						if colon >= 0 && strings.TrimSpace(line[:colon]) == label && position > after {
							return position
						}
						if colon < 0 && strings.TrimSpace(line) == label && position > after {
							return position
						}
						position += len(line) + 1
					}
					return -1
				}
				ordered := []string{
					"Status", "Version", "Build", "Go", "Uptime", "Mode", "Database type", "Database locality", "Checked", "Features",
					"Tor", "I2P", "GeoIP", "Checks", "Database", "Cache", "Disk", "Scheduler",
					"ZIP data", "Statistics", "Total requests", "Requests (24 hours)", "Active connections", "ZIP records", "States",
				}
				previous := -1
				for _, key := range ordered {
					index := linePosition(key, previous)
					if index <= previous {
						t.Errorf("frontend health line %s is out of order", key)
					}
					previous = index
				}
				for _, group := range [][]string{{"Tor", "I2P", "GeoIP", "Rate-limit cache fallback", "ZIP data"}, {"Database", "Cache", "Disk", "Scheduler"}, {"Total requests", "Requests (24 hours)", "Active connections", "ZIP records", "States"}} {
					column := -1
					for _, label := range group {
						position := linePosition(label, -1)
						if position < 0 {
							continue
						}
						lineStart := strings.LastIndex(body[:position], "\n") + 1
						line := body[lineStart:]
						colon := strings.Index(line, ":")
						currentColumn := colon
						if column == -1 {
							column = currentColumn
						} else if currentColumn != column {
							t.Errorf("frontend health labels are not aligned: %q column %d, expected %d", label, currentColumn, column)
						}
					}
				}
				frontendValue := func(label string) string {
					for _, line := range strings.Split(body, "\n") {
						parts := strings.SplitN(strings.TrimSpace(line), ":", 2)
						if len(parts) == 2 && strings.TrimSpace(parts[0]) == label {
							return strings.TrimSpace(parts[1])
						}
					}
					return ""
				}
				if frontendValue("Uptime") != "less than a minute" {
					t.Errorf("frontend uptime = %q, want human-readable duration", frontendValue("Uptime"))
				}
				checked := frontendValue("Checked")
				if parsed, err := time.Parse("January 2, 2006 at 15:04:05 MST", checked); err != nil || parsed.Nanosecond() != 0 {
					t.Errorf("frontend timestamp = %q, err=%v", checked, err)
				}
			}
		})
	}
}

func TestHealthFrontendTextShowsRestartReasons(t *testing.T) {
	var output strings.Builder
	request := httptest.NewRequest(http.MethodGet, "https://example.test/health", nil)
	writeHealthFrontendText(&output, request, "en", healthResponse{
		Status:         "restart_required",
		PendingRestart: true,
		RestartReason:  []string{"server.port", "ssl.enabled"},
	})
	body := output.String()
	for _, expected := range []string{"Restart required", "  server.port", "  ssl.enabled"} {
		if !strings.Contains(body, expected) {
			t.Errorf("frontend health text omitted %q: %s", expected, body)
		}
	}
	if strings.Index(body, "server.port") > strings.Index(body, "ssl.enabled") {
		t.Errorf("restart reasons lost their configured order: %s", body)
	}
}

func TestHealthAPITextShowsPendingRestartFlagInCanonicalPosition(t *testing.T) {
	var output strings.Builder
	if err := writeHealthText(&output, healthResponse{
		Status:         "restart_required",
		PendingRestart: true,
		RestartReason:  []string{"server.port", "ssl.enabled"},
	}); err != nil {
		t.Fatal(err)
	}
	body := output.String()
	statusIndex := strings.Index(body, "status: restart_required")
	restartIndex := strings.Index(body, "pending_restart: true")
	firstReasonIndex := strings.Index(body, "restart_reason: server.port")
	secondReasonIndex := strings.Index(body, "restart_reason: ssl.enabled")
	versionIndex := strings.Index(body, "version:")
	if statusIndex < 0 || restartIndex < 0 || firstReasonIndex < 0 || secondReasonIndex < 0 || versionIndex < 0 || statusIndex >= restartIndex || restartIndex >= firstReasonIndex || firstReasonIndex >= secondReasonIndex || secondReasonIndex >= versionIndex {
		t.Fatalf("health API text restart flag is missing or out of canonical order: %s", body)
	}
}

func TestHealthStatusPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name            string
		configure       func(*testing.T, *Server)
		want            string
		wantCheck       string
		wantCheckStatus string
	}{
		{name: "healthy", want: "healthy"},
		{name: "noncritical cache error is degraded", want: "degraded", wantCheck: "cache", wantCheckStatus: "error", configure: func(_ *testing.T, server *Server) { server.healthData.Cache = "error" }},
		{name: "unavailable overlay is degraded", want: "degraded", wantCheck: "tor", wantCheckStatus: "degraded", configure: func(_ *testing.T, server *Server) { server.SetTorState(true, "unavailable", "") }},
		{name: "restart required", want: "restart_required", configure: func(t *testing.T, server *Server) {
			path := filepath.Join(t.TempDir(), "server.yml")
			if err := os.WriteFile(path, []byte("server:\n  api_version: v1\n  port: 8080\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			manager := config.NewConfigReloadManager(path, config.DefaultConfig(), nil)
			if err := os.WriteFile(path, []byte("server:\n  api_version: v1\n  port: 8081\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := manager.Reload(); err != nil {
				t.Fatal(err)
			}
			server.SetConfigReloadManager(manager)
		}},
		{name: "unhealthy wins over degraded and restart", want: "unhealthy", wantCheck: "database", wantCheckStatus: "error", configure: func(t *testing.T, server *Server) {
			server.healthData.Database = "error"
			server.healthData.Cache = "error"
			path := filepath.Join(t.TempDir(), "server.yml")
			if err := os.WriteFile(path, []byte("server:\n  api_version: v1\n  port: 8080\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			manager := config.NewConfigReloadManager(path, config.DefaultConfig(), nil)
			if err := os.WriteFile(path, []byte("server:\n  api_version: v1\n  port: 8081\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := manager.Reload(); err != nil {
				t.Fatal(err)
			}
			server.SetConfigReloadManager(manager)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
				cfg.Tor.Enabled = false
				cfg.I2P.Enabled = false
			})
			server.healthDataMu.Lock()
			server.healthData = healthProbeSnapshot{Database: "ok", Cache: "ok", Disk: "ok", Scheduler: "ok", Stats: map[string]interface{}{"total_zipcodes": 90210, "total_states": 50}, Datasets: []healthCheckResult{{Key: "data_zipcodes", Status: "ok", Critical: true}}}
			server.healthDataMu.Unlock()
			if tc.configure != nil {
				tc.configure(t, server)
			}
			response, _ := server.computeHealthResponse()
			if response.Status != tc.want {
				t.Fatalf("health status = %q, want %q", response.Status, tc.want)
			}
			if tc.want == "healthy" {
				if response.Checks.Database != "ok" || response.Checks.Cache != "ok" || response.Checks.Disk != "ok" || response.Checks.Scheduler != "ok" || response.Checks.Zipcodes != "ok" {
					t.Fatalf("healthy response has non-ready core checks: %+v", response.Checks)
				}
				if response.Features.Tor.Enabled && (response.Features.Tor.Status != "healthy" || response.Checks.Tor != "ok") {
					t.Fatalf("healthy response has non-ready enabled Tor: feature=%+v check=%q", response.Features.Tor, response.Checks.Tor)
				}
				if response.Features.I2P.Enabled && (response.Features.I2P.Status != "healthy" || response.Checks.I2P != "ok") {
					t.Fatalf("healthy response has non-ready enabled I2P: feature=%+v check=%q", response.Features.I2P, response.Checks.I2P)
				}
			}
			if tc.wantCheck != "" {
				var got string
				switch tc.wantCheck {
				case "cache":
					got = response.Checks.Cache
				case "database":
					got = response.Checks.Database
				case "tor":
					got = response.Checks.Tor
				}
				if got != tc.wantCheckStatus {
					t.Fatalf("health check %q = %q, want %q", tc.wantCheck, got, tc.wantCheckStatus)
				}
			}
		})
	}
}

func TestHealthHumanDatesAndDatabaseMetadata(t *testing.T) {
	if got := humanBuildDateInZone("en", "2026-01-05T03:04:05Z", "UTC"); got != "January 05, 2026 at 03:04:05 UTC" {
		t.Fatalf("human build date = %q", got)
	}
	if got := humanTimestamp("en", "2026-01-05T03:04:05Z", "UTC"); got != "January 05, 2026 at 03:04:05 UTC" {
		t.Fatalf("human timestamp = %q", got)
	}
	for _, tc := range []struct {
		driver, url, wantType, wantLocality string
	}{
		{driver: "sqlite", wantType: "sqlite", wantLocality: "local"},
		{driver: "libsql", wantType: "libsql", wantLocality: "remote"},
		{url: "libsql://db.example.invalid", wantType: "libsql", wantLocality: "remote"},
		{driver: "postgres", wantType: "postgres", wantLocality: "remote"},
		{url: "postgresql://db.example.invalid/zipcodes", wantType: "postgres", wantLocality: "remote"},
		{driver: "mysql", wantType: "mysql", wantLocality: "remote"},
		{driver: "mariadb", wantType: "mysql", wantLocality: "remote"},
		{url: "mysql://db.example.invalid/zipcodes", wantType: "mysql", wantLocality: "remote"},
		{driver: "mssql", wantType: "mssql", wantLocality: "remote"},
		{driver: "sqlserver", wantType: "mssql", wantLocality: "remote"},
		{url: "sqlserver://db.example.invalid/zipcodes", wantType: "mssql", wantLocality: "remote"},
	} {
		dbType, locality := databaseHealthMetadata(tc.driver, tc.url)
		if dbType != tc.wantType || locality != tc.wantLocality {
			t.Errorf("databaseHealthMetadata(%q, %q) = %q, %q", tc.driver, tc.url, dbType, locality)
		}
	}
}

func TestStartupMaintenanceHealthGuidanceIsCompleteAndOrdered(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	cfg := config.DefaultConfig()
	lastAttempt := time.Date(2026, time.January, 5, 3, 0, 0, 0, time.UTC)
	nextAttempt := lastAttempt.Add(time.Minute)
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	WriteStartupMaintenanceHealthPage(response, request, cfg, StartupMaintenancePage{
		Reason: "database_connection", Message: "Database recovery is in progress.",
		Since: lastAttempt.Add(-time.Minute), Attempts: 2, MaxAttempts: 5,
		LastAttempt: &lastAttempt, NextAttempt: &nextAttempt,
		BuildDate: "2026-01-05T02:00:00Z", Version: "1.2.3", Commit: "abcdef0",
	})
	body := response.Body.String()
	for _, want := range []string{"Maintenance details", "Database connection", "Self-healing", "Retries exhausted", "Recovery attempts", "Last attempt", "Next retry", "January 04, 2026 at 22:00:00 EST"} {
		if !strings.Contains(body, want) {
			t.Errorf("maintenance health page omitted %q", want)
		}
	}
	status := strings.Index(body, `id="health-status"`)
	maintenance := strings.Index(body, `id="health-maintenance"`)
	build := strings.Index(body, `id="health-build"`)
	if status < 0 || maintenance < 0 || build < 0 || status >= maintenance || maintenance >= build {
		t.Fatalf("maintenance guidance order is invalid: status=%d maintenance=%d build=%d", status, maintenance, build)
	}
}

func TestHealthFrontendContentNegotiation(t *testing.T) {
	server, _ := newTestServer(t)
	for _, tc := range []struct {
		name, accept, userAgent, contentType, body string
	}{
		{"browser", "text/html", "Mozilla/5.0", "text/html; charset=utf-8", "<html"},
		{"json", "application/json", "Mozilla/5.0", "application/json; charset=utf-8", `"status": "degraded"`},
		{"text", "text/plain", "Mozilla/5.0", "text/plain; charset=utf-8", "Degraded"},
		{"curl", "*/*", "curl/8.0", "text/plain; charset=utf-8", "Degraded"},
		{"cli", "*/*", "zipcodes-cli/1.0", "application/json; charset=utf-8", `"status": "degraded"`},
		{"text_browser", "*/*", "Lynx/2.9", "text/html; charset=utf-8", "<html"},
		{"unknown_user_agent", "*/*", "", "text/html; charset=utf-8", "<html"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
			request.Header.Set("Accept", tc.accept)
			request.Header.Set("User-Agent", tc.userAgent)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Header().Get("Content-Type") != tc.contentType || !strings.Contains(response.Body.String(), tc.body) {
				t.Fatalf("response = status %d, content-type %q, body %q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
		})
	}
}

func TestTrustedProxyMiddleware(t *testing.T) {
	server, _ := newTestServer(t)
	var seenRemote, originalPeer string
	var trusted bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRemote = r.RemoteAddr
		if peer, ok := r.Context().Value(originalPeerKey{}).(string); ok {
			originalPeer = peer
		}
		trusted = server.isTrustedPeer(r)
	})
	handler := server.trustedProxyMiddleware(next)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.2.3.4:8080"
	request.Header.Set("X-Forwarded-For", "198.51.100.77, 10.2.3.4")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if seenRemote != "198.51.100.77" || originalPeer != "10.2.3.4:8080" {
		t.Fatalf("remote=%q peer=%q", seenRemote, originalPeer)
	}
	if !trusted {
		t.Fatal("rewritten request lost trusted original peer")
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.2.3.4:8080"
	request.Header.Set("X-Forwarded-For", "203.0.113.200, 198.51.100.77")
	seenRemote = ""
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if seenRemote != "198.51.100.77" {
		t.Fatalf("spoofed leftmost X-Forwarded-For hop was trusted: got %q", seenRemote)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "198.51.100.20:8080"
	request.Header.Set("X-Forwarded-For", "203.0.113.8")
	seenRemote = ""
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if seenRemote != "198.51.100.20" {
		t.Fatalf("untrusted peer rewrote RemoteAddr to %q", seenRemote)
	}
	if trusted {
		t.Fatal("untrusted peer was classified as trusted")
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "[::ffff:198.51.100.20]:8080"
	seenRemote = ""
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if seenRemote != "198.51.100.20" {
		t.Fatalf("IPv4-mapped untrusted peer was not normalized: got %q", seenRemote)
	}
}

func TestTrustedProxyHeaderSelectionAndNormalization(t *testing.T) {
	server, _ := newTestServer(t)
	server.config.Server.TrustedProxies.ClientIPHeader = "CF-Connecting-IP"
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.2.3.4:8080"
	request.Header.Set("X-Forwarded-For", "203.0.113.200")
	request.Header.Set("CF-Connecting-IP", "[2001:db8::17]:443")
	if got := server.clientIPFromHeaders(request); got != "2001:db8::17" {
		t.Fatalf("pinned client IP header = %q, want normalized IPv6 address", got)
	}

	server.config.Server.TrustedProxies.ClientIPHeader = "auto"
	request.Header.Del("CF-Connecting-IP")
	request.Header.Del("X-Forwarded-For")
	request.Header.Set("Forwarded", `for=198.51.100.12;proto=https, for="[2001:db8::1]:443"`)
	request.RemoteAddr = "2001:db8::2:8080"
	server.trustedProxies = buildTrustedProxies("[::]:8080", []string{"2001:db8::/32"})
	if got := server.clientIPFromHeaders(request); got != "198.51.100.12" {
		t.Fatalf("Forwarded chain client IP = %q, want the first untrusted hop", got)
	}

	request.RemoteAddr = "[::ffff:10.2.3.4]:8080"
	server.trustedProxies = buildTrustedProxies("0.0.0.0:8080", nil)
	if !server.isTrustedPeer(request) {
		t.Fatal("IPv4-mapped IPv6 peer did not match the trusted IPv4 range")
	}
}

func TestTrustedProxySet(t *testing.T) {
	server := &Server{trustedProxies: buildTrustedProxies("127.0.0.1:8080", []string{"203.0.113.10", "198.51.100.0/24", "not-a-proxy"})}
	for peer, want := range map[string]bool{
		"127.0.0.1:1": true, "127.0.0.2:2": true, "203.0.113.10:443": true,
		"198.51.100.23:80": true, "8.8.8.8:53": false, "not-an-ip": false,
	} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.RemoteAddr = peer
		if got := server.isTrustedPeer(request); got != want {
			t.Errorf("isTrustedPeer(%q) = %t, want %t", peer, got, want)
		}
	}
	if parseListenIP("0.0.0.0:8080") != nil || parseListenIP(":8080") != nil || parseListenIP("127.0.0.1:8080") == nil {
		t.Fatal("listen address parsing mismatch")
	}
}

func TestTrustedProxyRangesIncludesConfiguredListenSubnet(t *testing.T) {
	server := &Server{trustedProxies: buildTrustedProxies("192.0.2.17:8080", nil)}
	ranges := server.TrustedProxyRanges()
	for _, want := range []string{"192.0.2.0/24", "127.0.0.0/8", "fc00::/7"} {
		found := false
		for _, got := range ranges {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("trusted proxy ranges %v do not include %s", ranges, want)
		}
	}
}

func TestIPAllowlistNormalizesIPv4MappedAddresses(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Security.Allowlist = []config.AllowlistEntry{{CIDR: "192.0.2.17/24"}}
	if !isIPAllowlisted(cfg, "::ffff:192.0.2.17") {
		t.Fatal("IPv4-mapped client address did not match its IPv4 allowlist prefix")
	}
}

func TestConfiguredAPIVersionAndAutodiscovery(t *testing.T) {
	cliDir := t.TempDir()
	writeAutodiscoverCLITestRelease(t, cliDir, "1.2.3")
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.APIVersion = "v2"
		cfg.Server.Update.CLIMinVersion = "1.4.2"
		cfg.CLI.BinaryDownload.Dir = cliDir
	})
	request := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response
	}
	discovery := request("/api/autodiscover")
	var discoveryBody struct {
		OK   bool `json:"ok"`
		Data struct {
			API struct {
				CurrentVersion string `json:"current_version"`
			} `json:"api"`
			CLIMinVersion string `json:"cli_min_version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(discovery.Body.Bytes(), &discoveryBody); err != nil {
		t.Fatalf("decode autodiscover response: %v", err)
	}
	if discovery.Code != http.StatusOK || !discoveryBody.OK || discoveryBody.Data.API.CurrentVersion != "v2" || discoveryBody.Data.CLIMinVersion != "1.4.2" {
		t.Fatalf("autodiscover response = %d %s", discovery.Code, discovery.Body.String())
	}
	if response := request("/api/v2/zipcodes/90210"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Beverly Hills") {
		t.Fatalf("configured API version response = %d %s", response.Code, response.Body.String())
	}
	if response := request("/api/v1/zipcodes/90210"); response.Code != http.StatusNotFound {
		t.Fatalf("old API version response = %d %s", response.Code, response.Body.String())
	}
	openapi := request("/api/swagger")
	if openapi.Code != http.StatusOK || !strings.Contains(openapi.Body.String(), "/api/v2") || !strings.Contains(openapi.Body.String(), "/server/auth/check") {
		t.Fatalf("OpenAPI server version = %d %s", openapi.Code, openapi.Body.String())
	}
}

func TestAutodiscoveryOmitsInvalidCLIMinVersionAndWarnsOnce(t *testing.T) {
	for _, test := range []struct {
		name       string
		minimum    string
		artifact   string
		wantReason string
	}{
		{name: "malformed", minimum: "1.2.3-rc.1", artifact: "1.2.3", wantReason: "configured minimum has an unsupported format"},
		{name: "format mismatch", minimum: "1.2.3-beta", artifact: "1.2.3", wantReason: "configured minimum format does not match the published CLI artifact"},
		{name: "no verified artifact", minimum: "1.2.3", wantReason: "no verified CLI artifact is available"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cliDir := t.TempDir()
			if test.artifact != "" {
				writeAutodiscoverCLITestRelease(t, cliDir, test.artifact)
			}
			server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
				cfg.Server.Update.CLIMinVersion = test.minimum
				cfg.CLI.BinaryDownload.Dir = cliDir
			})
			var output bytes.Buffer
			previousWriter := log.Writer()
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(previousWriter) })
			for range 2 {
				response := httptest.NewRecorder()
				server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/autodiscover", nil))
				var body struct {
					Data map[string]json.RawMessage `json:"data"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if _, exists := body.Data["cli_min_version"]; exists {
					t.Fatalf("invalid minimum was published: %s", response.Body.String())
				}
			}
			if got := strings.Count(output.String(), test.wantReason); got != 1 {
				t.Fatalf("warning count = %d, want one; log=%q", got, output.String())
			}
		})
	}
}

func writeAutodiscoverCLITestRelease(t *testing.T, directory, version string) {
	t.Helper()
	name := "zipcodes-cli-linux-amd64"
	binary := []byte("versioned test CLI")
	if err := os.WriteFile(filepath.Join(directory, name), binary, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(binary)
	if err := os.WriteFile(filepath.Join(directory, "version.txt"), []byte(version+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "sha256.txt"), []byte(hex.EncodeToString(digest[:])+"  "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeCSSServiceWorkerAndManifestCacheContracts(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Notifications.WebUI = config.WebUINotificationConfig{Position: "bottom-left", Duration: 0, WarningDuration: 12}
		cfg.Web.UI.Accent = "#ff0000"
	})
	runtimeCSS := httptest.NewRecorder()
	server.Router().ServeHTTP(runtimeCSS, httptest.NewRequest(http.MethodGet, "/static/css/runtime.css", nil))
	if runtimeCSS.Code != http.StatusOK || !strings.Contains(runtimeCSS.Body.String(), "--toast-duration: 0s") || !strings.Contains(runtimeCSS.Body.String(), "--toast-inset-block-end: var(--space-4)") || !strings.Contains(runtimeCSS.Body.String(), ":root, html.theme-auto {") || !strings.Contains(runtimeCSS.Body.String(), "html.theme-light {") || !strings.Contains(runtimeCSS.Body.String(), "@media (prefers-color-scheme: light)") {
		t.Fatalf("generated runtime CSS = %d %s", runtimeCSS.Code, runtimeCSS.Body.String())
	}
	dark, light, ok := accessibleAccentColors("#ff0000")
	if !ok || !strings.Contains(runtimeCSS.Body.String(), "--color-primary: "+hexAccent(dark)+";") || !strings.Contains(runtimeCSS.Body.String(), "--color-primary: "+hexAccent(light)+";") {
		t.Fatalf("generated runtime CSS does not contain derived accent colors: %d %s", runtimeCSS.Code, runtimeCSS.Body.String())
	}
	etag := runtimeCSS.Header().Get("ETag")
	if etag == "" || runtimeCSS.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("generated runtime CSS cache headers = %#v", runtimeCSS.Header())
	}
	request := httptest.NewRequest(http.MethodGet, "/static/css/runtime.css", nil)
	request.Header.Set("If-None-Match", etag)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotModified {
		t.Fatalf("matching generated CSS ETag status = %d", response.Code)
	}

	worker := httptest.NewRecorder()
	server.Router().ServeHTTP(worker, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	workerBody := worker.Body.String()
	if worker.Code != http.StatusOK || !strings.Contains(workerBody, "zipcodes-cache-test-abc123") || !strings.Contains(workerBody, "NAV_TIMEOUT_MS = 8000") {
		t.Fatalf("service worker version/timeout = %d %s", worker.Code, workerBody)
	}
	for _, required := range []string{
		"async function fetchNavigation(request)",
		"attempt < 2",
		"const deadline = Date.now() + NAV_TIMEOUT_MS",
		"const remaining = deadline - Date.now()",
		"}, remaining);",
		"const clientOnline = clientOnlineState.get(clientID)",
		"clientOnline === false || (clientOnline === undefined && self.navigator.onLine === false)",
		"unavailable_title",
		`content=\"dark light\"`,
		`http-equiv=\"refresh\" content=\"10\"`,
		`statusText: "Service Unavailable"`,
	} {
		if !strings.Contains(workerBody, required) {
			t.Errorf("service worker missing recovery contract %q", required)
		}
	}
	appShell := workerBody[strings.Index(workerBody, "const APP_SHELL = "):strings.Index(workerBody, ";\nconst NAV_TIMEOUT_MS")]
	if strings.Contains(appShell, "runtime.css") || strings.Contains(appShell, "swagger-theme.css") || strings.Contains(appShell, "graphql-theme.css") {
		t.Fatalf("generated stylesheets were precached: %s", appShell)
	}

	manifest := httptest.NewRecorder()
	server.Router().ServeHTTP(manifest, httptest.NewRequest(http.MethodGet, "/manifest.json", nil))
	manifestETag := manifest.Header().Get("ETag")
	if manifest.Code != http.StatusOK || manifestETag == "" || manifest.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("manifest response headers = %d %#v", manifest.Code, manifest.Header())
	}
	request = httptest.NewRequest(http.MethodGet, "/manifest.json", nil)
	request.Header.Set("If-None-Match", manifestETag)
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusNotModified {
		t.Fatalf("matching manifest ETag status = %d", response.Code)
	}
}

func TestAccessibleAccentColorsMeetThemeContrast(t *testing.T) {
	for _, input := range []string{"#ff0000", "#336699", "#000000", "#ffffff", "#8250df"} {
		dark, light, ok := accessibleAccentColors(input)
		if !ok {
			t.Fatalf("accessibleAccentColors(%q) rejected a valid color", input)
		}
		if got := contrastRatio(dark, accentBackgrounds[0]); got < 4.5 {
			t.Errorf("dark %s contrast for %s = %.3f, want at least 4.5", hexAccent(dark), input, got)
		}
		if got := contrastRatio(light, accentBackgrounds[1]); got < 4.5 {
			t.Errorf("light %s contrast for %s = %.3f, want at least 4.5", hexAccent(light), input, got)
		}
	}
	if _, _, ok := accessibleAccentColors("red"); ok {
		t.Fatal("accessibleAccentColors accepted a non-hex color")
	}
}

func TestRuntimeCSSStampIncludesAccent(t *testing.T) {
	settings := config.WebUINotificationConfig{Position: "bottom-right", Duration: 3, WarningDuration: 5}
	first := runtimeCSSStamp("1.0.0", "abc123", settings, "#336699")
	second := runtimeCSSStamp("1.0.0", "abc123", settings, "#663399")
	if first == second {
		t.Fatalf("runtime CSS stamp did not change with accent: %q", first)
	}
}

func TestLocalizedBrandingFlowsThroughHealthPagesAndMachineDocuments(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Branding.Tagline = map[string]any{"en": "English tagline", "fr": "Accroche francaise"}
		cfg.Server.Branding.Description = map[string]any{"en": "English description", "fr": "Description francaise"}
	})
	request := func(path, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept-Language", "fr")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, req)
		return response
	}

	manifest := request("/manifest.json", "application/json")
	if manifest.Code != http.StatusOK || !strings.Contains(manifest.Body.String(), `"description":"Description francaise"`) {
		t.Fatalf("manifest did not resolve French description: %d %s", manifest.Code, manifest.Body.String())
	}
	llms := request("/llms.txt", "text/plain")
	if llms.Code != http.StatusOK || !strings.Contains(llms.Body.String(), "> Description francaise") {
		t.Fatalf("llms.txt did not resolve French description: %d %s", llms.Code, llms.Body.String())
	}
	health := request("/server/healthz", "application/json")
	if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), `"tagline": "Accroche francaise"`) || !strings.Contains(health.Body.String(), `"description": "Description francaise"`) {
		t.Fatalf("health response did not resolve French branding: %d %s", health.Code, health.Body.String())
	}
	page := request("/", "text/html")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `<meta name="description" content="Description francaise">`) || !strings.Contains(page.Body.String(), "Zipcodes API - Accroche francaise") {
		t.Fatalf("HTML metadata did not resolve French branding: %d %s", page.Code, page.Body.String())
	}
}

func TestHealthPageRefreshContract(t *testing.T) {
	server, _ := newTestServer(t, func(*config.ServerConfig) {})
	request := httptest.NewRequest(http.MethodGet, "/server/healthz?lang=fr", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("health page status = %d", response.Code)
	}
	body := response.Body.String()
	if !strings.Contains(body, `<a href="/server/healthz?lang=fr">Actualiser</a>`) {
		t.Fatalf("health page does not link to the same URL for manual refresh")
	}
	if !strings.Contains(body, "Dernière vérification: <time datetime=") {
		t.Fatal("health page does not show its last checked time")
	}
	templateStart := strings.Index(body, "<template>")
	templateEnd := strings.Index(body, "</template>")
	refreshMarkup := strings.Index(body, `class="auto-refresh"`)
	if templateStart < 0 || templateEnd < templateStart || refreshMarkup < templateStart || refreshMarkup > templateEnd {
		t.Fatal("health page did not keep the JavaScript-only countdown inside an inert template")
	}
	if !strings.Contains(body, `data-js-health-refresh`) {
		t.Fatal("health page omitted the refresh enhancement hook")
	}
	if !strings.Contains(body, "/static/js/app.js") {
		t.Fatal("health page did not request the global script containing its declared refresh feature")
	}
	asset, err := staticFS.Open("js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := asset.Close(); err != nil {
			t.Errorf("close app.js asset: %v", err)
		}
	}()
	script, err := io.ReadAll(asset)
	if err != nil {
		t.Fatal(err)
	}
	for _, contract := range []string{
		"zipcodes_health_refresh_paused",
		"prefers-reduced-motion: reduce",
		"setAttribute('aria-pressed', String(paused))",
		"setInterval(() =>",
		"}, 1000)",
		"window.location.reload()",
		"dataset.pauseLabel",
		"dataset.resumeLabel",
	} {
		if !strings.Contains(string(script), contract) {
			t.Errorf("health.js is missing health refresh contract %q", contract)
		}
	}
}

func TestLLMsTxtUsesConfiguredEndpointsSchemasContactsAndSafeCustomSections(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.LLMs.IncludeSchemas = true
		cfg.Web.LLMs.CustomSections = []config.WebLLMsCustomSection{{
			Title:   "Operator notes",
			Content: "<script>alert(1)</script> [safe](https://docs.example.test/guide) [blocked](javascript:alert(1)) [local](/help)",
		}}
		cfg.Server.Contact.General.Email = "api@example.test"
		cfg.Server.Contact.Security.Email = "security@example.test"
	})
	request := httptest.NewRequest(http.MethodGet, "http://zipcodes.example.test/llms.txt", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	body := response.Body.String()
	for _, required := range []string{
		"POST http://zipcodes.example.test:8080/api/v1/server/preferences/tokens/primary",
		"MCP: http://zipcodes.example.test:8080/mcp",
		"## Endpoints",
		"## Request and response schemas",
		"### GET /zipcodes/search",
		"## Contact\nAPI issues: api@example.test\nSecurity: security@example.test",
		"## Operator notes",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"[safe](https://docs.example.test/guide)",
		"[blocked](#)",
		"[local](/help)",
	} {
		if !strings.Contains(body, required) {
			t.Errorf("llms.txt missing %q:\n%s", required, body)
		}
	}
	if strings.Contains(body, "javascript:") || strings.Contains(body, "<script>") {
		t.Fatal("llms.txt emitted unsafe custom-section content")
	}
	if strings.Contains(body, "/server/metrics") || strings.Contains(body, "/server/debug") {
		t.Fatal("llms.txt exposed an operational or debug endpoint")
	}
}

func TestLLMsTxtHonorsEndpointListSetting(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.LLMs.IncludeEndpoints = false
		cfg.Web.LLMs.IncludeSchemas = false
	})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/.well-known/llms.txt", nil))
	if strings.Contains(response.Body.String(), "## Endpoints") || strings.Contains(response.Body.String(), "## Request and response schemas") {
		t.Fatalf("disabled endpoint list still emitted route data:\n%s", response.Body.String())
	}
}

func TestPublicOfflineCacheHeadersCarryRenderedVariants(t *testing.T) {
	server, _ := newTestServer(t)
	firstVisit := httptest.NewRecorder()
	server.Router().ServeHTTP(firstVisit, httptest.NewRequest(http.MethodGet, "/server/about", nil))
	firstVisitVariant := firstVisit.Header().Get("X-Offline-Variant")
	if firstVisit.Code != http.StatusOK || firstVisit.Header().Get("X-Offline-Cache") != "public" || firstVisitVariant == "" || !strings.Contains(firstVisit.Body.String(), `<meta name="offline-variant" content="`+firstVisitVariant+`">`) {
		t.Fatalf("first-visit consent page missing offline variant: status=%d headers=%#v", firstVisit.Code, firstVisit.Header())
	}
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	request.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("X-Offline-Cache") != "public" {
		t.Fatalf("eligible public page = %d, offline marker %q", response.Code, response.Header().Get("X-Offline-Cache"))
	}
	variant := response.Header().Get("X-Offline-Variant")
	if variant != "light.fr.s1e1p1a0c0g0d0" {
		t.Fatalf("offline render variants = %#v", response.Header())
	}
	if vary := strings.Join(response.Header().Values("Vary"), ","); !strings.Contains(vary, "Cookie") || !strings.Contains(vary, "Accept-Language") {
		t.Fatalf("offline response Vary = %q", vary)
	}
	if !strings.Contains(response.Body.String(), `<html lang="fr"`) || !strings.Contains(response.Body.String(), `class="theme-light"`) {
		t.Fatalf("rendered public page did not match cache variant: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `<meta name="offline-variant" content="`+variant+`">`) {
		t.Fatalf("rendered public page omitted offline variant meta: %s", response.Body.String())
	}
	private := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	private.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: "own_private_token"})
	if offlineCacheEligible(private, publicPage{}, http.StatusOK) {
		t.Fatal("owner-token page was eligible for offline caching")
	}
	privateResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(privateResponse, private)
	if privateResponse.Header().Get("X-Offline-Cache") != "" || strings.Contains(privateResponse.Body.String(), `name="offline-variant"`) {
		t.Fatal("owner-token page exposed an offline cache variant")
	}
	flash := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	flash.AddCookie(&http.Cookie{Name: visitorFlashCookie, Value: "visitor-specific"})
	if offlineCacheEligible(flash, publicPage{}, http.StatusOK) {
		t.Fatal("visitor-flash page was eligible for offline caching")
	}

	worker := httptest.NewRecorder()
	server.Router().ServeHTTP(worker, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	for _, contract := range []string{"OFFLINE_VARIANT", "NETWORK_STATUS", "clientOnlineState", "event.clientId", "VARIANT_KEY", "event.data.url", "publicRoutes", `fetch(pageURL.href`, "/__offline/", "deleteOfflineCopies", "validVariant", `match("/offline-strings.json")`} {
		if !strings.Contains(worker.Body.String(), contract) {
			t.Errorf("service worker lacks offline variant contract %q", contract)
		}
	}
	for _, obsolete := range []string{"X-Offline-Theme", "X-Offline-Language", "X-Offline-Consent", "__offline_theme", "RENDER_STATE", "offlineStringsURL", "?lang="} {
		if strings.Contains(worker.Body.String(), obsolete) {
			t.Errorf("service worker retained obsolete offline cache key %q", obsolete)
		}
	}

	appJS := httptest.NewRecorder()
	server.Router().ServeHTTP(appJS, httptest.NewRequest(http.MethodGet, "/static/js/app.js", nil))
	if appJS.Code != http.StatusOK || !strings.Contains(appJS.Body.String(), `meta[name="offline-variant"]`) || !strings.Contains(appJS.Body.String(), `type: 'OFFLINE_VARIANT'`) || !strings.Contains(appJS.Body.String(), `type: 'NETWORK_STATUS'`) || !strings.Contains(appJS.Body.String(), `navigator.onLine`) || !strings.Contains(appJS.Body.String(), `stringsCache.put('/offline-strings.json'`) || !strings.Contains(appJS.Body.String(), `lang: document.documentElement.lang || 'en'`) || strings.Contains(appJS.Body.String(), "RENDER_STATE") || strings.Contains(appJS.Body.String(), "renderState()") {
		t.Fatalf("page script does not publish the rendered offline variant: %d", appJS.Code)
	}
}

func TestDocumentationPagesUseConfiguredVersionAndBasePath(t *testing.T) {
	previousBaseURL := config.Get().Server.BaseURL
	t.Cleanup(func() { config.Get().Server.BaseURL = previousBaseURL })
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.APIVersion = "v2"
		cfg.Server.BaseURL = "/mounted"
	})
	config.Get().Server.BaseURL = "/mounted"
	for _, path := range []string{"/mounted/server/docs/swagger", "/mounted/server/docs/graphql"} {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, "/mounted/api/v2") {
			t.Fatalf("documentation route %s = %d; expected mounted v2 paths: %s", path, response.Code, body)
		}
		if strings.Contains(body, "/mounted/mounted/") || strings.Contains(body, "/api/v1") {
			t.Fatalf("documentation route %s contains a duplicated base or stale API version: %s", path, body)
		}
	}
}

func TestAutoDiscoverExposesOnlyOptedInOverlayAddresses(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Tor.PublishAddress = true
		cfg.I2P.PublishAddress = true
		cfg.Server.Branding.Title = "Custom public title"
	})
	server.SetTorState(true, "healthy", strings.Repeat("a", 56)+".onion")
	server.SetI2PState(true, "sam", "running", strings.Repeat("b", 52)+".b32.i2p")
	request := func() map[string]any {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/autodiscover", nil))
		var body struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode autodiscover: %v", err)
		}
		return body.Data
	}
	data := request()
	if data["name"] != projectpaths.ProjectName {
		t.Fatalf("autodiscover project name = %#v, want %q independent of branding", data["name"], projectpaths.ProjectName)
	}
	if data["onion"] != strings.Repeat("a", 56)+".onion" || data["i2p"] != strings.Repeat("b", 52)+".b32.i2p" {
		t.Fatalf("opted-in overlays missing from autodiscover: %#v", data)
	}
	server, _ = newTestServer(t)
	server.SetTorState(true, "healthy", strings.Repeat("a", 56)+".onion")
	server.SetI2PState(true, "sam", "running", strings.Repeat("b", 52)+".b32.i2p")
	data = request()
	if _, ok := data["onion"]; ok {
		t.Fatalf("Tor address was exposed without consent: %#v", data)
	}
	if _, ok := data["i2p"]; ok {
		t.Fatalf("I2P address was exposed without consent: %#v", data)
	}
}

func TestAutodiscoverOriginsIncludesConfiguredAndLearnedOrigins(t *testing.T) {
	t.Setenv("DOMAIN", "zipcodes.example,api.zipcodes.example")
	s := &Server{corsLearned: map[string]struct{}{"https://preview.example": {}, "https://api.zipcodes.example": {}}}
	origins := s.autodiscoverOrigins("http://request.example:8080")
	want := []string{"http://request.example:8080", "https://zipcodes.example", "https://api.zipcodes.example", "https://preview.example"}
	if !reflect.DeepEqual(origins, want) {
		t.Fatalf("autodiscover origins = %#v, want %#v", origins, want)
	}
}

func TestCLIBinaryInventoryAndDownload(t *testing.T) {
	directory := t.TempDir()
	name := "zipcodes-cli-linux-amd64"
	binary := []byte("release binary")
	if err := os.WriteFile(filepath.Join(directory, name), binary, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(binary)
	checksum := hex.EncodeToString(digest[:])
	if err := os.WriteFile(filepath.Join(directory, "version.txt"), []byte("1.2.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "sha256.txt"), []byte(checksum+"  "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.CLI.BinaryDownload.Dir = directory
	})

	discovery := httptest.NewRecorder()
	server.Router().ServeHTTP(discovery, httptest.NewRequest(http.MethodGet, "/api/autodiscover", nil))
	var body struct {
		Data struct {
			Versions map[string]map[string]string `json:"cli_versions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(discovery.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.Data.Versions["linux-amd64"]; got["version"] != "1.2.3" || got["sha256"] != checksum {
		t.Fatalf("published CLI version = %#v", got)
	}

	for _, path := range []string{"/cli/binaries/" + name, "/api/v1/cli/binaries/" + name} {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), binary) || response.Header().Get("X-Checksum-Sha256") != checksum {
			t.Fatalf("binary download %s = %d %q headers=%v", path, response.Code, response.Body.Bytes(), response.Header())
		}
	}

	if err := os.WriteFile(filepath.Join(directory, "sha256.txt"), []byte(strings.Repeat("0", 64)+"  "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/cli/binaries/" + name, "/api/v1/cli/binaries/" + name} {
		missing := httptest.NewRecorder()
		server.Router().ServeHTTP(missing, httptest.NewRequest(http.MethodGet, path, nil))
		if missing.Code != http.StatusNotFound {
			t.Fatalf("mismatched binary checksum response %s = %d %s", path, missing.Code, missing.Body.String())
		}
	}
}

func TestCLIBinaryDownloadCanRequireAuthentication(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.CLI.BinaryDownload.RequireAuth = true
	})
	for _, path := range []string{"/cli/binaries/zipcodes-cli-linux-amd64", "/api/v1/cli/binaries/zipcodes-cli-linux-amd64"} {
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("unauthenticated CLI download %s = %d headers=%v body=%s", path, response.Code, response.Header(), response.Body.String())
		}
	}
	wrongVersion := httptest.NewRecorder()
	server.Router().ServeHTTP(wrongVersion, httptest.NewRequest(http.MethodGet, "/api/v2/cli/binaries/zipcodes-cli-linux-amd64", nil))
	if wrongVersion.Code != http.StatusNotFound {
		t.Fatalf("unsupported API version CLI download = %d headers=%v body=%s", wrongVersion.Code, wrongVersion.Header(), wrongVersion.Body.String())
	}
}

func TestTorRequestUsesOnionURLsAndSecureCookies(t *testing.T) {
	t.Setenv("DOMAIN", "")
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.FQDN = "clearnet.example.test"
		cfg.Tor.PublishAddress = true
		cfg.Tor.ContactEmail = "onion@example.test"
		cfg.Server.Contact.Security.Email = "clearnet@example.test"
	})
	onion := strings.Repeat("a", 56) + ".onion"
	server.SetTorState(true, "healthy", onion)
	server.contactWorkflow.PublicAbuseEmail = "abuse@clearnet.example.test"
	request := httptest.NewRequest(http.MethodGet, "http://"+onion+"/api/autodiscover", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	var body struct {
		Data struct {
			URLs []string `json:"urls"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.URLs) != 1 || body.Data.URLs[0] != "http://"+onion {
		t.Fatalf("Tor autodiscovery URLs = %#v", body.Data.URLs)
	}
	pageResponse := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/", nil)
	pageRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(pageResponse, pageRequest)
	if pageResponse.Header().Get("Onion-Location") != "" {
		t.Fatalf("Tor response advertised Onion-Location: %q", pageResponse.Header().Get("Onion-Location"))
	}
	if strings.Contains(pageResponse.Body.String(), "clearnet.example.test") || strings.Contains(pageResponse.Body.String(), "clearnet@example.test") {
		t.Fatalf("Tor home page leaked clearnet identity: %s", pageResponse.Body.String())
	}
	foundSecureCookie := false
	for _, cookie := range pageResponse.Header().Values("Set-Cookie") {
		if strings.HasPrefix(cookie, "zipcodes_build=") && !strings.Contains(cookie, "; Secure") {
			t.Fatalf("Tor cookie lacks Secure attribute: %s", cookie)
		}
		foundSecureCookie = foundSecureCookie || strings.HasPrefix(cookie, "zipcodes_build=") && strings.Contains(cookie, "; Secure")
	}
	if !foundSecureCookie {
		t.Fatal("Tor page did not set a Secure build cookie")
	}
	if pageResponse.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("Tor response sent HSTS")
	}
	securityPage := httptest.NewRecorder()
	securityPageRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/server/security", nil)
	securityPageRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(securityPage, securityPageRequest)
	if strings.Contains(securityPage.Body.String(), "clearnet@example.test") || strings.Contains(securityPage.Body.String(), "clearnet.example.test") || strings.Contains(securityPage.Body.String(), "github.com") || !strings.Contains(securityPage.Body.String(), "onion@example.test") {
		t.Fatalf("Tor security page leaked clearnet identity or omitted Tor contact: %s", securityPage.Body.String())
	}
	contactResponse := httptest.NewRecorder()
	contactRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/server/contact?type=abuse", nil)
	contactRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(contactResponse, contactRequest)
	if strings.Contains(contactResponse.Body.String(), "abuse@clearnet.example.test") || strings.Contains(contactResponse.Body.String(), "clearnet.example.test") {
		t.Fatalf("Tor contact page leaked clearnet email: %s", contactResponse.Body.String())
	}
	contactAPIResponse := httptest.NewRecorder()
	contactAPIRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/server/contact?type=abuse", nil)
	contactAPIRequest.Header.Set("Accept", "application/json")
	server.Router().ServeHTTP(contactAPIResponse, contactAPIRequest)
	if strings.Contains(contactAPIResponse.Body.String(), "abuse@clearnet.example.test") || strings.Contains(contactAPIResponse.Body.String(), "clearnet.example.test") || !strings.Contains(contactAPIResponse.Body.String(), "onion@example.test") {
		t.Fatalf("Tor contact API leaked clearnet email or omitted configured Tor email: %s", contactAPIResponse.Body.String())
	}
	errorResponse := httptest.NewRecorder()
	errorRequest := httptest.NewRequest(http.MethodGet, "http://"+onion+"/missing", nil)
	errorRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(errorResponse, errorRequest)
	if strings.Contains(errorResponse.Body.String(), "clearnet@example.test") || strings.Contains(errorResponse.Body.String(), "clearnet.example.test") || errorResponse.Header().Get("Onion-Location") != "" {
		t.Fatalf("Tor error response leaked clearnet data or advertised Onion-Location: %s", errorResponse.Body.String())
	}
	clearnetPage := httptest.NewRecorder()
	clearnetRequest := httptest.NewRequest(http.MethodGet, "https://clearnet.example.test/server/security?view=1", nil)
	clearnetRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(clearnetPage, clearnetRequest)
	if got, want := clearnetPage.Header().Get("Onion-Location"), "http://"+onion+"/server/security?view=1"; got != want {
		t.Fatalf("clearnet Onion-Location = %q, want %q", got, want)
	}
	securityID := server.contactWorkflow.SecurityID(time.Now())
	clearnetContact := httptest.NewRecorder()
	clearnetContactRequest := httptest.NewRequest(http.MethodGet, "https://clearnet.example.test/server/contact?security_id="+securityID+"&view=1", nil)
	clearnetContactRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(clearnetContact, clearnetContactRequest)
	onionContact := clearnetContact.Header().Get("Onion-Location")
	if strings.Contains(onionContact, securityID) || !strings.Contains(onionContact, "security_id=[redacted]") || !strings.Contains(onionContact, "view=1") {
		t.Fatalf("clearnet contact Onion-Location leaked or lost query state: %q", onionContact)
	}
	clearnetError := httptest.NewRecorder()
	clearnetErrorRequest := httptest.NewRequest(http.MethodGet, "https://clearnet.example.test/missing", nil)
	clearnetErrorRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(clearnetError, clearnetErrorRequest)
	if clearnetError.Code < http.StatusBadRequest || clearnetError.Header().Get("Onion-Location") != "" {
		t.Fatalf("clearnet error status/header = %d / %q", clearnetError.Code, clearnetError.Header().Get("Onion-Location"))
	}
	apiResponse := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "https://clearnet.example.test/api/autodiscover", nil)
	apiRequest.Header.Set("Accept", "text/html,application/json")
	server.Router().ServeHTTP(apiResponse, apiRequest)
	if apiResponse.Header().Get("Onion-Location") != "" {
		t.Fatalf("API response advertised Onion-Location: %q", apiResponse.Header().Get("Onion-Location"))
	}
	securityResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(securityResponse, httptest.NewRequest(http.MethodGet, "http://"+onion+"/.well-known/security.txt", nil))
	securityText := securityResponse.Body.String()
	if !strings.Contains(securityText, "http://"+onion+"/server/contact") || !strings.Contains(securityText, "mailto:onion@example.test") || strings.Contains(securityText, "clearnet@example.test") || strings.Contains(securityText, "clearnet.example.test") || strings.Contains(securityText, "Preferred-Languages:") {
		t.Fatalf("Tor security.txt leaked or omitted the wrong data: %s", securityText)
	}
}

func TestI2PContactResponsesOmitEveryProjectEmail(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Security.ReportURL = "https://clearnet.example.test/security"
		cfg.Server.Contact.Security.Email = "security@example.test"
		cfg.Server.Contact.Admin.Email = "admin@example.test"
		cfg.Server.Contact.DPO.Email = "dpo@example.test"
		cfg.Server.Contact.General.Email = "general@example.test"
		cfg.Tor.ContactEmail = "tor@example.onion"
	})
	server.contactWorkflow.PublicAbuseEmail = "abuse@example.test"
	host := strings.Repeat("c", 52) + ".b32.i2p"
	server.SetI2PState(true, "sam", "running", host)
	for _, path := range []string{
		"/server/security", "/api/v1/server/security", "/server/dpo", "/api/v1/server/dpo",
		"/server/contact?type=abuse", "/api/v1/server/contact?type=abuse",
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		I2PBackendHandler(server.Router()).ServeHTTP(response, request)
		body := response.Body.String()
		if strings.Contains(body, "@") || strings.Contains(body, "clearnet.example.test") || strings.Contains(body, "github.com/apimgr/zipcodes/security") {
			t.Errorf("I2P response %s exposed project contact data: status=%d body=%s", path, response.Code, body)
		}
	}
}

func TestRateLimitCannotBeDisabledByConfig(t *testing.T) {
	srv, db := newTestServer(t)
	configPath := filepath.Join(srv.configDir, "server.yml")
	legacyConfig := "server:\n  spec_version: \"" + config.SpecVersion + "\"\nlimit:\n  rate:\n    enabled: false\n    read:\n      requests: 1\n      window: 60\n    global_burst: 0\n"
	if err := os.WriteFile(configPath, []byte(legacyConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadFile(configPath); err != nil {
		t.Fatal(err)
	}
	middleware := rateLimitMiddleware(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for index, want := range []int{http.StatusNoContent, http.StatusTooManyRequests} {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		request.RemoteAddr = "192.0.2.44:1234"
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("request %d status = %d, want %d; body=%s", index+1, response.Code, want, response.Body.String())
		}
	}
}

func TestRateLimitHTMLResponseUsesLocalizedVisitorToast(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 0
	})
	serve := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
		request.RemoteAddr = "192.0.2.101:1234"
		request.Header.Set("Accept", "text/html")
		request.Header.Set("Accept-Language", "es")
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		return response
	}
	if first := serve(); first.Code != http.StatusOK {
		t.Fatalf("first about request = %d, want 200", first.Code)
	}
	limited := serve()
	seconds, err := strconv.Atoi(limited.Header().Get("Retry-After"))
	if err != nil || seconds < 1 {
		t.Fatalf("browser Retry-After = %q, want positive seconds", limited.Header().Get("Retry-After"))
	}
	want := i18n.T("es", "errors.rate_limited", map[string]any{"seconds": seconds})
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("browser rate limit response = %d, type %q, retry %q", limited.Code, limited.Header().Get("Content-Type"), limited.Header().Get("Retry-After"))
	}
	if !strings.Contains(limited.Body.String(), `data-visitor-flash="warning"`) || !strings.Contains(limited.Body.String(), want) || !strings.Contains(limited.Body.String(), `id="toast-container"`) {
		t.Fatalf("browser rate limit response omitted its localized toast: %s", limited.Body.String())
	}
	if limited.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("browser rate limit response cache policy = %q, want no-store", limited.Header().Get("Cache-Control"))
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	apiRequest.Header.Set("Accept", "text/html")
	apiResponse := httptest.NewRecorder()
	server.writeRateLimitResponse(apiResponse, apiRequest, time.Second)
	if apiResponse.Code != http.StatusTooManyRequests || apiResponse.Header().Get("Content-Type") != "application/json; charset=utf-8" || strings.Contains(apiResponse.Body.String(), "data-visitor-flash") {
		t.Fatalf("API rate-limit response changed format: %d %q %s", apiResponse.Code, apiResponse.Header().Get("Content-Type"), apiResponse.Body.String())
	}
}

func TestLinkedTokenValidationShowsLocalizedToast(t *testing.T) {
	server, _ := newTestServer(t)
	_, ownerToken, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	ownerCookie := &http.Cookie{Name: ownerTokenCookie, Value: ownerToken}
	page := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	page.Header.Set("Accept", "text/html")
	page.AddCookie(ownerCookie)
	pageResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(pageResponse, page)
	csrf := extractFormValue(pageResponse.Body.String(), "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("owner token page did not provide CSRF state")
	}
	form := url.Values{"csrf_token": {csrf}, "name": {""}, "scope": {"read"}, "expiry": {"never"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/tokens", strings.NewReader(form.Encode()))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(ownerCookie)
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	want := i18n.T("en", "errors.validation_failed", nil)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `data-visitor-flash="error"`) || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("invalid linked token form = %d, want localized toast %q: %s", response.Code, want, response.Body.String())
	}
}

func TestGlobalBurstCountsRequestsRejectedByEndpointClass(t *testing.T) {
	_, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 1, Window: 60}
		cfg.Server.RateLimit.Write = config.RateLimitRule{Requests: 100, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 2
	})
	middleware := rateLimitMiddleware(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	serve := func(method string) int {
		request := httptest.NewRequest(method, "http://example.test/", nil)
		request.RemoteAddr = "192.0.2.88:1234"
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		return response.Code
	}
	if status := serve(http.MethodGet); status != http.StatusNoContent {
		t.Fatalf("first read status = %d, want %d", status, http.StatusNoContent)
	}
	if status := serve(http.MethodGet); status != http.StatusTooManyRequests {
		t.Fatalf("class-limited read status = %d, want %d", status, http.StatusTooManyRequests)
	}
	if status := serve(http.MethodPost); status != http.StatusTooManyRequests {
		t.Fatalf("write after class-limited read status = %d, want global-burst 429", status)
	}
}

func TestGlobalBurstCountsOptionsRequests(t *testing.T) {
	_, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Read = config.RateLimitRule{Requests: 100, Window: 60}
		cfg.Server.RateLimit.Write = config.RateLimitRule{Requests: 100, Window: 60}
		cfg.Server.RateLimit.GlobalBurst = 1
	})
	middleware := rateLimitMiddleware(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	serve := func() int {
		request := httptest.NewRequest(http.MethodOptions, "http://example.test/", nil)
		request.RemoteAddr = "192.0.2.89:1234"
		response := httptest.NewRecorder()
		middleware.ServeHTTP(response, request)
		return response.Code
	}
	if status := serve(); status != http.StatusNoContent {
		t.Fatalf("first OPTIONS status = %d, want %d", status, http.StatusNoContent)
	}
	if status := serve(); status != http.StatusTooManyRequests {
		t.Fatalf("second OPTIONS status = %d, want global-burst 429", status)
	}
}

func TestRateLimitIdentityUsesValidBearerToken(t *testing.T) {
	srv, db := newTestServer(t)
	_, rawToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	first := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	first.RemoteAddr = "192.0.2.44:1234"
	first.Header.Set("Authorization", "Bearer "+rawToken)
	second := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	second.RemoteAddr = "198.51.100.12:2345"
	second.Header.Set("Authorization", "Bearer "+rawToken)
	if got, want := rateLimitIdentity(db, config.Get(), first), rateLimitIdentity(db, config.Get(), second); got != want {
		t.Fatalf("valid bearer token rate-limit identities differ by IP: %q != %q", got, want)
	}
	invalid := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	invalid.RemoteAddr = first.RemoteAddr
	invalid.Header.Set("Authorization", "Bearer own_invalid")
	if got := rateLimitIdentity(db, config.Get(), invalid); got == rateLimitIdentity(db, config.Get(), first) {
		t.Fatal("invalid bearer token shared the authenticated token's rate-limit bucket")
	}
}

func TestFailedAuthenticationLocksOutIPIncludingValidTokens(t *testing.T) {
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.AuthFailures = config.AuthFailureRateLimitRule{Requests: 2, Window: 60, PrefixRequests: 20, GlobalRequests: 1000}
	})
	for range 2 {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		request.RemoteAddr = "192.0.2.77:1234"
		request.Header.Set("Authorization", "Bearer own_invalid")
		if _, err := srv.resolveOwnerCredential(request, false); err == nil {
			t.Fatal("invalid owner token was accepted")
		}
	}
	_, validToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	middleware := rateLimitMiddleware(db)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodOptions, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.77:1234"
	request.Header.Set("Authorization", "Bearer "+validToken)
	response := httptest.NewRecorder()
	middleware.ServeHTTP(response, request)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("request after failed-auth lockout status = %d, want %d: %s", response.Code, http.StatusTooManyRequests, response.Body.String())
	}
}

func TestFailedAuthenticationPrefixAndGlobalBudgetsAcrossIPs(t *testing.T) {
	srv, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.AuthFailures = config.AuthFailureRateLimitRule{Requests: 100, Window: 60, PrefixRequests: 1, GlobalRequests: 2}
	})
	_, validToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	prefixGuess := []byte(validToken)
	if prefixGuess[8] == 'A' {
		prefixGuess[8] = 'B'
	} else {
		prefixGuess[8] = 'A'
	}
	unknownPrefixGuess := []byte(validToken)
	if unknownPrefixGuess[4] == 'A' {
		unknownPrefixGuess[4] = 'B'
	} else {
		unknownPrefixGuess[4] = 'A'
	}
	for index := 8; index < len(unknownPrefixGuess); index++ {
		unknownPrefixGuess[index] = 'Z'
	}
	serve := func(token, address string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/server/auth/check", nil)
		request.RemoteAddr = address
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		srv.handleAuthCheck(response, request)
		return response
	}
	if response := serve(string(prefixGuess), "192.0.2.10:1000"); response.Code != http.StatusUnauthorized {
		t.Fatalf("first same-prefix failure status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if response := serve(string(prefixGuess), "192.0.2.11:1000"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("cross-IP prefix-budget status = %d, want %d", response.Code, http.StatusTooManyRequests)
	} else {
		var body map[string]any
		if response.Header().Get("Retry-After") == "" || json.Unmarshal(response.Body.Bytes(), &body) != nil || body["error"] != "RATE_LIMITED" {
			t.Fatalf("cross-IP prefix-budget response lacks its canonical rate-limit error: %#v %s", response.Header(), response.Body.String())
		}
		if _, exists := body["details"]; exists {
			t.Fatalf("cross-IP prefix-budget response included empty details: %s", response.Body.String())
		}
	}
	if response := serve(string(unknownPrefixGuess), "192.0.2.12:1000"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("global-budget status = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
	if response := serve(validToken, "192.0.2.13:1000"); response.Code != http.StatusOK {
		t.Fatalf("valid token after prefix/global budgets were spent status = %d, want %d", response.Code, http.StatusOK)
	}
}

func TestAuthCheckAcceptsOperatorAndOwnerTokensWithoutEchoingThem(t *testing.T) {
	srv, db := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Secrets.Server.Token = "adm_0123456789abcdefghijklmnopqrstuv"
	})
	_, ownerToken, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		token string
		kind  string
	}{
		{name: "operator", token: "adm_0123456789abcdefghijklmnopqrstuv", kind: "operator"},
		{name: "owner", token: ownerToken, kind: "owner"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
			request.Header.Set("Authorization", "Bearer "+test.token)
			response := httptest.NewRecorder()
			srv.Router().ServeHTTP(response, request)
			var body struct {
				Data struct {
					Kind string `json:"kind"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode auth check: %v", err)
			}
			if response.Code != http.StatusOK || body.Data.Kind != test.kind || strings.Contains(response.Body.String(), test.token) {
				t.Fatalf("auth check = %d %s", response.Code, response.Body.String())
			}
		})
	}
	ownerRecord, err := db.APITokenByHash(tokenHash(ownerToken))
	if err != nil {
		t.Fatal(err)
	}
	if ownerRecord.LastUsedAt != nil {
		t.Fatalf("auth check changed token last-used time: %v", ownerRecord.LastUsedAt)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	response := httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), ownerToken) {
		t.Fatalf("unauthenticated auth check = %d %s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("Authorization", "Bearer own_invalid_token")
	response = httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), "own_invalid_token") {
		t.Fatalf("invalid-token auth check = %d %s", response.Code, response.Body.String())
	}
}

func TestInvalidOperatorTokenFailsClosedAndDegradesHealth(t *testing.T) {
	srv, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Secrets.Server.Token = "adm_invalid"
		cfg.Secrets.InvalidToken = true
		cfg.Secrets.Unavailable = true
		cfg.Runtime.ConfigurationDegraded = true
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("Authorization", "Bearer adm_invalid")
	response := httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("invalid operator token status = %d %s", response.Code, response.Body.String())
	}
	srv.RefreshHealth()
	healthResponse, healthy := srv.buildHealthResponse()
	if healthResponse.Status != "degraded" {
		t.Fatalf("invalid operator token health = healthy:%t status:%q", healthy, healthResponse.Status)
	}
	wantReasons := []string{"server_token_invalid", "secrets_unreadable"}
	if !reflect.DeepEqual(healthResponse.DegradedReasons, wantReasons) {
		t.Fatalf("degraded health reasons = %#v, want %#v", healthResponse.DegradedReasons, wantReasons)
	}
	foundReason := false
	for _, check := range healthResponse.Checks.Datasets {
		if check.Key == "server_token_invalid" && check.Status == "degraded" {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatalf("health checks omitted invalid-token reason: %+v", healthResponse.Checks.Datasets)
	}
	request = httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	response = httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	var healthJSON struct {
		DegradedReasons []string `json:"degraded_reasons"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &healthJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(healthJSON.DegradedReasons, wantReasons) {
		t.Fatalf("JSON degraded reasons = %#v, want %#v", healthJSON.DegradedReasons, wantReasons)
	}
	request = httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz.txt", nil)
	response = httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	textBody := response.Body.String()
	statusIndex := strings.Index(textBody, "status: degraded")
	reasonsIndex := strings.Index(textBody, "degraded_reasons: server_token_invalid, secrets_unreadable")
	versionIndex := strings.Index(textBody, "version:")
	if statusIndex < 0 || reasonsIndex < 0 || versionIndex < 0 || statusIndex >= reasonsIndex || reasonsIndex >= versionIndex {
		t.Fatalf("health text degraded reasons missing or out of order: %s", textBody)
	}
	request = httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "text/html")
	response = httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	for _, label := range []string{"Invalid operator token", "Secrets file could not be read"} {
		if !strings.Contains(response.Body.String(), label) {
			t.Errorf("health HTML omitted translated degraded reason %q: %s", label, response.Body.String())
		}
	}
}

func TestAuthCheckIdentifiesRevokedLinkedTokensToCLI(t *testing.T) {
	srv, _ := newTestServer(t)
	ownerID, _, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	raw, token, err := srv.newLinkedToken(ownerID, "automation", "read-write", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.db.CreateLinkedToken(ownerID, token); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.RevokeLinkedToken(ownerID, token.ID, "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("Authorization", "Bearer "+raw)
	request.Header.Set("User-Agent", "zipcodes-cli/1.2.3")
	response := httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"error": "TOKEN_REVOKED"`) || strings.Contains(response.Body.String(), raw) {
		t.Fatalf("revoked CLI token check = %d %s", response.Code, response.Body.String())
	}
}

func TestStrictRateLimitAppliesToPrimaryTokenIssuance(t *testing.T) {
	srv, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Strict = config.RateLimitRule{Requests: 1, Window: 60}
	})
	for index, want := range []int{http.StatusCreated, http.StatusTooManyRequests} {
		request := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/server/preferences/tokens/primary", strings.NewReader(`{}`))
		request.RemoteAddr = "192.0.2.88:1234"
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		srv.handleIssuePrimaryTokenAPI(response, request)
		if response.Code != want {
			t.Fatalf("issuance attempt %d status = %d, want %d: %s", index+1, response.Code, want, response.Body.String())
		}
		if index == 1 && response.Header().Get("Retry-After") == "" {
			t.Fatal("strict rate-limit response omitted Retry-After")
		}
	}
}

func TestStrictTokenActionsUseOwnerBucketsAndExcludeLinkedManagement(t *testing.T) {
	srv, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.RateLimit.Strict = config.RateLimitRule{Requests: 1, Window: 60}
	})
	ownerOne, tokenOne, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	_, tokenTwo, _, err := srv.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	callReveal := func(token string) int {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/server/preferences/tokens/primary/reveal", nil)
		request.RemoteAddr = "192.0.2.99:1234"
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		srv.handleRevealPrimaryTokenAPI(response, request)
		return response.Code
	}
	if got := callReveal(tokenOne); got != http.StatusOK {
		t.Fatalf("first owner reveal status = %d", got)
	}
	if got := callReveal(tokenOne); got != http.StatusTooManyRequests {
		t.Fatalf("second owner reveal status = %d, want 429", got)
	}
	if got := callReveal(tokenTwo); got != http.StatusOK {
		t.Fatalf("different owner reveal shared strict bucket: status=%d", got)
	}
	createLinked := httptest.NewRequest(http.MethodPost, "http://example.test/api/v1/server/preferences/tokens/linked", strings.NewReader(`{"name":"automation","expires":"never"}`))
	createLinked.RemoteAddr = "192.0.2.99:1234"
	createLinked.Header.Set("Authorization", "Bearer "+tokenOne)
	createLinked.Header.Set("Content-Type", "application/json")
	linkedResponse := httptest.NewRecorder()
	srv.handleCreateLinkedTokenAPI(linkedResponse, createLinked)
	if linkedResponse.Code != http.StatusCreated {
		t.Fatalf("linked-token creation incorrectly used strict limiter: status=%d body=%s", linkedResponse.Code, linkedResponse.Body.String())
	}
	if ownerOne == "" {
		t.Fatal("issued owner has an empty identity")
	}
}

func TestClearSiteDataHonorsFlowConfig(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Web.Headers.ClearSiteData.ExecutionContexts = true
	})
	t.Run("token revocation includes configured execution contexts", func(t *testing.T) {
		response := httptest.NewRecorder()
		server.setClearSiteData(response, true)
		if got, want := response.Header().Get("Clear-Site-Data"), `"cache", "storage", "executionContexts"`; got != want {
			t.Fatalf("token revocation Clear-Site-Data = %q, want %q", got, want)
		}
	})
	t.Run("consent withdrawal excludes execution contexts", func(t *testing.T) {
		response := httptest.NewRecorder()
		server.setClearSiteData(response, false)
		if got, want := response.Header().Get("Clear-Site-Data"), `"cache", "storage"`; got != want {
			t.Fatalf("consent withdrawal Clear-Site-Data = %q, want %q", got, want)
		}
	})
	t.Run("disabled flow emits no header", func(t *testing.T) {
		server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
			cfg.Web.Headers.ClearSiteData.OnTokenRevocation = false
			cfg.Web.Headers.ClearSiteData.OnConsentWithdrawal = false
		})
		for _, tokenRevocation := range []bool{false, true} {
			response := httptest.NewRecorder()
			server.setClearSiteData(response, tokenRevocation)
			if got := response.Header().Get("Clear-Site-Data"); got != "" {
				t.Errorf("tokenRevocation=%t Clear-Site-Data = %q", tokenRevocation, got)
			}
		}
	})
}

func TestCSPReportSamplingBoundaries(t *testing.T) {
	if cspReportSampled(0) {
		t.Fatal("zero CSP report sample rate selected a report for storage")
	}
	if !cspReportSampled(1) {
		t.Fatal("full CSP report sample rate rejected a report for storage")
	}
	cfg := config.DefaultConfig()
	cfg.Web.CSP.ReportsSampleRate = 0
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	applyContentSecurityPolicy(response, request, cfg, "v1")
	if got := response.Header().Get("Content-Security-Policy"); !strings.Contains(got, "report-uri") || !strings.Contains(got, "report-to") {
		t.Fatalf("zero storage sample must still advertise reporting: %q", got)
	}
}

func TestCSPReportStorageSamplingSelectsViolations(t *testing.T) {
	violations := []sanitizedCSPViolation{{ViolatedDirective: "script-src"}, {ViolatedDirective: "img-src"}}
	if got := sampleCSPViolations(violations, 0, func(float64) bool { return true }); len(got) != 0 {
		t.Fatalf("zero sample retained %d violations", len(got))
	}
	if got := sampleCSPViolations(violations, 1, func(float64) bool { return false }); !reflect.DeepEqual(got, violations) {
		t.Fatalf("full sample returned %#v, want %#v", got, violations)
	}
	calls := 0
	got := sampleCSPViolations(violations, 0.25, func(rate float64) bool {
		calls++
		if rate != 0.25 {
			t.Fatalf("sample rate = %v, want 0.25", rate)
		}
		return calls == 2
	})
	if calls != 2 || !reflect.DeepEqual(got, violations[1:]) {
		t.Fatalf("sampled violations = %#v after %d draws", got, calls)
	}
}

func TestCSPReportOnlyPolicyAdvertisesReportingEndpoints(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Web.CSP.Mode = "report-only"
	cfg.Web.CSP.ReportsEnabled = true
	cfg.Web.CSP.ReportsSampleRate = 1
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	applyContentSecurityPolicy(response, request, cfg, "v1")
	if got := response.Header().Get("Content-Security-Policy"); got != "" {
		t.Fatalf("enforcing CSP header in report-only mode = %q", got)
	}
	policy := response.Header().Get("Content-Security-Policy-Report-Only")
	if !strings.Contains(policy, "report-to default") || !strings.Contains(policy, "report-uri /api/v1/server/reports/csp") {
		t.Fatalf("report-only policy missing report endpoints: %q", policy)
	}
}

func TestUnknownAndMethodNotAllowedResponsesUseSelectedLanguage(t *testing.T) {
	server, _ := newTestServer(t)
	tests := []struct {
		name, method, path, accept, want string
	}{
		{name: "localized HTML not found", method: http.MethodGet, path: "/missing-localized-page", accept: "text/html", want: "No se encontró la página solicitada."},
		{name: "localized HTML method not allowed", method: http.MethodPost, path: "/server/about", accept: "text/html", want: "Este método no está permitido."},
		{name: "localized API not found", method: http.MethodGet, path: "/api/v1/not-a-route", accept: "application/json", want: "No se encontró el elemento solicitado."},
		{name: "localized API method not allowed", method: http.MethodPost, path: "/api/v1/zipcodes/90210", accept: "application/json", want: "Este método no está permitido."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Accept", test.accept)
			request.Header.Set("Accept-Language", "es")
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if !strings.Contains(response.Body.String(), test.want) {
				t.Fatalf("response body does not contain selected-language message %q: %s", test.want, response.Body.String())
			}
		})
	}
}

func TestEveryGETRouteAcceptsHEAD(t *testing.T) {
	server, _ := newTestServer(t)
	var checkRoutes func(chi.Routes)
	checkRoutes = func(routes chi.Routes) {
		for _, route := range routes.Routes() {
			if _, acceptsGET := route.Handlers[http.MethodGet]; acceptsGET {
				if _, acceptsHEAD := route.Handlers[http.MethodHead]; !acceptsHEAD {
					t.Errorf("GET route %s is missing HEAD", route.Pattern)
				}
			}
			if route.SubRoutes != nil {
				checkRoutes(route.SubRoutes)
			}
		}
	}
	checkRoutes(server.Router())

	for _, path := range []string{"/api/v1/zipcodes/90210", "/api/v1/zipcodes/90210.txt", "/api/v1/server/about", "/api/v1/server/graphql?query=%7B%20about%20%7D", "/server/about"} {
		accept := "application/json"
		if strings.HasSuffix(path, ".txt") {
			accept = "text/plain"
		} else if path == "/server/about" {
			accept = "text/html"
		}
		getRequest := httptest.NewRequest(http.MethodGet, path, nil)
		getRequest.Header.Set("Accept", accept)
		getResponse := httptest.NewRecorder()
		server.Router().ServeHTTP(getResponse, getRequest)

		headRequest := httptest.NewRequest(http.MethodHead, path, nil)
		headRequest.Header.Set("Accept", accept)
		headResponse := httptest.NewRecorder()
		server.Router().ServeHTTP(headResponse, headRequest)
		if headResponse.Code != getResponse.Code || headResponse.Body.Len() != 0 {
			t.Fatalf("HEAD %s response = %d body=%q, GET=%d", path, headResponse.Code, headResponse.Body.String(), getResponse.Code)
		}
		for _, header := range []string{"Content-Type", "Cache-Control", "ETag", "X-Build"} {
			if got, want := headResponse.Header().Get(header), getResponse.Header().Get(header); got != want {
				t.Errorf("HEAD %s %s = %q, GET = %q", path, header, got, want)
			}
		}
		if headResponse.Header().Get("Set-Cookie") != "" {
			t.Errorf("HEAD %s issued a cookie: %q", path, headResponse.Header().Values("Set-Cookie"))
		}
		if headResponse.Header().Get("X-Request-ID") == "" {
			t.Errorf("HEAD %s omitted the request ID", path)
		}
		if got := headResponse.Header().Get("Content-Length"); got != strconv.Itoa(getResponse.Body.Len()) {
			t.Errorf("HEAD %s Content-Length = %q, GET body length = %d", path, got, getResponse.Body.Len())
		}
	}
}

func TestHEADDoesNotIssueContactChallengesOrImportPreferences(t *testing.T) {
	server, _ := newTestServer(t)
	issueCount := 0
	server.contactWorkflow.IssueCaptcha = func(context.Context, *http.Request) (string, string, error) {
		issueCount++
		return "captcha-id", "question", nil
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		request := httptest.NewRequest(method, "/api/v1/server/contact", nil)
		response := httptest.NewRecorder()
		server.Router().ServeHTTP(response, request)
		if response.Code != http.StatusOK || method == http.MethodHead && response.Body.Len() != 0 {
			t.Fatalf("%s contact response = %d body=%q", method, response.Code, response.Body.String())
		}
	}
	if issueCount != 1 {
		t.Fatalf("contact CAPTCHA issue count after GET and HEAD = %d", issueCount)
	}

	consent := &http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})}
	importPath := "/api/v1/server/preferences/sync/import?theme=light&lang=es"
	getRequest := httptest.NewRequest(http.MethodGet, importPath, nil)
	getRequest.AddCookie(consent)
	getResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(getResponse, getRequest)
	if getResponse.Code != http.StatusOK || len(getResponse.Header().Values("Set-Cookie")) == 0 {
		t.Fatalf("preference import GET = %d cookies=%q", getResponse.Code, getResponse.Header().Values("Set-Cookie"))
	}
	headRequest := httptest.NewRequest(http.MethodHead, importPath, nil)
	headRequest.AddCookie(consent)
	headResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(headResponse, headRequest)
	if headResponse.Code != getResponse.Code || headResponse.Body.Len() != 0 || headResponse.Header().Get("Set-Cookie") != "" {
		t.Fatalf("preference import HEAD = %d body=%q cookies=%q", headResponse.Code, headResponse.Body.String(), headResponse.Header().Values("Set-Cookie"))
	}
	if headResponse.Header().Get("Content-Length") != strconv.Itoa(getResponse.Body.Len()) {
		t.Fatalf("preference import HEAD Content-Length = %q, GET body length = %d", headResponse.Header().Get("Content-Length"), getResponse.Body.Len())
	}
}

func TestHEADMethodAppearsInAllowAndCORS(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.CORS.AllowedOrigins = []string{"https://client.example.test"}
	})
	wrongMethod := httptest.NewRecorder()
	server.Router().ServeHTTP(wrongMethod, httptest.NewRequest(http.MethodPut, "/api/v1/server/about", nil))
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("method-not-allowed response = %d Allow=%q", wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	options := httptest.NewRequest(http.MethodOptions, "/api/v1/server/about", nil)
	options.Header.Set("Origin", "https://client.example.test")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, options)
	if !strings.Contains(response.Header().Get("Access-Control-Allow-Methods"), "HEAD") {
		t.Fatalf("CORS methods omit HEAD: %q", response.Header().Get("Access-Control-Allow-Methods"))
	}
}
