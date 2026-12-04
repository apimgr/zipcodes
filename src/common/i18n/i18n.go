package i18n

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

//go:embed locales/*.json
var localeFS embed.FS

const languageCookie = "lang"

type Language struct {
	Code             string
	Name             string
	NativeName       string
	Direction        string
	PluralCategories []string
}

type localeFile struct {
	Meta struct {
		Language   string `json:"language"`
		Name       string `json:"name"`
		NativeName string `json:"native_name"`
		Direction  string `json:"direction"`
		Version    string `json:"version"`
	} `json:"meta"`
	Messages map[string]any
}

func (file *localeFile) UnmarshalJSON(data []byte) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return err
	}
	if err := json.Unmarshal(root["meta"], &file.Meta); err != nil {
		return err
	}
	delete(root, "meta")
	file.Messages = make(map[string]any, len(root))
	for key, encoded := range root {
		var value any
		if err := json.Unmarshal(encoded, &value); err != nil {
			return err
		}
		file.Messages[key] = value
	}
	return nil
}

type languageContextKey struct{}
type torTimeContextKey struct{}

var registry = []Language{
	{Code: "en", Name: "English", NativeName: "English", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "es", Name: "Spanish", NativeName: "Español", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "fr", Name: "French", NativeName: "Français", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "ar", Name: "Arabic", NativeName: "العربية", Direction: "rtl", PluralCategories: []string{"zero", "one", "two", "few", "many", "other"}},
	{Code: "de", Name: "German", NativeName: "Deutsch", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "it", Name: "Italian", NativeName: "Italiano", Direction: "ltr", PluralCategories: []string{"one", "many", "other"}},
}

var (
	loadOnce sync.Once
	locales  map[string]localeFile
	loadErr  error
)

func Languages() []Language {
	result := make([]Language, len(registry))
	for i, item := range registry {
		result[i] = item
		result[i].PluralCategories = append([]string(nil), item.PluralCategories...)
	}
	return result
}

func IsSupported(code string) bool {
	if loadLocales() != nil {
		return false
	}
	_, ok := locales[normalizeLanguage(code)]
	return ok
}

func Direction(code string) string {
	item, ok := languageByCode(normalizeLanguage(code))
	if !ok {
		item, _ = languageByCode("en")
	}
	return item.Direction
}

func NativeName(code string) string {
	item, ok := languageByCode(normalizeLanguage(code))
	if !ok {
		item, _ = languageByCode("en")
	}
	return item.NativeName
}

func ResolveCLI(flagLanguage, configLanguage string) string {
	if candidate := strings.TrimSpace(flagLanguage); candidate != "" && !strings.EqualFold(candidate, "auto") {
		if code := supportedLanguage(candidate); code != "" {
			return code
		}
		return "en"
	}
	if candidate := strings.TrimSpace(configLanguage); candidate != "" && !strings.EqualFold(candidate, "auto") {
		if code := supportedLanguage(candidate); code != "" {
			return code
		}
		return "en"
	}
	for _, candidate := range []string{os.Getenv("LC_ALL"), os.Getenv("LANG")} {
		if code := supportedLanguage(candidate); code != "" {
			return code
		}
	}
	return "en"
}

func supportedLanguage(candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || strings.EqualFold(candidate, "auto") {
		return ""
	}
	code := normalizeLanguage(candidate)
	if IsSupported(code) {
		return code
	}
	return ""
}

func LanguageMiddleware(next http.Handler) http.Handler {
	return LanguageContextMiddleware(next)
}

func LanguageContextMiddleware(next http.Handler) http.Handler {
	return LanguageContextMiddlewareWithConfig(next, "en", nil)
}

