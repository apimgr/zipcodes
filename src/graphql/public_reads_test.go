package graphql

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gql "github.com/graphql-go/graphql"
)

type publicReadTestStore struct {
	testZIPStore
	value any
}

func (store publicReadTestStore) ReadPublic(string) (any, error) {
	return store.value, nil
}

type publicReadFailureStore struct{ testZIPStore }

func (publicReadFailureStore) ReadPublic(string) (any, error) {
	return nil, NewResolverError("The public read failed.", "NOT_FOUND", http.StatusNotFound)
}

func TestPublicReadGraphQLErrorPreservesRESTCodeAndStatus(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverAbout { title content format } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, publicReadFailureStore{})
	for _, expected := range []string{`"code": "NOT_FOUND"`, `"status": 404`, `"serverAbout": null`} {
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), expected) {
			t.Fatalf("GraphQL error omitted %q: %d %s", expected, response.Code, response.Body.String())
		}
	}
}

func TestPublicReadFieldsExposeReadOnlyServerData(t *testing.T) {
	store := publicReadTestStore{value: map[string]any{"title": "About Zipcodes", "content": "Public information.", "format": "markdown"}}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverAbout { title content format } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, store)
	if response.Code != http.StatusOK {
		t.Fatalf("public read response = %d %s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			About struct {
				Title   string `json:"title"`
				Content string `json:"content"`
				Format  string `json:"format"`
			} `json:"serverAbout"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.About.Title != "About Zipcodes" || payload.Data.About.Content != "Public information." || payload.Data.About.Format != "markdown" {
		t.Fatalf("GraphQL public about data = %#v", payload.Data.About)
	}
}

func TestDPOFieldExposesTypedPublicData(t *testing.T) {
	store := publicReadTestStore{value: map[string]any{"name": "Privacy Officer", "email": "privacy@example.test", "privacy_url": "https://example.test/privacy"}}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ serverDpo { name email privacyUrl } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, store)
	if response.Code != http.StatusOK {
		t.Fatalf("DPO GraphQL response = %d %s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			DPO struct {
				Name       string `json:"name"`
				Email      string `json:"email"`
				PrivacyURL string `json:"privacyUrl"`
			} `json:"serverDpo"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.DPO.Name != "Privacy Officer" || payload.Data.DPO.Email != "privacy@example.test" || payload.Data.DPO.PrivacyURL != "https://example.test/privacy" {
		t.Fatalf("DPO GraphQL data = %#v", payload.Data.DPO)
	}
}

