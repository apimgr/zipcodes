package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/health"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func setupTestAPI(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LoadFromJSON([]byte(`[{"state":"CA","city":"Beverly Hills","county":"Los Angeles","zip_code":90210,"latitude":34.0901,"longitude":-118.4065},{"state":"CA","city":"Los Angeles","county":"Los Angeles","zip_code":90001,"latitude":33.9731,"longitude":-118.2479},{"state":"NY","city":"New York","county":"New York","zip_code":10001,"latitude":40.7506,"longitude":-73.9972}]`)); err != nil {
		t.Fatal(err)
	}
	SetDatabase(db)
	SetZipcodesJSON([]byte(`[{"zip_code":90210}]`))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestPublicZIPResponsesSetCachePolicy(t *testing.T) {
	setupTestAPI(t)
	for _, test := range []struct {
		path string
		code string
		text bool
		want string
	}{
		{path: "/zipcodes/90210", code: "90210", want: "public, max-age=30"},
		{path: "/zipcodes/90210.txt", code: "90210", text: true, want: "public, max-age=30"},
		{path: "/zipcodes/invalid", code: "invalid", want: "no-store"},
		{path: "/zipcodes/99999", code: "99999", want: "no-store"},
	} {
		t.Run(test.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			routeContext := chi.NewRouteContext()
			routeContext.URLParams.Add("code", test.code)
			request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
			if test.text {
				GetByZipCodeTextHandler(response, request)
			} else {
				GetByZipCodeHandler(response, request)
			}
			if got := response.Header().Get("Cache-Control"); got != test.want {
				t.Fatalf("Cache-Control = %q, want %q (status %d)", got, test.want, response.Code)
			}
		})
	}
}

func TestRegisterHealthChecksReflectsZipcodeDataset(t *testing.T) {
	previous := zipcodesJSON
	t.Cleanup(func() { zipcodesJSON = previous })
	for _, test := range []struct {
		name string
		data []byte
		want string
	}{
		{name: "empty", data: nil, want: "error"},
		{name: "invalid", data: []byte("{"), want: "error"},
		{name: "empty dataset", data: []byte("[]"), want: "error"},
		{name: "available", data: []byte(`[{"zip_code":90210}]`), want: "ok"},
	} {
		t.Run(test.name, func(t *testing.T) {
			SetZipcodesJSON(test.data)
			registry := health.NewRegistry()
			if err := RegisterHealthChecks(registry); err != nil {
				t.Fatal(err)
			}
			results := registry.Results()
			if len(results) != 1 || results[0].Key != "data_zipcodes" || !results[0].Critical || results[0].Status != test.want {
				t.Fatalf("health results = %#v, want critical %s", results, test.want)
			}
			if err := RegisterHealthChecks(registry); err == nil {
				t.Fatal("duplicate health check registration succeeded")
			}
		})
	}
	if err := RegisterHealthChecks(nil); err == nil {
		t.Fatal("nil registry accepted health check")
	}
}

func TestAPIErrorMessagesUseRequestLanguage(t *testing.T) {
	setupTestAPI(t)
	router := chi.NewRouter()
	router.Use(i18n.LanguageContextMiddleware)
	router.Get("/zipcodes/{code}", GetByZipCodeHandler)
	request := httptest.NewRequest(http.MethodGet, "/zipcodes/bad", nil)
	request.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var body struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusBadRequest || body.OK || body.Error != "INVALID_FORMAT" || body.Message != "El formato del código postal no es válido." {
		t.Fatalf("Spanish API error = %d %+v", response.Code, body)
	}
}

