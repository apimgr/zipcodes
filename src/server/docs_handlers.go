package server

import (
	"bytes"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	graphqlapi "github.com/apimgr/zipcodes/src/graphql"
	"github.com/apimgr/zipcodes/src/swagger"
)

type docsPageData struct {
	Lang        string
	BaseURL     string
	APIBasePath string
	CSRFToken   string
	Query       string
	Result      string
	ResultError bool
	SchemaSDL   string
}

func (s *Server) docsPageData(w http.ResponseWriter, r *http.Request) docsPageData {
	return docsPageData{Lang: i18n.FromContext(r.Context()), BaseURL: requestBasePath(r), APIBasePath: s.apiBasePath(), CSRFToken: csrfToken(w, r)}
}

var (
	swaggerDocsBodyTemplate = parseWebTemplate("template/page/docs_swagger.tmpl")
	graphqlDocsBodyTemplate = parseWebTemplate("template/page/docs_graphql.tmpl")
)

func renderDocsBody(body *template.Template, data docsPageData) (string, error) {
	var rendered bytes.Buffer
	if err := body.ExecuteTemplate(&rendered, "content", data); err != nil {
		return "", err
	}
	return rendered.String(), nil
}

// handleSwaggerUI serves a server-rendered API reference linked to the OpenAPI document.
func (s *Server) handleSwaggerUI(w http.ResponseWriter, r *http.Request) {
	seo := s.configSnapshot().Server.SEO
	if seo.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	format := frontendPageFormat(r)
	if format == "json" {
		s.handleOpenAPISpec(w, r)
		return
	}
	if format == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		lang := i18n.FromContext(r.Context())
		text := i18n.T(lang, "web.docs.swagger.text_summary", nil) + "\n" + i18n.T(lang, "web.docs.swagger.text_zip_routes", nil) + "\n" + i18n.T(lang, "web.docs.swagger.text_geoip_routes", nil) + "\n" + i18n.T(lang, "web.docs.swagger.text_openapi", nil) + "\n"
		_, _ = io.WriteString(w, strings.ReplaceAll(text, "/api/v1", requestPath(r, s.apiBasePath())))
		return
	}
	content, err := renderDocsBody(swaggerDocsBodyTemplate, s.docsPageData(w, r))
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	lang := i18n.FromContext(r.Context())
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "web.docs.swagger.title", nil), PageHeading: i18n.T(lang, "web.docs.swagger.title", nil), Lead: i18n.T(lang, "web.docs.swagger.lead", nil), Body: template.HTML(content), SwaggerTheme: true})
}

func (s *Server) handleAPIRoot(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	name := strings.TrimSpace(cfg.Server.Branding.Title)
	if name == "" {
		name = "Zipcodes API"
	}
	apiVersion := strings.TrimPrefix(s.apiBasePath(), "/api/")
	baseURL := BuildURL(r, s.apiBasePath())
	links := map[string]string{
		"about":     BuildURL(r, "/server/about"),
		"health":    BuildURL(r, s.apiBasePath()+"/server/healthz"),
		"openapi":   BuildURL(r, s.apiBasePath()+"/server/swagger"),
		"graphql":   BuildURL(r, s.apiBasePath()+"/server/graphql"),
		"zipcodes":  BuildURL(r, s.apiBasePath()+"/zipcodes/search"),
		"geoip":     BuildURL(r, s.apiBasePath()+"/geoip"),
		"discovery": BuildURL(r, "/api/autodiscover"),
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"data": map[string]any{
			"name": name, "version": s.version, "api_version": apiVersion,
			"base_url": baseURL, "links": links,
		},
	})
}

// handleOpenAPISpec serves the OpenAPI specification JSON.
func (s *Server) handleOpenAPISpec(w http.ResponseWriter, r *http.Request) {
	spec, err := swagger.ServedOpenAPISpec(r, s.apiBasePath(), BuildURL, isTorRequest(r), s.configSnapshot())
	if err != nil {
		s.writeRequestError(w, r, http.StatusInternalServerError, "The API route specification could not be generated.")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(spec)
}

// handleGraphQLPlayground serves a no-JavaScript GraphQL query form.
func (s *Server) handleGraphQLPlayground(w http.ResponseWriter, r *http.Request) {
	seo := s.configSnapshot().Server.SEO
	if seo.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	query := ""
	result := ""
	resultError := false
	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			respondError(w, http.StatusBadRequest, "invalid GraphQL form")
			return
		}
		cookie, err := r.Cookie("csrf_token")
		submitted := r.Header.Get("X-CSRF-Token")
		if submitted == "" {
			submitted = r.Form.Get("csrf_token")
		}
		if err != nil || !validCSRFValues(cookie.Value, submitted, time.Now()) {
			s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
			return
		}
		query = r.Form.Get("query")
		graphqlRequest := r.Clone(r.Context())
		graphqlRequest.Header = r.Header.Clone()
		graphqlRequest.Header.Set("Content-Type", "application/graphql")
		graphqlRequest.Body = io.NopCloser(strings.NewReader(query))
		resultResponse := httptest.NewRecorder()
		s.serveGraphQL(resultResponse, graphqlRequest)
		result = strings.TrimSpace(resultResponse.Body.String())
		resultError = resultResponse.Code >= http.StatusBadRequest
		var graphqlResult struct {
			Errors []json.RawMessage `json:"errors"`
		}
		if json.Unmarshal(resultResponse.Body.Bytes(), &graphqlResult) == nil && len(graphqlResult.Errors) > 0 {
			resultError = true
		}
	}
	if r.Method != http.MethodPost {
		format := frontendPageFormat(r)
		if format == "json" {
			s.handleGraphQL(w, r)
			return
		}
		if format == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			lang := i18n.FromContext(r.Context())
			text := i18n.T(lang, "web.docs.graphql.text_summary", nil) + "\n" + i18n.T(lang, "web.docs.graphql.text_endpoint", nil) + "\n"
			_, _ = io.WriteString(w, strings.ReplaceAll(text, "/api/v1", requestPath(r, s.apiBasePath())))
			return
		}
	}
	pageData := s.docsPageData(w, r)
	pageData.Query, pageData.Result, pageData.ResultError = query, result, resultError
	schemaSnapshot, err := graphqlapi.EmbeddedSchema()
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	pageData.SchemaSDL = string(schemaSnapshot)
	content, err := renderDocsBody(graphqlDocsBodyTemplate, pageData)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{
		Title:        i18n.T(pageData.Lang, "web.docs.graphql.title", nil),
		PageHeading:  i18n.T(pageData.Lang, "web.docs.graphql.title", nil),
		Lead:         i18n.T(pageData.Lang, "web.docs.graphql.lead", nil),
		Body:         template.HTML(content),
		GraphQLTheme: true,
	})
}

// handleGraphQL handles GraphQL queries
func (s *Server) handleGraphQL(w http.ResponseWriter, r *http.Request) {
	s.serveGraphQL(w, r)
}
