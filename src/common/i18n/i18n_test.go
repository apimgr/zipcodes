package i18n

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFormatTimeUsesLocaleAndExplicitZone(t *testing.T) {
	instant := time.Date(2026, time.January, 1, 12, 4, 5, 0, time.UTC)
	cases := []struct {
		language string
		zone     string
		want     string
	}{
		{language: "en", zone: "America/New_York", want: "January 01, 2026 at 07:04:05 EST"},
		{language: "de", zone: "Europe/Berlin", want: "01.01.2026 13:04:05 CET"},
		{language: "ar", zone: "UTC", want: "٠١/٠١/٢٠٢٦ ١٢:٠٤:٠٥ م UTC"},
	}
	for _, test := range cases {
		t.Run(test.language, func(t *testing.T) {
			if got := FormatTimeInZone(instant, test.language, test.zone); got != test.want {
				t.Fatalf("FormatTimeInZone() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestFormatTimeUsesRequestZoneAndTorUTC(t *testing.T) {
	t.Setenv("TZ", "Europe/Berlin")
	instant := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	request := httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
	if got := FormatTime(request, instant, "en"); got != "January 01, 2026 at 13:00:00 CET" {
		t.Fatalf("clearnet FormatTime() = %q", got)
	}
	request = request.WithContext(WithTorTimeZone(context.Background()))
	if got := FormatTime(request, instant, "en"); got != "January 01, 2026 at 12:00:00 UTC" {
		t.Fatalf("Tor FormatTime() = %q", got)
	}
}

func TestRequestTimeZoneFallsBackForInvalidTZ(t *testing.T) {
	t.Setenv("TZ", "invalid/zone")
	if got := RequestTimeZone(nil); got != "America/New_York" {
		t.Fatalf("invalid TZ fell back to %q", got)
	}
}

var placeholderPattern = regexp.MustCompile(`\{([a-zA-Z][a-zA-Z0-9_]*)\}`)
var templateTranslationKeyPattern = regexp.MustCompile(`\{\{\s*t\s+[^\n]*?"([a-zA-Z][a-zA-Z0-9_.-]*)"\s*\}\}`)
var javascriptTranslationKeyPattern = regexp.MustCompile(`(?:i18n\.(?:T|t)|translate|(?:^|[^A-Za-z0-9_$.])t)\(\s*["']([a-zA-Z][a-zA-Z0-9_.-]*)["']`)

func TestLocalesFS(t *testing.T) {
	entries, err := fs.ReadDir(localeFS, "locales")
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			t.Fatalf("unexpected locale entry %q", entry.Name())
		}
		files = append(files, strings.TrimSuffix(entry.Name(), ".json"))
	}
	registered := make([]string, 0, len(registry))
	for _, item := range registry {
		registered = append(registered, item.Code)
	}
	sort.Strings(files)
	sort.Strings(registered)
	if fmt.Sprint(files) != fmt.Sprint(registered) {
		t.Fatalf("embedded locale files %v do not match registry %v", files, registered)
	}
	if err := loadLocales(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyConsistency(t *testing.T) {
	if err := loadLocales(); err != nil {
		t.Fatal(err)
	}
	english := locales["en"].Messages
	englishKeys, englishPlurals := localeKeys(english)
	for _, item := range registry {
		file := locales[item.Code]
		keys, pluralMessages := localeKeys(file.Messages)
		if !sameStrings(englishKeys, keys) {
			t.Errorf("%s message keys differ from en.json: missing %v, extra %v", item.Code, stringDifference(englishKeys, keys), stringDifference(keys, englishKeys))
		}
		for key, englishForms := range englishPlurals {
			forms, ok := pluralMessages[key]
			if !ok {
				t.Errorf("%s is missing plural message %q", item.Code, key)
				continue
			}
			categories := pluralCategories(item.Code)
			if !sameStrings(categories, mapKeys(forms)) {
				t.Errorf("%s plural categories for %q are %v, expected %v", item.Code, key, mapKeys(forms), categories)
			}
			for category, englishText := range englishForms {
				localized, exists := forms[category]
				if !exists {
					continue
				}
				if !sameStrings(withoutCount(placeholders(englishText)), withoutCount(placeholders(localized))) {
					t.Errorf("%s plural placeholders differ for %s.%s", item.Code, key, category)
				}
			}
			for _, localized := range forms {
				if !sameStrings(withoutCount(placeholders(englishForms["other"])), withoutCount(placeholders(localized))) {
					t.Errorf("%s plural placeholders differ in %s", item.Code, key)
				}
			}
		}
		validateNonEmpty(t, item.Code, file.Messages)
		validatePlaceholders(t, item.Code, english, file.Messages, "")
	}
}

func TestLiteralTranslationReferencesExistInEnglish(t *testing.T) {
	if err := loadLocales(); err != nil {
		t.Fatal(err)
	}
	root := projectRoot(t)
	fileSet := token.NewFileSet()
	err := filepath.WalkDir(filepath.Join(root, "src"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			plural, translationCall := isTranslationCall(file, call)
			if !translationCall {
				return true
			}
			literal, ok := call.Args[1].(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			key, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Errorf("%s: invalid translation key literal: %v", path, err)
				return true
			}
			if plural && lookupPlural("en", key, "other") == "" || !plural && lookup("en", key) == "" {
				t.Errorf("%s: translation key %q is missing from en.json", path, key)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, scan := range []struct {
		directory string
		extension string
		pattern   *regexp.Regexp
	}{
		{directory: filepath.Join(root, "src", "server", "template"), extension: ".tmpl", pattern: templateTranslationKeyPattern},
		{directory: filepath.Join(root, "src", "server", "static", "js"), extension: ".js", pattern: javascriptTranslationKeyPattern},
	} {
		err := filepath.WalkDir(scan.directory, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || filepath.Ext(path) != scan.extension {
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range scan.pattern.FindAllSubmatch(content, -1) {
				key := string(match[1])
				if lookup("en", key) == "" {
					t.Errorf("%s: translation key %q is missing from en.json", path, key)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestTranslationReferencePatterns(t *testing.T) {
	templateMatches := templateTranslationKeyPattern.FindAllStringSubmatch(`{{t .Lang "web.shell.home"}}`, -1)
	if len(templateMatches) != 1 || templateMatches[0][1] != "web.shell.home" {
		t.Fatalf("template translation references = %v", templateMatches)
	}
	javascriptMatches := javascriptTranslationKeyPattern.FindAllStringSubmatch(`i18n.T("web.shell.home")`, -1)
	if len(javascriptMatches) != 1 || javascriptMatches[0][1] != "web.shell.home" {
		t.Fatalf("JavaScript translation references = %v", javascriptMatches)
	}
	javascriptMatches = javascriptTranslationKeyPattern.FindAllStringSubmatch(`t('web.shell.home')`, -1)
	if len(javascriptMatches) != 1 || javascriptMatches[0][1] != "web.shell.home" {
		t.Fatalf("short JavaScript translation references = %v", javascriptMatches)
	}
	if matches := javascriptTranslationKeyPattern.FindAllStringSubmatch(`document.querySelector("main")`, -1); len(matches) != 0 {
		t.Fatalf("DOM selector was classified as a translation reference: %v", matches)
	}
}

func isTranslationCall(file *ast.File, call *ast.CallExpr) (bool, bool) {
	switch function := call.Fun.(type) {
	case *ast.SelectorExpr:
		packageName, ok := function.X.(*ast.Ident)
		if !ok || packageName.Name != "i18n" {
			return false, false
		}
		return function.Sel.Name == "Plural", function.Sel.Name == "T" || function.Sel.Name == "Plural"
	case *ast.Ident:
		if file.Name.Name != "i18n" {
			return false, false
		}
		return function.Name == "Plural", function.Name == "T" || function.Name == "Plural"
	default:
		return false, false
	}
}

func projectRoot(t *testing.T) string {
	t.Helper()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			return root
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("could not locate project root containing go.mod")
		}
		root = parent
	}
}

func stringDifference(left, right []string) []string {
	counts := make(map[string]int, len(right))
	for _, value := range right {
		counts[value]++
	}
	difference := make([]string, 0)
	for _, value := range left {
		if counts[value] == 0 {
			difference = append(difference, value)
			continue
		}
		counts[value]--
	}
	return difference
}

func TestLanguageMiddlewareFallbackOrder(t *testing.T) {
	var got string
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context())
	})
	handler := LanguageMiddleware(next)

	request := httptest.NewRequest(http.MethodGet, "/?lang=fr", nil)
	request.Header.Set("Accept-Language", "de")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	cookies := response.Result().Cookies()
	if got != "fr" || len(cookies) != 0 {
		t.Fatalf("one-shot query language = %q, cookies=%v", got, response.Result().Cookies())
	}

	request = httptest.NewRequest(http.MethodGet, "/?lang=ko", nil)
	request.Header.Set("Accept-Language", "de")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "en" {
		t.Fatalf("unsupported query language = %q, want en", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: languageCookie, Value: "it"})
	request.Header.Set("Accept-Language", "de")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("language cookie without consent = %q, want de", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: languageCookie, Value: "it"})
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":true}`)})
	request.Header.Set("Accept-Language", "de")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "it" {
		t.Fatalf("consented cookie language = %q, want it", got)
	}
	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: languageCookie, Value: "it"})
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":false}`)})
	request.Header.Set("Accept-Language", "de")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("revoked preference cookie language = %q, want de", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: languageCookie, Value: "it"})
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":true}`)})
	request.Header.Set("Accept-Language", "de")
	request.Header.Set("Sec-GPC", "1")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("GPC-disabled preference cookie language = %q, want de", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "es-MX,fr;q=0.8")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "es" {
		t.Fatalf("Accept-Language result = %q, want es", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "zz-ZZ")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "en" {
		t.Fatalf("unsupported language result = %q, want en", got)
	}
}

func TestConfiguredLanguageMiddlewareHonorsAvailableAndDefaultLanguages(t *testing.T) {
	var got string
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context())
	})
	handler := LanguageContextMiddlewareWithConfig(next, "de", []string{"de", "es"})
	request := httptest.NewRequest(http.MethodGet, "/?lang=fr", nil)
	request.Header.Set("Accept-Language", "es,de;q=0.8")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("unsupported query language = %q, want configured default de", got)
	}
	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "fr-CA, es;q=0.8")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "es" {
		t.Fatalf("available Accept-Language match = %q, want es", got)
	}
	request = httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("configured fallback = %q, want de", got)
	}
}

