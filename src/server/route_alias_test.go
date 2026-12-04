package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/apimgr/zipcodes/src/config"
)

func TestUnversionedAliasesPreserveCanonicalResponse(t *testing.T) {
	server, _ := newTestServer(t, func(cfg *config.ServerConfig) {
		cfg.Server.Metrics.Auth.AllowUnauthenticated = true
		cfg.Server.Metrics.Root.Enabled = true
		cfg.Server.Healthz.Root.Enabled = true
	})
	_, token, _, err := server.issueOwner()
	if err != nil {
		t.Fatal(err)
	}
	const mcpList = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	const graphqlQuery = `{"query":"{ zipcodesStats { totalZipcodes } }"}`
	metricsSample := regexp.MustCompile(`(?m)^([a-zA-Z_:][a-zA-Z0-9_:]*(?:\{[^}\n]*\})?)[ \t]+[-+]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][-+]?[0-9]+)?(?:[ \t]+[0-9]+)?$`)
	normalizeMetrics := func(body []byte) []byte {
		lines := bytes.Split(body, []byte("\n"))
		filtered := lines[:0]
		for _, line := range lines {
			if bytes.HasPrefix(line, []byte("# HELP zipcodes_http_")) || bytes.HasPrefix(line, []byte("# TYPE zipcodes_http_")) || bytes.HasPrefix(line, []byte("zipcodes_http_")) {
				continue
			}
			filtered = append(filtered, line)
		}
		return metricsSample.ReplaceAll(bytes.Join(filtered, []byte("\n")), []byte("$1 <sample>"))
	}
	for _, tc := range []struct {
		name, canonical, alias, method, accept, body, token string
		normalize                                           func([]byte) []byte
	}{
		{name: "swagger", canonical: "/api/v1/server/swagger", alias: "/api/swagger", method: http.MethodGet, accept: "application/json"},
		{name: "graphql", canonical: "/api/v1/server/graphql", alias: "/api/graphql", method: http.MethodPost, accept: "application/json", body: graphqlQuery},
		{name: "graphql GET alias", canonical: "/api/v1/server/graphql?query=%7B%20stats%20%7B%20totalZipcodes%20%7D%20%7D", alias: "/api/graphql?query=%7B%20stats%20%7B%20totalZipcodes%20%7D%20%7D", method: http.MethodGet, accept: "application/graphql-response+json"},
		{name: "health", canonical: "/api/v1/server/healthz", alias: "/api/healthz", method: http.MethodGet, accept: "application/json", normalize: normalizeHealthAliasBody},
		{name: "frontend health root alias", canonical: "/server/healthz", alias: "/healthz", method: http.MethodGet, accept: "application/json", normalize: normalizeHealthAliasBody},
		{name: "mcp api alias", canonical: "/api/v1/server/mcp", alias: "/api/mcp", method: http.MethodPost, accept: "application/json", body: mcpList, token: token},
		{name: "mcp root alias", canonical: "/api/v1/server/mcp", alias: "/mcp", method: http.MethodPost, accept: "application/json", body: mcpList, token: token},
		{name: "metrics api alias", canonical: "/api/v1/server/metrics/prometheus", alias: "/api/metrics/prometheus", method: http.MethodGet, accept: "text/plain", normalize: normalizeMetrics},
		{name: "metrics server alias", canonical: "/api/v1/server/metrics/prometheus", alias: "/server/metrics/prometheus", method: http.MethodGet, accept: "text/plain", normalize: normalizeMetrics},
		{name: "metrics root alias", canonical: "/api/v1/server/metrics/prometheus", alias: "/metrics/prometheus", method: http.MethodGet, accept: "text/plain", normalize: normalizeMetrics},
		{name: "metrics api default alias", canonical: "/api/v1/server/metrics", alias: "/api/metrics", method: http.MethodGet, accept: "text/plain", normalize: normalizeMetrics},
		{name: "metrics server default alias", canonical: "/api/v1/server/metrics", alias: "/server/metrics", method: http.MethodGet, accept: "text/plain", normalize: normalizeMetrics},
		{name: "metrics root default alias", canonical: "/api/v1/server/metrics", alias: "/metrics", method: http.MethodGet, accept: "text/plain", normalize: normalizeMetrics},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := func(path string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
				req.Header.Set("Accept", tc.accept)
				if tc.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				if tc.name == "mcp api alias" || tc.name == "mcp root alias" {
					req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
					req.Header.Set("Mcp-Method", "tools/list")
				}
				if tc.token != "" {
					req.Header.Set("Authorization", "Bearer "+tc.token)
				}
				req.Header.Set("X-Request-ID", "550e8400-e29b-41d4-a716-446655440000")
				response := httptest.NewRecorder()
				server.Router().ServeHTTP(response, req)
				return response
			}
			canonical := request(tc.canonical)
			alias := request(tc.alias)
			if alias.Code != canonical.Code {
				t.Fatalf("alias status %d differs from canonical %d", alias.Code, canonical.Code)
			}
			for _, header := range []string{"Content-Type", "Cache-Control", "Vary", "WWW-Authenticate"} {
				if got, want := alias.Header().Get(header), canonical.Header().Get(header); got != want {
					t.Errorf("alias %s header %q differs from canonical %q", header, got, want)
				}
			}
			canonicalBody, aliasBody := canonical.Body.Bytes(), alias.Body.Bytes()
			if tc.normalize != nil {
				canonicalBody, aliasBody = tc.normalize(canonicalBody), tc.normalize(aliasBody)
			}
			if !bytes.Equal(aliasBody, canonicalBody) {
				t.Fatalf("alias body differs from canonical body\nalias: %s\ncanonical: %s", aliasBody, canonicalBody)
			}
		})
	}

	for _, alias := range []string{"/api/mcp", "/mcp"} {
		canonical := httptest.NewRecorder()
		aliasResponse := httptest.NewRecorder()
		canonicalRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/mcp", strings.NewReader(mcpList))
		aliasRequest := httptest.NewRequest(http.MethodPost, alias, strings.NewReader(mcpList))
		for _, request := range []*http.Request{canonicalRequest, aliasRequest} {
			request.Header.Set("Accept", "application/json")
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
			request.Header.Set("Mcp-Method", "tools/list")
			request.Header.Set("X-Request-ID", "550e8400-e29b-41d4-a716-446655440000")
		}
		server.Router().ServeHTTP(canonical, canonicalRequest)
		server.Router().ServeHTTP(aliasResponse, aliasRequest)
		if aliasResponse.Code != canonical.Code || aliasResponse.Code != http.StatusUnauthorized || aliasResponse.Header().Get("WWW-Authenticate") != canonical.Header().Get("WWW-Authenticate") || !bytes.Equal(aliasResponse.Body.Bytes(), canonical.Body.Bytes()) {
			t.Errorf("unauthorized MCP alias %s diverges from canonical: status=%d/%d challenge=%q/%q bodies equal=%v", alias, aliasResponse.Code, canonical.Code, aliasResponse.Header().Get("WWW-Authenticate"), canonical.Header().Get("WWW-Authenticate"), bytes.Equal(aliasResponse.Body.Bytes(), canonical.Body.Bytes()))
		}
	}
}

func normalizeHealthAliasBody(body []byte) []byte {
	var payload map[string]any
	if json.Unmarshal(body, &payload) != nil {
		return body
	}
	delete(payload, "timestamp")
	delete(payload, "stats")
	normalized, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return normalized
}
