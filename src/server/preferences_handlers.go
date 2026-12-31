package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/paths"
)

type cookieConsent struct {
	Essential   bool  `json:"essential"`
	Preferences bool  `json:"preferences"`
	Analytics   bool  `json:"analytics"`
	Timestamp   int64 `json:"timestamp"`
}

type (
	preferenceOption struct {
		Value, Label string
		Selected     bool
	}
	preferenceLanguageOption struct {
		Code, Name string
		Selected   bool
	}
	preferencePageLink  struct{ Href, Title, Description string }
	preferencesPageData struct {
		Lang, CSRF, AutomaticLabel string
		Themes                     []preferenceOption
		Languages                  []preferenceLanguageOption
		AutoLanguage               bool
		Consent                    cookieConsent
		CCPA, CCPAOptOut           bool
		GPCNotice, DNTNotice       bool
		Pages                      []preferencePageLink
	}
)

type preferencesSyncPageData struct {
	Lang, CSRF, URL, Code, CancelURL string
}

func readCookieConsent(r *http.Request) cookieConsent {
	cookie, err := r.Cookie("cookie_consent")
	if err != nil {
		return cookieConsent{Essential: true}
	}
	consent, ok := decodeCookieConsent(cookie.Value)
	if !ok || !consent.Essential {
		return cookieConsent{Essential: true}
	}
	return consent
}

func validConsentCookie(value string) bool {
	consent, ok := decodeCookieConsent(value)
	return ok && consent.Essential
}

func decodeCookieConsent(value string) (cookieConsent, bool) {
	decoded, err := url.PathUnescape(value)
	if err != nil {
		return cookieConsent{}, false
	}
	var consent cookieConsent
	if err := json.Unmarshal([]byte(decoded), &consent); err != nil {
		return cookieConsent{}, false
	}
	return consent, true
}

func encodeCookieConsent(consent cookieConsent) string {
	data, _ := json.Marshal(consent)
	return url.PathEscape(string(data))
}

func preferenceCookie(name string) bool {
	return name == "theme" || name == "lang" || strings.HasPrefix(name, paths.ProjectName+"_pref_")
}

func resettableGuestCookie(name string) bool {
	if preferenceCookie(name) {
		return true
	}
	switch name {
	case "cookie_consent", "ccpa_opt_out", "zipcodes_build", dismissedAnnouncementsCookie, visitorFlashCookie:
		return true
	default:
		return false
	}
}