func LanguageContextMiddlewareWithConfig(next http.Handler, defaultLanguage string, availableLanguages []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := ResolveRequestLanguage(r, defaultLanguage, availableLanguages)
		ctx := context.WithValue(r.Context(), languageContextKey{}, code)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ResolveRequestLanguage chooses the configured language for an HTTP request.
func ResolveRequestLanguage(r *http.Request, defaultLanguage string, availableLanguages []string) string {
	available := make(map[string]bool, len(availableLanguages))
	for _, candidate := range availableLanguages {
		code := normalizeLanguage(candidate)
		if IsSupported(code) {
			available[code] = true
		}
	}
	if len(available) == 0 {
		for _, item := range registry {
			available[item.Code] = true
		}
	}
	defaultLanguage = normalizeLanguage(defaultLanguage)
	if !available[defaultLanguage] || !IsSupported(defaultLanguage) {
		defaultLanguage = "en"
	}
	code := ""
	if r == nil {
		return defaultLanguage
	}
	if raw := r.URL.Query().Get("lang"); raw != "" {
		requested := normalizeLanguage(raw)
		if available[requested] && IsSupported(requested) {
			code = requested
		} else {
			code = defaultLanguage
		}
	} else if preferenceCookieAllowed(r) {
		if cookie, err := r.Cookie(languageCookie); err == nil {
			candidate := normalizeLanguage(cookie.Value)
			if available[candidate] && IsSupported(candidate) {
				code = candidate
			} else if strings.TrimSpace(cookie.Value) != "" {
				code = defaultLanguage
			}
		}
	}
	if code == "" {
		code = fromAcceptLanguage(r.Header.Get("Accept-Language"), available)
	}
	if code == "" {
		code = defaultLanguage
	}
	return code
}

func preferenceCookieAllowed(r *http.Request) bool {
	if r == nil || r.Header.Get("Sec-GPC") == "1" {
		return false
	}
	cookie, err := r.Cookie("cookie_consent")
	if err != nil {
		return false
	}
	decoded, err := url.QueryUnescape(cookie.Value)
	if err != nil {
		return false
	}
	var consent struct {
		Essential   bool `json:"essential"`
		Preferences bool `json:"preferences"`
	}
	if err := json.Unmarshal([]byte(decoded), &consent); err != nil {
		return false
	}
	return consent.Essential && consent.Preferences
}

func LocaleHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/locales/")
		if !strings.HasPrefix(r.URL.Path, "/locales/") || !strings.HasSuffix(name, ".json") || strings.Contains(name, "/") {
			http.NotFound(w, r)
			return
		}
		code := strings.TrimSuffix(name, ".json")
		if !IsSupported(code) {
			http.NotFound(w, r)
			return
		}
		data, err := localeFS.ReadFile("locales/" + code + ".json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		digest := sha256.Sum256(data)
		etag := `"` + hex.EncodeToString(digest[:]) + `"`
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	})
}

func FromContext(ctx context.Context) string {
	code, ok := ctx.Value(languageContextKey{}).(string)
	if !ok || !IsSupported(code) {
		return "en"
	}
	return code
}

func FromAcceptLanguage(header string) string {
	return fromAcceptLanguage(header, nil)
}

func fromAcceptLanguage(header string, available map[string]bool) string {
	tags, _, err := language.ParseAcceptLanguage(header)
	if err != nil || len(tags) == 0 {
		return ""
	}
	for _, tag := range tags {
		base, _ := tag.Base()
		code := normalizeLanguage(base.String())
		if IsSupported(code) && (available == nil || available[code]) {
			return code
		}
	}
	return ""
}

func T(code, key string, values map[string]any) string {
	code = normalizeLanguage(code)
	if !IsSupported(code) {
		code = "en"
	}
	localized := lookup(code, key)
	if localized == "" {
		localized = lookup("en", key)
	}
	if localized == "" {
		return key
	}
	for name, value := range values {
		localized = strings.ReplaceAll(localized, "{"+name+"}", fmt.Sprint(value))
	}
	return localized
}

func Plural(code, key string, count int, values map[string]any) string {
	code = normalizeLanguage(code)
	if !IsSupported(code) {
		code = "en"
	}
	localized := lookupPlural(code, key, pluralCategory(code, count))
	if localized == "" {
		localized = lookupPlural("en", key, pluralCategory("en", count))
	}
	if localized == "" {
		return key
	}
	interpolations := make(map[string]any, len(values)+1)
	for name, value := range values {
		interpolations[name] = value
	}
	interpolations["count"] = count
	for name, value := range interpolations {
		localized = strings.ReplaceAll(localized, "{"+name+"}", fmt.Sprint(value))
	}
	return localized
}

func FormatNumber(value float64, code string) string {
	code = normalizeLanguage(code)
	if !IsSupported(code) {
		code = "en"
	}
	return message.NewPrinter(language.MustParse(code)).Sprintf("%.2f", value)
}

// WithTorTimeZone marks a request as arriving over Tor for user-facing time formatting.
func WithTorTimeZone(ctx context.Context) context.Context {
	return context.WithValue(ctx, torTimeContextKey{}, true)
}

// FormatTime formats a user-facing timestamp using the request's effective timezone.
func FormatTime(r *http.Request, value time.Time, code string) string {
	return FormatTimeInZone(value, code, RequestTimeZone(r))
}

// RequestTimeZone resolves the user-facing timezone for a request.
func RequestTimeZone(r *http.Request) string {
	zone := strings.TrimSpace(os.Getenv("TZ"))
	if zone == "" {
		zone = "America/New_York"
	}
	if r != nil && (r.Context().Value(torTimeContextKey{}) == true || strings.HasSuffix(strings.ToLower(r.Host), ".onion")) {
		return "UTC"
	}
	if _, err := time.LoadLocation(zone); err != nil {
		zone = "America/New_York"
	}
	return zone
}

