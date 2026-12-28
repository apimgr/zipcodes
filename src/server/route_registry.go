package server

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/apimgr/zipcodes/src/api"
	"github.com/apimgr/zipcodes/src/geoip"
	"github.com/apimgr/zipcodes/src/routes"
	"github.com/apimgr/zipcodes/src/swagger"
)

var apiPathParameter = regexp.MustCompile(`\{([^{}]+)\}`)

func (s *Server) registerVersionedAPIRoutes() {
	for _, route := range []routes.Definition{
		{Method: http.MethodGet, Path: "/api/{api_version}/homepage", Handler: http.HandlerFunc(s.handleHomepage), Response: "HomepageResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/search", Handler: http.HandlerFunc(s.handleSearchAPI), Response: "SearchPageResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}", Handler: http.HandlerFunc(s.handleAPIRoot), Response: "APIRootResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/cli/binaries/{filename}", Handler: http.HandlerFunc(s.handleCLIBinary), Binary: "application/octet-stream"},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/mcp", Handler: http.HandlerFunc(s.handleMCP)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/swagger", Handler: http.HandlerFunc(s.handleOpenAPISpec)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/graphql", Handler: http.HandlerFunc(s.handleGraphQL)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/graphql", Handler: http.HandlerFunc(s.handleGraphQL)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/auth/check", Handler: http.HandlerFunc(s.handleAuthCheck)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/reports/{name}", Handler: http.HandlerFunc(s.handleBrowserReport)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/preferences/tokens", Handler: http.HandlerFunc(s.handleListTokensAPI)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/security", Handler: http.HandlerFunc(s.handleSecurityOverview), Response: "SecurityResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/contact", Handler: http.HandlerFunc(s.handleContact)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/contact", Handler: http.HandlerFunc(s.handleContact)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/security/policy", Handler: http.HandlerFunc(s.handleSecurityPolicy), Response: "SecurityPolicyResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/security/thanks", Handler: http.HandlerFunc(s.handleSecurityThanks), Response: "SecurityThanksResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/dpo", Handler: http.HandlerFunc(s.handleDPO), Response: "DPOResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/help/mcp", Handler: http.HandlerFunc(s.handleMCPHelp), Response: "MCPHelpResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/preferences", Handler: http.HandlerFunc(s.handlePreferencesAPI)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences", Handler: http.HandlerFunc(s.handlePreferenceSaveAPI)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/preferences/sync", Handler: http.HandlerFunc(s.handlePreferenceSyncAPI)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/preferences/sync/import", Handler: http.HandlerFunc(s.handlePreferenceImport)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences/tokens/primary", Handler: http.HandlerFunc(s.handleIssuePrimaryTokenAPI)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences/tokens/primary/reveal", Handler: http.HandlerFunc(s.handleRevealPrimaryTokenAPI)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences/tokens/primary/rotate", Handler: http.HandlerFunc(s.handleRotatePrimaryTokenAPI)},
		{Method: http.MethodDelete, Path: "/api/{api_version}/server/preferences/tokens/primary", Handler: http.HandlerFunc(s.handleRevokePrimaryTokenAPI)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences/tokens", Handler: http.HandlerFunc(s.handleCreateLinkedTokenAPI)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences/tokens/{id}/reveal", Handler: http.HandlerFunc(s.handleLinkedTokenActionAPI)},
		{Method: http.MethodPost, Path: "/api/{api_version}/server/preferences/tokens/{id}/rotate", Handler: http.HandlerFunc(s.handleLinkedTokenActionAPI)},
		{Method: http.MethodPatch, Path: "/api/{api_version}/server/preferences/tokens/{id}", Handler: http.HandlerFunc(s.handleLinkedTokenActionAPI)},
		{Method: http.MethodDelete, Path: "/api/{api_version}/server/preferences/tokens/{id}", Handler: http.HandlerFunc(s.handleLinkedTokenActionAPI)},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/about", Handler: http.HandlerFunc(s.handleAbout), Response: "AboutResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/help", Handler: http.HandlerFunc(s.handleHelp), Response: "HelpResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/healthz", Handler: http.HandlerFunc(s.handleHealth), Response: "HealthData"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/healthz.txt", Handler: http.HandlerFunc(s.handleHealth), Summary: "Get server health as plain text"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/privacy", Handler: http.HandlerFunc(s.handlePrivacy), Response: "PrivacyResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/server/terms", Handler: http.HandlerFunc(s.handleTerms), Response: "TermsResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes.json", Handler: api.RawJSONHandler},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/search", Handler: api.SearchHandler},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/autocomplete", Handler: api.AutoCompleteHandler, Response: "AutocompleteResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/nearby", Handler: api.NearbyHandler, Response: "NearbyResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/stats", Handler: api.StatsHandler, Response: "StatsResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/{code}", Handler: api.GetByZipCodeHandler, Primary: "zip", Response: "ZipcodeResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/city/{city}", Handler: api.GetByCityHandler},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/state/{state}", Handler: api.GetByStateHandler},
		{Method: http.MethodGet, Path: "/api/{api_version}/zipcodes/random", Handler: api.RandomHandler, Primary: "zip", Response: "ZipcodeResponse"},
		{Method: http.MethodGet, Path: "/api/{api_version}/me", Handler: geoip.MeHandler},
		{Method: http.MethodGet, Path: "/api/{api_version}/geoip", Handler: geoip.LookupHandler},
		{Method: http.MethodPost, Path: "/api/{api_version}/geoip/batch", Handler: geoip.BatchLookupHandler},
	} {
		s.registerAPIRoute(route)
	}
	for _, route := range []routes.Definition{
		{Method: http.MethodGet, Path: "/api/autodiscover", Handler: http.HandlerFunc(s.handleAutoDiscover), Response: "AutoDiscoverResponse"},
		{Method: http.MethodGet, Path: "/cli/binaries/{binary}", Handler: http.HandlerFunc(s.handleCLIBinary), Binary: "application/octet-stream"},
		{Method: http.MethodPost, Path: "/mcp", Auth: "token", Handler: http.HandlerFunc(apiCacheMiddleware(http.HandlerFunc(s.handleMCP), false).ServeHTTP)},
		{Method: http.MethodPost, Path: "/api/mcp", Auth: "token", Handler: http.HandlerFunc(s.handleMCP)},
		{Method: http.MethodGet, Path: "/api/swagger", Handler: http.HandlerFunc(s.handleOpenAPISpec)},
		{Method: http.MethodGet, Path: "/api/graphql", Handler: http.HandlerFunc(s.handleGraphQL)},
		{Method: http.MethodPost, Path: "/api/graphql", Handler: http.HandlerFunc(s.handleGraphQL)},
		{Method: http.MethodGet, Path: "/api/healthz", Handler: http.HandlerFunc(s.handleHealth), Response: "HealthData"},
	} {
		s.registerAPIRoute(route)
	}
	for _, route := range []routes.Definition{
		{Method: http.MethodGet, Path: "/server/tor/status", Handler: http.HandlerFunc(s.handleTorStatus), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/validate", Handler: http.HandlerFunc(s.handleTorValidate), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/restart", Handler: http.HandlerFunc(s.handleTorRestart), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/regenerate", Handler: http.HandlerFunc(s.handleTorRegenerate), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/vanity/start", Handler: http.HandlerFunc(s.handleTorVanityStart), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/vanity/stop", Handler: http.HandlerFunc(s.handleTorVanityStop), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/vanity/apply", Handler: http.HandlerFunc(s.handleTorVanityApply), Internal: true, Listed: false},
		{Method: http.MethodPost, Path: "/server/tor/import-keys", Handler: http.HandlerFunc(s.handleTorImportKeys), Internal: true, Listed: false},
	} {
		s.registerAPIRoute(route)
	}
	s.registerVersionedMetricsRoutes()
}

