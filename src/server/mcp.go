package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/swagger"
	"github.com/go-chi/chi/v5"
)

const mcpProtocolVersion = "2026-07-28"

type mcpAuditRequestKey struct{}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	route       string
	method      string
	pathArgs    []string
	queryArgs   []string
}

func (s *Server) mcpTools(r *http.Request, scope string) []mcpTool {
	specResponse := httptest.NewRecorder()
	s.handleOpenAPISpec(specResponse, r)
	var spec struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if json.Unmarshal(specResponse.Body.Bytes(), &spec) != nil {
		return nil
	}
	methods := map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true}
	var tools []mcpTool
	for path, pathItem := range spec.Paths {
		if path == "/server/mcp" || path == "/server/preferences" || strings.HasPrefix(path, "/server/preferences/") {
			continue
		}
		for method, operation := range pathItem {
			if !methods[method] {
				continue
			}
			if scope == "read" && !strings.EqualFold(method, http.MethodGet) {
				continue
			}
			routeContext := chi.NewRouteContext()
			if !s.router.Match(routeContext, strings.ToUpper(method), s.apiBasePath()+path) {
				continue
			}
			name, _ := operation["operationId"].(string)
			if name == "" {
				name = swagger.APIOperationID(method, path)
			}
			description, _ := operation["description"].(string)
			if description == "" {
				description, _ = operation["summary"].(string)
			}
			properties := map[string]any{}
			var required []string
			var pathArgs, queryArgs []string
			if parameters, ok := operation["parameters"].([]any); ok {
				for _, raw := range parameters {
					parameter, _ := raw.(map[string]any)
					key, _ := parameter["name"].(string)
					location, _ := parameter["in"].(string)
					if key == "" || (location != "path" && location != "query") {
						continue
					}
					schema, ok := parameter["schema"].(map[string]any)
					if !ok {
						schema = map[string]any{"type": "string"}
					}
					properties[key] = schema
					if parameter["required"] == true {
						required = append(required, key)
					}
					if location == "path" {
						pathArgs = append(pathArgs, key)
					} else {
						queryArgs = append(queryArgs, key)
					}
				}
			}
			if body, ok := operation["requestBody"].(map[string]any); ok {
				if content, ok := body["content"].(map[string]any); ok {
					if jsonContent, ok := content["application/json"].(map[string]any); ok {
						if schema, ok := jsonContent["schema"].(map[string]any); ok {
							if bodyProps, ok := schema["properties"].(map[string]any); ok {
								for key, value := range bodyProps {
									properties[key] = value
								}
							}
							if bodyRequired, ok := schema["required"].([]any); ok {
								for _, key := range bodyRequired {
									if name, ok := key.(string); ok {
										required = append(required, name)
									}
								}
							}
						}
					}
				}
			}
			annotations := map[string]any{}
			switch strings.ToUpper(method) {
			case http.MethodGet:
				annotations["readOnlyHint"] = true
			case http.MethodDelete:
				annotations["destructiveHint"] = true
				annotations["idempotentHint"] = true
			case http.MethodPut:
				annotations["idempotentHint"] = true
			case http.MethodPost, http.MethodPatch:
				annotations["readOnlyHint"] = false
			}
			tools = append(tools, mcpTool{Name: name, Description: description, InputSchema: objectSchema(required, properties), Annotations: annotations, route: s.apiBasePath() + path, method: strings.ToUpper(method), pathArgs: pathArgs, queryArgs: queryArgs})
		}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

func objectSchema(required []string, properties map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.writeMCPEnvelopeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "errors.method_not_allowed")
		return
	}
	if !s.mcpOriginAllowed(r) {
		s.writeMCPEnvelopeError(w, r, http.StatusForbidden, "FORBIDDEN", "errors.unauthorized")
		return
	}
	credential, err := s.resolveOwnerCredential(r, false)
	if err != nil {
		var limitErr *authenticationRateLimitError
		if errors.As(err, &limitErr) {
			if limitErr.unavailable {
				s.writeMCPError(w, http.StatusServiceUnavailable, nil, -32000, i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil))
				return
			}
			seconds := int(limitErr.retryAfter.Seconds()) + 1
			w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
			s.writeMCPError(w, http.StatusTooManyRequests, nil, -32000, i18n.T(i18n.FromContext(r.Context()), "errors.rate_limited", map[string]any{"seconds": seconds}))
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		s.writeMCPError(w, http.StatusUnauthorized, nil, -32002, "Invalid credentials")
		return
	}
	var request struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  struct {
			Name      string         `json:"name"`
			URI       string         `json:"uri"`
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		} `json:"params"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if decoder.Decode(&request) != nil || request.JSONRPC != "2.0" {
		respondJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "BAD_REQUEST", "message": i18n.T(i18n.FromContext(r.Context()), "errors.invalid_request", nil), "details": map[string]any{}})
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		respondJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "BAD_REQUEST", "message": i18n.T(i18n.FromContext(r.Context()), "errors.invalid_request", nil), "details": map[string]any{}})
		return
	}
	version, _ := request.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	protocolHeader := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	if request.Method == "initialize" || (protocolHeader != "" && protocolHeader != mcpProtocolVersion) {
		requested := protocolHeader
		s.writeMCPProtocolError(w, r, request.ID, requested)
		return
	}
	methodHeader := strings.TrimSpace(r.Header.Get("Mcp-Method"))
	if protocolHeader == "" || protocolHeader != version || methodHeader == "" || methodHeader != request.Method {
		s.writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "MCP method header does not match the request")
		return
	}
	if !acceptsMCPResponse(r.Header.Get("Accept")) {
		s.writeMCPError(w, http.StatusNotAcceptable, request.ID, -32600, "Accept must allow application/json and text/event-stream")
		return
	}
	if request.Method == "tools/call" || request.Method == "resources/read" || request.Method == "prompts/get" {
		name, nameErr := decodeMCPName(r.Header.Get("Mcp-Name"))
		expected := request.Params.Name
		if request.Method == "resources/read" {
			expected = request.Params.URI
		}
		if nameErr != nil || name == "" || name != expected {
			s.writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "MCP name header does not match the request")
			return
		}
	}
	if request.Method != "tools/list" && request.Method != "tools/call" {
		s.writeMCPError(w, http.StatusNotFound, request.ID, -32601, "Method not found")
		return
	}
	if request.Method == "tools/list" {
		tools := s.mcpTools(r, credentialScope(credential))
		for i := range tools {
			tools[i].route = ""
			tools[i].method = ""
			tools[i].pathArgs = nil
			tools[i].queryArgs = nil
		}
		s.writeMCPResult(w, request.ID, map[string]any{"tools": tools})
		return
	}
	for _, tool := range s.mcpTools(r, "read-write") {
		if tool.Name != request.Params.Name {
			continue
		}
		if !mcpScopeAllows(credential, tool.method) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
			s.writeMCPError(w, http.StatusForbidden, request.ID, -32003, "Insufficient token scope")
			return
		}
		if err := validateMCPArguments(request.Params.Arguments, tool.InputSchema); err != nil {
			s.writeMCPError(w, http.StatusBadRequest, request.ID, -32602, "Invalid tool arguments")
			return
		}
		s.dispatchMCPTool(w, r, request.ID, credential, tool, request.Params.Arguments)
		return
	}
	s.writeMCPError(w, http.StatusNotFound, request.ID, -32602, "Tool not found")
}

func (s *Server) writeMCPEnvelopeError(w http.ResponseWriter, r *http.Request, status int, code, messageKey string) {
	respondJSON(w, status, map[string]any{
		"ok":      false,
		"error":   code,
		"message": i18n.T(i18n.FromContext(r.Context()), messageKey, nil),
		"details": map[string]any{},
	})
}

func credentialScope(credential *ownerCredential) string {
	if credential == nil || credential.Admin || credential.Primary || credential.Token == nil {
		return "global"
	}
	return credential.Token.Scope
}

func mcpScopeAllows(credential *ownerCredential, method string) bool {
	scope := credentialScope(credential)
	return scope != "read" || method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func acceptsMCPResponse(header string) bool {
	acceptsJSON := false
	for _, entry := range strings.Split(header, ",") {
		parts := strings.Split(entry, ";")
		mediaType := strings.TrimSpace(parts[0])
		quality := 1.0
		for _, parameter := range parts[1:] {
			name, value, ok := strings.Cut(strings.TrimSpace(parameter), "=")
			if ok && strings.EqualFold(name, "q") {
				if _, err := fmt.Sscanf(value, "%f", &quality); err != nil {
					quality = 0
				}
			}
		}
		if quality <= 0 {
			continue
		}
		acceptsJSON = acceptsJSON || mediaType == "application/json" || mediaType == "*/*"
	}
	return acceptsJSON
}

func (s *Server) mcpOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	scheme := "http"
	if requestIsHTTPS(r) {
		scheme = "https"
	}
	requestOrigin := scheme + "://" + r.Host
	if sameOrigin(origin, requestOrigin) {
		return true
	}
	configuredOrigins := []string{strings.TrimSpace(s.configSnapshot().Server.FQDN)}
	if corsOrigins, disabled := s.resolvedCORSOrigins(r); !disabled {
		for _, configured := range corsOrigins {
			if configured != "*" {
				configuredOrigins = append(configuredOrigins, configured)
			}
		}
	}
	for _, configured := range configuredOrigins {
		if configured == "" || configured == "*" {
			continue
		}
		if !strings.Contains(configured, "://") {
			configured = scheme + "://" + strings.TrimPrefix(configured, "//")
		}
		if sameOrigin(origin, configured) {
			return true
		}
	}
	return false
}

func sameOrigin(left, right string) bool {
	leftURL, leftErr := url.Parse(strings.TrimSpace(left))
	rightURL, rightErr := url.Parse(strings.TrimRight(strings.TrimSpace(right), "/"))
	return leftErr == nil && rightErr == nil && leftURL.Scheme != "" && leftURL.Host != "" && leftURL.Path == "" && leftURL.RawQuery == "" && leftURL.Fragment == "" && rightURL.Path == "" && rightURL.RawQuery == "" && rightURL.Fragment == "" && strings.EqualFold(leftURL.Scheme, rightURL.Scheme) && strings.EqualFold(leftURL.Host, rightURL.Host)
}

func decodeMCPName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "=?") {
		const prefix, suffix = "=?base64?", "?="
		if !strings.HasPrefix(value, prefix) || !strings.HasSuffix(value, suffix) {
			return "", fmt.Errorf("invalid MCP name encoding")
		}
		encoded := strings.TrimSuffix(strings.TrimPrefix(value, prefix), suffix)
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !utf8.Valid(decoded) {
			return "", fmt.Errorf("invalid MCP name encoding")
		}
		return string(decoded), nil
	}
	if !isASCII(value) {
		return "", fmt.Errorf("MCP name must be ASCII or encoded")
	}
	return value, nil
}

func isASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return false
		}
	}
	return true
}

func validateMCPArguments(arguments map[string]any, schema map[string]any) error {
	if arguments == nil {
		arguments = map[string]any{}
	}
	properties, _ := schema["properties"].(map[string]any)
	for key := range arguments {
		if _, ok := properties[key]; !ok {
			return fmt.Errorf("unknown argument")
		}
	}
	switch required := schema["required"].(type) {
	case []string:
		for _, key := range required {
			if _, ok := arguments[key]; !ok {
				return fmt.Errorf("missing argument")
			}
		}
	case []any:
		for _, raw := range required {
			key, ok := raw.(string)
			if !ok {
				continue
			}
			if _, ok := arguments[key]; !ok {
				return fmt.Errorf("missing argument")
			}
		}
	}
	for key, value := range arguments {
		property, _ := properties[key].(map[string]any)
		if property == nil {
			continue
		}
		if expected, ok := property["type"].(string); ok && !mcpValueHasType(value, expected) {
			return fmt.Errorf("invalid argument type")
		}
	}
	return nil
}

func mcpValueHasType(value any, expected string) bool {
	switch expected {
	case "string":
		_, ok := value.(string)
		return ok
	case "number", "integer":
		number, ok := value.(float64)
		return ok && (expected != "integer" || number == float64(int64(number)))
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	default:
		return true
	}
}

func (s *Server) dispatchMCPTool(w http.ResponseWriter, source *http.Request, id json.RawMessage, credential *ownerCredential, tool mcpTool, arguments map[string]any) {
	path := tool.route
	for _, key := range tool.pathArgs {
		value, _ := arguments[key].(string)
		path = strings.ReplaceAll(path, "{"+key+"}", url.PathEscape(value))
	}
	query := url.Values{}
	consumed := map[string]bool{}
	for _, key := range tool.queryArgs {
		if value, ok := arguments[key]; ok {
			query.Set(key, fmt.Sprint(value))
			consumed[key] = true
		}
	}
	for _, key := range tool.pathArgs {
		consumed[key] = true
	}
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	request := source.Clone(source.Context())
	requestContext := context.WithValue(source.Context(), mcpAuditRequestKey{}, true)
	request = request.WithContext(context.WithValue(requestContext, chi.RouteCtxKey, chi.NewRouteContext()))
	request.Method = tool.method
	request.URL, _ = url.Parse(path)
	request.RequestURI = path
	request.Header = source.Header.Clone()
	request.Header.Del("Mcp-Name")
	request.Header.Del("Mcp-Method")
	request.Header.Del("MCP-Protocol-Version")
	if tool.method != http.MethodGet && tool.method != http.MethodDelete {
		body := make(map[string]any)
		for key, value := range arguments {
			if !consumed[key] {
				body[key] = value
			}
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			s.writeMCPError(w, http.StatusBadRequest, id, -32602, "Invalid tool arguments")
			return
		}
		request.Body = io.NopCloser(bytes.NewReader(encoded))
		request.ContentLength = int64(len(encoded))
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptestMCPRecorder()
	s.router.ServeHTTP(response, request)
	if err := s.db.RecordAuditEventFromSourceWithUserAgent("api", "mcp.tool_call", "mcp", requestIP(source.RemoteAddr), source.UserAgent(), "tool", tool.Name, map[string]any{"owner_id": credential.OwnerID}, response.status < 400); err != nil {
		log.Printf("could not record MCP tool audit event")
	}
	var body any
	if json.Unmarshal(response.body.Bytes(), &body) != nil {
		body = map[string]any{"message": i18n.T(i18n.FromContext(source.Context()), "errors.service_unavailable", nil)}
	}
	result := map[string]any{"content": []map[string]string{{"type": "text", "text": response.body.String()}}, "isError": response.status >= 400}
	if response.status >= 400 {
		result["structuredContent"] = body
	}
	s.writeMCPResult(w, id, result)
	_ = credential
}

type mcpRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func httptestMCPRecorder() *mcpRecorder    { return &mcpRecorder{header: make(http.Header)} }
func (r *mcpRecorder) Header() http.Header { return r.header }
func (r *mcpRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *mcpRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(body)
}

func (s *Server) writeMCPResult(w http.ResponseWriter, id json.RawMessage, result any) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil {
		s.writeMCPError(w, http.StatusInternalServerError, id, -32603, "Internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(append(body, '\n'))
}

func (s *Server) writeMCPError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (s *Server) writeMCPProtocolError(w http.ResponseWriter, r *http.Request, id json.RawMessage, requested string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32022, "message": i18n.T(i18n.FromContext(r.Context()), "errors.invalid_request", nil), "data": map[string]any{"supported": []string{mcpProtocolVersion}, "requested": requested}}})
}
