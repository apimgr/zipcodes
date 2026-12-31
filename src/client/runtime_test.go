package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/logging"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}
func TestRetryTransportLocalizesNonReplayableRequestError(t *testing.T) {
	request, err := http.NewRequest(http.MethodPost, "https://example.test/api", io.NopCloser(strings.NewReader("payload")))
	if err != nil {
		t.Fatal(err)
	}
	transport := retryRoundTripper{
		next: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, io.ErrUnexpectedEOF
		}),
		retries:  1,
		language: "es",
	}
	_, err = transport.RoundTrip(request)
	if err == nil || err.Error() != "No se puede reintentar la solicitud porque su cuerpo no se puede volver a enviar." {
		t.Fatalf("localized retry error = %v", err)
	}
}

func TestResponseCacheStoresPublicGETResponses(t *testing.T) {
	directory := t.TempDir()
	var requests atomic.Int32
	transport := &responseCacheTransport{
		next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"X-Request-ID": []string{"request-1"}},
				Body:       io.NopCloser(strings.NewReader("public response")),
				Request:    request,
			}, nil
		}),
		directory: directory,
		ttl:       time.Minute,
		maxBytes:  1024,
	}
	endpoint, err := url.Parse("https://api.example.test/api/v1/zipcodes/90210")
	if err != nil {
		t.Fatal(err)
	}
	request := &http.Request{Method: http.MethodGet, URL: endpoint, Header: make(http.Header)}
	for range 2 {
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != "public response" {
			t.Fatalf("cached response body = %q", body)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("network requests = %d, want one cache fill", requests.Load())
	}
	request.Header.Set("Authorization", "Bearer owner-token")
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 {
		t.Fatalf("authenticated request used cache: network requests=%d", requests.Load())
	}
}

func TestResponseCacheAlwaysRefreshesAutodiscover(t *testing.T) {
	var requests atomic.Int32
	transport := &responseCacheTransport{
		next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Request:    request,
			}, nil
		}),
		directory: t.TempDir(), ttl: time.Minute, maxBytes: 1024,
	}
	endpoint, err := url.Parse("https://api.example.test/api/autodiscover")
	if err != nil {
		t.Fatal(err)
	}
	request := &http.Request{Method: http.MethodGet, URL: endpoint, Header: make(http.Header)}
	for range 2 {
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("autodiscover requests = %d, want a fresh request for each invocation", requests.Load())
	}
}

func TestResponseCacheBypassesVaryResponses(t *testing.T) {
	var requests atomic.Int32
	transport := &responseCacheTransport{
		next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requests.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Vary": []string{"Accept"}},
				Body:       io.NopCloser(strings.NewReader("representation")),
				Request:    request,
			}, nil
		}),
		directory: t.TempDir(), ttl: time.Minute, maxBytes: 1024,
	}
	endpoint, err := url.Parse("https://api.example.test/api/v1/zipcodes/90210")
	if err != nil {
		t.Fatal(err)
	}
	request := &http.Request{Method: http.MethodGet, URL: endpoint, Header: make(http.Header)}
	for range 2 {
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("network requests = %d, want Vary responses to bypass cache", requests.Load())
	}
}

func TestCacheSizeAndPagerSettingsValidation(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int64
		valid bool
	}{
		{value: "100MB", want: 100 << 20, valid: true},
		{value: "2GB", want: 2 << 30, valid: true},
		{value: "0MB", valid: false},
		{value: "large", valid: false},
	} {
		got, err := parseCacheLimit(test.value)
		if (err == nil) != test.valid || err == nil && got != test.want {
			t.Errorf("parseCacheLimit(%q) = %d, %v; want %d valid=%t", test.value, got, err, test.want, test.valid)
		}
	}
	for _, pager := range []string{"auto", "always", "never"} {
		if err := writeCLIOutput(io.Discard, io.Discard, []byte("value\n"), pager); err != nil {
			t.Errorf("writeCLIOutput with pager %q: %v", pager, err)
		}
	}
	if err := writeCLIOutput(io.Discard, io.Discard, nil, "sometimes"); err == nil {
		t.Fatal("invalid pager mode was accepted")
	}
	if _, err := parseCacheLimit("large", "es"); err == nil || !strings.Contains(err.Error(), "unidades") {
		t.Fatalf("Spanish cache validation error = %v", err)
	}
	if err := writeCLIOutput(io.Discard, io.Discard, nil, "sometimes", "es"); err == nil || !strings.Contains(err.Error(), "output.pager debe") {
		t.Fatalf("Spanish pager validation error = %v", err)
	}
}

type clientOutputFailure struct{}

