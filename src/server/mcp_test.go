package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/config"
)

func TestAuditRequestSourcePreservesMCPToolOrigin(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", nil)
	request = request.WithContext(context.WithValue(request.Context(), mcpAuditRequestKey{}, true))
	if source := auditRequestSource(request); source != "mcp" {
		t.Fatalf("audit source = %q, want mcp", source)
	}
}

func TestMCPRequiresBearerToken(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	request.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	request.Header.Set("Mcp-Method", "tools/list")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" || !strings.Contains(response.Body.String(), `"error"`) {
		t.Fatalf("unauthenticated MCP response = %d %s", response.Code, response.Body.String())
	}
}

func TestMCPPreParseRejectionsUseCanonicalErrorEnvelope(t *testing.T) {
	instance, _ := newTestServer(t)
	for _, test := range []struct {
		name   string
		method string
		origin string
		status int
	}{
		{name: "method", method: http.MethodGet, status: http.StatusMethodNotAllowed},
		{name: "origin", method: http.MethodPost, origin: "https://attacker.example", status: http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/api/v1/server/mcp", strings.NewReader("not-json-rpc"))
			if test.origin != "" {
				request.Header.Set("Origin", test.origin)
			}
			response := httptest.NewRecorder()
			instance.handleMCP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.status, response.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode canonical error: %v", err)
			}
			for _, field := range []string{"ok", "error", "message"} {
				if _, exists := body[field]; !exists {
					t.Errorf("canonical error omitted %q: %#v", field, body)
				}
			}
			if _, exists := body["details"]; exists {
				t.Errorf("canonical error included empty details: %#v", body)
			}
			if body["ok"] != false || body["jsonrpc"] != nil {
				t.Errorf("pre-parse error shape = %#v", body)
			}
		})
	}
}

func TestMCPMethodErrorsStayJSONAcrossEveryAlias(t *testing.T) {
	instance, _ := newTestServer(t)
	for _, path := range []string{"/api/v1/server/mcp", "/api/mcp", "/mcp"} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			response := httptest.NewRecorder()
			instance.Router().ServeHTTP(response, request)
			if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodPost {
				t.Fatalf("method response = %d Allow=%q: %s", response.Code, response.Header().Get("Allow"), response.Body.String())
			}
			if !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") || strings.Contains(response.Body.String(), "jsonrpc") {
				t.Fatalf("unparsed MCP method rejection is not a canonical JSON error: %s %s", response.Header().Get("Content-Type"), response.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode method error: %v", err)
			}
			if body["ok"] != false || body["error"] != "METHOD_NOT_ALLOWED" {
				t.Errorf("method error envelope = %#v", body)
			}
		})
	}
}

