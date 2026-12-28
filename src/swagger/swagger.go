package swagger

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/routes"
)

func graphQLOperation(method string) map[string]interface{} {
	responseSchema := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"data": map[string]interface{}{"type": "object", "nullable": true, "additionalProperties": true},
			"errors": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
				"message":    map[string]string{"type": "string"},
				"extensions": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"code": map[string]string{"type": "string"}}, "additionalProperties": true},
			}}},
		},
	}
	operation := map[string]interface{}{
		"summary": "Execute a read-only GraphQL query",
		"responses": map[string]interface{}{
			"200": map[string]interface{}{"description": "GraphQL response; execution errors use the errors field", "content": map[string]interface{}{"application/graphql-response+json": map[string]interface{}{"schema": responseSchema}}},
			"400": map[string]interface{}{"description": "Malformed GraphQL request", "content": map[string]interface{}{"application/graphql-response+json": map[string]interface{}{"schema": responseSchema}}},
			"422": map[string]interface{}{"description": "GET query parameter is missing", "content": map[string]interface{}{"application/graphql-response+json": map[string]interface{}{"schema": responseSchema}}},
			"405": map[string]interface{}{"description": "Only GET and POST are supported", "content": map[string]interface{}{"application/graphql-response+json": map[string]interface{}{"schema": responseSchema}}},
		},
	}
	if method == http.MethodGet {
		operation["parameters"] = []map[string]interface{}{
			{"name": "query", "in": "query", "required": true, "schema": map[string]string{"type": "string"}},
			{"name": "variables", "in": "query", "required": false, "schema": map[string]string{"type": "string", "format": "json"}},
			{"name": "operationName", "in": "query", "required": false, "schema": map[string]string{"type": "string"}},
		}
	} else {
		operation["requestBody"] = map[string]interface{}{"required": true, "content": map[string]interface{}{
			"application/json":    map[string]interface{}{"schema": map[string]interface{}{"type": "object", "required": []string{"query"}, "properties": map[string]interface{}{"query": map[string]string{"type": "string"}, "variables": map[string]interface{}{"type": "object", "additionalProperties": true}, "operationName": map[string]string{"type": "string"}}}},
			"application/graphql": map[string]interface{}{"schema": map[string]string{"type": "string"}},
		}}
	}
	return operation
}

