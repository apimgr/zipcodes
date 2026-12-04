package server

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/logging"
)

func TestAccessLogSuppressesSuccessfulHealthAndKeepsFailures(t *testing.T) {
	directory := t.TempDir()
	manager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
		"access": {Filename: "access.log", Format: "apache", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	handler := accessLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	for _, path := range []string{"/server/healthz", "/api/v1/server/healthz", "/healthz"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	}
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodHead, "/server/healthz", nil),
		httptest.NewRequest(http.MethodGet, "/other/healthz", nil),
	} {
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	contents, err := os.ReadFile(filepath.Join(directory, "access.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "GET /server/healthz") || strings.Contains(string(contents), "GET /api/v1/server/healthz") {
		t.Fatalf("successful health check was logged: %s", contents)
	}
	if !strings.Contains(string(contents), "GET /healthz HTTP/1.1\" 503") {
		t.Fatalf("failed health check was suppressed: %s", contents)
	}
	for _, want := range []string{"HEAD /server/healthz", "GET /other/healthz"} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("non-probe request %q was suppressed: %s", want, contents)
		}
	}
}

func TestAccessLogRedactsSensitiveQueryValues(t *testing.T) {
	directory := t.TempDir()
	manager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
		"access": {Filename: "access.log", Format: "apache", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	var applicationLog bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&applicationLog)
	defer log.SetOutput(previousOutput)

	handler := accessLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	request := httptest.NewRequest(http.MethodGet, "/server/security/report/sec_0123456789abcdef?token=status-secret&security_id=security-secret&safe=visible&ACCESS_TOKEN=api-secret", nil)
	request.Header.Set("X-Request-ID", "550e8400-e29b-41d4-a716-446655440000")
	request.Header.Set("Referer", "https://example.test/start?token=referer-secret&safe=kept")
	handler.ServeHTTP(httptest.NewRecorder(), request)

	contents, err := os.ReadFile(filepath.Join(directory, "access.log"))
	if err != nil {
		t.Fatal(err)
	}
	combined := string(contents) + applicationLog.String()
	for _, secret := range []string{"status-secret", "security-secret", "api-secret", "referer-secret"} {
		if strings.Contains(combined, secret) {
			t.Errorf("access or application log contains a sensitive query value %q", secret)
		}
	}
	for _, safe := range []string{"token=[redacted]", "security_id=[redacted]", "ACCESS_TOKEN=[redacted]", "safe=visible", "safe=kept", "request_id=550e8400-e29b-41d4-a716-446655440000"} {
		if !strings.Contains(combined, safe) {
			t.Errorf("redacted log output is missing %q: %s", safe, combined)
		}
	}
}

func TestAccessLogIncludesRequestIDInEveryFormat(t *testing.T) {
	const requestID = "550e8400-e29b-41d4-a716-446655440000"
	formats := []struct {
		name   string
		format string
		custom string
	}{
		{name: "apache", format: "apache"},
		{name: "nginx", format: "nginx"},
		{name: "json", format: "json"},
		{name: "custom-appended", format: "custom", custom: "{method} {path}"},
		{name: "custom-placeholder", format: "custom", custom: "request_id={request_id}"},
	}
	for _, test := range formats {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			manager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
				"access": {Filename: "access.log", Format: test.format, Custom: test.custom, Enabled: true},
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = manager.Close() }()

			request := httptest.NewRequest(http.MethodGet, "/request-id", nil)
			request.Header.Set("X-Request-ID", requestID)
			handler := accessLogMiddlewareWithConfig(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}), func() accessLogConfig {
				return accessLogConfig{Format: test.format, Custom: test.custom}
			})
			handler.ServeHTTP(httptest.NewRecorder(), request)

			contents, err := os.ReadFile(filepath.Join(directory, "access.log"))
			if err != nil {
				t.Fatal(err)
			}
			line := string(contents)
			if test.format == "json" {
				if !strings.Contains(line, `"request_id":"`+requestID+`"`) {
					t.Fatalf("JSON access log omitted request ID: %s", line)
				}
				return
			}
			if !strings.Contains(line, "request_id="+requestID) {
				t.Fatalf("%s access log omitted request ID: %s", test.name, line)
			}
			if test.name == "custom-placeholder" && strings.Count(line, requestID) != 1 {
				t.Fatalf("custom request ID placeholder was duplicated: %s", line)
			}
		})
	}
}

func TestRedactSensitiveURLQueryNamesCaseInsensitively(t *testing.T) {
	got := redactSensitiveURL("https://example.test/path?TOKEN=a&refresh_token=b&Code=c&key=d&security_id=credential&safe=visible#fragment")
	for _, want := range []string{"TOKEN=[redacted]", "refresh_token=[redacted]", "Code=[redacted]", "key=[redacted]", "security_id=[redacted]", "safe=visible", "#fragment"} {
		if !strings.Contains(got, want) {
			t.Errorf("redactSensitiveURL() = %q, missing %q", got, want)
		}
	}
	for _, secret := range []string{"=a", "=b", "=c", "=d", "=credential"} {
		if strings.Contains(got, secret) {
			t.Errorf("redactSensitiveURL() retained a sensitive value: %q", got)
		}
	}
}

func TestAccessLogEscapesQuotedFields(t *testing.T) {
	if got := escapeAccessQuoted("a\"b\\c\tend"); got != `a\"b\\c end` {
		t.Fatalf("escaped quoted field = %q", got)
	}

	for _, format := range []string{"apache", "nginx"} {
		t.Run(format, func(t *testing.T) {
			directory := t.TempDir()
			manager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
				"access": {Filename: "access.log", Format: format, Enabled: true},
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = manager.Close() }()

			request := httptest.NewRequest(http.MethodGet, "/quoted", nil)
			request.URL.RawQuery = "q=\"quoted\"\\path"
			request.Header.Set("User-Agent", `agent "quoted" \path`)
			request.Header.Set("Referer", `https://ref.example.test/"quoted"\path`)
			accessLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})).ServeHTTP(httptest.NewRecorder(), request)

			contents, err := os.ReadFile(filepath.Join(directory, "access.log"))
			if err != nil {
				t.Fatal(err)
			}
			line := string(contents)
			target := request.URL.EscapedPath() + "?" + request.URL.RawQuery
			requestField := `"` + escapeAccessQuoted("GET "+target+" "+request.Proto) + `"`
			if !strings.Contains(line, requestField) {
				t.Fatalf("access log did not escape quoted request target: %q (want %q)", line, requestField)
			}
			if strings.Contains(line, `q="quoted"`) {
				t.Fatalf("access log retained an unescaped quote: %q", line)
			}
			if format == "apache" {
				userAgentField := `"` + escapeAccessQuoted(request.UserAgent()) + `"`
				if !strings.Contains(line, userAgentField) {
					t.Fatalf("Apache access log did not escape user-agent: %q (want %q)", line, userAgentField)
				}
			}
		})
	}
}
