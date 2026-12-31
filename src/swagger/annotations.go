package swagger

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/route"
)

// addRouterOperations derives the OpenAPI operation set from the registered
// API routes. Detailed operations above remain authoritative for request and
// response shapes; this fills in route registrations that would otherwise drift
// out of the published API contract.
func addRouterOperations(paths map[string]interface{}, definitions []route.Definition, request *http.Request, buildURL func(*http.Request, string) string) error {
	for _, definition := range definitions {
		method := strings.ToLower(definition.Method)
		if !isOpenAPIMethod(method) || definition.Internal || definition.Auth == "operator" || definition.Auth == "service" {
			continue
		}
		path, serverURL, ok := openAPIPathForRoute(definition.Path, request, buildURL)
		if !ok {
			continue
		}
		item, ok := paths[path].(map[string]interface{})
		if !ok {
			item = make(map[string]interface{})
			paths[path] = item
		}
		operation, exists := item[method].(map[string]interface{})
		if !exists {
			operation = routerOperation(method, path)
			item[method] = operation
		}
		if definition.OperationID != "" {
			operation["operationId"] = definition.OperationID
		}
		if definition.Summary != "" {
			operation["summary"] = definition.Summary
		}
		parameters := make([]map[string]interface{}, 0)
		for _, segment := range strings.Split(path, "/") {
			if len(segment) < 3 || !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
				continue
			}
			name := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
			schema, exists := definition.PathParams[name]
			if !exists {
				continue
			}
			parameters = append(parameters, map[string]interface{}{"name": name, "in": "path", "required": true, "schema": schema})
		}
		if len(parameters) > 0 {
			mergePathParameters(operation, parameters)
		}
		if definition.Auth == "token" || definition.Auth == "owner" {
			operation["security"] = []map[string][]string{{"BearerAuth": {}}}
		}
		if serverURL != "" {
			operation["servers"] = []map[string]string{{"url": serverURL}}
		}
	}
	return nil
}

func completeResponseSchemas(paths map[string]interface{}, definitions []route.Definition, request *http.Request, buildURL func(*http.Request, string) string) {
	for _, definition := range definitions {
		method := strings.ToLower(definition.Method)
		path, _, ok := openAPIPathForRoute(definition.Path, request, buildURL)
		if !ok || definition.Internal || definition.Auth == "operator" || definition.Auth == "service" {
			continue
		}
		item, ok := paths[path].(map[string]interface{})
		if !ok {
			continue
		}
		operation, ok := item[method].(map[string]interface{})
		if !ok {
			continue
		}
		responses, ok := operation["responses"].(map[string]interface{})
		if !ok {
			continue
		}
		for code, rawResponse := range responses {
			status, err := strconv.Atoi(code)
			if err != nil || status == http.StatusNoContent || status == http.StatusNotModified || (strings.Contains(path, "/server/reports/") && status == http.StatusTooManyRequests) {
				continue
			}
			response, ok := responseMap(rawResponse)
			if !ok {
				continue
			}
			_, hasContent := response["content"]
			explicitSuccessResponse := status >= http.StatusOK && status < http.StatusMultipleChoices && definition.Response != nil
			if hasContent && !explicitSuccessResponse {
				continue
			}
			mediaType, schema := defaultResponseRepresentation(path, status, definition)
			response["content"] = map[string]interface{}{mediaType: map[string]interface{}{"schema": schema}}
			responses[code] = response
		}
	}
	completeTextRouteSchemas(paths)
}

func completeTextRouteSchemas(paths map[string]interface{}) {
	for path, rawItem := range paths {
		if !strings.HasSuffix(path, ".txt") {
			continue
		}
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			continue
		}
		for method, rawOperation := range item {
			if !isOpenAPIMethod(method) {
				continue
			}
			operation, ok := rawOperation.(map[string]interface{})
			if !ok {
				continue
			}
			responses, ok := operation["responses"].(map[string]interface{})
			if !ok {
				continue
			}
			for code, rawResponse := range responses {
				status, err := strconv.Atoi(code)
				if err != nil || status == http.StatusNoContent || status == http.StatusNotModified {
					continue
				}
				response, ok := responseMap(rawResponse)
				if !ok {
					continue
				}
				response["content"] = map[string]interface{}{"text/plain": map[string]interface{}{"schema": map[string]interface{}{"type": "string"}}}
				responses[code] = response
			}
		}
	}
}

