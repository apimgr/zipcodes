package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPrivacyPageRendersNoJavaScriptConsentForm(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("privacy status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	for _, required := range []string{
		`href="#cookie-preferences" data-action="cookie-preferences"`,
		`<dialog id="cookie-preferences-modal" class="modal" open`,
		`<form id="cookie-preferences" class="stack" method="post" action="/server/consent">`,
		`name="choice" value="save"`,
		`name="consent_preferences" value="true" checked`,
		`name="consent_analytics" value="true"`,
		`type="checkbox" checked disabled`,
	} {
		if !strings.Contains(body, required) {
			t.Errorf("privacy page is missing no-JavaScript consent markup %q", required)
		}
	}
	if extractFormValue(body, "csrf_token") == "" {
		t.Fatal("privacy consent form has no CSRF token")
	}
	csrfCookieFound := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "csrf_token" && cookie.Value != "" {
			csrfCookieFound = true
		}
	}
	if !csrfCookieFound {
		t.Fatal("privacy consent form did not issue a CSRF cookie")
	}
}

func TestCookiePreferencesDialogUsesDataJSHook(t *testing.T) {
	stylesheet, err := staticFiles.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	script, err := staticFiles.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stylesheet), ".js-modal") || strings.Contains(string(script), "classList.add('js-modal')") {
		t.Fatal("cookie preferences JavaScript hook must not use a CSS class")
	}
	if !strings.Contains(string(stylesheet), ":not([data-js-modal])") || !strings.Contains(string(script), "setAttribute('data-js-modal', '')") {
		t.Fatal("cookie preferences dialog must use the data-js-modal hook")
	}
}

func TestPreferencesPageShowsEssentialCookiesAlwaysOn(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want 200", response.Code)
	}
	if !strings.Contains(response.Body.String(), `type="checkbox" checked disabled><span class="check-label">Essential cookies</span>`) {
		t.Fatal("preferences page does not expose essential cookies as checked and non-editable")
	}
}