func TestSearchHandler(t *testing.T) {
	setupTestAPI(t)
	for _, tc := range []struct {
		query    string
		status   int
		contains string
	}{
		{"", http.StatusBadRequest, "MISSING_PARAMETER"},
		{"90210", http.StatusOK, "Beverly Hills"},
		{"99999", http.StatusNotFound, "NOT_FOUND"},
		{"Los Angeles, CA", http.StatusOK, "Los Angeles"},
		{"New York", http.StatusOK, "New York"},
		{"90", http.StatusOK, "90210"},
		{"!", http.StatusBadRequest, "INVALID_QUERY"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/?q="+strings.ReplaceAll(tc.query, " ", "%20"), nil)
			response := httptest.NewRecorder()
			SearchHandler(response, request)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("response = %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestLookupAndListHandlers(t *testing.T) {
	setupTestAPI(t)
	requestFor := func(key, value string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		ctx := chi.NewRouteContext()
		ctx.URLParams.Add(key, value)
		return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, ctx))
	}
	for _, tc := range []struct {
		name       string
		handler    http.HandlerFunc
		key, value string
		status     int
		contains   string
	}{
		{"valid zip", GetByZipCodeHandler, "code", "90210", http.StatusOK, "Beverly Hills"},
		{"invalid zip", GetByZipCodeHandler, "code", "bad", http.StatusBadRequest, "INVALID_FORMAT"},
		{"missing zip", GetByZipCodeHandler, "code", "99999", http.StatusNotFound, "NOT_FOUND"},
		{"city", GetByCityHandler, "city", "Los Angeles", http.StatusOK, "Los Angeles"},
		{"missing city", GetByCityHandler, "city", "", http.StatusBadRequest, "MISSING_PARAMETER"},
		{"state", GetByStateHandler, "state", "CA", http.StatusOK, "90210"},
		{"missing state", GetByStateHandler, "state", "", http.StatusBadRequest, "MISSING_PARAMETER"},
		{"text zip", GetByZipCodeTextHandler, "code", "90210", http.StatusOK, "Coordinates:"},
		{"text zip invalid", GetByZipCodeTextHandler, "code", "bad", http.StatusBadRequest, "correction"},
		{"text zip absent", GetByZipCodeTextHandler, "code", "99999", http.StatusNotFound, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tc.handler(response, requestFor(tc.key, tc.value))
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("response = %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestAutocompleteStatsAndRawHandlers(t *testing.T) {
	setupTestAPI(t)
	for _, tc := range []struct {
		handler        http.HandlerFunc
		path, contains string
	}{
		{AutoCompleteHandler, "/", "suggestions"},
		{AutoCompleteHandler, "/?q=Los&limit=1", "Los Angeles, CA"},
		{AutoCompleteHandler, "/?q=New&limit=not-a-number", "New York, NY"},
		{AutoCompleteHandler, "/?q=New&limit=99", "New York, NY"},
		{StatsHandler, "/", "total_zipcodes"},
		{StatsTextHandler, "/", "Total States: 2"},
		{CountHandler, "/", `"count": 3`},
		{CountTextHandler, "/", "3"},
		{RandomHandler, "/", "zip_code"},
		{RandomTextHandler, "/", "Zip Code:"},
		{RawJSONHandler, "/", "90210"},
	} {
		response := httptest.NewRecorder()
		tc.handler(response, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), tc.contains) {
			t.Errorf("%s response = %d %s", tc.path, response.Code, response.Body.String())
		}
	}
	response := httptest.NewRecorder()
	RawJSONHandler(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Header().Get("Content-Disposition") != `inline; filename="zipcodes.json"` {
		t.Fatalf("content disposition = %q", response.Header().Get("Content-Disposition"))
	}
	if isNumeric("123") != true || isNumeric("") != true || isNumeric("12a") {
		t.Fatal("isNumeric returned an unexpected result")
	}
	if got := formatZipcodeText(&database.Zipcode{ZipCode: 1, City: "Town", State: "ST"}); strings.Contains(got, "Coordinates:") || strings.Contains(got, "County:") {
		t.Fatalf("optional fields were rendered: %q", got)
	}
}

func TestSuccessfulResponsesKeepPayloadInsideData(t *testing.T) {
	setupTestAPI(t)
	for _, test := range []struct {
		name, path, key string
		handler         http.HandlerFunc
	}{
		{name: "autocomplete", path: "/?q=Los&limit=1", key: "suggestions", handler: AutoCompleteHandler},
		{name: "count", path: "/", key: "count", handler: CountHandler},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.handler(response, httptest.NewRequest(http.MethodGet, test.path, nil))
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if string(payload["ok"]) != "true" {
				t.Fatalf("response has no success discriminator: %s", response.Body.String())
			}
			var data map[string]json.RawMessage
			if err := json.Unmarshal(payload["data"], &data); err != nil {
				t.Fatalf("response data is not an object: %v", err)
			}
			if _, ok := data[test.key]; !ok {
				t.Fatalf("response data has no %q field: %s", test.key, response.Body.String())
			}
			if _, exists := payload[test.key]; exists {
				t.Fatalf("%q leaked outside the data envelope: %s", test.key, response.Body.String())
			}
		})
	}
}

func TestDatabaseErrorResponses(t *testing.T) {
	db := setupTestAPI(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []http.HandlerFunc{SearchHandler, StatsHandler, CountHandler, RandomHandler} {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(http.MethodGet, "/?q=90210", nil))
		if response.Code != http.StatusInternalServerError {
			t.Errorf("status = %d", response.Code)
		}
	}
}

func TestRespondErrorLogsContextWithoutExposingInternals(t *testing.T) {
	previousOutput := log.Writer()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousOutput) })

	request := httptest.NewRequest(http.MethodGet, "/api/v1/zipcodes/90210?token=private", nil)
	request = request.WithContext(context.WithValue(request.Context(), middleware.RequestIDKey, "req-test"))
	response := httptest.NewRecorder()
	respondError(response, request, errors.New("database connection detail"))

	if !strings.Contains(logs.String(), "request_id=req-test") || !strings.Contains(logs.String(), "method=GET") || !strings.Contains(logs.String(), "database connection detail") {
		t.Fatalf("error log lacks request context/internal cause: %q", logs.String())
	}
	if strings.Contains(logs.String(), "token=private") {
		t.Fatalf("error log contains query secrets: %q", logs.String())
	}
	if strings.Contains(response.Body.String(), "database connection detail") || strings.Contains(response.Body.String(), "token=private") {
		t.Fatalf("error response exposed internal/query data: %q", response.Body.String())
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	var code string
	if err := json.Unmarshal(payload["error"], &code); err != nil || code != "SERVER_ERROR" {
		t.Fatalf("error code = %q, error = %v; want SERVER_ERROR", code, err)
	}
	for _, field := range []string{"ok", "message"} {
		if _, exists := payload[field]; !exists {
			t.Errorf("error envelope is missing %q: %s", field, response.Body.String())
		}
	}
	if _, exists := payload["details"]; exists {
		t.Errorf("error envelope includes empty details: %s", response.Body.String())
	}
}