func BuildOpenAPISpec(r *http.Request, apiBasePath string, routeDefinitions []routes.Definition, buildURL func(*http.Request, string) string, tor bool) (map[string]interface{}, error) {
	contact := map[string]string{"name": "Zipcode Lookup API", "url": "https://github.com/apimgr/zipcodes"}
	if tor {
		delete(contact, "url")
	}
	spec := map[string]interface{}{
		"openapi": "3.0.0",
		"info": map[string]interface{}{
			"title":       "Zipcode Lookup API",
			"description": "Public US ZIP lookup API using an embedded 33,100-record geographic dataset",
			"version":     "1.0.0",
			"contact":     contact,
			"license": map[string]string{
				"name": "MIT",
				"url":  "https://opensource.org/licenses/MIT",
			},
		},
		"servers": []map[string]string{
			{"url": buildURL(r, apiBasePath), "description": "API " + strings.TrimPrefix(apiBasePath, "/api/")},
		},
		"tags": []map[string]string{
			{"name": "zipcodes", "description": "Zipcode data endpoints"},
			{"name": "geoip", "description": "GeoIP location endpoints"},
		},
		"paths": map[string]interface{}{
			"/": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"server"},
					"operationId": "getApiRoot",
					"summary":     "Get the API index",
					"responses": map[string]interface{}{
						"200": map[string]string{"description": "API name, version, base URL, and endpoint links"},
					},
				},
			},
			"/zipcodes.json": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Download complete dataset",
					"description": "Get the embedded ZIP dataset as JSON (33,100 source records)",
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"type": "object",
										"properties": map[string]interface{}{
											"ok":   map[string]string{"type": "boolean"},
											"data": map[string]interface{}{"type": "array", "items": map[string]string{"$ref": "#/components/schemas/Zipcode"}},
										},
									},
								},
							},
						},
					},
				},
			},
			"/me": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"server"},
					"summary":     "Look up the caller IP",
					"description": "Returns the request IP and GeoIP fields when a public address and database are available.",
					"responses": map[string]interface{}{"200": map[string]interface{}{
						"description": "Caller location or IP-only result",
						"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": schemaReference("GeoIPResponse")}},
					}},
				},
			},
			"/zipcodes/nearby": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Search ZIP codes within a radius",
					"description": "Supply zip or a lat/lng pair and a radius in miles. The radius is bounded by server configuration and never exceeds 100 miles.",
					"parameters": []map[string]interface{}{
						{"name": "zip", "in": "query", "schema": map[string]string{"type": "string", "pattern": "^[0-9]{5}$"}},
						{"name": "lat", "in": "query", "schema": map[string]interface{}{"type": "number", "minimum": -90, "maximum": 90}},
						{"name": "lng", "in": "query", "schema": map[string]interface{}{"type": "number", "minimum": -180, "maximum": 180}},
						{"name": "radius", "in": "query", "required": true, "schema": map[string]interface{}{"type": "number", "exclusiveMinimum": 0, "maximum": 100}},
					},
					"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Nearest ZIP records within the requested radius"}, "400": map[string]interface{}{"description": "Invalid radius or origin"}},
				},
			},
			"/zipcodes/search": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Search zipcodes",
					"description": "Search zipcodes by code, city, state, or prefix. List results are paginated with page and limit.",
					"parameters": []map[string]interface{}{
						{
							"name":        "q",
							"in":          "query",
							"description": "Search query (zipcode, city, state, or prefix)",
							"required":    true,
							"schema":      map[string]string{"type": "string"},
							"examples": map[string]interface{}{
								"zipcode": map[string]string{
									"value":   "94102",
									"summary": "Search by zipcode",
								},
								"city": map[string]string{
									"value":   "San Francisco",
									"summary": "Search by city",
								},
								"state": map[string]string{
									"value":   "CA",
									"summary": "Search by state",
								},
								"cityState": map[string]string{
									"value":   "New York, NY",
									"summary": "Search by city and state",
								},
							},
						},
					},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"$ref": "#/components/schemas/SearchResponse",
									},
								},
							},
						},
						"400": map[string]interface{}{
							"description": "Bad request",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"$ref": "#/components/schemas/ErrorResponse",
									},
								},
							},
						},
					},
				},
			},
			"/zipcodes/{code}": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Get zipcode details",
					"description": "Get detailed information for a specific zipcode",
					"parameters": []map[string]interface{}{
						{
							"name":        "code",
							"in":          "path",
							"description": "5-digit zipcode",
							"required":    true,
							"schema":      map[string]string{"type": "string"},
							"example":     "94102",
						},
					},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"$ref": "#/components/schemas/ZipcodeResponse",
									},
								},
							},
						},
						"404": map[string]interface{}{
							"description": "Zipcode not found",
						},
					},
				},
			},
			"/zipcodes/{code}.txt": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Get zipcode as plain text",
					"description": "Get zipcode information in plain text format",
					"parameters": []map[string]interface{}{
						{
							"name":        "code",
							"in":          "path",
							"description": "5-digit zipcode",
							"required":    true,
							"schema":      map[string]string{"type": "string"},
							"example":     "94102",
						},
					},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"text/plain": map[string]interface{}{
									"schema": map[string]string{"type": "string"},
								},
							},
						},
					},
				},
			},
			"/zipcodes/city/{city}": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Get zipcodes by city",
					"description": "Get paginated ZIP records for a specific city (default 250 records per page).",
					"parameters": []map[string]interface{}{
						{
							"name":        "city",
							"in":          "path",
							"description": "City name",
							"required":    true,
							"schema":      map[string]string{"type": "string"},
							"example":     "San Francisco",
						},
					},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"$ref": "#/components/schemas/SearchResponse",
									},
								},
							},
						},
					},
				},
			},
			"/zipcodes/state/{state}": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Get zipcodes by state",
					"description": "Get paginated ZIP records for a specific state (default 250 records per page).",
					"parameters": []map[string]interface{}{
						{
							"name":        "state",
							"in":          "path",
							"description": "State code (2 letters)",
							"required":    true,
							"schema":      map[string]string{"type": "string"},
							"example":     "CA",
						},
					},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"$ref": "#/components/schemas/SearchResponse",
									},
								},
							},
						},
					},
				},
			},
			"/zipcodes/autocomplete": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Autocomplete suggestions",
					"description": "Get autocomplete suggestions for zipcode search",
					"parameters": []map[string]interface{}{
						{
							"name":        "q",
							"in":          "query",
							"description": "Search query",
							"required":    true,
							"schema":      map[string]string{"type": "string"},
						},
						{
							"name":        "limit",
							"in":          "query",
							"description": "Maximum number of suggestions (1-50, default: 10)",
							"schema":      map[string]string{"type": "integer"},
						},
					},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"type": "object",
										"properties": map[string]interface{}{
											"ok": map[string]string{"type": "boolean"},
											"data": map[string]interface{}{
												"type": "object",
												"properties": map[string]interface{}{
													"suggestions": map[string]interface{}{
														"type":  "array",
														"items": map[string]string{"type": "string"},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			"/zipcodes/stats": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"zipcodes"},
					"summary":     "Get database statistics",
					"description": "Get statistics about the zipcode database",
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"application/json": map[string]interface{}{
									"schema": map[string]interface{}{
										"type": "object",
										"properties": map[string]interface{}{
											"ok": map[string]string{"type": "boolean"},
											"data": map[string]interface{}{
												"type": "object",
												"properties": map[string]interface{}{
													"total_zipcodes": map[string]string{"type": "integer"},
													"total_cities":   map[string]string{"type": "integer"},
													"total_states":   map[string]string{"type": "integer"},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			"/geoip": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"geoip"},
					"summary":     "Lookup request IP",
					"description": "Get geolocation information for the request IP address",
					"parameters":  []map[string]interface{}{{"name": "ip", "in": "query", "required": true, "schema": map[string]string{"type": "string", "format": "ip"}}},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": schemaReference("GeoIPResponse")}},
						},
					},
				},
			},
			"/geoip.txt": map[string]interface{}{
				"get": map[string]interface{}{
					"tags":        []string{"geoip"},
					"summary":     "Lookup request IP (text)",
					"description": "Get geolocation information for the request IP as plain text",
					"responses": map[string]interface{}{
						"200": map[string]interface{}{
							"description": "Successful response",
							"content": map[string]interface{}{
								"text/plain": map[string]interface{}{
									"schema": map[string]string{"type": "string"},
								},
							},
						},
					},
				},
			},
		},
		"components": map[string]interface{}{
			"securitySchemes": map[string]interface{}{
				"BearerAuth": map[string]string{"type": "http", "scheme": "bearer"},
			},
			"schemas": map[string]interface{}{
				"DPOResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "data"},
					"properties": map[string]interface{}{
						"ok": map[string]interface{}{"type": "boolean", "enum": []bool{true}},
						"data": map[string]interface{}{
							"type":     "object",
							"required": []string{"name", "email", "privacy_url"},
							"properties": map[string]interface{}{
								"name":        map[string]string{"type": "string"},
								"email":       map[string]string{"type": "string"},
								"privacy_url": map[string]string{"type": "string", "format": "uri"},
							},
							"additionalProperties": false,
						},
					},
					"additionalProperties": false,
				},
				"AboutResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "data"},
					"properties": map[string]interface{}{
						"ok": map[string]interface{}{"type": "boolean", "enum": []bool{true}},
						"data": map[string]interface{}{
							"type":     "object",
							"required": []string{"title", "content", "format"},
							"properties": map[string]interface{}{
								"title":   map[string]string{"type": "string"},
								"content": map[string]string{"type": "string"},
								"format":  map[string]string{"type": "string"},
							},
							"additionalProperties": false,
						},
					},
					"additionalProperties": false,
				},
				"Zipcode": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"zip":        map[string]string{"type": "string", "pattern": "^[0-9]{5}$"},
						"zip_code":   map[string]string{"type": "integer", "description": "Legacy numeric ZIP field"},
						"state_full": map[string]string{"type": "string"},
						"timezone":   map[string]string{"type": "string"},
						"area_codes": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}},
						"city":       map[string]string{"type": "string", "description": "City name"},
						"state":      map[string]string{"type": "string", "description": "State abbreviation"},
						"county":     map[string]string{"type": "string", "description": "County name"},
						"latitude":   map[string]interface{}{"type": "number", "format": "float", "nullable": true},
						"longitude":  map[string]interface{}{"type": "number", "format": "float", "nullable": true},
					},
				},
				"ZipcodeResponse": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"ok": map[string]string{"type": "boolean"},
						"data": map[string]interface{}{
							"$ref": "#/components/schemas/Zipcode",
						},
					},
				},
				"SearchResponse": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"ok": map[string]string{"type": "boolean"},
						"data": map[string]interface{}{
							"type":  "array",
							"items": map[string]string{"$ref": "#/components/schemas/Zipcode"},
						},
						"pagination": map[string]interface{}{"$ref": "#/components/schemas/Pagination"},
					},
				},
				"Pagination": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"page":  map[string]string{"type": "integer"},
						"limit": map[string]string{"type": "integer"},
						"total": map[string]string{"type": "integer"},
						"pages": map[string]string{"type": "integer"},
					},
				},
				"ErrorResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "error", "message"},
					"properties": map[string]interface{}{
						"ok":      map[string]interface{}{"type": "boolean", "enum": []bool{false}},
						"error":   map[string]string{"type": "string"},
						"message": map[string]string{"type": "string"},
						"details": map[string]interface{}{"type": "object", "additionalProperties": true},
					},
					"additionalProperties": false,
				},
				"SuccessResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "data"},
					"properties": map[string]interface{}{
						"ok":   map[string]interface{}{"type": "boolean", "enum": []bool{true}},
						"data": map[string]interface{}{},
					},
					"additionalProperties": true,
				},
				"GeoIPLocation": map[string]interface{}{
					"type":     "object",
					"required": []string{"ip", "country", "country_code", "city", "region", "latitude", "longitude", "timezone"},
					"properties": map[string]interface{}{
						"ip":           map[string]string{"type": "string", "format": "ip"},
						"country":      map[string]string{"type": "string"},
						"country_code": map[string]string{"type": "string"},
						"city":         map[string]string{"type": "string"},
						"region":       map[string]string{"type": "string", "description": "Trimmed state1, or trimmed state2 when state1 is empty"},
						"latitude":     map[string]string{"type": "number", "format": "double"},
						"longitude":    map[string]string{"type": "number", "format": "double"},
						"timezone":     map[string]string{"type": "string"},
						"asn":          map[string]string{"type": "integer", "format": "int64"},
						"asn_org":      map[string]string{"type": "string"},
					},
					"additionalProperties": false,
				},
				"GeoIPResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "data"},
					"properties": map[string]interface{}{
						"ok":   map[string]interface{}{"type": "boolean", "enum": []bool{true}},
						"data": map[string]interface{}{"$ref": "#/components/schemas/GeoIPLocation"},
					},
					"additionalProperties": false,
				},
				"GeoIPBatchResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "data"},
					"properties": map[string]interface{}{
						"ok": map[string]interface{}{"type": "boolean", "enum": []bool{true}},
						"data": map[string]interface{}{
							"type":     "object",
							"required": []string{"count", "results"},
							"properties": map[string]interface{}{
								"count":   map[string]string{"type": "integer"},
								"results": map[string]interface{}{"type": "array", "items": map[string]interface{}{"$ref": "#/components/schemas/GeoIPLocation"}},
							},
							"additionalProperties": false,
						},
					},
					"additionalProperties": false,
				},
				"HomepageResponse": map[string]interface{}{
					"type":     "object",
					"required": []string{"ok", "data"},
					"properties": map[string]interface{}{
						"ok": map[string]interface{}{"type": "boolean", "enum": []bool{true}},
						"data": map[string]interface{}{
							"type":     "object",
							"required": []string{"title", "description", "badge", "lead_component", "actions", "stats", "sections"},
							"properties": map[string]interface{}{
								"title":          map[string]string{"type": "string"},
								"description":    map[string]string{"type": "string"},
								"badge":          map[string]interface{}{"allOf": []map[string]string{{"$ref": "#/components/schemas/HomepageBadge"}}, "nullable": true},
								"lead_component": map[string]interface{}{"type": "string", "nullable": true},
								"actions":        map[string]interface{}{"type": "array", "maxItems": 2, "items": map[string]interface{}{"$ref": "#/components/schemas/HomepageAction"}},
								"stats":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"$ref": "#/components/schemas/HomepageStat"}},
								"sections":       map[string]interface{}{"type": "array", "items": map[string]interface{}{"$ref": "#/components/schemas/HomepageSection"}},
							},
							"additionalProperties": false,
						},
					},
					"additionalProperties": false,
				},
				"HomepageAction": map[string]interface{}{
					"type":     "object",
					"required": []string{"id", "label", "url", "primary"},
					"properties": map[string]interface{}{
						"id":      map[string]string{"type": "string", "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"},
						"label":   map[string]string{"type": "string"},
						"url":     map[string]string{"type": "string", "format": "uri-reference"},
						"primary": map[string]interface{}{"type": "boolean"},
					},
					"additionalProperties": false,
				},
				"HomepageBadge": map[string]interface{}{
					"type":     "object",
					"required": []string{"label", "status"},
					"properties": map[string]interface{}{
						"label":  map[string]string{"type": "string"},
						"status": map[string]interface{}{"type": "string", "enum": []string{"ok", "info", "warning", "neutral"}},
					},
					"additionalProperties": false,
				},
				"HomepageCommand": map[string]interface{}{
					"type":     "object",
					"required": []string{"id", "lang", "command"},
					"properties": map[string]interface{}{
						"id":      map[string]string{"type": "string", "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"},
						"lang":    map[string]interface{}{"type": "string", "minLength": 1},
						"command": map[string]interface{}{"type": "string", "minLength": 1},
					},
					"additionalProperties": false,
				},
				"HomepageStat": map[string]interface{}{
					"type":     "object",
					"required": []string{"id", "label", "value"},
					"properties": map[string]interface{}{
						"id":    map[string]string{"type": "string", "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"},
						"label": map[string]string{"type": "string"},
						"value": map[string]string{"type": "string"},
					},
					"additionalProperties": false,
				},
				"HomepageSection": map[string]interface{}{
					"type":     "object",
					"required": []string{"id", "title", "description"},
					"oneOf":    []map[string][]string{{"required": []string{"items"}}, {"required": []string{"commands"}}, {"required": []string{"component"}}},
					"properties": map[string]interface{}{
						"id":          map[string]string{"type": "string", "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"},
						"title":       map[string]string{"type": "string"},
						"description": map[string]string{"type": "string"},
						"items":       map[string]interface{}{"type": "array", "items": map[string]interface{}{"$ref": "#/components/schemas/HomepageItem"}},
						"commands":    map[string]interface{}{"type": "array", "items": map[string]interface{}{"$ref": "#/components/schemas/HomepageCommand"}},
						"component":   map[string]string{"type": "string"},
					},
					"additionalProperties": false,
				},
				"HomepageItem": map[string]interface{}{
					"type":     "object",
					"required": []string{"id", "label", "url", "description"},
					"properties": map[string]interface{}{
						"id":          map[string]string{"type": "string", "pattern": "^[a-z0-9]+(?:-[a-z0-9]+)*$"},
						"label":       map[string]string{"type": "string"},
						"url":         map[string]interface{}{"type": "string", "format": "uri-reference", "nullable": true},
						"description": map[string]string{"type": "string"},
					},
					"additionalProperties": false,
				},
				"RawJSONObject": map[string]interface{}{
					"type": "object", "additionalProperties": true,
				},
				"JSONRPCResponse": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"jsonrpc": map[string]interface{}{"type": "string", "enum": []string{"2.0"}},
						"id":      map[string]interface{}{},
						"result":  map[string]interface{}{},
						"error":   map[string]interface{}{"type": "object", "additionalProperties": true},
					},
					"required": []string{"jsonrpc"},
				},
				"GraphQLResponse": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"data": map[string]interface{}{"type": "object", "nullable": true, "additionalProperties": true},
						"errors": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
							"message":    map[string]string{"type": "string"},
							"extensions": map[string]interface{}{"type": "object", "additionalProperties": true},
						}}},
					},
				},
				"OwnerToken": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id":           map[string]interface{}{"type": "string", "format": "uuid"},
						"name":         map[string]string{"type": "string"},
						"kind":         map[string]interface{}{"type": "string", "enum": []string{"primary", "linked"}},
						"scope":        map[string]interface{}{"type": "string", "enum": []string{"read", "read-write", "global"}},
						"token_masked": map[string]string{"type": "string"},
						"created_at":   map[string]interface{}{"type": "string", "format": "date-time"},
						"last_used_at": map[string]interface{}{"type": "string", "format": "date-time", "nullable": true},
						"expires_at":   map[string]interface{}{"type": "string", "format": "date-time", "nullable": true},
						"status":       map[string]interface{}{"type": "string", "enum": []string{"active", "expired", "revoked"}},
					},
					"required": []string{"id", "kind", "scope", "token_masked", "created_at", "status"},
				},
			},
		},
	}

	components := spec["components"].(map[string]interface{})
	schemas := components["schemas"].(map[string]interface{})
	for name, schema := range publicDataSchemas() {
		schemas[name] = schema
	}

	paths := spec["paths"].(map[string]interface{})
	if err := addRouterOperations(paths, routeDefinitions, r, buildURL); err != nil {
		return nil, err
	}
	pageParameters := []map[string]interface{}{
		{"name": "page", "in": "query", "description": "Page number (default 1)", "schema": map[string]interface{}{"type": "integer", "minimum": 1, "default": 1}},
		{"name": "limit", "in": "query", "description": "Records per page (default 250, maximum 250)", "schema": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 250, "default": 250}},
	}
	searchPath, _ := paths["/search"].(map[string]interface{})
	if searchPath != nil {
		if searchOperation, ok := searchPath["get"].(map[string]interface{}); ok {
			searchOperation["summary"] = "Search ZIP records for the browser search page"
			searchOperation["description"] = "Returns the same data envelope as the JSON representation of /search. A radius search accepts zip or lat/lng with radius; text search uses q."
			searchOperation["parameters"] = []map[string]interface{}{
				{"name": "q", "in": "query", "schema": map[string]string{"type": "string"}},
				{"name": "zip", "in": "query", "schema": map[string]interface{}{"type": "string", "pattern": "^[0-9]{5}$"}},
				{"name": "radius", "in": "query", "schema": map[string]interface{}{"type": "number", "exclusiveMinimum": 0}},
				{"name": "lat", "in": "query", "schema": map[string]interface{}{"type": "number", "minimum": -90, "maximum": 90}},
				{"name": "lng", "in": "query", "schema": map[string]interface{}{"type": "number", "minimum": -180, "maximum": 180}},
			}
		}
	}
	operation := func(summary string) map[string]interface{} {
		return map[string]interface{}{
			"get": map[string]interface{}{
				"summary":   summary,
				"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Successful response"}},
			},
		}
	}
	pathItem := func(path string) map[string]interface{} {
		item, ok := paths[path].(map[string]interface{})
		if !ok {
			item = make(map[string]interface{})
			paths[path] = item
		}
		return item
	}
	for path, summary := range map[string]string{
		"/zipcodes/stats.txt":             "Dataset statistics as text",
		"/zipcodes/random":                "Return a random ZIP record",
		"/zipcodes/random.txt":            "Return a random ZIP record as text",
		"/server/about":                   "Public about page content",
		"/server/help":                    "Public help content",
		"/server/healthz":                 "Server health information",
		"/server/healthz.txt":             "Server health information as text",
		"/server/privacy":                 "Privacy information",
		"/server/terms":                   "Terms of service",
		"/server/security":                "Security policy and reporting information",
		"/server/security/policy":         "Security policy details",
		"/server/security/thanks":         "Security report confirmation",
		"/server/dpo":                     "Data protection officer contact information",
		"/server/help/mcp":                "MCP connection instructions",
		"/server/preferences":             "Read visitor preferences",
		"/server/preferences/sync":        "Export visitor preferences",
		"/server/preferences/sync/import": "Import visitor preferences",
		"/server/preferences/tokens":      "List owner token metadata",
		"/geoip.txt":                      "GeoIP lookup as text",
	} {
		if _, exists := paths[path]; !exists {
			paths[path] = operation(summary)
		}
	}
	paths["/geoip/batch"] = map[string]interface{}{
		"post": map[string]interface{}{
			"summary": "Look up a batch of IP addresses",
			"responses": map[string]interface{}{"200": map[string]interface{}{
				"description": "GeoIP lookup results",
				"content":     map[string]interface{}{"application/json": map[string]interface{}{"schema": schemaReference("GeoIPBatchResponse")}},
			}},
		},
	}
	paths["/server/graphql"] = map[string]interface{}{
		"get":  graphQLOperation(http.MethodGet),
		"post": graphQLOperation(http.MethodPost),
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		item := pathItem("/api/graphql")
		operation := graphQLOperation(method)
		if existing, ok := item[strings.ToLower(method)].(map[string]interface{}); ok {
			if servers, hasServers := existing["servers"]; hasServers {
				operation["servers"] = servers
			}
		}
		item[strings.ToLower(method)] = operation
	}
	paths["/server/mcp"] = map[string]interface{}{
		"post": map[string]interface{}{"summary": "Call the authenticated MCP Streamable HTTP endpoint", "description": "JSON-RPC 2.0 tools endpoint; requires a Bearer owner or operator token and MCP protocol headers.", "security": []map[string][]string{{"BearerAuth": {}}}, "responses": map[string]interface{}{
			"200": map[string]interface{}{"description": "MCP JSON-RPC result"},
			"400": map[string]interface{}{"description": "MCP JSON-RPC protocol error, or canonical error when the request cannot be parsed"},
			"401": map[string]interface{}{"description": "Bearer token required"},
			"403": map[string]interface{}{"description": "MCP origin or tool scope is not allowed; pre-parse origin errors use the canonical body"},
			"404": map[string]interface{}{"description": "MCP method or tool not found"},
			"405": map[string]interface{}{"description": "MCP accepts POST only"},
			"406": map[string]interface{}{"description": "MCP client must accept JSON and text/event-stream"},
			"500": map[string]interface{}{"description": "MCP internal error"},
		}},
	}
	paths["/cli/binaries/{filename}"] = map[string]interface{}{
		"get": map[string]interface{}{
			"summary":     "Download a verified CLI release binary",
			"description": "Streams an operator-provisioned CLI binary. Public by default; requires Bearer authentication when server.cli.binary_download.require_auth is enabled.",
			"parameters":  []map[string]interface{}{{"name": "filename", "in": "path", "required": true, "schema": map[string]string{"type": "string"}}},
			"responses": map[string]interface{}{
				"200": map[string]interface{}{"description": "Verified CLI binary", "content": map[string]interface{}{"application/octet-stream": map[string]interface{}{"schema": map[string]string{"type": "string", "format": "binary"}}}},
				"401": map[string]interface{}{"description": "Bearer token required when downloads require authentication"},
				"404": map[string]interface{}{"description": "CLI binary not found or its checksum does not match"},
			},
		},
	}
	pathItem("/server/auth/check")["get"] = map[string]interface{}{
		"summary":     "Validate a Bearer owner or operator token",
		"description": "Returns the token kind without echoing the token or changing token state.",
		"security":    []map[string][]string{{"BearerAuth": {}}},
		"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Token is valid"}, "401": map[string]interface{}{"description": "Token is missing, invalid, or expired"}},
	}
	pathItem("/server/reports/{name}")["post"] = map[string]interface{}{
		"summary":     "Receive a browser security report",
		"description": "Public, rate-limited intake for browser CSP, NEL, default, deprecation, intervention, crash, and error reports. Report contents are never returned.",
		"parameters":  []map[string]interface{}{{"name": "name", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string", "enum": []string{"csp", "nel", "default", "deprecation", "intervention", "crash", "error"}}}},
		"requestBody": map[string]interface{}{"required": true, "content": map[string]interface{}{
			"application/csp-report":   map[string]interface{}{"schema": map[string]interface{}{"type": "object"}},
			"application/json":         map[string]interface{}{"schema": map[string]interface{}{"type": "object", "description": "Error report body; accepted only for the error route."}},
			"application/reports+json": map[string]interface{}{"schema": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}}},
		}},
		"responses": map[string]interface{}{
			"204": map[string]interface{}{"description": "Report accepted; response has no body"},
			"404": map[string]interface{}{"description": "Unsupported report name"},
			"415": map[string]interface{}{"description": "Unsupported report media type"},
			"429": map[string]interface{}{"description": "Rate limit exceeded"},
			"503": map[string]interface{}{"description": "Request rate limiter unavailable"},
		},
	}
	pathItem("/server/preferences")["post"] = map[string]interface{}{
		"summary": "Save visitor preferences",
		"requestBody": map[string]interface{}{"content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
			"type": "object", "properties": map[string]interface{}{
				"theme": map[string]interface{}{"type": "string", "enum": []string{"dark", "light", "auto"}},
				"lang":  map[string]interface{}{"type": "string"},
			},
		}}}},
		"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Preferences saved"}},
	}
	pathItem("/server/preferences/tokens/primary")["post"] = map[string]interface{}{"summary": "Issue a primary owner token", "responses": map[string]interface{}{"201": map[string]interface{}{"description": "Primary token created"}, "409": map[string]interface{}{"description": "Owner token already present"}}}
	pathItem("/server/preferences/tokens/primary/reveal")["post"] = map[string]interface{}{"summary": "Reveal primary owner token", "responses": map[string]interface{}{"200": map[string]interface{}{"description": "Primary token revealed"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}}}
	pathItem("/server/preferences/tokens/primary/rotate")["post"] = map[string]interface{}{"summary": "Rotate primary owner token", "responses": map[string]interface{}{"200": map[string]interface{}{"description": "Primary token rotated"}, "400": map[string]interface{}{"description": "Confirmation is missing or invalid"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}}}
	pathItem("/server/preferences/tokens/primary")["delete"] = map[string]interface{}{"summary": "Revoke primary owner token", "responses": map[string]interface{}{"200": map[string]interface{}{"description": "Owner and its tokens deleted"}, "400": map[string]interface{}{"description": "Confirmation is missing or invalid"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}}}
	pathItem("/server/preferences/tokens")["post"] = map[string]interface{}{
		"summary":     "Create a linked owner token",
		"description": "Creates a linked token with read or read-write scope. Scope defaults to read-write; global is not accepted.",
		"requestBody": map[string]interface{}{"required": true, "content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"name":       map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 64},
				"scope":      map[string]interface{}{"type": "string", "enum": []string{"read", "read-write"}, "default": "read-write"},
				"expires":    map[string]interface{}{"type": "string", "enum": []string{"never", "7d", "30d", "90d", "1y"}, "default": "never"},
				"expires_on": map[string]interface{}{"type": "string", "format": "date"},
			},
			"required":             []string{"name"},
			"additionalProperties": false,
		}}}},
		"responses": map[string]interface{}{
			"201": map[string]interface{}{"description": "Linked token created; token metadata includes scope and the response includes linked_token once"},
			"400": map[string]interface{}{"description": "Invalid name, scope, expiry, or conflicting expiry fields"},
			"401": map[string]interface{}{"description": "Bearer owner token required"},
			"403": map[string]interface{}{"description": "Primary owner token required"},
			"409": map[string]interface{}{"description": "Name already used or linked token limit reached"},
		},
	}
	tokenListOperation := pathItem("/server/preferences/tokens")["get"].(map[string]interface{})
	tokenListOperation["responses"] = map[string]interface{}{
		"200": map[string]interface{}{
			"description": "Masked owner token metadata, including global primary scope and each linked token scope",
			"content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ok": map[string]string{"type": "boolean"},
					"data": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
						"primary":    map[string]interface{}{"$ref": "#/components/schemas/OwnerToken"},
						"linked":     map[string]interface{}{"type": "array", "items": map[string]interface{}{"$ref": "#/components/schemas/OwnerToken"}},
						"max_linked": map[string]string{"type": "integer"},
					}},
				},
			}}},
		},
		"401": map[string]interface{}{"description": "Bearer token required"},
		"403": map[string]interface{}{"description": "Primary token required"},
	}
	createTokenOperation := pathItem("/server/preferences/tokens")["post"].(map[string]interface{})
	createTokenOperation["responses"].(map[string]interface{})["201"] = map[string]interface{}{
		"description": "Linked token metadata and the raw linked_token value, returned only on creation",
		"content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"ok": map[string]string{"type": "boolean"},
				"data": map[string]interface{}{"allOf": []map[string]interface{}{
					{"$ref": "#/components/schemas/OwnerToken"},
					{"type": "object", "properties": map[string]interface{}{"linked_token": map[string]string{"type": "string"}}, "required": []string{"linked_token"}},
				}},
			},
		}}},
	}
	pathItem("/server/preferences/tokens/{id}/reveal")["post"] = map[string]interface{}{"summary": "Reveal a linked token", "responses": map[string]interface{}{"200": map[string]interface{}{"description": "Linked token revealed"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}, "404": map[string]interface{}{"description": "Linked token not found"}}}
	pathItem("/server/preferences/tokens/{id}/rotate")["post"] = map[string]interface{}{"summary": "Rotate a linked token", "responses": map[string]interface{}{"200": map[string]interface{}{"description": "Linked token rotated"}, "400": map[string]interface{}{"description": "Confirmation is missing or invalid"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}, "404": map[string]interface{}{"description": "Linked token not found"}}}
	pathItem("/server/preferences/tokens/{id}")["patch"] = map[string]interface{}{
		"summary":     "Update a linked token",
		"description": "Rename a linked token or change its expiry. Scope cannot be changed after creation.",
		"requestBody": map[string]interface{}{"required": true, "content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"name":       map[string]interface{}{"type": "string", "minLength": 1, "maxLength": 64},
				"expires":    map[string]interface{}{"type": "string", "enum": []string{"never", "7d", "30d", "90d", "1y"}},
				"expires_on": map[string]interface{}{"type": "string", "format": "date"},
			},
			"additionalProperties": false,
		}}}},
		"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Linked token updated; metadata includes its scope"}, "400": map[string]interface{}{"description": "Invalid update fields"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}, "404": map[string]interface{}{"description": "Linked token not found"}, "409": map[string]interface{}{"description": "Token name conflict"}},
	}
	pathItem("/server/preferences/tokens/{id}")["delete"] = map[string]interface{}{"summary": "Revoke a linked token", "responses": map[string]interface{}{"200": map[string]interface{}{"description": "Linked token revoked"}, "401": map[string]interface{}{"description": "Bearer token required"}, "403": map[string]interface{}{"description": "Primary token required"}, "404": map[string]interface{}{"description": "Linked token not found"}}}
	for _, path := range []string{"/server/preferences/tokens/{id}/reveal", "/server/preferences/tokens/{id}/rotate", "/server/preferences/tokens/{id}"} {
		pathItem := paths[path].(map[string]interface{})
		for _, value := range pathItem {
			operation, ok := value.(map[string]interface{})
			if !ok {
				continue
			}
			operation["parameters"] = []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string", "format": "uuid", "pattern": "^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$"}}}
		}
	}
	pathItem("/geoip/batch")["post"].(map[string]interface{})["requestBody"] = map[string]interface{}{"content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"ips": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}}}, "required": []string{"ips"}}}}}
	for _, path := range []string{"/zipcodes/search", "/zipcodes/nearby", "/zipcodes/city/{city}", "/zipcodes/state/{state}"} {
		pathItem, ok := paths[path].(map[string]interface{})
		if !ok {
			continue
		}
		operation, ok := pathItem["get"].(map[string]interface{})
		if !ok {
			continue
		}
		parameters, _ := operation["parameters"].([]map[string]interface{})
		operation["parameters"] = append(parameters, pageParameters...)
	}
	for path, itemValue := range paths {
		item, ok := itemValue.(map[string]interface{})
		if !ok {
			continue
		}
		for method, operationValue := range item {
			operation, ok := operationValue.(map[string]interface{})
			if !ok {
				continue
			}
			operation["operationId"] = APIOperationID(method, path)
			if routerOperationRequiresBearer(method, path) {
				operation["security"] = []map[string][]string{{"BearerAuth": {}}}
			}
		}
	}
	for path, itemValue := range paths {
		item, ok := itemValue.(map[string]interface{})
		if !ok {
			continue
		}
		for method, operationValue := range item {
			operation, ok := operationValue.(map[string]interface{})
			if !ok {
				continue
			}
			internalMetrics := strings.Contains(path, "metrics")
			servers, _ := operation["servers"].([]map[string]string)
			for _, server := range servers {
				parsed, err := url.Parse(server["url"])
				if err == nil && strings.Contains(parsed.Path, "metrics") {
					internalMetrics = true
				}
			}
			if internalMetrics {
				delete(item, method)
			}
		}
		if len(item) == 0 {
			delete(paths, path)
		}
	}
	ensureMCPResponses(paths)
	ensureHealthResponses(paths)
	completeResponseSchemas(paths, routeDefinitions, r, buildURL)

	return spec, nil
}

