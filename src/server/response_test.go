package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func TestRespondError(t *testing.T) {
	response := httptest.NewRecorder()
	respondError(response, http.StatusBadRequest, "invalid request")

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if got := response.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != false || body["error"] != "REQUEST_FAILED" || body["message"] != "invalid request" {
		t.Fatalf("response = %#v", body)
	}
}

func TestHTMLRequestErrorsShowLocalizedValidationFlash(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	handler := i18n.LanguageContextMiddlewareWithConfig(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.writeRequestError(w, r, http.StatusBadRequest, "Invalid consent choice")
	}), "en", nil)
	handler.ServeHTTP(response, request)

	want := i18n.T("es", "web.error.invalid_consent", nil)
	body := response.Body.String()
	if response.Code != http.StatusBadRequest || !strings.Contains(body, `data-visitor-flash="error"`) || !strings.Contains(body, want) {
		t.Fatalf("HTML validation response = %d, expected localized error flash %q: %s", response.Code, want, body)
	}
	if strings.Contains(body, `<p role="alert">`+want+`</p>`) {
		t.Fatal("HTML validation error was duplicated as inline text and a toast")
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HTML validation cache policy = %q, want no-store", response.Header().Get("Cache-Control"))
	}

	jsonRequest := httptest.NewRequest(http.MethodPost, "/api/v1/example", nil)
	jsonRequest.Header.Set("Accept", "application/json")
	jsonResponse := httptest.NewRecorder()
	server.writeRequestError(jsonResponse, jsonRequest, http.StatusBadRequest, "Invalid consent choice")
	var payload map[string]any
	if err := json.Unmarshal(jsonResponse.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["message"] != i18n.T("en", "web.error.invalid_consent", nil) {
		t.Fatalf("JSON validation message = %#v", payload["message"])
	}
}