func TestMCPUsesConfiguredAPIVersionForRegistrationAndDispatch(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) { cfg.Server.APIVersion = "v2" })
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	listBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	listResponse := mcpRequest(server, "/api/v2/server/mcp", token, "tools/list", "", listBody)
	if listResponse.Code != http.StatusOK || !strings.Contains(listResponse.Body.String(), "getZipcodesCode") {
		t.Fatalf("v2 tools/list response = %d %s", listResponse.Code, listResponse.Body.String())
	}
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},"name":"getZipcodesCode","arguments":{"code":"90210"}}}`
	callResponse := mcpRequest(server, "/api/v2/server/mcp", token, "tools/call", "getZipcodesCode", callBody)
	if callResponse.Code != http.StatusOK || !strings.Contains(callResponse.Body.String(), "Beverly Hills") {
		t.Fatalf("v2 tools/call response = %d %s", callResponse.Code, callResponse.Body.String())
	}
}

func TestMCPListsToolsAndDispatchesAPIHandler(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	listBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	listResponse := mcpRequest(server, "/api/v1/server/mcp", token, "tools/list", "", listBody)
	if listResponse.Code != http.StatusOK || !strings.Contains(listResponse.Body.String(), "getZipcodesCode") {
		t.Fatalf("tools/list response = %d %s", listResponse.Code, listResponse.Body.String())
	}
	for _, forbidden := range []string{"postServerPreferencesTokensPrimary", "getServerPreferencesSyncImport", "getServerPreferencesSync", "postServerMcp", "apiAutodiscover"} {
		if strings.Contains(listResponse.Body.String(), forbidden) {
			t.Fatalf("tools/list exposed forbidden operation %q", forbidden)
		}
	}
	for _, required := range []string{"getServerAbout", "getServerAuthCheck", "getServerPrivacy", "getServerTerms", "getZipcodesCode"} {
		if !strings.Contains(listResponse.Body.String(), `"name":"`+required+`"`) {
			t.Fatalf("tools/list omitted versioned API operation %q", required)
		}
	}
	if !strings.Contains(listResponse.Body.String(), `"readOnlyHint":true`) {
		t.Fatalf("tools/list lacks method annotations: %s", listResponse.Body.String())
	}

	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},"name":"getZipcodesCode","arguments":{"code":"90210"}}}`
	callResponse := mcpRequest(server, "/mcp", token, "tools/call", "getZipcodesCode", callBody)
	if callResponse.Code != http.StatusOK || !strings.Contains(callResponse.Body.String(), "Beverly Hills") {
		t.Fatalf("tools/call response = %d %s", callResponse.Code, callResponse.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(callResponse.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["jsonrpc"] != "2.0" || result["id"] != float64(2) {
		t.Fatalf("MCP result envelope = %#v", result)
	}
}

func TestMCPLimitsLinkedReadScopeToReadTools(t *testing.T) {
	server, _ := newTestServer(t)
	_, primary, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	createRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{"name":"read-only","scope":"read"}`))
	createRequest.Header.Set("Authorization", "Bearer "+primary)
	createRequest.Header.Set("Content-Type", "application/json")
	createResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(createResponse, createRequest)
	var created struct {
		Data struct {
			LinkedToken string `json:"linked_token"`
			Scope       string `json:"scope"`
		} `json:"data"`
	}
	if createResponse.Code != http.StatusCreated || json.Unmarshal(createResponse.Body.Bytes(), &created) != nil || created.Data.LinkedToken == "" || created.Data.Scope != "read" {
		t.Fatalf("read token creation response = %d %s", createResponse.Code, createResponse.Body.String())
	}
	token, err := server.db.APITokenByHash(tokenHash(created.Data.LinkedToken))
	if err != nil || token.Scope != "read" {
		t.Fatalf("stored linked scope = %q, err=%v", token.Scope, err)
	}

	listBody := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	listResponse := mcpRequest(server, "/api/v1/server/mcp", created.Data.LinkedToken, "tools/list", "", listBody)
	if listResponse.Code != http.StatusOK || !strings.Contains(listResponse.Body.String(), `"getZipcodesCode"`) || strings.Contains(listResponse.Body.String(), `"postServerContact"`) {
		t.Fatalf("read-scope tools/list response = %d %s", listResponse.Code, listResponse.Body.String())
	}

	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"},"name":"postServerContact","arguments":{}}}`
	callResponse := mcpRequest(server, "/api/v1/server/mcp", created.Data.LinkedToken, "tools/call", "postServerContact", callBody)
	if callResponse.Code != http.StatusForbidden || callResponse.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope"` {
		t.Fatalf("read-scope write call response = %d %q %s", callResponse.Code, callResponse.Header().Get("WWW-Authenticate"), callResponse.Body.String())
	}

	defaultRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{"name":"default-scope"}`))
	defaultRequest.Header.Set("Authorization", "Bearer "+primary)
	defaultRequest.Header.Set("Content-Type", "application/json")
	defaultResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(defaultResponse, defaultRequest)
	var defaultCreated struct {
		Data struct {
			Scope     string `json:"scope"`
			CreatedAt string `json:"created_at"`
		} `json:"data"`
	}
	if defaultResponse.Code != http.StatusCreated || json.Unmarshal(defaultResponse.Body.Bytes(), &defaultCreated) != nil || defaultCreated.Data.Scope != "read-write" || defaultCreated.Data.CreatedAt == "" || strings.HasPrefix(defaultCreated.Data.CreatedAt, "0001-") {
		t.Fatalf("default linked scope response = %d %s", defaultResponse.Code, defaultResponse.Body.String())
	}
	expiryDate := time.Now().UTC().AddDate(0, 0, 2).Format("2006-01-02")
	expiryRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{"name":"date-expiry","expires_on":"`+expiryDate+`"}`))
	expiryRequest.Header.Set("Authorization", "Bearer "+primary)
	expiryRequest.Header.Set("Content-Type", "application/json")
	expiryResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(expiryResponse, expiryRequest)
	if expiryResponse.Code != http.StatusCreated || !strings.Contains(expiryResponse.Body.String(), `"expires_at"`) {
		t.Fatalf("expires_on linked token response = %d %s", expiryResponse.Code, expiryResponse.Body.String())
	}

	badExpiryRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{"name":"bad-expiry","expires":"`+expiryDate+`"}`))
	badExpiryRequest.Header.Set("Authorization", "Bearer "+primary)
	badExpiryRequest.Header.Set("Content-Type", "application/json")
	badExpiryResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(badExpiryResponse, badExpiryRequest)
	if badExpiryResponse.Code != http.StatusBadRequest {
		t.Fatalf("date in expires field status = %d, want 400: %s", badExpiryResponse.Code, badExpiryResponse.Body.String())
	}

	globalRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences/tokens", strings.NewReader(`{"name":"invalid-global","scope":"global"}`))
	globalRequest.Header.Set("Authorization", "Bearer "+primary)
	globalRequest.Header.Set("Content-Type", "application/json")
	globalResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(globalResponse, globalRequest)
	if globalResponse.Code != http.StatusBadRequest {
		t.Fatalf("global linked scope status = %d, want 400: %s", globalResponse.Code, globalResponse.Body.String())
	}
}

func TestMCPNameSentinelDecoding(t *testing.T) {
	name := "recherche-éclair"
	encoded := "=?base64?cmVjaGVyY2hlLcOpY2xhaXI=?="
	decoded, err := decodeMCPName(encoded)
	if err != nil || decoded != name {
		t.Fatalf("decodeMCPName(%q) = %q, %v", encoded, decoded, err)
	}
	if _, err := decodeMCPName("=?utf-8?B?cmVjaGVyY2hl?="); err == nil {
		t.Fatal("accepted a non-MCP encoded-word header")
	}
}

func TestMCPUsesJSONForNonStreamingTools(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		accept     string
		wantStatus int
		wantJSON   bool
	}{
		{name: "JSON only", accept: "application/json", wantStatus: http.StatusOK, wantJSON: true},
		{name: "JSON and SSE", accept: "text/event-stream, application/json", wantStatus: http.StatusOK, wantJSON: true},
		{name: "SSE only without a streaming tool", accept: "text/event-stream", wantStatus: http.StatusNotAcceptable},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`))
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
			request.Header.Set("Mcp-Method", "tools/list")
			request.Header.Set("Accept", test.accept)
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("MCP response status = %d, want %d: %s", response.Code, test.wantStatus, response.Body.String())
			}
			if test.wantJSON && (!strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") || !strings.Contains(response.Body.String(), `"tools"`)) {
				t.Fatalf("non-streaming MCP response = %d %q %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
		})
	}
}