// ServedOpenAPISpec derives the request-specific document from the embedded build-time superset.
func ServedOpenAPISpec(r *http.Request, apiBasePath string, buildURL func(*http.Request, string) string, tor bool, cfg *config.ServerConfig) (map[string]interface{}, error) {
	contents, err := EmbeddedSpec()
	if err != nil {
		return nil, fmt.Errorf("read embedded OpenAPI document: %w", err)
	}
	var specification map[string]interface{}
	if err := json.Unmarshal(contents, &specification); err != nil {
		return nil, fmt.Errorf("decode embedded OpenAPI document: %w", err)
	}
	servers, ok := specification["servers"].([]interface{})
	if !ok || len(servers) == 0 {
		return nil, fmt.Errorf("embedded OpenAPI document has no server")
	}
	server, ok := servers[0].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("embedded OpenAPI server entry is invalid")
	}
	serverURL := buildURL(r, apiBasePath)
	parsedServerURL, parseErr := url.Parse(serverURL)
	if parseErr != nil || !parsedServerURL.IsAbs() || parsedServerURL.Host == "" {
		delete(specification, "servers")
	} else {
		server["url"] = serverURL
		server["description"] = "API " + strings.TrimPrefix(apiBasePath, "/api/")
	}
	if tor {
		if info, ok := specification["info"].(map[string]interface{}); ok {
			if contact, ok := info["contact"].(map[string]interface{}); ok {
				delete(contact, "url")
			}
		}
	}
	FilterMountedOpenAPIRoutes(specification, cfg)
	return specification, nil
}
