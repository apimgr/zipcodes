package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
)

func preferencesCSRFForTest(t *testing.T, server *Server, ownerTokens ...string) (string, *http.Cookie) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	if len(ownerTokens) > 0 {
		request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: ownerTokens[0]})
	}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	token := extractFormValue(response.Body.String(), "csrf_token")
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			return token, cookie
		}
	}
	t.Fatal("preferences page did not provide a CSRF cookie")
	return "", nil
}

func TestPreferenceImportValuesDropsWebControls(t *testing.T) {
	input := url.Values{
		"theme":               {"light"},
		"consent_form":        {"invalid"},
		"consent_preferences": {"true"},
		"consent_analytics":   {"true"},
		"ccpa_opt_out":        {"true"},
		"csrf_token":          {"token"},
		"code":                {"lang=fr"},
		"redirect":            {"/server/preferences"},
		"action":              {"reset"},
		"cookie_consent":      {"forged"},
	}
	got := preferenceImportValues(input)
	if got.Get("theme") != "light" || got.Get("cookie_consent") != "forged" {
		t.Fatalf("preference import values = %#v", got)
	}
	for _, key := range []string{"consent_form", "consent_preferences", "consent_analytics", "ccpa_opt_out", "csrf_token", "code", "redirect", "action"} {
		if _, exists := got[key]; exists {
			t.Errorf("control field %q was retained", key)
		}
	}
	if input.Get("consent_form") != "invalid" {
		t.Fatal("filter mutated the caller's form values")
	}
}

func TestPreferencesPageLocalizesVisibleControls(t *testing.T) {
	server, _ := newTestServer(t)
	cases := []struct {
		language string
		labels   []string
	}{
		{language: "en", labels: []string{"Appearance", "Cookie consent", "Allow preference cookies", "Reset", "Erase everything"}},
		{language: "es", labels: []string{"Apariencia", "Consentimiento de cookies", "Permitir cookies de preferencias", "Restablecer", "Borrar todo"}},
		{language: "fr", labels: []string{"Apparence", "Consentement aux cookies", "Autoriser les cookies de préférences", "Réinitialiser", "Tout effacer"}},
		{language: "de", labels: []string{"Darstellung", "Cookie-Einwilligung", "Präferenz-Cookies erlauben", "Zurücksetzen", "Alles löschen"}},
		{language: "ar", labels: []string{"المظهر", "الموافقة على ملفات تعريف الارتباط", "السماح بملفات تعريف ارتباط التفضيلات", "إعادة الضبط", "محو كل شيء"}},
		{language: "it", labels: []string{"Aspetto", "Consenso ai cookie", "Consenti i cookie delle preferenze", "Reimposta", "Cancella tutto"}},
	}
	for _, test := range cases {
		t.Run(test.language, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Accept-Language", test.language)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("preferences status = %d, want 200", response.Code)
			}
			for _, label := range test.labels {
				if !strings.Contains(response.Body.String(), label) {
					t.Errorf("%s preferences page is missing translated control %q", test.language, label)
				}
			}
			parts := strings.SplitN(response.Body.String(), `id="lang" name="lang">`, 2)
			if len(parts) != 2 {
				t.Fatal("preferences language selector was not rendered")
			}
			languageOptions := strings.SplitN(parts[1], "</select>", 2)[0]
			if strings.Count(languageOptions, " selected") != 1 || !strings.Contains(languageOptions, `<option value="auto" selected>`) {
				t.Errorf("automatic language is not the sole selected option: %s", languageOptions)
			}
		})
	}
	explicit := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	explicit.Header.Set("Accept", "text/html")
	explicit.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	explicitResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(explicitResponse, explicit)
	parts := strings.SplitN(explicitResponse.Body.String(), `id="lang" name="lang">`, 2)
	if len(parts) != 2 {
		t.Fatal("preferences language selector was not rendered")
	}
	languageOptions := strings.SplitN(parts[1], "</select>", 2)[0]
	if strings.Count(languageOptions, " selected") != 1 || !strings.Contains(languageOptions, `<option value="fr" lang="fr" selected>`) {
		t.Fatalf("explicit language is not the sole selected option: %s", languageOptions)
	}
}