func TestOpenAPIOperationIDsArePresentAndUnique(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	var document struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for path, pathItem := range document.Paths {
		for method, operation := range pathItem {
			id, ok := operation["operationId"].(string)
			if !ok {
				continue
			}
			if previous, exists := ids[id]; exists {
				t.Fatalf("OpenAPI operationId %q is shared by %s and %s %s", id, previous, method, path)
			}
			ids[id] = method + " " + path
		}
	}
	for path := range document.Paths {
		if strings.HasSuffix(path, ".txt") {
			operation, ok := document.Paths[path][strings.ToLower(http.MethodGet)]
			if !ok {
				t.Errorf("text route %q is missing its GET operation", path)
				continue
			}
			responses, ok := operation["responses"].(map[string]any)
			if !ok {
				t.Errorf("text route %q is missing responses", path)
				continue
			}
			response, ok := responses["200"].(map[string]any)
			if !ok {
				t.Errorf("text route %q is missing its 200 response", path)
				continue
			}
			content, ok := response["content"].(map[string]any)
			if !ok {
				t.Errorf("text route %q is missing content", path)
				continue
			}
			if _, ok := content["text/plain"]; !ok {
				t.Errorf("text route %q is missing text/plain content", path)
			}
		}
	}
}

func TestMCPRejectsUnsupportedProtocol(t *testing.T) {
	server, _ := newTestServer(t)
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"old"}}}`))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("MCP-Protocol-Version", "old")
	request.Header.Set("Mcp-Method", "tools/list")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "2026-07-28") {
		t.Fatalf("unsupported protocol response = %d %s", response.Code, response.Body.String())
	}
}

func mcpRequest(server *Server, path, token, method, name, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	request.Header.Set("Mcp-Method", method)
	request.Header.Set("Accept", "application/json, text/event-stream")
	if name != "" {
		request.Header.Set("Mcp-Name", name)
	}
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	return response
}