func TestLanguageRegistryAndPluralRules(t *testing.T) {
	if len(Languages()) != 6 || Direction("ar") != "rtl" || NativeName("fr") != "Français" || IsSupported("ko") {
		t.Fatal("language registry is inconsistent")
	}
	for _, tc := range []struct {
		lang  string
		count int
		want  string
	}{
		{"en", 1, "one"}, {"en", 0, "other"}, {"fr", 0, "one"}, {"ar", 2, "two"}, {"ar", 7, "few"}, {"ar", 15, "many"}, {"it", 1_000_000, "many"}, {"de", 2, "other"},
	} {
		if got := pluralCategory(tc.lang, tc.count); got != tc.want {
			t.Errorf("pluralCategory(%q, %d) = %q, want %q", tc.lang, tc.count, got, tc.want)
		}
	}
}

func TestTranslationFallbackAndPlural(t *testing.T) {
	if got := T("unknown", "common.save", nil); got != "Save" {
		t.Fatalf("unsupported language translation = %q", got)
	}
	if got := T("es", "missing.key", nil); got != "missing.key" {
		t.Fatalf("missing translation fallback = %q", got)
	}
	if got := T("es", "common.page_x_of_y", map[string]any{"current": 2, "total": 4}); got != "Página 2 de 4" {
		t.Fatalf("interpolated translation = %q", got)
	}
	if got := Plural("ar", "plurals.requests", 2, nil); got != "طلبان" {
		t.Fatalf("Arabic plural = %q", got)
	}
	if got := FormatNumber(1234.5, "de"); !strings.Contains(got, ",") {
		t.Fatalf("localized number = %q", got)
	}
}