func ensureMCPResponses(paths map[string]interface{}) {
	responses := map[string]string{
		"200": "MCP JSON-RPC result",
		"400": "MCP JSON-RPC protocol error, or canonical error when the request cannot be parsed",
		"401": "Bearer token required",
		"403": "MCP origin or tool scope is not allowed; pre-parse origin errors use the canonical body",
		"404": "MCP method or tool not found",
		"405": "MCP accepts POST only",
		"406": "MCP client must accept JSON and text/event-stream",
		"500": "MCP internal error",
	}
	for path, rawItem := range paths {
		if path != "/server/mcp" && path != "/api/mcp" && path != "/mcp" {
			continue
		}
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			continue
		}
		operation, ok := item["post"].(map[string]interface{})
		if !ok {
			continue
		}
		current, _ := operation["responses"].(map[string]interface{})
		if current == nil {
			current = make(map[string]interface{})
			operation["responses"] = current
		}
		for status, description := range responses {
			response, ok := responseMap(current[status])
			if !ok {
				response = map[string]interface{}{"description": description}
				current[status] = response
				continue
			}
			if _, exists := response["description"]; !exists {
				response["description"] = description
			}
			current[status] = response
		}
	}
}

func ensureHealthResponses(paths map[string]interface{}) {
	for _, path := range []string{"/server/healthz", "/server/healthz.txt", "/api/healthz"} {
		item, ok := paths[path].(map[string]interface{})
		if !ok {
			continue
		}
		operation, ok := item["get"].(map[string]interface{})
		if !ok {
			continue
		}
		responses, _ := operation["responses"].(map[string]interface{})
		if responses == nil {
			responses = make(map[string]interface{})
			operation["responses"] = responses
		}
		if _, exists := responses["503"]; !exists {
			responses["503"] = map[string]interface{}{"description": "Health status is unhealthy, in maintenance, or shutting down"}
		}
	}
}

func responseMap(value interface{}) (map[string]interface{}, bool) {
	switch response := value.(type) {
	case map[string]interface{}:
		return response, true
	case map[string]string:
		converted := make(map[string]interface{}, len(response))
		for key, entry := range response {
			converted[key] = entry
		}
		return converted, true
	default:
		return nil, false
	}
}

func defaultResponseRepresentation(path string, status int, definition route.Definition) (string, map[string]interface{}) {
	if strings.HasSuffix(path, ".txt") {
		return "text/plain", map[string]interface{}{"type": "string"}
	}
	if isHealthEndpoint(path) && status == http.StatusServiceUnavailable {
		return "application/json", schemaReference("HealthData")
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		if strings.Contains(path, "/mcp") {
			if status == http.StatusBadRequest || status == http.StatusForbidden {
				return "application/json", map[string]interface{}{"oneOf": []map[string]interface{}{schemaReference("JSONRPCResponse"), schemaReference("ErrorResponse")}}
			}
			if status == http.StatusMethodNotAllowed {
				return "application/json", schemaReference("ErrorResponse")
			}
			return "application/json", schemaReference("JSONRPCResponse")
		}
		return "application/json", schemaReference("ErrorResponse")
	}
	if definition.Binary != "" {
		return definition.Binary, map[string]interface{}{"type": "string", "format": "binary"}
	}
	if responseName, ok := definition.Response.(string); ok && responseName != "" {
		return "application/json", schemaReference(responseName)
	}
	if strings.Contains(path, "/server/graphql") {
		return "application/graphql-response+json", schemaReference("GraphQLResponse")
	}
	if strings.Contains(path, "/mcp") {
		return "application/json", schemaReference("JSONRPCResponse")
	}
	if isHealthEndpoint(path) || strings.HasSuffix(path, "/swagger") || path == "/api/swagger" {
		return "application/json", schemaReference("RawJSONObject")
	}
	return "application/json", schemaReference("SuccessResponse")
}

func isHealthEndpoint(path string) bool {
	return strings.HasSuffix(path, "/healthz") || path == "/healthz"
}

func schemaReference(name string) map[string]interface{} {
	return map[string]interface{}{"$ref": "#/components/schemas/" + name}
}

func mergePathParameters(operation map[string]interface{}, generated []map[string]interface{}) {
	existing, ok := operation["parameters"].([]map[string]interface{})
	if !ok {
		if raw, isSlice := operation["parameters"].([]interface{}); isSlice {
			existing = make([]map[string]interface{}, 0, len(raw))
			for _, value := range raw {
				if parameter, valid := value.(map[string]interface{}); valid {
					existing = append(existing, parameter)
				}
			}
		}
	}
	for _, generatedParameter := range generated {
		name, _ := generatedParameter["name"].(string)
		matched := false
		for _, current := range existing {
			currentName, _ := current["name"].(string)
			currentLocation, _ := current["in"].(string)
			generatedLocation, _ := generatedParameter["in"].(string)
			if currentName != name || currentLocation != generatedLocation {
				continue
			}
			mergeSchemaDetails(current, generatedParameter)
			matched = true
			break
		}
		if !matched {
			existing = append(existing, generatedParameter)
		}
	}
	if len(existing) > 0 {
		operation["parameters"] = existing
	}
}

