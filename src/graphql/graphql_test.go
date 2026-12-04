package graphql

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/database"
)

type failingZIPStore struct{}

func (failingZIPStore) SearchByZipCode(int) (*database.Zipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) SearchByPrefix(string) ([]database.Zipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) SearchByStateAndCity(string, string) ([]database.Zipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) SearchByCity(string) ([]database.Zipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) SearchByState(string) ([]database.Zipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) AutoComplete(string, int) ([]string, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) SearchWithinRadius(float64, float64, float64) ([]database.NearbyZipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) GetRandom() (*database.Zipcode, error) {
	return nil, errors.New("database unavailable")
}

func (failingZIPStore) GetStats() (map[string]interface{}, error) {
	return nil, errors.New("database unavailable")
}

type testZIPStore struct{}

func (testZIPStore) SearchByZipCode(code int) (*database.Zipcode, error) {
	return &database.Zipcode{ZipCode: code, Zip: "90210", City: "Beverly Hills", State: "CA"}, nil
}

func (testZIPStore) SearchByPrefix(string) ([]database.Zipcode, error) {
	return []database.Zipcode{{Zip: "90210", City: "Beverly Hills", State: "CA"}}, nil
}

func (testZIPStore) SearchByStateAndCity(string, string) ([]database.Zipcode, error) {
	return []database.Zipcode{{Zip: "90210", City: "Beverly Hills", State: "CA"}}, nil
}

func (testZIPStore) SearchByCity(string) ([]database.Zipcode, error) {
	return []database.Zipcode{{Zip: "90210", City: "Beverly Hills", State: "CA"}}, nil
}

func (testZIPStore) SearchByState(string) ([]database.Zipcode, error) {
	return []database.Zipcode{{Zip: "90210", City: "Beverly Hills", State: "CA"}}, nil
}

func (testZIPStore) AutoComplete(string, int) ([]string, error) {
	return []string{"Beverly Hills, CA"}, nil
}

func (testZIPStore) SearchWithinRadius(float64, float64, float64) ([]database.NearbyZipcode, error) {
	return []database.NearbyZipcode{{Zipcode: database.Zipcode{Zip: "90210", City: "Beverly Hills", State: "CA"}, DistanceMiles: 1.25}}, nil
}

func (testZIPStore) GetRandom() (*database.Zipcode, error) {
	return &database.Zipcode{Zip: "90210", City: "Beverly Hills", State: "CA"}, nil
}

func (testZIPStore) GetDataset() ([]database.Zipcode, error) {
	return []database.Zipcode{{Zip: "90210", City: "Beverly Hills", State: "CA"}}, nil
}

func (testZIPStore) GetStats() (map[string]interface{}, error) {
	return map[string]interface{}{"total_zipcodes": 33100, "total_cities": 19000, "total_states": 51}, nil
}

func TestServeHTTPReturnsUsageAndZipcodeResults(t *testing.T) {
	usage := httptest.NewRecorder()
	ServeHTTP(usage, httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql", nil), testZIPStore{})
	if usage.Code != http.StatusUnprocessableEntity || usage.Header().Get("Content-Type") != "application/graphql-response+json; charset=utf-8" || !strings.Contains(usage.Body.String(), "Missing required query parameter: query") || strings.Contains(usage.Body.String(), `"data"`) {
		t.Fatalf("empty query response = %d %s", usage.Code, usage.Body.String())
	}

	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ zipcodesCode(code: \"90210\") { zip city state } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, testZIPStore{})
	for _, expected := range []string{"\"zip\": \"90210\"", "\"city\": \"Beverly Hills\"", "\"state\": \"CA\""} {
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), expected) {
			t.Fatalf("GraphQL response omitted %s: %d %s", expected, response.Code, response.Body.String())
		}
	}
}

func TestGraphQLSchemaDescriptionsFollowRequestLocale(t *testing.T) {
	locales := map[string]string{
		"en": "public ZIP lookup schema",
		"es": "esquema público",
		"fr": "schéma public",
		"ar": "مخطط البحث",
		"de": "öffentlichen Schema",
		"it": "schema pubblico",
	}
	for language, marker := range locales {
		t.Run(language, func(t *testing.T) {
			payload, err := json.Marshal(Request{Query: `{ __type(name: "Zipcode") { description fields { name description } } }`})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(string(payload)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept-Language", language)
			response := httptest.NewRecorder()
			handler := i18n.LanguageContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ServeHTTP(w, r, testZIPStore{})
			}))
			handler.ServeHTTP(response, request)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, marker) || !strings.Contains(body, `"name": "city"`) || !strings.Contains(body, `"description":`) {
				t.Fatalf("localized schema description missing for %s: %d %s", language, response.Code, body)
			}
			if language != "en" && strings.Contains(body, "public ZIP lookup schema") {
				t.Fatalf("schema description fell back to English for %s: %s", language, body)
			}
		})
	}
}