func TestPreferencesActionOrderAndResetStyle(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preferences status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	start := strings.Index(body, `<div class="form-actions preferences-actions">`)
	if start < 0 {
		t.Fatal("preferences action row was not rendered")
	}
	end := strings.Index(body[start:], `</div>`)
	if end < 0 {
		t.Fatal("preferences action row was not closed")
	}
	actions := body[start : start+end]
	save := strings.Index(actions, `class="btn btn-primary"`)
	cancel := strings.Index(actions, `class="btn btn-secondary"`)
	reset := strings.Index(actions, `class="btn btn-danger preferences-reset"`)
	if save < 0 || cancel < 0 || reset < 0 || save >= cancel || cancel >= reset {
		t.Fatalf("preferences actions must be Save, Cancel, Reset in tab order: %s", actions)
	}
}

func TestConfiguredAvailableLanguagesLimitPreferencesAndCookies(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.I18N.DefaultLanguage = "fr"
		cfg.Server.I18N.AvailableLanguages = []string{"en", "fr"}
	})
	request := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `<option value="fr" lang="fr">Français</option>`) || strings.Contains(response.Body.String(), `<option value="es" lang="es">Español</option>`) {
		t.Fatalf("preference language choices do not follow configured locales: status=%d body=%s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodGet, "/server/about?lang=es", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" && cookie.Value == "es" {
			t.Fatal("unavailable locale was persisted as a language preference")
		}
	}
}

func TestPreferenceSyncPageLocalizesVisibleControls(t *testing.T) {
	server, _ := newTestServer(t)
	cases := []struct {
		language string
		labels   []string
	}{
		{language: "en", labels: []string{"Sync preferences", "Preference URL", "Preference code", "Paste a preference URL, query string, or code"}},
		{language: "es", labels: []string{"Sincronizar preferencias", "URL de preferencias", "Código de preferencias", "Pega una URL, una cadena de consulta o un código de preferencias"}},
		{language: "fr", labels: []string{"Synchroniser les préférences", "URL des préférences", "Code des préférences", "Collez une URL, une chaîne de requête ou un code de préférences"}},
		{language: "de", labels: []string{"Einstellungen synchronisieren", "Einstellungs-URL", "Einstellungscode", "Fügen Sie eine Einstellungs-URL, Abfragezeichenfolge oder einen Code ein"}},
		{language: "ar", labels: []string{"مزامنة التفضيلات", "رابط التفضيلات", "رمز التفضيلات", "الصق رابط تفضيلات أو سلسلة استعلام أو رمزًا"}},
		{language: "it", labels: []string{"Sincronizza preferenze", "URL delle preferenze", "Codice delle preferenze", "Incolla un URL, una stringa di query o un codice delle preferenze"}},
	}
	for _, test := range cases {
		t.Run(test.language, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Accept-Language", test.language)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("preferences sync status = %d, want 200", response.Code)
			}
			for _, label := range test.labels {
				if !strings.Contains(response.Body.String(), label) {
					t.Errorf("%s preferences sync page is missing translated control %q", test.language, label)
				}
			}
		})
	}
}

func TestPreferenceSyncExportCaptionsAreNotFormLabels(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("sync page status = %d, want %d", response.Code, http.StatusOK)
	}
	body := response.Body.String()
	for _, invalid := range []string{`<label for="sync-url">`, `<label for="sync-code">`} {
		if strings.Contains(body, invalid) {
			t.Errorf("export caption uses a form label for non-control content: %q", invalid)
		}
	}
	for _, expected := range []string{`<p class="form-group-label">Preference URL</p>`, `<p class="form-group-label">Preference code</p>`} {
		if !strings.Contains(body, expected) {
			t.Errorf("sync page is missing non-control export caption %q", expected)
		}
	}
}

