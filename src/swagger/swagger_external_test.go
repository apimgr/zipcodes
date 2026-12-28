package swagger_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/server"
	"github.com/apimgr/zipcodes/src/swagger"
)

func TestBuildOpenAPISpecFromRegisteredRoutes(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close in-memory database: %v", err)
		}
	}()

	instance := server.New(db, config.DefaultConfig(), "127.0.0.1", "8080", "test", "", "", nil)
	request := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/v1/server/swagger", nil)
	specification, err := swagger.BuildOpenAPISpec(request, "/api/v1", instance.APIRoutes(), server.BuildURL, false)
	if err != nil {
		t.Fatalf("build route superset: %v", err)
	}
	paths, ok := specification["paths"].(map[string]interface{})
	if !ok {
		t.Fatalf("OpenAPI paths have type %T", specification["paths"])
	}
	components := specification["components"].(map[string]interface{})
	schemas := components["schemas"].(map[string]interface{})
	errorSchema := schemas["ErrorResponse"].(map[string]interface{})
	required, ok := errorSchema["required"].([]string)
	if !ok {
		t.Fatalf("OpenAPI error required fields have type %T", errorSchema["required"])
	}
	for _, field := range required {
		if field == "details" {
			t.Fatal("OpenAPI ErrorResponse marks optional details as required")
		}
	}
	if _, exists := errorSchema["properties"].(map[string]interface{})["details"]; !exists {
		t.Fatal("OpenAPI ErrorResponse is missing the optional details property")
	}
	for _, route := range []string{"/", "/zipcodes/{code}", "/server/auth/check", "/server/reports/{name}", "/server/preferences/tokens/{id}/reveal", "/server/healthz.txt"} {
		if _, exists := paths[route]; !exists {
			t.Errorf("generated route superset is missing %q", route)
		}
	}
	healthText, ok := paths["/server/healthz.txt"].(map[string]interface{})
	if !ok {
		t.Fatal("health text route has no OpenAPI path item")
	}
	healthGet, ok := healthText["get"].(map[string]interface{})
	if !ok {
		t.Fatal("health text route has no GET operation")
	}
	healthResponses, ok := healthGet["responses"].(map[string]interface{})
	if !ok {
		t.Fatal("health text route has no responses")
	}
	healthOK, ok := healthResponses["200"].(map[string]interface{})
	if !ok {
		t.Fatal("health text route has no 200 response")
	}
	healthContent, ok := healthOK["content"].(map[string]interface{})
	if !ok {
		t.Fatal("health text route has no response content")
	}
	if _, ok := healthContent["text/plain"]; !ok {
		t.Fatalf("health text response media types = %#v", healthContent)
	}
	for path, expected := range map[string]string{
		"/":                       "APIRootResponse",
		"/api/autodiscover":       "AutoDiscoverResponse",
		"/api/healthz":            "HealthData",
		"/homepage":               "HomepageResponse",
		"/search":                 "SearchPageResponse",
		"/server/healthz":         "HealthData",
		"/server/about":           "AboutResponse",
		"/server/dpo":             "DPOResponse",
		"/server/help":            "HelpResponse",
		"/server/help/mcp":        "MCPHelpResponse",
		"/server/privacy":         "PrivacyResponse",
		"/server/security":        "SecurityResponse",
		"/server/security/policy": "SecurityPolicyResponse",
		"/server/security/thanks": "SecurityThanksResponse",
		"/server/terms":           "TermsResponse",
		"/zipcodes/{code}":        "ZipcodeResponse",
		"/zipcodes/search":        "SearchResponse",
		"/zipcodes/city/{city}":   "SearchResponse",
		"/zipcodes/state/{state}": "SearchResponse",
		"/zipcodes/autocomplete":  "AutocompleteResponse",
		"/zipcodes/nearby":        "NearbyResponse",
		"/zipcodes/stats":         "StatsResponse",
		"/zipcodes/random":        "ZipcodeResponse",
		"/me":                     "GeoIPResponse",
		"/geoip":                  "GeoIPResponse",
	} {
		pathItem, exists := paths[path].(map[string]interface{})
		if !exists {
			t.Errorf("typed public read path %q is missing", path)
			continue
		}
		get, exists := pathItem["get"].(map[string]interface{})
		if !exists {
			t.Errorf("typed public read %q has no GET operation", path)
			continue
		}
		responses, exists := get["responses"].(map[string]interface{})
		if !exists {
			t.Errorf("typed public read %q has no responses", path)
			continue
		}
		response, exists := responses["200"].(map[string]interface{})
		if !exists {
			t.Errorf("typed public read %q has no 200 response", path)
			continue
		}
		content, exists := response["content"].(map[string]interface{})
		if !exists {
			t.Errorf("typed public read %q has no content schema", path)
			continue
		}
		media, exists := content["application/json"].(map[string]interface{})
		if !exists {
			t.Errorf("typed public read %q has no JSON response", path)
			continue
		}
		schema, exists := media["schema"].(map[string]interface{})
		if !exists || schema["$ref"] != "#/components/schemas/"+expected {
			t.Errorf("typed public read %q response schema = %#v, want %s", path, media["schema"], expected)
		}
	}
	datasetGet := paths["/zipcodes.json"].(map[string]interface{})["get"].(map[string]interface{})
	datasetSchema := datasetGet["responses"].(map[string]interface{})["200"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
	datasetProperties := datasetSchema["properties"].(map[string]interface{})
	datasetData := datasetProperties["data"].(map[string]interface{})
	itemsRef := ""
	switch items := datasetData["items"].(type) {
	case map[string]interface{}:
		itemsRef, _ = items["$ref"].(string)
	case map[string]string:
		itemsRef = items["$ref"]
	}
	if datasetData["type"] != "array" || itemsRef != "#/components/schemas/Zipcode" {
		t.Errorf("dataset read must expose a typed ZIP list in data: %#v", datasetData)
	}
	zipcodeOperation := paths["/zipcodes/{code}"].(map[string]interface{})["get"].(map[string]interface{})
	zipcodeParameters := zipcodeOperation["parameters"].([]map[string]interface{})
	if len(zipcodeParameters) != 1 {
		t.Fatalf("zipcode path parameters = %#v", zipcodeParameters)
	}
	zipcodeParameter := zipcodeParameters[0]
	if zipcodeParameter["description"] != "5-digit zipcode" || zipcodeParameter["example"] != "94102" {
		t.Errorf("zipcode path annotation metadata was lost: %#v", zipcodeParameter)
	}
	zipcodeSchema := zipcodeParameter["schema"].(map[string]interface{})
	if zipcodeSchema["pattern"] != "^[0-9]{5}$" || zipcodeSchema["minLength"] != 5 || zipcodeSchema["maxLength"] != 5 {
		t.Errorf("zipcode path schema = %#v", zipcodeSchema)
	}
	reportPath := paths["/server/reports/{name}"].(map[string]interface{})
	reportOperation := reportPath["post"].(map[string]interface{})
	reportParameters := reportOperation["parameters"].([]map[string]interface{})
	if len(reportParameters) != 1 {
		t.Fatalf("report path parameters = %#v", reportParameters)
	}
	reportNameSchema := reportParameters[0]["schema"].(map[string]interface{})
	wantReportNames := "csp,nel,default,deprecation,intervention,crash,error"
	if got := strings.Join(reportNameSchema["enum"].([]string), ","); got != wantReportNames {
		t.Errorf("report name enum = %q, want %q", got, wantReportNames)
	}
	reportRequestBody := reportOperation["requestBody"].(map[string]interface{})
	reportContent := reportRequestBody["content"].(map[string]interface{})
	if _, exists := reportContent["application/csp-report"]; !exists {
		t.Error("legacy CSP report request body is undocumented")
	}
	errorBody, exists := reportContent["application/json"].(map[string]interface{})
	if !exists {
		t.Error("error report's application/json request body is undocumented")
	} else if errorBody["schema"].(map[string]interface{})["type"] != "object" {
		t.Errorf("error report schema = %#v, want object", errorBody["schema"])
	}
	reportsBody, exists := reportContent["application/reports+json"].(map[string]interface{})
	if !exists {
		t.Error("Reporting API request body is undocumented")
	} else if reportsBody["schema"].(map[string]interface{})["type"] != "array" {
		t.Errorf("Reporting API schema = %#v, want array", reportsBody["schema"])
	}
	reportResponses := reportOperation["responses"].(map[string]interface{})
	if _, exists := reportResponses["204"]; !exists {
		t.Error("browser report endpoint does not document its 204 response")
	}
	if _, exists := reportResponses["400"]; exists {
		t.Error("browser report endpoint must silently discard malformed payloads instead of documenting a 400 response")
	}
	if _, hasContent := reportResponses["429"].(map[string]interface{})["content"]; hasContent {
		t.Error("rate-limited browser reports must keep their response body empty")
	}
	authCheck := paths["/server/auth/check"].(map[string]interface{})["get"].(map[string]interface{})
	authResponses := authCheck["responses"].(map[string]interface{})
	for status, expectedSchema := range map[string]string{"200": "SuccessResponse", "401": "ErrorResponse"} {
		response := authResponses[status].(map[string]interface{})
		content := response["content"].(map[string]interface{})
		jsonResponse := content["application/json"].(map[string]interface{})
		schema := jsonResponse["schema"].(map[string]interface{})
		if schema["$ref"] != "#/components/schemas/"+expectedSchema {
			t.Errorf("auth check %s response schema = %#v", status, schema)
		}
	}
	for _, route := range []string{"/server/mcp", "/api/mcp", "/mcp"} {
		mcpOperation := paths[route].(map[string]interface{})["post"].(map[string]interface{})
		mcpResponses := mcpOperation["responses"].(map[string]interface{})
		for status, expectedSchema := range map[string]string{"200": "JSONRPCResponse", "401": "JSONRPCResponse", "404": "JSONRPCResponse", "405": "ErrorResponse", "406": "JSONRPCResponse", "500": "JSONRPCResponse"} {
			response, exists := mcpResponses[status].(map[string]interface{})
			if !exists {
				t.Errorf("MCP route %s response %s is undocumented", route, status)
				continue
			}
			schema := response["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
			if schema["$ref"] != "#/components/schemas/"+expectedSchema {
				t.Errorf("MCP route %s response %s schema = %#v", route, status, schema)
			}
		}
		mcpBadRequest := mcpResponses["400"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		variants, ok := mcpBadRequest["oneOf"].([]map[string]interface{})
		if !ok || len(variants) != 2 || variants[0]["$ref"] != "#/components/schemas/JSONRPCResponse" || variants[1]["$ref"] != "#/components/schemas/ErrorResponse" {
			t.Errorf("MCP route %s 400 must describe parsed JSON-RPC and unparseable canonical errors: %#v", route, mcpBadRequest)
		}
		mcpForbidden := mcpResponses["403"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		forbiddenVariants, ok := mcpForbidden["oneOf"].([]map[string]interface{})
		if !ok || len(forbiddenVariants) != 2 || forbiddenVariants[0]["$ref"] != "#/components/schemas/JSONRPCResponse" || forbiddenVariants[1]["$ref"] != "#/components/schemas/ErrorResponse" {
			t.Errorf("MCP route %s 403 must describe parsed scope errors and pre-parse canonical origin errors: %#v", route, mcpForbidden)
		}
	}
	for _, route := range []string{"/server/healthz", "/server/healthz.txt", "/api/healthz"} {
		operation := paths[route].(map[string]interface{})["get"].(map[string]interface{})
		response, exists := operation["responses"].(map[string]interface{})["503"].(map[string]interface{})
		if !exists {
			t.Errorf("health route %s omits its unavailable response", route)
			continue
		}
		mediaType := "application/json"
		if strings.HasSuffix(route, ".txt") {
			mediaType = "text/plain"
		}
		schema := response["content"].(map[string]interface{})[mediaType].(map[string]interface{})["schema"].(map[string]interface{})
		if strings.HasSuffix(route, ".txt") && schema["type"] != "string" || !strings.HasSuffix(route, ".txt") && schema["$ref"] != "#/components/schemas/HealthData" {
			t.Errorf("health route %s 503 is not a bare health object: %#v", route, schema)
		}
	}
	for route := range paths {
		if strings.HasSuffix(route, ".txt") {
			item := paths[route].(map[string]interface{})
			operation, exists := item["get"].(map[string]interface{})
			if !exists {
				t.Errorf("text route %q has no GET operation", route)
				continue
			}
			response, exists := operation["responses"].(map[string]interface{})["200"].(map[string]interface{})
			if !exists {
				t.Errorf("text route %q has no 200 response", route)
				continue
			}
			content, exists := response["content"].(map[string]interface{})
			if !exists {
				t.Errorf("text route %q has no response content", route)
				continue
			}
			media, exists := content["text/plain"].(map[string]interface{})
			if !exists {
				t.Errorf("text route %q has no text/plain response", route)
				continue
			}
			schema, exists := media["schema"].(map[string]interface{})
			if !exists || schema["type"] != "string" {
				t.Errorf("text route %q response schema = %#v, want string", route, schema)
			}
		}
		if strings.Contains(route, "metrics") || strings.Contains(route, "/debug/") || strings.Contains(route, "/server/tor/") {
			t.Errorf("internal route %q appears in OpenAPI superset", route)
		}
	}
	for route, rawPathItem := range paths {
		pathItem, ok := rawPathItem.(map[string]interface{})
		if !ok {
			continue
		}
		for method, rawOperation := range pathItem {
			operation, ok := rawOperation.(map[string]interface{})
			if !ok {
				continue
			}
			responses, ok := operation["responses"].(map[string]interface{})
			if !ok {
				t.Errorf("%s %s has no response map", method, route)
				continue
			}
			for status, rawResponse := range responses {
				response := rawResponse.(map[string]interface{})
				if status == "204" || status == "304" || (strings.Contains(route, "/server/reports/") && status == "429") {
					if _, exists := response["content"]; exists {
						t.Errorf("%s %s %s should have no response body", method, route, status)
					}
					continue
				}
				content, ok := response["content"].(map[string]interface{})
				if !ok || len(content) == 0 {
					t.Errorf("%s %s %s has no response schema", method, route, status)
					continue
				}
				for mediaType, rawMedia := range content {
					media, ok := rawMedia.(map[string]interface{})
					if !ok || media["schema"] == nil {
						t.Errorf("%s %s %s %s has no schema", method, route, status, mediaType)
					}
				}
			}
			if rawRequestBody, exists := operation["requestBody"]; exists {
				requestBody := rawRequestBody.(map[string]interface{})
				content, ok := requestBody["content"].(map[string]interface{})
				if !ok {
					t.Errorf("%s %s request body has no content schema", method, route)
					continue
				}
				for mediaType, rawMedia := range content {
					media := rawMedia.(map[string]interface{})
					if media["schema"] == nil {
						t.Errorf("%s %s request body %s has no schema", method, route, mediaType)
					}
				}
			}
		}
	}
	tokenPaths := paths["/server/preferences/tokens"].(map[string]interface{})
	createToken := tokenPaths["post"].(map[string]interface{})
	requestBody := createToken["requestBody"].(map[string]interface{})
	content := requestBody["content"].(map[string]interface{})
	jsonContent := content["application/json"].(map[string]interface{})
	requestSchema := jsonContent["schema"].(map[string]interface{})
	properties := requestSchema["properties"].(map[string]interface{})
	scope := properties["scope"].(map[string]interface{})
	if scope["default"] != "read-write" {
		t.Errorf("linked-token scope default = %#v", scope["default"])
	}
	tokenByID := paths["/server/preferences/tokens/{id}"].(map[string]interface{})
	updateToken := tokenByID["patch"].(map[string]interface{})
	parameters := updateToken["parameters"].([]map[string]interface{})
	idSchema := parameters[0]["schema"].(map[string]interface{})
	if idSchema["type"] != "string" || idSchema["format"] != "uuid" {
		t.Errorf("token ID parameter schema = %#v", idSchema)
	}
	if got := swagger.APIOperationID("get", "/zipcodes/{code}.txt"); got != "getZipcodesCodeText" {
		t.Errorf("text route operation ID = %q", got)
	}
	if got := swagger.APIOperationID("get", "/"); got != "getApiRoot" {
		t.Errorf("root operation ID = %q", got)
	}
}

func TestGeoIPResponsesDocumentRegionAcrossAllJSONRoutes(t *testing.T) {
	db, err := database.Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close in-memory database: %v", err)
		}
	}()

	instance := server.New(db, config.DefaultConfig(), "127.0.0.1", "8080", "test", "", "", nil)
	request := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/v1/server/swagger", nil)
	specification, err := swagger.BuildOpenAPISpec(request, "/api/v1", instance.APIRoutes(), server.BuildURL, false)
	if err != nil {
		t.Fatalf("build OpenAPI spec: %v", err)
	}
	paths := specification["paths"].(map[string]interface{})
	for path, method := range map[string]string{"/me": "get", "/geoip": "get", "/geoip/batch": "post"} {
		operation := paths[path].(map[string]interface{})[method].(map[string]interface{})
		responses := operation["responses"].(map[string]interface{})
		response := responses["200"].(map[string]interface{})
		schema := response["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		want := "GeoIPResponse"
		if path == "/geoip/batch" {
			want = "GeoIPBatchResponse"
		}
		if schema["$ref"] != "#/components/schemas/"+want {
			t.Errorf("%s %s response schema = %#v, want %s", method, path, schema, want)
		}
	}

	schemas := specification["components"].(map[string]interface{})["schemas"].(map[string]interface{})
	location := schemas["GeoIPLocation"].(map[string]interface{})
	properties := location["properties"].(map[string]interface{})
	if _, exists := properties["region"]; !exists {
		t.Error("GeoIPLocation schema omits region")
	}
	if _, exists := properties["state2"]; exists {
		t.Error("GeoIPLocation schema exposes the raw state2 field")
	}
}