func TestResolveCLIPrecedence(t *testing.T) {
	t.Setenv("ZIPCODES_LANG", "de_DE.UTF-8")
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANG", "it_IT.UTF-8")
	if got := ResolveCLI("es-MX", "ar"); got != "es" {
		t.Fatalf("flag language = %q, want es", got)
	}
	if got := ResolveCLI("auto", "ar"); got != "ar" {
		t.Fatalf("config language = %q, want ar", got)
	}
	if got := ResolveCLI("auto", ""); got != "fr" {
		t.Fatalf("LC_ALL language = %q, want fr", got)
	}
	t.Setenv("LC_ALL", "")
	if got := ResolveCLI("auto", ""); got != "it" {
		t.Fatalf("LANG language = %q, want it", got)
	}
	t.Setenv("LANG", "")
	if got := ResolveCLI("auto", "ar"); got != "ar" {
		t.Fatalf("config language = %q, want ar", got)
	}
	if got := ResolveCLI("unsupported", "ar"); got != "en" {
		t.Fatalf("unsupported explicit language = %q, want en", got)
	}
}

func TestLocaleJSONIsValid(t *testing.T) {
	for _, item := range registry {
		data, err := localeFS.ReadFile("locales/" + item.Code + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if err := json.Unmarshal(data, &value); err != nil {
			t.Errorf("%s: %v", item.Code, err)
		}
	}
}

func TestLocaleHandlerServesOnlyRegisteredLocales(t *testing.T) {
	handler := LocaleHandler()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/locales/ar.json", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json; charset=utf-8" || !strings.Contains(response.Body.String(), `"direction": "rtl"`) {
		t.Fatalf("locale response = %d %q", response.Code, response.Body.String())
	}

	request := httptest.NewRequest(http.MethodGet, "/locales/ar.json", nil)
	request.Header.Set("If-None-Match", response.Header().Get("ETag"))
	conditional := httptest.NewRecorder()
	handler.ServeHTTP(conditional, request)
	if conditional.Code != http.StatusNotModified {
		t.Fatalf("conditional locale status = %d", conditional.Code)
	}

	for _, path := range []string{"/locales/ko.json", "/locales/../en.json", "/en.json"} {
		missing := httptest.NewRecorder()
		handler.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, path, nil))
		if missing.Code != http.StatusNotFound {
			t.Errorf("locale path %q status = %d, want 404", path, missing.Code)
		}
	}
}