func TestGraphQLResolverErrorsFollowRequestLocale(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql?lang=es", strings.NewReader(`{"query":"{ zipcodesCode(code: \"abcde\") { zip } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler := i18n.LanguageContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeHTTP(w, r, testZIPStore{})
	}))
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "El código postal debe tener cinco dígitos de Estados Unidos.") || !strings.Contains(response.Body.String(), `"code": "INVALID_FORMAT"`) || !strings.Contains(response.Body.String(), `"status": 400`) {
		t.Fatalf("resolver error was not localized: %d %s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql?lang=es", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "Falta el parámetro de consulta obligatorio: query") {
		t.Fatalf("request error was not localized: %d %s", response.Code, response.Body.String())
	}
}

func TestDecodeRequestMethodsAndBodies(t *testing.T) {
	tests := []struct {
		name, method, contentType, body string
		wantErr                         bool
	}{
		{"get", http.MethodGet, "", "", false},
		{"unsupported method", http.MethodPut, "", "", true},
		{"graphql media type", http.MethodPost, "application/graphql; charset=utf-8", "{ zipcodesStats { totalZipcodes } }", false},
		{"empty graphql body", http.MethodPost, "application/graphql", "  ", true},
		{"invalid json", http.MethodPost, "application/json", "{", true},
		{"empty query", http.MethodPost, "application/json", `{"query":" "}`, true},
		{"json request", http.MethodPost, "application/json", `{"query":"{ zipcodesStats { totalZipcodes } }","operationName":"Stats","variables":{"x":1}}`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(test.method, "/graphql?query=%7Bstats%7BtotalZipcodes%7D%7D&operationName=Stats", strings.NewReader(test.body))
			req.Header.Set("Content-Type", test.contentType)
			got, err := DecodeRequest(httptest.NewRecorder(), req)
			if (err != nil) != test.wantErr {
				t.Fatalf("DecodeRequest() error = %v, wantErr %v", err, test.wantErr)
			}
			if err == nil && strings.TrimSpace(got.Query) == "" {
				t.Fatalf("DecodeRequest() returned empty query: %+v", got)
			}
		})
	}
}

func TestSchemaQueriesAndResolverErrors(t *testing.T) {
	queries := []string{
		`{ zipcodesSearch(q: "Beverly Hills, CA") { zip city } }`,
		`{ zipcodesSearch(q: "Beverly Hills") { zip } }`,
		`{ zipcodesSearch(q: "CA") { zip } }`,
		`{ zipcodesSearch(q: "90") { zip } }`,
		`{ zipcodesAutocomplete(q: "Beverly", limit: 5) { suggestions } }`,
		`{ zipcodesNearby(zip: "90210", radius: 5) { zipcode { zip city } distanceMiles } }`,
		`{ zipcodesRandom { zip city } }`,
		`{ zipcodes { zip } }`,
		`{ geoip(ip: "8.8.8.8") { ip countryCode } }`,
		`{ zipcodesStats { totalZipcodes totalCities totalStates } }`,
		`{ zipcodesCode(code: "90210") { latitude longitude } }`,
		`{ zipcodesCode(code: "abcde") { zip } }`,
		`{ zipcodesSearch(q: "") { zip } }`,
		`{ zipcodesCityCity(city: "Beverly Hills") { zip } }`,
		`{ zipcodesStateState(state: "CA") { zip } }`,
	}
	for _, query := range queries {
		t.Run(query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":`+quoteGraphQLJSON(query)+`}`))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			ServeHTTP(response, req, testZIPStore{})
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data") {
				t.Fatalf("query response = %d %s", response.Code, response.Body.String())
			}
		})
	}
	for _, query := range []string{`{ zipcodesCode(code: "90210") { zip } }`, `{ zipcodesSearch(q: "Beverly Hills") { zip } }`, `{ zipcodesStats { totalZipcodes } }`} {
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":`+quoteGraphQLJSON(query)+`}`))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		ServeHTTP(response, req, failingZIPStore{})
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "errors") {
			t.Fatalf("failing store response = %d %s", response.Code, response.Body.String())
		}
	}
}

func quoteGraphQLJSON(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