func TestPreferenceSyncImportCannotGrantConsent(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?theme=light&consent_form=invalid&consent_preferences=true&ccpa_opt_out=true", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("import status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" || cookie.Name == "cookie_consent" || cookie.Name == "ccpa_opt_out" {
			t.Fatalf("unconsented import changed %s cookie: %#v", cookie.Name, cookie)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	data, _ := payload["data"].(map[string]any)
	if data["consent_required"] != true {
		t.Fatalf("import response does not report consent requirement: %#v", data)
	}
	ignored, _ := data["ignored"].([]any)
	for _, value := range ignored {
		if strings.Contains(strings.Join([]string{"consent_form", "consent_preferences", "ccpa_opt_out"}, ","), value.(string)) {
			t.Fatalf("control field appeared in ignored values: %#v", ignored)
		}
	}
}

func TestPreferenceSyncDirectValuesOverrideCode(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?code=theme%3Dlight%26lang%3Dfr&theme=auto&consent_form=not-a-bool", nil)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("import status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	want := map[string]string{"theme": "auto", "lang": "fr"}
	for _, cookie := range response.Result().Cookies() {
		if value, ok := want[cookie.Name]; ok {
			if cookie.Value != value {
				t.Errorf("%s cookie = %q, want %q", cookie.Name, cookie.Value, value)
			}
			delete(want, cookie.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing imported cookies: %#v", want)
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	data, _ := payload["data"].(map[string]any)
	if data["consent_required"] != nil {
		t.Fatalf("valid consent unexpectedly required: %#v", data)
	}
}

func TestPreferenceAPISaveCannotUseWebConsentControls(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(`{"theme":"light","consent_form":"true","consent_preferences":"true","ccpa_opt_out":"true"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("save status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" || cookie.Name == "cookie_consent" || cookie.Name == "ccpa_opt_out" {
			t.Fatalf("API save changed cookie %q using web-only controls: %#v", cookie.Name, cookie)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode save response: %v", err)
	}
	data, _ := payload["data"].(map[string]any)
	if data["consent_required"] != true {
		t.Fatalf("save response does not report consent requirement: %#v", data)
	}
}

func TestPreferenceAPISaveRejectsEmptyOrInvalidInput(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "empty JSON", contentType: "application/json", body: `{}`},
		{name: "invalid JSON value", contentType: "application/json", body: `{"theme":"sepia"}`},
		{name: "unsupported language without consent", contentType: "application/json", body: `{"lang":"unsupported"}`},
		{name: "invalid form value", contentType: "application/x-www-form-urlencoded", body: "theme=sepia"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newTestServer(t)
			request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.contentType)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("save status = %d, want %d: %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload["error"] != "VALIDATION_FAILED" {
				t.Fatalf("save error = %#v, want VALIDATION_FAILED", payload["error"])
			}
		})
	}
}

func TestPreferenceImportDoesNotReportConsentForInvalidValues(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?lang=unsupported&zipcodes_pref_Upper=value&zipcodes_pref_sort=bad%2Fvalue", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("import status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	data, _ := payload["data"].(map[string]any)
	if data["consent_required"] != nil {
		t.Fatalf("invalid values unexpectedly require consent: %#v", data)
	}
	ignored, _ := data["ignored"].([]any)
	if len(ignored) != 3 || ignored[0] != "lang" || ignored[1] != "zipcodes_pref_Upper" || ignored[2] != "zipcodes_pref_sort" {
		t.Fatalf("invalid values were not reported as ignored: %#v", ignored)
	}
}

func TestSafePreferenceSyncRedirectFallsThroughUnsafeAndRecursiveTargets(t *testing.T) {
	tests := []struct {
		name     string
		redirect string
		referer  string
		want     string
	}{
		{name: "external redirect falls through to same origin referer", redirect: "//evil.example/path", referer: "https://example.test/continue?from=sync", want: "/continue?from=sync"},
		{name: "save route falls through to referer", redirect: "/server/preferences?theme=dark", referer: "https://example.test/continue", want: "/continue"},
		{name: "import route falls through to fallback", redirect: "/server/preferences/sync/import?theme=dark", want: "/"},
		{name: "backslash path falls through to referer", redirect: `/\evil.example`, referer: "https://example.test/continue", want: "/continue"},
		{name: "absolute URL falls through to referer", redirect: "https://evil.example/path", referer: "https://example.test/continue", want: "/continue"},
		{name: "CRLF path falls through to referer", redirect: "/safe\r\nLocation: https://evil.example", referer: "https://example.test/continue", want: "/continue"},
		{name: "unsafe referer falls through to fallback", redirect: "//evil.example", referer: "https://evil.example/continue", want: "/"},
		{name: "safe relative redirect wins", redirect: "/continue?ok=1", referer: "https://example.test/other", want: "/continue?ok=1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/preferences/sync/import?redirect="+url.QueryEscape(test.redirect), nil)
			request.Host = "example.test"
			request.Header.Set("Referer", test.referer)
			if got := safePreferenceSyncRedirect(request, "/"); got != test.want {
				t.Fatalf("redirect = %q, want %q", got, test.want)
			}
		})
	}
}

func TestPreferencesPostInvalidValuesRedirects(t *testing.T) {
	server, _ := newTestServer(t)
	pageResponse := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	pageRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(pageResponse, pageRequest)
	csrf := extractFormValue(pageResponse.Body.String(), "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("preferences page did not provide a CSRF field and cookie")
	}
	form := url.Values{"csrf_token": {csrf}, "theme": {"sepia"}, "consent_form": {"invalid"}, "consent_preferences": {"perhaps"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid preference submit = %d Cache-Control=%q", response.Code, response.Header().Get("Cache-Control"))
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" || cookie.Name == "cookie_consent" {
			t.Fatalf("invalid preferences wrote %s cookie: %#v", cookie.Name, cookie)
		}
	}
}

func TestPreferencesPostRequiresCSRFAndRedirectsEmptyValues(t *testing.T) {
	server, _ := newTestServer(t)
	csrf, csrfCookie := preferencesCSRFForTest(t, server)
	tests := []struct {
		name   string
		form   url.Values
		status int
	}{
		{name: "no preference fields", form: url.Values{"csrf_token": {csrf}}, status: http.StatusSeeOther},
		{name: "only invalid code", form: url.Values{"csrf_token": {csrf}, "code": {"%%%"}}, status: http.StatusSeeOther},
		{name: "missing csrf field", form: url.Values{"theme": {"dark"}}, status: http.StatusForbidden},
		{name: "invalid csrf field", form: url.Values{"csrf_token": {"invalid"}}, status: http.StatusForbidden},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(test.form.Encode()))
			request.Header.Set("Accept", "text/html")
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.AddCookie(csrfCookie)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("preferences POST status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			if test.status == http.StatusSeeOther {
				if response.Header().Get("Location") != "/" || response.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("empty preferences redirect headers = %#v", response.Header())
				}
			}
		})
	}
}

func TestPreferenceSyncPostRequiresCSRFAndRedirectsEmptyImports(t *testing.T) {
	server, _ := newTestServer(t)
	pageResponse := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
	pageRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(pageResponse, pageRequest)
	csrf := extractFormValue(pageResponse.Body.String(), "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("preference sync page did not provide a CSRF field and cookie")
	}
	tests := []struct {
		name   string
		form   url.Values
		cookie bool
		status int
	}{
		{name: "no preference fields", form: url.Values{"csrf_token": {csrf}}, cookie: true, status: http.StatusSeeOther},
		{name: "only invalid code", form: url.Values{"csrf_token": {csrf}, "code": {"%%%"}}, cookie: true, status: http.StatusSeeOther},
		{name: "missing csrf", form: url.Values{"code": {"%%%"}}, cookie: true, status: http.StatusForbidden},
		{name: "invalid csrf", form: url.Values{"csrf_token": {"invalid"}}, cookie: true, status: http.StatusForbidden},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/server/preferences/sync", strings.NewReader(test.form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if test.cookie {
				request.AddCookie(csrfCookie)
			}
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("preference sync POST status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			if test.status == http.StatusSeeOther && response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("preference sync redirect Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestPreferencesSaveIgnoresSyncCodeField(t *testing.T) {
	server, _ := newTestServer(t)
	pageResponse := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	pageRequest.Header.Set("Accept", "text/html")
	server.Router().ServeHTTP(pageResponse, pageRequest)
	csrf := extractFormValue(pageResponse.Body.String(), "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("preferences page did not provide a CSRF field and cookie")
	}
	form := url.Values{"csrf_token": {csrf}, "code": {"theme=light&lang=fr"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Accept", "text/html")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("preferences save with a code control field = %d, want 303", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" || cookie.Name == "lang" {
			t.Fatalf("preferences save applied sync code to %s: %#v", cookie.Name, cookie)
		}
	}
}

func TestPreferencesResetClearsPathScopedAndGuestCookies(t *testing.T) {
	server, _ := newTestServer(t)
	pageResponse := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageRequest.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: "owner-secret", Path: "/"})
	server.Router().ServeHTTP(pageResponse, pageRequest)
	csrf := extractFormValue(pageResponse.Body.String(), "csrf_token")
	var csrfCookie *http.Cookie
	for _, cookie := range pageResponse.Result().Cookies() {
		if cookie.Name == "csrf_token" {
			csrfCookie = cookie
		}
	}
	if csrf == "" || csrfCookie == nil {
		t.Fatal("preferences page did not provide a CSRF field and cookie")
	}
	form := url.Values{"csrf_token": {csrf}, "action": {"reset"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: "owner-secret", Path: "/"})
	request.AddCookie(&http.Cookie{Name: "other_app_cookie", Value: "preserve-me", Path: "/"})
	for _, name := range []string{"theme", "lang", "zipcodes_pref_sort", "cookie_consent", "ccpa_opt_out", "zipcodes_build", dismissedAnnouncementsCookie, visitorFlashCookie} {
		request.AddCookie(&http.Cookie{Name: name, Value: "guest-state", Path: "/"})
	}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != `"storage"` {
		t.Fatalf("reset response = %d Clear-Site-Data=%q", response.Code, response.Header().Get("Clear-Site-Data"))
	}
	cleared := make(map[string]bool)
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == visitorFlashCookie && cookie.MaxAge >= 0 {
			t.Fatal("reset recreated a visitor flash cookie")
		}
		if cookie.Name == ownerTokenCookie || cookie.Name == "csrf_token" {
			t.Fatalf("reset cleared credential cookie %q", cookie.Name)
		}
		if cookie.Name == "other_app_cookie" {
			t.Fatal("reset attempted to clear a cookie this app does not own")
		}
		if cookie.MaxAge < 0 {
			cleared[cookie.Name] = true
			if !cookie.HttpOnly {
				t.Errorf("reset cookie %q is not HttpOnly", cookie.Name)
			}
		}
	}
	for _, name := range []string{"theme", "lang", "zipcodes_pref_sort", "cookie_consent", "ccpa_opt_out", "zipcodes_build", dismissedAnnouncementsCookie, visitorFlashCookie} {
		if !cleared[name] {
			t.Errorf("reset did not clear %q", name)
		}
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == tokenViewCookie {
			t.Error("reset must preserve the token view credential cookie")
		}
	}
}

func TestConsentAuditOmitsOriginIPUnlessPCIDSSIsEnabled(t *testing.T) {
	logDir := t.TempDir()
	manager, err := logging.Configure(logDir, logging.Config{Files: map[string]logging.FileConfig{
		"audit": {Filename: "audit.log", Format: "json", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	server, _ := newTestServer(t)
	token, csrfCookie := preferencesCSRFForTest(t, server, "owner-secret")
	form := url.Values{"csrf_token": {token}, "choice": {"decline"}}
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.RemoteAddr = "203.0.113.149:43122"
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true, Analytics: true})})
	request.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})
	request.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	request.AddCookie(&http.Cookie{Name: "zipcodes_pref_sort", Value: "name"})
	request.AddCookie(&http.Cookie{Name: ownerTokenCookie, Value: "owner-secret"})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("decline response = %d Clear-Site-Data=%q", response.Code, response.Header().Get("Clear-Site-Data"))
	}
	cleared := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			cleared[cookie.Name] = true
		}
		if cookie.Name == ownerTokenCookie {
			t.Fatal("consent decline cleared the owner credential")
		}
	}
	for _, name := range []string{"theme", "lang", "zipcodes_pref_sort"} {
		if !cleared[name] {
			t.Errorf("decline did not expire preference cookie %q", name)
		}
	}
	consentFound := false
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "cookie_consent" {
			consentFound = true
			if !cookie.HttpOnly {
				t.Error("consent cookie is not HttpOnly")
			}
			consent, ok := decodeCookieConsent(cookie.Value)
			if !ok || consent.Preferences || consent.Analytics {
				t.Errorf("decline consent cookie = %#v, valid=%t", consent, ok)
			}
		}
	}
	if !consentFound {
		t.Fatal("decline did not persist the consent choice")
	}
	defaultAudit, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"203.0.113.149", "2001:db8::149"} {
		if strings.Contains(string(defaultAudit), address) {
			t.Fatalf("default consent audit contains request-source address %q: %s", address, defaultAudit)
		}
	}
	updatedConfig := server.configSnapshot()
	updatedConfig.Compliance.PCIDSS = true
	server.ApplyConfig(updatedConfig)
	request.RemoteAddr = "[2001:db8::149]:43122"
	server.auditConsentUpdate(request, cookieConsent{Essential: true})
	event, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"event":"compliance.consent_updated"`, `"type":"anonymous"`, `"ip":"2001:db8::149"`, `"policy_version":"1"`} {
		if !strings.Contains(string(event), field) {
			t.Errorf("consent audit event missing %s: %s", field, event)
		}
	}
}

func TestPreferencesSaveWithdrawalExpiresCookiesAndBlocksWrites(t *testing.T) {
	server, _ := newTestServer(t)
	token, csrfCookie := preferencesCSRFForTest(t, server)
	form := url.Values{
		"csrf_token":          {token},
		"consent_form":        {"1"},
		"consent_preferences": {"false"},
		"consent_analytics":   {"false"},
		"theme":               {"dark"},
		"lang":                {"fr"},
	}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true, Analytics: true})})
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	request.AddCookie(&http.Cookie{Name: "lang", Value: "en"})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("withdrawal response = %d Clear-Site-Data=%q", response.Code, response.Header().Get("Clear-Site-Data"))
	}
	cleared := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" || cookie.Name == "lang" {
			if cookie.MaxAge < 0 {
				cleared[cookie.Name] = true
				if !cookie.HttpOnly {
					t.Errorf("withdrawn preference cookie %q is not HttpOnly", cookie.Name)
				}
			} else {
				t.Errorf("withdrawal re-applied %s=%q", cookie.Name, cookie.Value)
			}
		}
		if cookie.Name == "cookie_consent" {
			if !cookie.HttpOnly {
				t.Error("withdrawn consent cookie is not HttpOnly")
			}
			consent, ok := decodeCookieConsent(cookie.Value)
			if !ok || consent.Preferences || consent.Analytics {
				t.Errorf("withdrawal consent cookie = %#v, valid=%t", consent, ok)
			}
		}
	}
	if !cleared["theme"] || !cleared["lang"] {
		t.Fatalf("withdrawal did not expire existing preferences: %#v", cleared)
	}
}