func localeKeys(messages map[string]any) ([]string, map[string]map[string]string) {
	keys := make([]string, 0)
	plurals := make(map[string]map[string]string)
	var visit func(string, map[string]any)
	visit = func(prefix string, current map[string]any) {
		for key, value := range current {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			switch typed := value.(type) {
			case string:
				keys = append(keys, path)
			case map[string]any:
				if prefix == "plurals" {
					forms := make(map[string]string, len(typed))
					for category, form := range typed {
						if text, ok := form.(string); ok {
							forms[category] = text
						}
					}
					plurals[path] = forms
					keys = append(keys, path)
				} else {
					visit(path, typed)
				}
			}
		}
	}
	visit("", messages)
	sort.Strings(keys)
	return keys, plurals
}

func validateNonEmpty(t *testing.T, code string, value any) {
	t.Helper()
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			t.Errorf("%s contains an empty message", code)
		}
	case map[string]any:
		for key, item := range typed {
			validateNonEmpty(t, code+"."+key, item)
		}
	default:
		t.Errorf("%s contains an unsupported message value %T", code, value)
	}
}

func validatePlaceholders(t *testing.T, code string, reference, localized map[string]any, prefix string) {
	t.Helper()
	for key, referenceValue := range reference {
		localizedValue, ok := localized[key]
		if !ok {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		switch expected := referenceValue.(type) {
		case string:
			actual, ok := localizedValue.(string)
			if ok && !sameStrings(placeholders(expected), placeholders(actual)) {
				t.Errorf("%s placeholders differ for %s", code, path)
			}
		case map[string]any:
			actual, ok := localizedValue.(map[string]any)
			if ok && prefix != "plurals" {
				validatePlaceholders(t, code, expected, actual, path)
			}
		}
	}
}

func placeholders(value string) []string {
	matches := placeholderPattern.FindAllStringSubmatch(value, -1)
	result := make([]string, 0, len(matches))
	for _, match := range matches {
		result = append(result, match[1])
	}
	sort.Strings(result)
	return result
}

func withoutCount(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value != "count" {
			result = append(result, value)
		}
	}
	return result
}

func mapKeys(values map[string]string) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aCopy := append([]string(nil), a...)
	bCopy := append([]string(nil), b...)
	sort.Strings(aCopy)
	sort.Strings(bCopy)
	for i := range aCopy {
		if aCopy[i] != bCopy[i] {
			return false
		}
	}
	return true
}

func TestLocaleFilesHaveSingleTrailingNewline(t *testing.T) {
	for _, item := range registry {
		data, err := localeFS.ReadFile("locales/" + item.Code + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if len(data) < 2 || data[len(data)-1] != '\n' || data[len(data)-2] == '\n' {
			t.Errorf("%s locale must end with a newline", item.Code)
		}
	}
}
