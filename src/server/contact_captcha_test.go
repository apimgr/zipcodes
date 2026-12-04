package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/requestid"
	"github.com/apimgr/zipcodes/src/database"
)

type contactCaptchaStub struct{ calls int }

func (stub *contactCaptchaStub) VerifyContactCaptcha(context.Context, *http.Request, map[string]string) error {
	stub.calls++
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return fn(request) }

func TestConfiguredContactCaptchaProviderAndFallbackPaths(t *testing.T) {
	requestID := "550e8400-e29b-41d4-a716-446655440000"
	ctx := requestid.WithContext(context.Background(), requestID)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.test/server/contact", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.RemoteAddr = "198.51.100.5:12345"
	providerCalls := 0
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		providerCalls++
		if request.URL.Host != "www.google.com" || request.URL.Path != "/recaptcha/api/siteverify" {
			t.Errorf("provider request URL = %s", request.URL)
		}
		if got := request.Header.Get("X-Request-ID"); got != requestID {
			t.Errorf("provider request ID = %q, want %q", got, requestID)
		}
		if err := request.ParseForm(); err != nil || request.Form.Get("secret") != "provider-secret" || request.Form.Get("response") != "captcha-token" || request.Form.Get("remoteip") != "198.51.100.5" {
			t.Errorf("provider request form = %v, err=%v", request.Form, err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true}`)), Header: make(http.Header)}, nil
	})}
	fallback := &contactCaptchaStub{}
	captcha := configuredContactCaptcha{simple: fallback, provider: "recaptcha", secret: "provider-secret", client: client}
	if err := captcha.VerifyContactCaptcha(ctx, request, map[string]string{"captcha_response": "captcha-token"}); err != nil {
		t.Fatalf("valid provider response: %v", err)
	}
	if providerCalls != 1 || fallback.calls != 0 {
		t.Fatalf("provider calls=%d fallback calls=%d", providerCalls, fallback.calls)
	}
	if err := captcha.VerifyContactCaptcha(ctx, request, map[string]string{}); err != nil {
		t.Fatalf("simple fallback: %v", err)
	}
	if fallback.calls != 1 {
		t.Fatalf("simple fallback calls=%d", fallback.calls)
	}
	request.Host = "hidden-service.onion"
	if err := captcha.VerifyContactCaptcha(ctx, request, map[string]string{"captcha_response": "ignored"}); err != nil {
		t.Fatalf("overlay fallback: %v", err)
	}
	request.Host = "hidden-service.onion:80"
	if err := captcha.VerifyContactCaptcha(ctx, request, map[string]string{"captcha_response": "ignored"}); err != nil {
		t.Fatalf("onion host with port fallback: %v", err)
	}
	request.Host = "private-site.i2p:80"
	if err := captcha.VerifyContactCaptcha(ctx, request, map[string]string{"captcha_response": "ignored"}); err != nil {
		t.Fatalf("I2P host with port fallback: %v", err)
	}
	if providerCalls != 1 || fallback.calls != 4 {
		t.Fatalf("overlay should use local CAPTCHA: provider=%d fallback=%d", providerCalls, fallback.calls)
	}
}

func TestSimpleContactCaptchaUsesVisitorLanguage(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close CAPTCHA database: %v", err)
		}
	})
	_, issuer := NewSimpleContactCaptcha(db)
	request, err := http.NewRequest(http.MethodGet, "https://example.test/server/contact", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept-Language", "es")
	var question string
	wrapped := i18n.LanguageContextMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, localized *http.Request) {
		_, question, err = issuer(localized.Context(), localized)
	}))
	wrapped.ServeHTTP(httptest.NewRecorder(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(question, "¿Cuánto es ") || !strings.HasSuffix(question, "?") {
		t.Fatalf("Spanish CAPTCHA question = %q", question)
	}
}

func TestConfiguredContactCaptchaRejectsUnavailableOrFailedProviders(t *testing.T) {
	request, err := http.NewRequest(http.MethodPost, "https://example.test/contact", nil)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{"h-captcha-response": "token"}
	for _, captcha := range []configuredContactCaptcha{
		{provider: "hcaptcha", client: &http.Client{}},
		{provider: "unknown", secret: "secret", client: &http.Client{}},
	} {
		if err := captcha.VerifyContactCaptcha(context.Background(), request, fields); err == nil {
			t.Fatal("unavailable provider was accepted")
		}
	}
	for _, response := range []struct {
		status int
		body   string
	}{{http.StatusForbidden, `{"success":true}`}, {http.StatusOK, `{"success":false}`}, {http.StatusOK, `invalid`}} {
		captcha := configuredContactCaptcha{provider: "hcaptcha", secret: "secret", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: response.status, Body: io.NopCloser(strings.NewReader(response.body)), Header: make(http.Header)}, nil
		})}}
		if err := captcha.VerifyContactCaptcha(context.Background(), request, fields); err == nil {
			t.Errorf("provider response %d %q was accepted", response.status, response.body)
		}
	}
	transportErr := errors.New("provider unavailable")
	captcha := configuredContactCaptcha{provider: "hcaptcha", secret: "secret", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, transportErr })}}
	if err := captcha.VerifyContactCaptcha(context.Background(), request, fields); !errors.Is(err, transportErr) {
		t.Fatalf("provider transport error = %v", err)
	}
}