func (s *Server) registerAPIRoute(definition routes.Definition) {
	if strings.HasPrefix(definition.Path, "/api/{api_version}") {
		definition.Handler = http.HandlerFunc(s.configuredAPIVersionMiddleware(definition.Handler).ServeHTTP)
	}
	if strings.HasPrefix(definition.Path, "/api/") {
		definition.Handler = http.HandlerFunc(apiCacheMiddleware(definition.Handler, definition.Method == http.MethodGet && publicCacheableAPIPath(definition.Path)).ServeHTTP)
	}
	operationPath := definition.Path
	if strings.HasPrefix(operationPath, "/api/{api_version}") {
		operationPath = strings.TrimPrefix(operationPath, "/api/{api_version}")
		if operationPath == "" {
			operationPath = "/"
		}
	}
	definition.OperationID = swagger.APIOperationID(definition.Method, operationPath)
	definition.Summary = routeSummary(definition.Method, operationPath)
	if definition.Auth == "" {
		definition.Auth = routeAuth(definition.Path)
	}
	if !definition.Listed && !definition.Internal && definition.Auth != "operator" && definition.Auth != "service" {
		definition.Listed = true
	}
	definition.PathParams = make(map[string]any)
	for _, match := range apiPathParameter.FindAllStringSubmatch(definition.Path, -1) {
		pathSchema := map[string]any{"type": "string"}
		if match[1] == "code" && strings.Contains(definition.Path, "/zipcodes/{code}") {
			pathSchema["pattern"] = "^[0-9]{5}$"
			pathSchema["minLength"] = 5
			pathSchema["maxLength"] = 5
		}
		definition.PathParams[match[1]] = pathSchema
	}
	if definition.Message == "" {
		definition.Message = defaultRouteMessage(definition.Method)
	}
	if err := s.apiRoutes.Add(s.router, definition); err != nil {
		panic(fmt.Errorf("register API route %s %s: %w", definition.Method, definition.Path, err))
	}
}