func TestHomepageFieldExposesCanonicalPublicData(t *testing.T) {
	store := publicReadTestStore{value: map[string]any{
		"title": "Zipcodes API", "description": "Public ZIP tools",
		"badge":          map[string]any{"label": "Online", "status": "ok"},
		"lead_component": "search-box",
		"stats":          []any{map[string]any{"id": "zip-count", "label": "ZIP codes", "value": "33,100"}},
		"sections": []any{
			map[string]any{"id": "api", "title": "API", "description": "References", "items": []any{
				map[string]any{"id": "openapi", "label": "OpenAPI", "url": "/server/swagger", "description": "API schema"},
			}},
		},
	}}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ homepage { title description badge { label status } leadComponent actions { id label url primary } stats { id label value } sections { id title description items { id label url description } } } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, store)
	if response.Code != http.StatusOK {
		t.Fatalf("GraphQL homepage response = %d %s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			Homepage struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				Badge       struct {
					Label  string `json:"label"`
					Status string `json:"status"`
				} `json:"badge"`
				LeadComponent string `json:"leadComponent"`
				Actions       []struct {
					ID      string `json:"id"`
					Label   string `json:"label"`
					URL     string `json:"url"`
					Primary bool   `json:"primary"`
				} `json:"actions"`
				Stats []struct {
					ID    string `json:"id"`
					Label string `json:"label"`
					Value string `json:"value"`
				} `json:"stats"`
				Sections []struct {
					ID          string `json:"id"`
					Title       string `json:"title"`
					Description string `json:"description"`
					Items       []struct {
						Label       string `json:"label"`
						ID          string `json:"id"`
						URL         string `json:"url"`
						Description string `json:"description"`
					} `json:"items"`
				} `json:"sections"`
			} `json:"homepage"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.Homepage.Title != "Zipcodes API" || payload.Data.Homepage.Description != "Public ZIP tools" || payload.Data.Homepage.Badge.Label != "Online" || payload.Data.Homepage.Badge.Status != "ok" || payload.Data.Homepage.LeadComponent != "search-box" || len(payload.Data.Homepage.Actions) != 0 || len(payload.Data.Homepage.Stats) != 1 || len(payload.Data.Homepage.Sections) != 1 {
		t.Fatalf("GraphQL homepage data = %#v", payload.Data.Homepage)
	}
	if stat := payload.Data.Homepage.Stats[0]; stat.ID != "zip-count" || stat.Label != "ZIP codes" || stat.Value != "33,100" {
		t.Fatalf("GraphQL homepage stat = %#v", stat)
	}
	section := payload.Data.Homepage.Sections[0]
	if section.ID != "api" || section.Title != "API" || section.Description != "References" || len(section.Items) != 1 {
		t.Fatalf("GraphQL homepage section = %#v", section)
	}
	item := section.Items[0]
	if item.ID != "openapi" || item.Label != "OpenAPI" || item.URL != "/server/swagger" || item.Description != "API schema" {
		t.Fatalf("GraphQL homepage item = %#v", item)
	}
}

func TestQuerySchemaListsPublicServerReads(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ __type(name: \"Query\") { fields { name } } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, testZIPStore{})
	if response.Code != http.StatusOK {
		t.Fatalf("schema introspection = %d %s", response.Code, response.Body.String())
	}
	for _, field := range []string{"apiRoot", "apiAutodiscover", "health", "homepage", "search", "serverAbout", "serverHelp", "serverHelpMcp", "serverPrivacy", "serverTerms", "serverDpo", "serverSecurity", "serverSecurityPolicy", "serverSecurityThanks", "zipcodes", "zipcodesAutocomplete", "zipcodesCityCity", "zipcodesNearby", "zipcodesRandom", "zipcodesSearch", "zipcodesStateState", "zipcodesStats", "zipcodesCode", "geoip", "me"} {
		if !strings.Contains(response.Body.String(), `"name": "`+field+`"`) {
			t.Errorf("public read field %q missing from GraphQL schema: %s", field, response.Body.String())
		}
	}
	for _, field := range []string{"apiHealthz", "serverHealthz", "preferencesSyncImport", "serverPreferencesSyncImport", "apiSwagger", "serverSwagger", "postGeoipBatch"} {
		if strings.Contains(response.Body.String(), `"name": "`+field+`"`) {
			t.Errorf("noncanonical or state-changing field %q is exposed by GraphQL", field)
		}
	}
}

func TestAPIRootFieldExposesTypedDiscoveryData(t *testing.T) {
	store := publicReadTestStore{value: map[string]any{
		"name": "Zipcodes API", "version": "1.2.3", "api_version": "v1", "base_url": "https://api.example.test/api/v1",
		"links": map[string]any{"about": "https://api.example.test/server/about", "health": "https://api.example.test/api/v1/server/healthz"},
	}}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ apiRoot { name version apiVersion baseUrl links { about health } } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, store)
	for _, expected := range []string{`"name": "Zipcodes API"`, `"version": "1.2.3"`, `"apiVersion": "v1"`, `"baseUrl": "https://api.example.test/api/v1"`, `"about": "https://api.example.test/server/about"`} {
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), expected) {
			t.Fatalf("API-root GraphQL data omitted %q: %d %s", expected, response.Code, response.Body.String())
		}
	}
}

func TestGraphQLPublicReadsUseTypedObjectsAndExcludeDocuments(t *testing.T) {
	schema, err := NewSchema(nil, "en")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"apiRoot", "apiAutodiscover", "serverHelp", "serverHelpMcp", "serverPrivacy", "serverSecurity", "serverSecurityPolicy", "serverSecurityThanks", "serverTerms"} {
		field := schema.QueryType().Fields()[name]
		if field == nil {
			t.Fatalf("typed public query field %q is missing", name)
		}
		if _, ok := field.Type.(*gql.Object); !ok {
			t.Errorf("Query.%s has type %s; want a typed object", name, field.Type.String())
		}
	}
	sdl, err := SchemaSDL()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sdl, "PublicJSON") || strings.Contains(sdl, "apiSwagger:") || strings.Contains(sdl, "serverSwagger:") || strings.Contains(sdl, "postGeoipBatch") {
		t.Fatalf("schema exposes an untyped, document, redirect, or POST-only field:\n%s", sdl)
	}
}

func TestGraphQLHealthUsesTypedDynamicEntries(t *testing.T) {
	store := publicReadTestStore{value: map[string]any{
		"status":   "degraded",
		"project":  map[string]any{"name": "Zipcodes"},
		"build":    map[string]any{"date": "2026-12-03T00:00:00Z"},
		"features": map[string]any{"geoip": "always active", "cache": map[string]any{"fallback": false}},
		"checks":   map[string]any{"database": "ok", "z_dataset": "warning"},
		"stats":    map[string]any{"requests_total": float64(12), "custom_count": float64(3)},
	}}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"{ health { status project { name } build { date } features { geoip cache { fallback } } checks { name status message } stats { name value } } }"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	ServeHTTP(response, request, store)
	for _, expected := range []string{`"status": "degraded"`, `"project": {`, `"name": "Zipcodes"`, `"date": "2026-12-03T00:00:00Z"`, `"geoip": "always active"`, `"fallback": false`, `"name": "database"`, `"status": "ok"`, `"message": ""`, `"name": "requests_total"`, `"value": 12`} {
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), expected) {
			t.Fatalf("GraphQL health omitted %q: %d %s", expected, response.Code, response.Body.String())
		}
	}
}