func TestPreferenceSyncImportInputVariantsAndLimits(t *testing.T) {
	query := "theme=light&lang=fr"
	plainURL := "https://example.test/server/preferences/sync/import?" + query
	rawCode := base64.RawURLEncoding.EncodeToString([]byte(query))
	paddedCode := base64.URLEncoding.EncodeToString([]byte(query))
	tests := []struct {
		name   string
		code   string
		want   string
		direct string
	}{
		{name: "plain query", code: query, want: "light"},
		{name: "full URL", code: plainURL, want: "light"},
		{name: "base64url without padding", code: rawCode, want: "light"},
		{name: "base64url with padding", code: paddedCode, want: "light"},
		{name: "oversized code is discarded while direct values apply", code: strings.Repeat("x", 2049), want: "dark", direct: "dark"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newTestServer(t)
			values := url.Values{"code": {test.code}}
			if test.direct != "" {
				values.Set("theme", test.direct)
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?"+values.Encode(), nil)
			request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("import status = %d: %s", response.Code, response.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			data, _ := payload["data"].(map[string]any)
			if data["theme"] != test.want {
				t.Fatalf("theme = %#v, want %q; data=%#v", data["theme"], test.want, data)
			}
			for _, cookie := range response.Result().Cookies() {
				if cookie.Name == "theme" && (cookie.Path != "/" || cookie.MaxAge != 31536000 || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode) {
					t.Errorf("theme cookie attributes = %#v", cookie)
				}
			}
		})
	}
}

func TestPreferenceSyncExportAndImportRoundTrip(t *testing.T) {
	server, _ := newTestServer(t)
	consent := &http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})}
	exportRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync", nil)
	exportRequest.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	exportRequest.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	exportRequest.AddCookie(&http.Cookie{Name: "zipcodes_pref_sort", Value: "name"})
	exportRequest.AddCookie(&http.Cookie{Name: "zipcodes_pref_invalid", Value: "not/a/value"})
	exportRequest.AddCookie(&http.Cookie{Name: "zipcodes_build", Value: "local-stamp"})
	exportRequest.AddCookie(&http.Cookie{Name: "ccpa_opt_out", Value: "true"})
	exportRequest.AddCookie(consent)
	exportResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(exportResponse, exportRequest)
	var exportPayload map[string]any
	if err := json.Unmarshal(exportResponse.Body.Bytes(), &exportPayload); err != nil {
		t.Fatal(err)
	}
	exportData, _ := exportPayload["data"].(map[string]any)
	if exportData["url"] != "http://example.com:8080/server/preferences/sync/import?lang=fr&theme=light&zipcodes_pref_sort=name" {
		t.Fatalf("canonical export URL = %#v", exportData["url"])
	}
	exportedPrefs, _ := exportData["prefs"].(map[string]any)
	if exportedPrefs["sort"] != "name" || len(exportedPrefs) != 1 {
		t.Fatalf("exported app preferences = %#v", exportedPrefs)
	}
	code, _ := exportData["code"].(string)
	decoded, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || string(decoded) != "lang=fr&theme=light&zipcodes_pref_sort=name" {
		t.Fatalf("canonical export code = %q, decoded=%q, error=%v", code, decoded, err)
	}
	importRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?code="+url.QueryEscape(code), nil)
	importRequest.AddCookie(consent)
	importResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(importResponse, importRequest)
	if importResponse.Code != http.StatusOK {
		t.Fatalf("round-trip import status = %d: %s", importResponse.Code, importResponse.Body.String())
	}
	var importPayload map[string]any
	if err := json.Unmarshal(importResponse.Body.Bytes(), &importPayload); err != nil {
		t.Fatal(err)
	}
	importData, _ := importPayload["data"].(map[string]any)
	if importData["theme"] != "light" || importData["lang"] != "fr" {
		t.Fatalf("round-trip import state = %#v", importData)
	}
	got := make(map[string]string)
	for _, cookie := range importResponse.Result().Cookies() {
		got[cookie.Name] = cookie.Value
	}
	if got["theme"] != "light" || got["lang"] != "fr" || got["zipcodes_pref_sort"] != "name" || len(got) != 3 {
		t.Fatalf("round-trip cookies = %#v", got)
	}
}