func publicCacheableAPIPath(path string) bool {
	switch path {
	case "/api/autodiscover",
		"/api/{api_version}/homepage",
		"/api/swagger",
		"/api/healthz",
		"/api/{api_version}",
		"/api/{api_version}/server/swagger",
		"/api/{api_version}/server/healthz",
		"/api/{api_version}/server/healthz.txt",
		"/api/{api_version}/server/about",
		"/api/{api_version}/server/help",
		"/api/{api_version}/server/privacy",
		"/api/{api_version}/server/terms",
		"/api/{api_version}/server/security",
		"/api/{api_version}/server/security/policy",
		"/api/{api_version}/server/security/thanks",
		"/api/{api_version}/server/dpo",
		"/api/{api_version}/server/help/mcp":
		return true
	default:
		return false
	}
}

func apiCacheMiddleware(next http.Handler, public bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Cache-Control", "public, max-age=60")
			addVaryHeader(w.Header(), "Accept-Language")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func routeAuth(path string) string {
	switch {
	case strings.HasSuffix(path, "/server/mcp"), strings.HasSuffix(path, "/server/auth/check"):
		return "token"
	case strings.Contains(path, "/server/preferences/tokens"):
		return "owner"
	default:
		return "none"
	}
}

func routeSummary(method, path string) string {
	segments := apiPathParameter.ReplaceAllString(path, "")
	segments = strings.ReplaceAll(strings.Trim(segments, "/"), "/", " ")
	if segments == "" {
		return "Get the API index"
	}
	return strings.ToUpper(method[:1]) + strings.ToLower(method[1:]) + " " + strings.ReplaceAll(segments, "-", " ")
}

func defaultRouteMessage(method string) string {
	switch method {
	case http.MethodPost:
		return "Created successfully"
	case http.MethodPut, http.MethodPatch:
		return "Updated successfully"
	case http.MethodDelete:
		return "Deleted successfully"
	default:
		return "Retrieved successfully"
	}
}