func expirePreferenceCookies(w http.ResponseWriter, r *http.Request) {
	for _, cookie := range r.Cookies() {
		if !preferenceCookie(cookie.Name) {
			continue
		}
		http.SetCookie(w, &http.Cookie{Name: cookie.Name, Value: "", Path: "/", MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
}

func (s *Server) auditConsentUpdate(r *http.Request, consent cookieConsent) {
	if s.db == nil || r == nil {
		return
	}
	config := s.configSnapshot()
	if config == nil {
		return
	}
	details := map[string]any{
		"consent_type":   "cookie",
		"new_value":      map[string]bool{"essential": consent.Essential, "preferences": consent.Preferences, "analytics": consent.Analytics},
		"policy_version": config.Server.Privacy.Consent.Policy.Version,
	}
	actorRequest := r.Clone(r.Context())
	actorRequest.Header = r.Header.Clone()
	actorRequest.Header.Del("Authorization")
	if ownerID := s.strictOwnerID(actorRequest, true); ownerID != "" {
		details["owner_id"] = ownerID
	}
	if err := s.db.RecordAuditEventFromSource("compliance", "compliance.consent_updated", auditRequestSource(r), requestIP(r.RemoteAddr), "cookie_consent", "", details, true); err != nil {
		log.Printf("could not record consent audit event")
	}
}

func preferencesConsent(r *http.Request) bool {
	return readCookieConsent(r).Preferences && !privacySignalsForRequest(r).OptOut()
}

func (s *Server) preferenceWritesAllowed(r *http.Request, values url.Values) bool {
	if preferenceBool(values, "consent_form") {
		privacy := s.configSnapshot().Server.Privacy
		return privacy.Cookies.Preferences.Enabled && preferenceBool(values, "consent_preferences") && !privacySignalsForRequest(r).OptOut()
	}
	return preferencesConsent(r)
}

func languagePreferenceCookieMiddleware(next http.Handler) http.Handler {
	return languagePreferenceCookieMiddlewareWithAvailable(next, nil)
}

func (s *Server) languagePreferenceCookieMiddleware(next http.Handler) http.Handler {
	return languagePreferenceCookieMiddlewareWithAvailable(next, s.configSnapshot().Server.I18N.AvailableLanguages)
}

func languagePreferenceCookieMiddlewareWithAvailable(next http.Handler, available []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lang, valid := normalizePreferenceLanguageAvailable(r.URL.Query().Get("lang"), available)
		persist := r.Method != http.MethodHead && valid && preferencesConsent(r)
		next.ServeHTTP(w, r)
		if persist {
			setPreferenceCookie(w, r, "lang", lang)
		}
	})
}

func (s *Server) preferenceConsentRequired(r *http.Request, values url.Values) bool {
	if s.preferenceWritesAllowed(r, values) {
		return false
	}
	for key, items := range values {
		if len(items) == 0 {
			continue
		}
		value := items[0]
		if key == "theme" && validTheme(value) {
			return true
		}
		if key == "lang" {
			if value == "auto" && preferenceBool(values, "consent_form") {
				return true
			}
			if _, valid := s.normalizePreferenceLanguage(value); valid {
				return true
			}
		}
		if _, validKey := appPreferenceKey(key); validKey && validGenericPreferenceValue(value) {
			return true
		}
	}
	return false
}

func validatePreferenceBooleans(values url.Values) error {
	for _, key := range []string{"consent_form", "consent_preferences", "consent_analytics", "ccpa_opt_out"} {
		if _, exists := values[key]; !exists {
			continue
		}
		if _, err := config.ParseBool(values.Get(key), false); err != nil {
			return fmt.Errorf("%s must be a boolean", key)
		}
	}
	return nil
}

func preferenceBool(values url.Values, key string) bool {
	value, err := config.ParseBool(values.Get(key), false)
	return err == nil && value
}

func addConsentNotice(target string) string {
	parsed, err := url.Parse(target)
	if err != nil {
		return target
	}
	query := parsed.Query()
	query.Set("consent_required", "1")
	parsed.RawQuery = query.Encode()
	return parsed.RequestURI()
}

func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request) {
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	if err := validatePreferenceBooleans(r.Form); err != nil {
		s.writeRequestError(w, r, http.StatusBadRequest, "Invalid boolean preference")
		return
	}
	previous := readCookieConsent(r)
	choice := r.Form.Get("choice")
	categories := s.configSnapshot().Server.Privacy.Cookies
	consent := cookieConsent{Essential: true, Timestamp: time.Now().UTC().Unix()}
	switch choice {
	case "accept":
		consent.Preferences, consent.Analytics = categories.Preferences.Enabled, categories.Analytics.Enabled
	case "decline":
	case "save":
		consent.Preferences = categories.Preferences.Enabled && preferenceBool(r.Form, "consent_preferences")
		consent.Analytics = categories.Analytics.Enabled && preferenceBool(r.Form, "consent_analytics")
	default:
		s.writeRequestError(w, r, http.StatusBadRequest, "Invalid consent choice")
		return
	}
	if privacySignalsForRequest(r).OptOut() {
		consent.Analytics = false
		consent.Preferences = false
	}
	if !consent.Preferences {
		expirePreferenceCookies(w, r)
	}
	if choice == "decline" || previous.Preferences && !consent.Preferences || previous.Analytics && !consent.Analytics {
		s.setClearSiteData(w, false)
	}
	http.SetCookie(w, &http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(consent), Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
	s.auditConsentUpdate(r, consent)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, safePreferenceRedirect(r, "/"), http.StatusSeeOther)
}

