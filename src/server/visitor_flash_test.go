package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func TestVisitorFlashRendersLocalizedNoJavaScriptFallbackAndConsumesOnce(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Accept-Language", "es")
	request.AddCookie(&http.Cookie{
		Name:  visitorFlashCookie,
		Value: server.signTokenViewCookie("flash:success:web.toast.preferences_saved"),
	})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)

	want := i18n.T("es", "web.toast.preferences_saved", nil)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `data-visitor-flash="success"`) || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("visitor flash response = %d, expected localized flash %q: %s", response.Code, want, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `id="toast-container"`) {
		t.Fatal("public page omitted its toast container")
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("flash response cache policy = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	cleared := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == visitorFlashCookie && cookie.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("visitor flash cookie was not cleared after rendering")
	}

	next := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	next.Header.Set("Accept", "text/html")
	next.Header.Set("Accept-Language", "es")
	nextResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(nextResponse, next)
	if strings.Contains(nextResponse.Body.String(), want) {
		t.Fatal("visitor flash was rendered more than once")
	}
}

func TestVisitorFlashRejectsUntrustedPayloadAndDoesNotConsumeForAPI(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: visitorFlashCookie, Value: "flash:success:web.toast.preferences_saved.invalid"})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if strings.Contains(response.Body.String(), "Preferences saved.") {
		t.Fatal("untrusted flash payload was rendered")
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	apiRequest.Header.Set("Accept", "text/html")
	apiRequest.AddCookie(&http.Cookie{Name: visitorFlashCookie, Value: server.signTokenViewCookie("flash:success:web.toast.preferences_saved")})
	apiResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(apiResponse, apiRequest)
	for _, cookie := range apiResponse.Result().Cookies() {
		if cookie.Name == visitorFlashCookie && cookie.MaxAge < 0 {
			t.Fatal("API response consumed a visitor flash intended for an HTML navigation")
		}
	}
}

func TestVisitorFlashTypeAndKeyAreAllowlisted(t *testing.T) {
	server, _ := newTestServer(t)
	for _, payload := range []string{
		"flash:unknown:web.toast.preferences_saved",
		"flash:success:errors.service_unavailable",
	} {
		if got := server.parseVisitorFlash(server.signTokenViewCookie(payload)); got != nil {
			t.Fatalf("unallowlisted flash %q parsed as %#v", payload, got)
		}
	}
	if got := server.parseVisitorFlash(server.signTokenViewCookie("flash:warning:preferences.consent_required")); got == nil || got.Type != "warning" {
		t.Fatalf("consent warning flash = %#v, want allowed warning", got)
	}
}

func TestVisitorFlashTextIsSignedAndEscaped(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/server/preferences/token/restore", nil)
	recorder := httptest.NewRecorder()
	server.setVisitorFlashText(recorder, request, "error", "Limit is <2>.")
	cookie := recorder.Result().Cookies()[0]
	message := server.parseVisitorFlash(cookie.Value)
	if message == nil || message.Type != "error" || message.Text != "Limit is <2>." {
		t.Fatalf("signed text flash = %#v", message)
	}
	redirect := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	redirect.Header.Set("Accept", "text/html")
	redirect.AddCookie(cookie)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, redirect)
	if !strings.Contains(response.Body.String(), "Limit is &lt;2&gt;.") {
		t.Fatal("flash text was not HTML-escaped")
	}
	for _, invalid := range []string{"flash-text:unknown:VGVzdA", "flash-text:error:***"} {
		if parsed := server.parseVisitorFlash(server.signTokenViewCookie(invalid)); parsed != nil {
			t.Fatalf("invalid text flash parsed as %#v", parsed)
		}
	}
}

func TestPreferencesPostSetsOneUseFlashForRedirect(t *testing.T) {
	server, _ := newTestServer(t)
	csrf, csrfCookie := preferencesCSRFForTest(t, server)
	form := "csrf_token=" + csrf + "&theme=light"
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("preferences POST = %d, want redirect", response.Code)
	}
	var flash *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == visitorFlashCookie {
			flash = cookie
		}
	}
	if flash == nil || !flash.HttpOnly || flash.MaxAge <= 0 || strings.Contains(flash.Value, "Preferences saved") {
		t.Fatalf("preferences flash cookie = %#v", flash)
	}

	redirected := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	redirected.Header.Set("Accept", "text/html")
	redirected.Header.Set("Accept-Language", "fr")
	redirected.AddCookie(flash)
	redirectedResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(redirectedResponse, redirected)
	want := i18n.T("fr", "web.toast.preferences_saved", nil)
	if redirectedResponse.Code != http.StatusOK || !strings.Contains(redirectedResponse.Body.String(), want) {
		t.Fatalf("redirected preferences flash = %d, want localized %q", redirectedResponse.Code, want)
	}
}
