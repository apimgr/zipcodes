package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHomepageAPIAndRootUseCanonicalData(t *testing.T) {
	server, _ := newTestServer(t)

	apiResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(apiResponse, httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil))
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("homepage API status = %d, body = %s", apiResponse.Code, apiResponse.Body.String())
	}
	var envelope struct {
		OK   bool         `json:"ok"`
		Data HomepageData `json:"data"`
	}
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	want := homepageData("en", "")
	if !envelope.OK || envelope.Data.Title != want.Title || envelope.Data.Description == "" || len(envelope.Data.Actions) != 0 || len(envelope.Data.Sections) != 1 || len(envelope.Data.Sections[0].Items) != 2 {
		t.Fatalf("homepage data = %#v, want %#v", envelope, want)
	}
	if envelope.Data.Sections[0].Items[0].ID != "search" || envelope.Data.Sections[0].Items[0].URL != "/search" {
		t.Fatalf("homepage search item = %#v", envelope.Data.Sections[0].Items[0])
	}
	var raw map[string]any
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	data, ok := raw["data"].(map[string]any)
	if !ok || len(data) != 4 {
		t.Fatalf("homepage data fields = %#v, want exactly title, description, actions, sections", raw["data"])
	}
	if got := apiResponse.Header().Get("Cache-Control"); got != "public, max-age=60" {
		t.Errorf("homepage Cache-Control = %q", got)
	}

	pageResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(pageResponse, httptest.NewRequest(http.MethodGet, "/", nil))
	if pageResponse.Code != http.StatusOK || !strings.Contains(pageResponse.Body.String(), "<h1 class=\"page-title\">"+want.Title+"</h1>") || !strings.Contains(pageResponse.Body.String(), `id="homepage-item-search-search"`) || strings.Contains(pageResponse.Body.String(), "dataset-heading") {
		t.Fatalf("homepage HTML did not render canonical data: status=%d body=%s", pageResponse.Code, pageResponse.Body.String())
	}

	specResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(specResponse, httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil))
	if specResponse.Code != http.StatusOK {
		t.Fatalf("OpenAPI status = %d", specResponse.Code)
	}
	var spec map[string]any
	if err := json.Unmarshal(specResponse.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	components := spec["components"].(map[string]any)["schemas"].(map[string]any)
	if _, exists := components["HomepageResponse"]; !exists {
		t.Fatal("OpenAPI is missing HomepageResponse")
	}
	paths := spec["paths"].(map[string]any)
	operation := paths["/homepage"].(map[string]any)["get"].(map[string]any)
	response := operation["responses"].(map[string]any)["200"].(map[string]any)
	content := response["content"].(map[string]any)["application/json"].(map[string]any)
	if schema := content["schema"].(map[string]any); schema["$ref"] != "#/components/schemas/HomepageResponse" {
		t.Fatalf("homepage OpenAPI response schema = %#v", schema)
	}
}

func TestHomepageDataValidation(t *testing.T) {
	tests := []struct {
		name    string
		section HomepageSection
		valid   bool
	}{
		{name: "same-origin path", section: HomepageSection{ID: "api-docs", Items: []HomepageItem{{ID: "docs", URL: "/server/docs/swagger"}}}, valid: true},
		{name: "https URL", section: HomepageSection{ID: "api-docs", Items: []HomepageItem{{ID: "docs", URL: "https://docs.example.test/api"}}}, valid: true},
		{name: "protocol-relative URL", section: HomepageSection{ID: "api-docs", Items: []HomepageItem{{ID: "docs", URL: "//evil.example/path"}}}},
		{name: "backslash URL", section: HomepageSection{ID: "api-docs", Items: []HomepageItem{{ID: "docs", URL: `/\\evil.example`}}}},
		{name: "invalid item slug", section: HomepageSection{ID: "api-docs", Items: []HomepageItem{{ID: "Bad Slug", URL: "/server/docs/swagger"}}}},
		{name: "duplicate item slug", section: HomepageSection{ID: "api-docs", Items: []HomepageItem{{ID: "docs", URL: "/one"}, {ID: "docs", URL: "/two"}}}},
		{name: "invalid slug", section: HomepageSection{ID: "Bad Slug", Items: []HomepageItem{}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data := homepageData("en", "")
			data.Sections = []HomepageSection{test.section}
			err := validateHomepage(data)
			if (err == nil) != test.valid {
				t.Fatalf("validateHomepage() error = %v, want valid=%t", err, test.valid)
			}
		})
	}
	if got := homepageData("es", "").Sections[0].Title; got == homepageData("en", "").Sections[0].Title {
		t.Fatalf("localized homepage section title did not vary: %q", got)
	}
}

func TestHomepageActionValidation(t *testing.T) {
	validAction := HomepageAction{ID: "search", Label: "Search", URL: "/search", Primary: true}
	for _, test := range []struct {
		name    string
		actions []HomepageAction
		valid   bool
	}{
		{name: "empty actions", actions: []HomepageAction{}, valid: true},
		{name: "one primary action", actions: []HomepageAction{validAction}, valid: true},
		{name: "secondary action", actions: []HomepageAction{validAction, {ID: "docs", Label: "Docs", URL: "/docs"}}, valid: true},
		{name: "primary action after first", actions: []HomepageAction{validAction, {ID: "docs", Label: "Docs", URL: "/docs", Primary: true}}},
		{name: "duplicate action ID", actions: []HomepageAction{validAction, {ID: "search", Label: "Again", URL: "/again"}}},
		{name: "more than two", actions: []HomepageAction{validAction, {ID: "docs", Label: "Docs", URL: "/docs"}, {ID: "help", Label: "Help", URL: "/help"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := homepageData("en", "")
			data.Actions = test.actions
			err := validateHomepage(data)
			if (err == nil) != test.valid {
				t.Fatalf("validateHomepage() error = %v, want valid=%t", err, test.valid)
			}
		})
	}
}