func mergeSchemaDetails(current, generated map[string]interface{}) {
	currentSchema, currentOK := schemaDetails(current["schema"])
	generatedSchema, generatedOK := schemaDetails(generated["schema"])
	if !generatedOK {
		return
	}
	if !currentOK {
		current["schema"] = generatedSchema
		return
	}
	current["schema"] = currentSchema
	for key, value := range generatedSchema {
		if _, exists := currentSchema[key]; !exists {
			currentSchema[key] = value
		}
	}
}

func schemaDetails(value interface{}) (map[string]interface{}, bool) {
	switch schema := value.(type) {
	case map[string]interface{}:
		return schema, true
	case map[string]string:
		converted := make(map[string]interface{}, len(schema))
		for key, entry := range schema {
			converted[key] = entry
		}
		return converted, true
	default:
		return nil, false
	}
}

func isOpenAPIMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

func openAPIPathForRoute(route string, request *http.Request, buildURL func(*http.Request, string) string) (string, string, bool) {
	// /healthz is a page-class alias of /server/healthz. It is deliberately
	// absent from OpenAPI even when enabled, per the API route contract.
	if route == "/healthz" {
		return "", "", false
	}
	const versionedPrefix = "/api/{api_version}"
	if route == versionedPrefix {
		return "/", "", true
	}
	if strings.HasPrefix(route, versionedPrefix+"/") {
		return strings.TrimPrefix(route, versionedPrefix), "", true
	}
	if strings.HasPrefix(route, "/api/") || route == "/mcp" {
		return route, buildURL(request, "/"), true
	}
	return "", "", false
}

func routerOperation(method, path string) map[string]interface{} {
	operation := map[string]interface{}{
		"operationId": APIOperationID(method, path),
		"summary":     routerOperationSummary(method, path),
		"responses": map[string]interface{}{
			"200": map[string]interface{}{"description": "Successful response"},
			"400": map[string]interface{}{"description": "Invalid request"},
			"404": map[string]interface{}{"description": "Resource not found"},
		},
	}
	parameters := make([]map[string]interface{}, 0)
	for _, segment := range strings.Split(path, "/") {
		if len(segment) < 3 || !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
		if name == "apiVersion" {
			continue
		}
		parameters = append(parameters, map[string]interface{}{
			"name": name, "in": "path", "required": true,
			"schema": map[string]interface{}{"type": "string"},
		})
	}
	if len(parameters) > 0 {
		operation["parameters"] = parameters
	}
	if method == "post" || method == "put" || method == "patch" {
		operation["requestBody"] = map[string]interface{}{
			"required": false,
			"content": map[string]interface{}{
				"application/json": map[string]interface{}{"schema": map[string]interface{}{"type": "object", "additionalProperties": true}},
			},
		}
	}
	if routerOperationRequiresBearer(method, path) {
		operation["security"] = []map[string][]string{{"BearerAuth": {}}}
	}
	return operation
}

func routerOperationSummary(method, path string) string {
	segments := strings.FieldsFunc(strings.Trim(path, "/"), func(r rune) bool { return r == '/' || r == '{' || r == '}' })
	if len(segments) == 0 {
		return "Get the API index"
	}
	for index := range segments {
		segments[index] = strings.ReplaceAll(segments[index], "-", " ")
	}
	return strings.ToUpper(method[:1]) + method[1:] + " " + strings.Join(segments, " ")
}

func routerOperationRequiresBearer(method, path string) bool {
	if path == "/api/mcp" || path == "/mcp" || strings.Contains(path, "/server/mcp") {
		return true
	}
	if !strings.Contains(path, "/server/preferences/tokens") {
		return false
	}
	return method != "post" || !strings.HasSuffix(path, "/server/preferences/tokens/primary")
}

func FilterMountedOpenAPIRoutes(spec map[string]interface{}, _ *config.ServerConfig) {
	paths, ok := spec["paths"].(map[string]interface{})
	if !ok {
		return
	}
	item, ok := paths["/healthz"].(map[string]interface{})
	if !ok {
		return
	}
	delete(item, "get")
	if len(item) == 0 {
		delete(paths, "/healthz")
	}
}

// APIOperationID returns a stable OpenAPI operation ID for a route.
func APIOperationID(method, path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	textRepresentation := strings.HasSuffix(path, ".txt")
	words := make([]string, 0, len(parts)+2)
	words = append(words, strings.ToLower(method))
	if path == "/" {
		words = append(words, "api", "root")
	}
	for _, part := range parts {
		part = strings.TrimSuffix(part, ".txt")
		part = strings.TrimSuffix(part, ".json")
		part = strings.Trim(part, "{}")
		part = strings.ReplaceAll(part, "-", " ")
		part = strings.ReplaceAll(part, ".", " ")
		if part != "" {
			words = append(words, strings.Fields(part)...)
		}
	}
	if textRepresentation {
		words = append(words, "text")
	}
	for index := 1; index < len(words); index++ {
		if words[index] == "" {
			continue
		}
		words[index] = strings.ToUpper(words[index][:1]) + words[index][1:]
	}
	return strings.Join(words, "")
}