// LocalTimeZone returns an explicit IANA name for CLI output when available.
func LocalTimeZone() string {
	if zone := strings.TrimSpace(os.Getenv("TZ")); zone != "" {
		if _, err := time.LoadLocation(zone); err == nil {
			return zone
		}
	}
	if zone := strings.TrimSpace(time.Local.String()); zone != "" && zone != "Local" {
		if _, err := time.LoadLocation(zone); err == nil {
			return zone
		}
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		const marker = "/zoneinfo/"
		if index := strings.LastIndex(target, marker); index >= 0 {
			zone := target[index+len(marker):]
			if _, err := time.LoadLocation(zone); err == nil {
				return zone
			}
		}
	}
	if data, err := os.ReadFile("/etc/timezone"); err == nil {
		if zone := strings.TrimSpace(string(data)); zone != "" {
			if _, err := time.LoadLocation(zone); err == nil {
				return zone
			}
		}
	}
	return "UTC"
}

// FormatTimeInZone formats a timestamp with an explicit IANA timezone.
func FormatTimeInZone(value time.Time, code, zone string) string {
	code = normalizeLanguage(code)
	if !IsSupported(code) {
		code = "en"
	}
	location, err := time.LoadLocation(strings.TrimSpace(zone))
	if err != nil {
		location = time.UTC
	}
	value = value.In(location)
	layout := lookup(code, "format.datetime")
	if layout == "" {
		layout = "January 02, 2006 at 15:04:05 MST"
	}
	formatted := value.Format(layout)
	if am := lookup(code, "format.am"); am != "" {
		formatted = strings.ReplaceAll(formatted, "AM", am)
	}
	if pm := lookup(code, "format.pm"); pm != "" {
		formatted = strings.ReplaceAll(formatted, "PM", pm)
	}
	digits := []rune(lookup(code, "format.digits"))
	if len(digits) == 10 {
		var output strings.Builder
		for _, character := range formatted {
			if character >= '0' && character <= '9' {
				output.WriteRune(digits[character-'0'])
			} else {
				output.WriteRune(character)
			}
		}
		formatted = output.String()
	}
	return formatted
}

func LoadLocale(code string) (map[string]any, error) {
	if err := loadLocales(); err != nil {
		return nil, err
	}
	code = normalizeLanguage(code)
	file, ok := locales[code]
	if !ok {
		file = locales["en"]
	}
	copy := make(map[string]any, len(file.Messages))
	for key, value := range file.Messages {
		copy[key] = value
	}
	return copy, nil
}

func loadLocales() error {
	loadOnce.Do(func() {
		locales = make(map[string]localeFile, len(registry))
		for _, item := range registry {
			data, err := localeFS.ReadFile("locales/" + item.Code + ".json")
			if err != nil {
				loadErr = fmt.Errorf("read locale %s: %w", item.Code, err)
				return
			}
			var file localeFile
			if err := json.Unmarshal(data, &file); err != nil {
				loadErr = fmt.Errorf("parse locale %s: %w", item.Code, err)
				return
			}
			if file.Meta.Language != item.Code || file.Meta.Name != item.Name || file.Meta.NativeName != item.NativeName || file.Meta.Direction != item.Direction || file.Meta.Version != "1.0.0" {
				loadErr = fmt.Errorf("locale metadata does not match registry for %s", item.Code)
				return
			}
			locales[item.Code] = file
		}
	})
	return loadErr
}

func lookup(code, key string) string {
	if loadLocales() != nil {
		return ""
	}
	value, ok := lookupPath(locales[code].Messages, strings.Split(key, "."))
	if !ok {
		return ""
	}
	text, _ := value.(string)
	return text
}

func lookupPlural(code, key, category string) string {
	if loadLocales() != nil {
		return ""
	}
	value, ok := lookupPath(locales[code].Messages, strings.Split(key, "."))
	if !ok {
		return ""
	}
	forms, _ := value.(map[string]any)
	text, _ := forms[category].(string)
	if text == "" {
		text, _ = forms["other"].(string)
	}
	return text
}

func lookupPath(data map[string]any, path []string) (any, bool) {
	var current any = data
	for _, part := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func languageByCode(code string) (Language, bool) {
	for _, item := range registry {
		if item.Code == code {
			return item, true
		}
	}
	return Language{}, false
}

func normalizeLanguage(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if index := strings.IndexAny(code, "_.-"); index >= 0 {
		code = code[:index]
	}
	return code
}

func pluralCategory(code string, count int) string {
	switch code {
	case "ar":
		switch {
		case count == 0:
			return "zero"
		case count == 1:
			return "one"
		case count == 2:
			return "two"
		case count%100 >= 3 && count%100 <= 10:
			return "few"
		case count%100 >= 11 && count%100 <= 99:
			return "many"
		default:
			return "other"
		}
	case "fr":
		if count == 0 || count == 1 {
			return "one"
		}
	case "it":
		if count == 1 {
			return "one"
		}
		if count != 0 && count%1_000_000 == 0 {
			return "many"
		}
	default:
		if count == 1 {
			return "one"
		}
	}
	return "other"
}

func pluralCategories(code string) []string {
	item, ok := languageByCode(code)
	if !ok {
		return []string{"other"}
	}
	return append([]string(nil), item.PluralCategories...)
}
