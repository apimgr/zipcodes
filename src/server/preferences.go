package server

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

func validTheme(value string) bool { return value == "dark" || value == "light" || value == "auto" }

func normalizePreferenceLanguageAvailable(value string, available []string) (string, bool) {
	allowed := make(map[string]bool, len(available))
	for _, code := range available {
		allowed[strings.ToLower(strings.TrimSpace(code))] = true
	}
	if len(allowed) == 0 {
		for _, language := range i18n.Languages() {
			allowed[language.Code] = true
		}
	}
	value = strings.ToLower(strings.TrimSpace(value))
	if index := strings.IndexAny(value, "_.-"); index >= 0 {
		value = value[:index]
	}
	for _, language := range i18n.Languages() {
		if value == language.Code && allowed[language.Code] {
			return language.Code, true
		}
	}
	return "", false
}

func (s *Server) normalizePreferenceLanguage(value string) (string, bool) {
	return normalizePreferenceLanguageAvailable(value, s.configSnapshot().Server.I18N.AvailableLanguages)
}

func (s *Server) configuredLanguages() []i18n.Language {
	allowed := make(map[string]bool)
	for _, code := range s.configSnapshot().Server.I18N.AvailableLanguages {
		allowed[strings.ToLower(strings.TrimSpace(code))] = true
	}
	result := make([]i18n.Language, 0, len(allowed))
	for _, language := range i18n.Languages() {
		if allowed[language.Code] {
			result = append(result, language)
		}
	}
	return result
}

func setPreferenceCookie(w http.ResponseWriter, r *http.Request, name, value string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func safePreferenceRedirect(r *http.Request, fallback string) string {
	return safePreferenceRedirectExcept(r, fallback, nil)
}

func safePreferenceSyncRedirect(r *http.Request, fallback string) string {
	return safePreferenceRedirectExcept(r, fallback, []string{"/server/preferences", "/server/preferences/sync"})
}

func safePreferenceRedirectExcept(r *http.Request, fallback string, forbiddenPrefixes []string) string {
	valid := func(value string) bool {
		if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.HasPrefix(value, "/\\") || strings.ContainsAny(value, "\r\n") {
			return false
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.IsAbs() || parsed.Host != "" {
			return false
		}
		for _, prefix := range forbiddenPrefixes {
			if parsed.Path == prefix || strings.HasPrefix(parsed.Path, strings.TrimSuffix(prefix, "/")+"/") {
				return false
			}
		}
		return true
	}
	if value := r.FormValue("redirect"); valid(value) {
		return value
	}
	if referer := r.Referer(); referer != "" {
		if parsed, err := url.Parse(referer); err == nil && parsed.Host == r.Host && valid(parsed.RequestURI()) {
			return parsed.RequestURI()
		}
	}
	return fallback
}

func decodePreferenceCode(code string) url.Values {
	code = strings.TrimSpace(code)
	if len(code) > 2048 {
		return url.Values{}
	}
	if _, query, ok := strings.Cut(code, "?"); ok {
		code = query
	}
	if strings.Contains(strings.TrimRight(code, "="), "=") {
		values, err := url.ParseQuery(code)
		if err == nil {
			return values
		}
		return url.Values{}
	}
	data, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil {
		data, err = base64.URLEncoding.DecodeString(code)
	}
	if err != nil {
		return url.Values{}
	}
	values, err := url.ParseQuery(string(data))
	if err != nil {
		return url.Values{}
	}
	return values
}