func TestAPIErrorJSONOmitsOnlyEmptyDetails(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
	for _, test := range []struct {
		name       string
		details    map[string]any
		wantDetail bool
	}{
		{name: "empty details omitted", details: map[string]any{}},
		{name: "structured details retained", details: map[string]any{"field": "email"}, wantDetail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			respondJSON(response, request, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "VALIDATION_FAILED", "message": "Invalid value", "details": test.details,
			})
			var payload map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			_, hasDetails := payload["details"]
			if hasDetails != test.wantDetail {
				t.Fatalf("details presence = %t, want %t: %s", hasDetails, test.wantDetail, response.Body.String())
			}
		})
	}
}

func TestTextDatabaseErrorsUseSelectedLanguage(t *testing.T) {
	db := setupTestAPI(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []http.HandlerFunc{RandomTextHandler, StatsTextHandler, CountTextHandler} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Header.Set("Accept-Language", "es")
		response := httptest.NewRecorder()
		i18n.LanguageContextMiddleware(handler).ServeHTTP(response, request)
		want := i18n.T("es", "errors.service_unavailable", nil)
		if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), want) {
			t.Errorf("%T error response = %d %q, want localized message %q", handler, response.Code, response.Body.String(), want)
		}
		if strings.Contains(strings.ToLower(response.Body.String()), "database is closed") {
			t.Errorf("%T exposed a database error: %q", handler, response.Body.String())
		}
	}
}

func TestNearbyHandler(t *testing.T) {
	setupTestAPI(t)
	for _, tc := range []struct {
		name, path string
		status     int
		contains   string
	}{
		{"missing radius", "/?lat=34&lng=-118", http.StatusBadRequest, "INVALID_RADIUS"},
		{"invalid radius", "/?lat=34&lng=-118&radius=0", http.StatusBadRequest, "INVALID_RADIUS"},
		{"invalid zip", "/?zip=9021&radius=5", http.StatusBadRequest, "INVALID_ZIPCODE"},
		{"unknown zip", "/?zip=99999&radius=5", http.StatusNotFound, "NOT_FOUND"},
		{"invalid latitude", "/?lat=nope&lng=-118&radius=5", http.StatusBadRequest, "INVALID_LATITUDE"},
		{"invalid longitude", "/?lat=34&lng=nope&radius=5", http.StatusBadRequest, "INVALID_LONGITUDE"},
		{"coordinates", "/?lat=34.09&lng=-118.40&radius=10", http.StatusOK, "Beverly Hills"},
		{"zip origin", "/?zip=90210&radius=10", http.StatusOK, "Beverly Hills"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			NearbyHandler(response, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.contains) {
				t.Fatalf("response = %d %s", response.Code, response.Body.String())
			}
		})
	}
}