func (clientOutputFailure) Write([]byte) (int, error) {
	return 0, errors.New("private output device detail")
}

func TestOutputWriteFailureUsesLocalizedMessageAndRetainsCause(t *testing.T) {
	err := writeCLIOutput(clientOutputFailure{}, io.Discard, []byte("result\n"), "never", "es")
	var localized localizedClientError
	if !errors.As(err, &localized) {
		t.Fatalf("output write failure type = %T, want localizedClientError", err)
	}
	if got, want := err.Error(), i18n.T("es", "client.messages.system_error", nil); got != want {
		t.Fatalf("output write failure message = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), "private output device detail") || errors.Unwrap(err) == nil {
		t.Fatalf("output write failure did not hide and retain the cause: %v", err)
	}
}

func TestClientEnvironmentUsesClosedAllowlist(t *testing.T) {
	t.Setenv("ZIPCODES_SERVER_TIMEOUT", "45s")
	t.Setenv("ZIPCODES_OUTPUT_FORMAT", "json")
	t.Setenv("ZIPCODES_OUTPUT_COLOR", "never")
	t.Setenv("ZIPCODES_LANG", "es")
	t.Setenv("ZIPCODES_CACHE_ENABLED", "false")
	t.Setenv("ZIPCODES_OUTPUT_EMOJI", "yes")
	t.Setenv("ZIPCODES_SERVER_RETRY", "invalid")
	configuration := defaultCLIConfig()
	if err := applyClientEnvironment(configuration, ""); err != nil {
		t.Fatalf("apply client environment: %v", err)
	}
	if configuration.Server.Timeout != "45s" || configuration.Output.Format != "json" || configuration.Output.Color != "never" {
		t.Fatalf("listed environment variables were ignored: %#v", configuration)
	}
	if configuredClientLanguage(configuration) != "auto" || !configuration.Cache.Enabled || configuration.Output.Emoji == nil || !*configuration.Output.Emoji || configuration.Server.Retry != 3 {
		t.Fatalf("listed and unlisted environment variables were applied incorrectly: %#v", configuration)
	}
}

func TestClientConfigLoadsEmojiOverride(t *testing.T) {
	configRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configRoot)
	path := filepath.Join(configRoot, internalOrg, projectName, "cli.yml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("output:\n  emoji: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configuration, _, err := loadConfigFor("")
	if err != nil {
		t.Fatal(err)
	}
	if configuration.Output.Emoji == nil || !*configuration.Output.Emoji {
		t.Fatalf("configured output.emoji = %v, want true", configuration.Output.Emoji)
	}
}

func TestPagerExitDoesNotChangeCommandResult(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestPagerCommandFailureHelper$")
	command.Env = append(os.Environ(), "ZIPCODES_PAGER_HELPER=1")
	if err := runPagerCommand(command, []byte("result\n"), io.Discard, io.Discard, "es"); err != nil {
		t.Fatalf("pager exit changed the command result: %v", err)
	}
}

func TestPagerStartFailurePrintsOutputDirectly(t *testing.T) {
	var output bytes.Buffer
	command := exec.Command(filepath.Join(t.TempDir(), "missing-pager"))
	if err := runPagerCommand(command, []byte("result\n"), &output, io.Discard, "es"); err != nil {
		t.Fatalf("pager start failure = %v", err)
	}
	if got := output.String(); got != "result\n" {
		t.Fatalf("direct fallback output = %q, want result", got)
	}
}

func TestAutoPagerRequiresEligibleTerminalOutput(t *testing.T) {
	for _, test := range []struct {
		name          string
		mode          string
		format        string
		inputTerminal bool
		outputTTY     bool
		terminal      string
		lines         int
		rows          int
		want          bool
	}{
		{name: "long table", mode: "auto", format: "table", inputTerminal: true, outputTTY: true, terminal: "xterm", lines: 25, rows: 24, want: true},
		{name: "long plain", mode: "auto", format: "plain", inputTerminal: true, outputTTY: true, terminal: "xterm", lines: 25, rows: 24, want: true},
		{name: "fits", mode: "auto", format: "table", inputTerminal: true, outputTTY: true, terminal: "xterm", lines: 24, rows: 24},
		{name: "json", mode: "auto", format: "json", inputTerminal: true, outputTTY: true, terminal: "xterm", lines: 80, rows: 24},
		{name: "stdin redirected", mode: "auto", format: "table", outputTTY: true, terminal: "xterm", lines: 80, rows: 24},
		{name: "stdout redirected", mode: "always", format: "table", inputTerminal: true, terminal: "xterm", lines: 80, rows: 24},
		{name: "dumb terminal", mode: "auto", format: "table", inputTerminal: true, outputTTY: true, terminal: "dumb", lines: 80, rows: 24},
		{name: "always accepts json", mode: "always", format: "json", outputTTY: true, terminal: "dumb", want: true},
		{name: "never", mode: "never", format: "table", inputTerminal: true, outputTTY: true, terminal: "xterm", lines: 80, rows: 24},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldPageCLIOutput(test.mode, test.format, test.inputTerminal, test.outputTTY, test.terminal, test.lines, test.rows); got != test.want {
				t.Fatalf("shouldPageCLIOutput() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestResolvePagerCommandPrecedenceAndLessEnvironment(t *testing.T) {
	environ := []string{"PATH=/bin", "PAGER=custom-pager --flag value"}
	command, ok := resolvePagerCommand(environ, func(name string) (string, error) {
		if name == "custom-pager" {
			return "/bin/custom-pager", nil
		}
		return "", exec.ErrNotFound
	})
	if !ok || command.Path != "/bin/custom-pager" || len(command.Args) != 3 || command.Args[1] != "--flag" || command.Args[2] != "value" {
		t.Fatalf("configured PAGER command = %#v, ok=%t", command, ok)
	}

	command, ok = resolvePagerCommand([]string{"PATH=/bin"}, func(name string) (string, error) {
		if name == "less" {
			return "/bin/less", nil
		}
		return "", exec.ErrNotFound
	})
	less, lessSet := environmentValue(command.Env, "LESS")
	if !ok || !lessSet || less != "FRX" {
		t.Fatalf("default less command/environment = %#v, ok=%t", command, ok)
	}

	command, ok = resolvePagerCommand([]string{"PATH=/bin", "LESS=F"}, func(name string) (string, error) {
		if name == "less" {
			return "/bin/less", nil
		}
		return "", exec.ErrNotFound
	})
	less, lessSet = environmentValue(command.Env, "LESS")
	if !ok || !lessSet || less != "F" {
		t.Fatalf("user LESS setting was changed: %#v, ok=%t", command, ok)
	}

	_, ok = resolvePagerCommand([]string{"PAGER=missing"}, func(string) (string, error) {
		return "", exec.ErrNotFound
	})
	if ok {
		t.Fatal("missing configured PAGER unexpectedly selected a fallback")
	}
}

func TestPagerCommandFailureHelper(t *testing.T) {
	if os.Getenv("ZIPCODES_PAGER_HELPER") == "1" {
		os.Exit(7)
	}
}

func TestClientInvocationLogsAreLocalizedASCIIAndOmitRawErrors(t *testing.T) {
	for _, language := range []string{"en", "es", "fr", "de", "it", "ar"} {
		t.Run(language, func(t *testing.T) {
			directory := t.TempDir()
			manager, err := logging.Configure(directory, logging.Config{
				Level: "debug",
				Files: map[string]logging.FileConfig{
					"server": {Filename: "server.log", Format: "text", Enabled: true},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			setActiveClientLogger(manager, "debug")
			logClientInvocation(language, errors.New("secret-private-diagnostic"), nil)
			trace := &requestTrace{
				started:   time.Now().Add(-time.Second),
				server:    "https://api.example.test",
				requestID: "request-123",
			}
			logClientInvocation(language, nil, trace)
			setActiveClientLogger(nil, "")
			if err := manager.Close(); err != nil {
				t.Fatal(err)
			}

			contents, err := os.ReadFile(filepath.Join(directory, "server.log"))
			if err != nil {
				t.Fatal(err)
			}
			text := string(contents)
			invocation := i18n.T(language, "client.messages.log_invocation_failed", map[string]any{"error_type": fmt.Sprintf("%T", errors.New("example"))})
			requestPrefix := i18n.T(language, "client.messages.log_request_completed", map[string]any{
				"server": "https://api.example.test", "request_id": "request-123", "elapsed": "",
			})
			for _, message := range []string{invocation, requestPrefix} {
				for _, character := range message {
					if character > 0x7e {
						t.Errorf("%s log translation is not ASCII: %q", language, message)
						break
					}
				}
				if !strings.Contains(text, message) {
					t.Errorf("%s log does not contain translated message %q: %s", language, message, text)
				}
			}
			for _, character := range text {
				if character > 0x7e {
					t.Fatalf("%s text log contains non-ASCII rune U+%04X", language, character)
				}
			}
			if strings.Contains(text, "secret-private-diagnostic") || !strings.Contains(text, "request-123") {
				t.Fatalf("%s log leaked a raw error or omitted request context: %s", language, text)
			}
		})
	}
}