func TestPreferenceSyncAppCookieRequiresPreferencesConsent(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?zipcodes_pref_sort=name", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("preference import status = %d, want 200: %s", response.Code, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	data, _ := payload["data"].(map[string]any)
	if data["consent_required"] != true {
		t.Fatalf("preference import consent_required = %#v, want true", data["consent_required"])
	}
	ignored, _ := data["ignored"].([]any)
	if len(ignored) != 1 || ignored[0] != "zipcodes_pref_sort" {
		t.Fatalf("preference import ignored = %#v", ignored)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "zipcodes_pref_sort" {
			t.Fatal("preference cookie was written without Preferences consent")
		}
	}
}

func TestPreferenceSyncPageExportsGenericAppCookie(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "zipcodes_pref_sort", Value: "name"})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("sync page status = %d, want 200", response.Code)
	}
	if !strings.Contains(response.Body.String(), "zipcodes_pref_sort=name") {
		t.Fatal("sync page omitted the valid app preference from its export")
	}
}

func TestPreferenceSyncInvalidExcludedAndAdditiveValues(t *testing.T) {
	server, _ := newTestServer(t)
	consent := &http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?theme=sepia&lang=unsupported&cookie_consent=forged&zipcodes_build=forged&owner_token=forged", nil)
	request.AddCookie(consent)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("invalid/excluded import status = %d: %s", response.Code, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	data, _ := payload["data"].(map[string]any)
	ignored, _ := data["ignored"].([]any)
	gotIgnored := make(map[string]bool, len(ignored))
	for _, value := range ignored {
		gotIgnored[value.(string)] = true
	}
	for _, key := range []string{"theme", "lang", "cookie_consent", "zipcodes_build", "owner_token"} {
		if !gotIgnored[key] {
			t.Errorf("invalid/excluded value %q missing from ignored: %#v", key, ignored)
		}
	}
	if len(response.Result().Cookies()) != 0 {
		t.Fatalf("invalid/excluded import changed cookies: %#v", response.Result().Cookies())
	}

	additive := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?theme=light", nil)
	additive.AddCookie(consent)
	additive.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	additiveResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(additiveResponse, additive)
	if additiveResponse.Code != http.StatusOK {
		t.Fatalf("additive import status = %d: %s", additiveResponse.Code, additiveResponse.Body.String())
	}
	if got := additiveResponse.Result().Cookies(); len(got) != 1 || got[0].Name != "theme" || got[0].Value != "light" {
		t.Fatalf("additive import cookies = %#v", got)
	}
}

func TestPreferenceSyncCookieSecureBehindTrustedTLSProxy(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.TrustedProxies.Additional = []string{"192.0.2.0/24"}
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?theme=light", nil)
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("X-Forwarded-Proto", "https")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(cookieConsent{Essential: true, Preferences: true})})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("proxied import status = %d: %s", response.Code, response.Body.String())
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "theme" {
			if !cookie.Secure || cookie.Path != "/" || cookie.MaxAge != 31536000 || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
				t.Fatalf("proxied theme cookie attributes = %#v", cookie)
			}
			return
		}
	}
	t.Fatal("proxied import did not set the theme cookie")
}