func (s *Server) handleCCPA(w http.ResponseWriter, r *http.Request) {
	if !s.configSnapshot().Server.Privacy.Data.Sold {
		s.writeRequestError(w, r, http.StatusNotFound, "The requested page was not found.")
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	value := r.Form.Get("choice")
	if privacySignalsForRequest(r).GPC {
		value = "opt-out"
	}
	if value != "opt-out" && value != "opt-in" {
		s.writeRequestError(w, r, http.StatusBadRequest, "Invalid opt-out choice")
		return
	}
	cookie := &http.Cookie{Name: "ccpa_opt_out", Value: "true", Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if value == "opt-in" {
		cookie.Value = ""
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)
	w.Header().Set("Cache-Control", "no-store")
	s.setVisitorFlash(w, r, "success", "web.toast.preferences_saved")
	http.Redirect(w, r, safePreferenceRedirect(r, "/server/privacy#ccpa-opt-out"), http.StatusSeeOther)
}

func (s *Server) handlePreferences(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if !s.verifyFormCSRF(r) {
			s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
			return
		}
		if r.Form.Get("action") == "reset" {
			for _, cookie := range r.Cookies() {
				if cookie.Name == ownerTokenCookie || cookie.Name == "csrf_token" || !resettableGuestCookie(cookie.Name) {
					continue
				}
				http.SetCookie(w, &http.Cookie{Name: cookie.Name, Value: "", Path: cookiePath(cookie.Name), MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Clear-Site-Data", `"storage"`)
			http.Redirect(w, r, "/server/preferences", http.StatusSeeOther)
			return
		}
		previousConsent := readCookieConsent(r)
		consentRequired := s.preferenceConsentRequired(r, r.Form)
		applied, ignored := s.applyPreferenceValues(w, r, r.Form)
		privacy := s.configSnapshot().Server.Privacy
		if preferenceBool(r.Form, "consent_form") && privacy.Data.Sold {
			if privacySignalsForRequest(r).GPC || preferenceBool(r.Form, "ccpa_opt_out") {
				http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "true", Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			} else {
				http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "", Path: "/", MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			}
		}
		if preferenceBool(r.Form, "consent_form") {
			optOut := privacySignalsForRequest(r).OptOut()
			consent := cookieConsent{Essential: true, Preferences: privacy.Cookies.Preferences.Enabled && preferenceBool(r.Form, "consent_preferences") && !optOut, Analytics: privacy.Cookies.Analytics.Enabled && preferenceBool(r.Form, "consent_analytics") && !optOut, Timestamp: time.Now().UTC().Unix()}
			if !consent.Preferences {
				expirePreferenceCookies(w, r)
			}
			if previousConsent.Preferences && !consent.Preferences || previousConsent.Analytics && !consent.Analytics {
				s.setClearSiteData(w, false)
			}
			http.SetCookie(w, &http.Cookie{Name: "cookie_consent", Value: encodeCookieConsent(consent), Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			s.auditConsentUpdate(r, consent)
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			values := s.effectivePreferencesAfterApply(r, r.Form, applied)
			data := preferenceState(values)
			data["applied"], data["ignored"] = applied, ignored
			if consentRequired {
				data["consent_required"] = true
			}
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		redirect := safePreferenceRedirect(r, "/")
		if consentRequired {
			redirect = addConsentNotice(redirect)
			s.setVisitorFlash(w, r, "warning", "preferences.consent_required")
		} else {
			s.setVisitorFlash(w, r, "success", "web.toast.preferences_saved")
		}
		http.Redirect(w, r, redirect, http.StatusSeeOther)
		return
	}
	values := s.currentPreferences(r)
	lang := i18n.FromContext(r.Context())
	csrf := csrfToken(w, r)
	signalState := privacySignalsForRequest(r)
	ccpaOptOut := signalState.GPC
	if cookie, err := r.Cookie("ccpa_opt_out"); err == nil && config.IsTruthy(cookie.Value) {
		ccpaOptOut = true
	}
	consent := readCookieConsent(r)
	if signalState.OptOut() {
		consent.Preferences = false
		consent.Analytics = false
	}
	privacy := s.configSnapshot().Server.Privacy
	explicitLanguage := false
	if cookie, err := r.Cookie("lang"); err == nil {
		_, explicitLanguage = s.normalizePreferenceLanguage(cookie.Value)
	}
	data := preferencesPageData{Lang: lang, CSRF: csrf, Consent: consent, CCPA: privacy.Data.Sold, CCPAOptOut: ccpaOptOut, GPCNotice: signalState.GPC, DNTNotice: signalState.DNT, AutoLanguage: !explicitLanguage}
	for _, option := range []string{"dark", "light", "auto"} {
		data.Themes = append(data.Themes, preferenceOption{Value: option, Label: i18n.T(lang, "theme."+option, nil), Selected: values["theme"] == option})
	}
	data.AutomaticLabel = i18n.T(lang, "common.automatic", nil) + " (" + i18n.NativeName(values["lang"]) + ")"
	for _, language := range s.configuredLanguages() {
		data.Languages = append(data.Languages, preferenceLanguageOption{Code: language.Code, Name: language.NativeName, Selected: explicitLanguage && values["lang"] == language.Code})
	}
	for _, page := range registeredPages("/server/preferences", s.configSnapshot()) {
		data.Pages = append(data.Pages, preferencePageLink{Href: requestPath(r, page.Path), Title: i18n.T(lang, page.TitleKey, nil), Description: i18n.T(lang, page.DescriptionKey, nil)})
	}
	body, err := renderPageTemplate(r, "template/page/preferences.tmpl", "content", data)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	pageTitle := i18n.T(lang, "preferences.title", nil)
	s.writePublicPage(w, r, publicPage{Title: pageTitle, PageHeading: pageTitle, Body: body})
}

func cookiePath(name string) string {
	if name == tokenViewCookie {
		return "/server/preferences/tokens"
	}
	return "/"
}

func (s *Server) currentPreferences(r *http.Request) map[string]string {
	values := map[string]string{"theme": "dark", "lang": "en"}
	if privacySignalsForRequest(r).OptOut() {
		values["lang"] = i18n.FromContext(r.Context())
		return values
	}
	if cookie, err := r.Cookie("theme"); err == nil && validTheme(cookie.Value) {
		values["theme"] = cookie.Value
	}
	if cookie, err := r.Cookie("lang"); err == nil {
		if lang, ok := s.normalizePreferenceLanguage(cookie.Value); ok {
			values["lang"] = lang
		}
	} else {
		values["lang"] = i18n.FromContext(r.Context())
	}
	for _, cookie := range r.Cookies() {
		if _, ok := appPreferenceKey(cookie.Name); ok && validGenericPreferenceValue(cookie.Value) {
			values[cookie.Name] = cookie.Value
		}
	}
	return values
}

func (s *Server) effectivePreferencesAfterApply(r *http.Request, input url.Values, applied []string) map[string]string {
	values := s.currentPreferences(r)
	for _, key := range applied {
		switch key {
		case "theme":
			values[key] = input.Get(key)
		case "lang":
			if language, ok := s.normalizePreferenceLanguage(input.Get(key)); ok {
				values[key] = language
			}
		default:
			if _, ok := appPreferenceKey(key); ok {
				values[key] = input.Get(key)
			}
		}
	}
	return values
}

func appPreferenceKey(name string) (string, bool) {
	prefix := paths.ProjectName + "_pref_"
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	key := strings.TrimPrefix(name, prefix)
	if len(key) == 0 || len(key) > 64 || key[0] < 'a' || key[0] > 'z' {
		return "", false
	}
	for _, char := range key[1:] {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '_' {
			return "", false
		}
	}
	return key, true
}

func validGenericPreferenceValue(value string) bool {
	if len(value) == 0 || len(value) > 64 {
		return false
	}
	for _, char := range value {
		if (char < 'A' || char > 'Z') && (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '_' && char != '.' && char != '-' {
			return false
		}
	}
	return true
}

func preferenceState(values map[string]string) map[string]any {
	prefs := make(map[string]string)
	for name, value := range values {
		if key, ok := appPreferenceKey(name); ok {
			prefs[key] = value
		}
	}
	return map[string]any{"theme": values["theme"], "lang": values["lang"], "prefs": prefs}
}

func (s *Server) handlePreferencesAPI(w http.ResponseWriter, r *http.Request) {
	values := s.currentPreferences(r)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": preferenceState(values)})
}

func (s *Server) applyPreferenceValues(w http.ResponseWriter, r *http.Request, input url.Values) ([]string, []string) {
	applied, ignored := s.preferenceApplication(r, input)
	for _, key := range applied {
		value := input.Get(key)
		if key == "lang" && value == "auto" && preferenceBool(input, "consent_form") {
			http.SetCookie(w, &http.Cookie{Name: "lang", Value: "", Path: "/", MaxAge: -1, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
			continue
		}
		if key == "lang" {
			value, _ = s.normalizePreferenceLanguage(value)
		}
		setPreferenceCookie(w, r, key, value)
	}
	return applied, ignored
}

func (s *Server) preferenceApplication(r *http.Request, input url.Values) ([]string, []string) {
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 32 {
		keys = keys[:32]
	}
	applied, ignored := []string{}, []string{}
	allowed := s.preferenceWritesAllowed(r, input)
	for _, key := range keys {
		if key == "csrf_token" || key == "redirect" || key == "code" || key == "action" || key == "consent_form" || key == "consent_preferences" || key == "consent_analytics" || key == "ccpa_opt_out" {
			continue
		}
		value := input.Get(key)
		if len(value) > 64 {
			ignored = append(ignored, key)
			continue
		}
		switch key {
		case "theme":
			if !validTheme(value) {
				ignored = append(ignored, key)
				continue
			}
			if !allowed {
				ignored = append(ignored, key)
				continue
			}
			applied = append(applied, key)
		case "lang":
			if !allowed {
				ignored = append(ignored, key)
				continue
			}
			if value == "auto" && preferenceBool(input, "consent_form") {
				applied = append(applied, key)
				continue
			}
			_, valid := s.normalizePreferenceLanguage(value)
			if !valid {
				ignored = append(ignored, key)
				continue
			}
			applied = append(applied, key)
		default:
			if _, validKey := appPreferenceKey(key); !validKey || !validGenericPreferenceValue(value) {
				ignored = append(ignored, key)
				continue
			}
			if !allowed {
				ignored = append(ignored, key)
				continue
			}
			applied = append(applied, key)
		}
	}
	return applied, ignored
}

func preferenceImportValues(input url.Values) url.Values {
	values := make(url.Values, len(input))
	for key, items := range input {
		values[key] = append([]string(nil), items...)
	}
	for _, key := range []string{"csrf_token", "redirect", "code", "action", "consent_form", "consent_preferences", "consent_analytics", "ccpa_opt_out"} {
		values.Del(key)
	}
	return values
}

func (s *Server) handlePreferenceSync(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		if !s.verifyFormCSRF(r) {
			s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
			return
		}
		_ = r.ParseForm()
		imports := decodePreferenceCode(r.Form.Get("code"))
		for key, items := range r.Form {
			if key != "code" {
				imports[key] = items
			}
		}
		imports = preferenceImportValues(imports)
		consentRequired := s.preferenceConsentRequired(r, imports)
		_, _ = s.applyPreferenceValues(w, r, imports)
		w.Header().Set("Cache-Control", "no-store")
		redirect := safePreferenceSyncRedirect(r, "/server/preferences/sync")
		if consentRequired {
			redirect = addConsentNotice(redirect)
			s.setVisitorFlash(w, r, "warning", "preferences.consent_required")
		} else {
			s.setVisitorFlash(w, r, "success", "web.toast.preferences_imported")
		}
		http.Redirect(w, r, redirect, http.StatusSeeOther)
		return
	}
	current := s.currentPreferences(r)
	queryValues := url.Values{"theme": {current["theme"]}, "lang": {current["lang"]}}
	for name, value := range current {
		if _, ok := appPreferenceKey(name); ok {
			queryValues.Set(name, value)
		}
	}
	query := queryValues.Encode()
	origin := BuildURL(r, "")
	code := base64.RawURLEncoding.EncodeToString([]byte(query))
	fullURL := ""
	if origin != "" {
		fullURL = origin + "/server/preferences/sync/import?" + query
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || frontendPageFormat(r) == "json" {
		w.Header().Set("Cache-Control", "no-store")
		data := preferenceState(current)
		data["url"], data["code"] = fullURL, code
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
		return
	}
	if frontendPageFormat(r) == "text" {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintf(w, "URL: %s\nCode: %s\n", fullURL, code)
		return
	}
	csrf := csrfToken(w, r)
	lang := i18n.FromContext(r.Context())
	data := preferencesSyncPageData{Lang: lang, CSRF: csrf, URL: fullURL, Code: code, CancelURL: safePreferenceRedirect(r, "/server/preferences")}
	body, err := renderPageTemplate(r, "template/page/preferences_sync.tmpl", "content", data)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	pageTitle := i18n.T(lang, "preferences.sync_title", nil)
	s.writePublicPage(w, r, publicPage{Title: pageTitle, PageHeading: pageTitle, Breadcrumb: "/server/preferences", Body: body})
}

func (s *Server) handlePreferenceImport(w http.ResponseWriter, r *http.Request) {
	imports := decodePreferenceCode(r.URL.Query().Get("code"))
	for key, values := range r.URL.Query() {
		if key != "code" {
			imports[key] = values
		}
	}
	imports = preferenceImportValues(imports)
	consentRequired := s.preferenceConsentRequired(r, imports)
	if r.Method == http.MethodHead {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			applied, ignored := s.preferenceApplication(r, imports)
			current := s.effectivePreferencesAfterApply(r, imports, applied)
			data := preferenceState(current)
			data["applied"], data["ignored"] = applied, ignored
			if consentRequired {
				data["consent_required"] = true
			}
			w.Header().Set("Cache-Control", "no-store")
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		redirect := safePreferenceSyncRedirect(r, "/")
		if consentRequired {
			redirect = addConsentNotice(redirect)
		}
		http.Redirect(w, r, redirect, http.StatusSeeOther)
		return
	}
	applied, ignored := s.applyPreferenceValues(w, r, imports)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		current := s.effectivePreferencesAfterApply(r, imports, applied)
		data := preferenceState(current)
		data["applied"], data["ignored"] = applied, ignored
		if consentRequired {
			data["consent_required"] = true
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	redirect := safePreferenceSyncRedirect(r, "/")
	if consentRequired {
		redirect = addConsentNotice(redirect)
		s.setVisitorFlash(w, r, "warning", "preferences.consent_required")
	} else {
		s.setVisitorFlash(w, r, "success", "web.toast.preferences_imported")
	}
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}

func (s *Server) handlePreferenceSyncAPI(w http.ResponseWriter, r *http.Request) {
	current := s.currentPreferences(r)
	queryValues := url.Values{"theme": {current["theme"]}, "lang": {current["lang"]}}
	for name, value := range current {
		if _, ok := appPreferenceKey(name); ok {
			queryValues.Set(name, value)
		}
	}
	query := queryValues.Encode()
	fullURL := ""
	if origin := BuildURL(r, ""); origin != "" {
		fullURL = origin + "/server/preferences/sync/import?" + query
	}
	data := preferenceState(current)
	data["url"], data["code"] = fullURL, base64.RawURLEncoding.EncodeToString([]byte(query))
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

func (s *Server) handlePreferenceSaveAPI(w http.ResponseWriter, r *http.Request) {
	input := url.Values{}
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var data map[string]string
		if json.NewDecoder(r.Body).Decode(&data) == nil {
			for key, value := range data {
				input.Set(key, value)
			}
		}
	} else {
		_ = r.ParseForm()
		input = r.Form
	}
	input = preferenceImportValues(input)
	if err := validatePreferenceBooleans(input); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid boolean preference")
		return
	}
	consentRequired := s.preferenceConsentRequired(r, input)
	applied, ignored := s.applyPreferenceValues(w, r, input)
	if len(applied) == 0 && !consentRequired {
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"ok":      false,
			"error":   "VALIDATION_FAILED",
			"message": i18n.T(i18n.FromContext(r.Context()), "errors.invalid_request", nil),
			"details": map[string]any{},
		})
		return
	}
	current := s.effectivePreferencesAfterApply(r, input, applied)
	data := preferenceState(current)
	data["applied"], data["ignored"] = applied, ignored
	if consentRequired {
		data["consent_required"] = true
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}
