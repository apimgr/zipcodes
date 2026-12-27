package server

import (
	"encoding/json"
	"fmt"
	stdhtml "html"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/swagger"
)

func (s *Server) renderLLMsTxt(r *http.Request, cfg *config.ServerConfig) string {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	projectName := cfg.Server.Branding.Title
	if projectName == "" {
		projectName = "Zipcodes API"
	}
	description := config.ResolveBrandingText(cfg.Server.Branding.Description, i18n.FromContext(r.Context()), cfg.Server.I18N.DefaultLanguage)
	if description == "" {
		description = "US ZIP code lookup service with a server-rendered web interface and public read-only APIs."
	}
	var output strings.Builder
	_, _ = fmt.Fprintf(&output, "# %s\n\n> %s\n\n## API\nBase URL: %s\nAuthentication: Public ZIP lookup is anonymous. Create the primary owner Bearer token with POST %s; create one linked token per MCP client from %s.\nMCP: %s (Streamable HTTP; use the primary owner token or a linked Bearer token)\nRate limit: read %d requests per %d seconds; write %d requests per %d seconds.\n",
		projectName,
		description,
		BuildURL(r, s.apiBasePath()),
		BuildURL(r, s.apiBasePath()+"/server/preferences/tokens/primary"),
		BuildURL(r, "/server/preferences/tokens"),
		BuildURL(r, "/mcp"),
		cfg.Server.RateLimit.Read.Requests,
		cfg.Server.RateLimit.Read.Window,
		cfg.Server.RateLimit.Write.Requests,
		cfg.Server.RateLimit.Write.Window,
	)
	if cfg.Web.LLMs.IncludeEndpoints {
		output.WriteString("\n## Endpoints\n")
		endpoints := s.llmsEndpoints(r)
		for _, endpoint := range endpoints {
			output.WriteString(endpoint.line)
			output.WriteByte('\n')
		}
		if cfg.Web.LLMs.IncludeSchemas {
			s.writeLLMsSchemas(&output, r, cfg, endpoints)
		}
	} else if cfg.Web.LLMs.IncludeSchemas {
		s.writeLLMsSchemas(&output, r, cfg, s.llmsEndpoints(r))
	}
	_, _ = fmt.Fprintf(&output, "\n## Documentation\n- %s\n- %s\n\n## Capabilities\n- Search and retrieve public US ZIP code records.\n- Search by geographic radius and retrieve dataset statistics.\n- Optional GeoIP lookup returns IP-only data when its databases are unavailable.\n",
		BuildURL(r, "/server/docs/swagger"), BuildURL(r, "/server/docs/graphql"))
	if email := strings.TrimSpace(cfg.Server.Contact.General.Email); email != "" {
		_, _ = fmt.Fprintf(&output, "\n## Contact\nAPI issues: %s\n", email)
		if securityEmail := strings.TrimSpace(cfg.Server.Contact.Security.Email); securityEmail != "" {
			_, _ = fmt.Fprintf(&output, "Security: %s\n", securityEmail)
		}
	} else if securityEmail := strings.TrimSpace(cfg.Server.Contact.Security.Email); securityEmail != "" {
		_, _ = fmt.Fprintf(&output, "\n## Contact\nSecurity: %s\n", securityEmail)
	}
	for _, section := range cfg.Web.LLMs.CustomSections {
		_, _ = fmt.Fprintf(&output, "\n## %s\n%s\n", stdhtml.EscapeString(section.Title), sanitizeLLMsMarkdown(section.Content))
	}
	return output.String()
}

type llmsEndpoint struct {
	line   string
	path   string
	method string
}

func (s *Server) llmsEndpoints(r *http.Request) []llmsEndpoint {
	endpoints := make([]llmsEndpoint, 0)
	const versionPrefix = "/api/{api_version}"
	for _, definition := range s.apiRoutes.Routes() {
		if !definition.Listed || definition.Internal || definition.DebugOnly || definition.Auth == "operator" || definition.Auth == "service" {
			continue
		}
		if !strings.HasPrefix(definition.Path, versionPrefix) {
			continue
		}
		path := s.apiBasePath() + strings.TrimPrefix(definition.Path, versionPrefix)
		line := "- " + definition.Method + " " + BuildURL(r, path) + " - " + definition.Summary
		if definition.Auth == "token" {
			line += " (Bearer token required)"
		}
		endpoints = append(endpoints, llmsEndpoint{line: line, path: strings.TrimPrefix(definition.Path, versionPrefix), method: strings.ToLower(definition.Method)})
	}
	sort.Slice(endpoints, func(i, j int) bool { return endpoints[i].line < endpoints[j].line })
	return endpoints
}

func (s *Server) writeLLMsSchemas(output *strings.Builder, r *http.Request, cfg *config.ServerConfig, endpoints []llmsEndpoint) {
	specification, err := swagger.ServedOpenAPISpec(r, s.apiBasePath(), BuildURL, isOverlayHost(r), cfg)
	if err != nil {
		log.Printf("WARN could not include OpenAPI schemas in llms.txt")
		return
	}
	paths, ok := specification["paths"].(map[string]interface{})
	if !ok {
		return
	}
	var schemas []struct {
		path      string
		method    string
		operation map[string]interface{}
	}
	for _, endpoint := range endpoints {
		path, ok := paths[endpoint.path].(map[string]interface{})
		if !ok {
			continue
		}
		operation, ok := path[endpoint.method].(map[string]interface{})
		if !ok {
			continue
		}
		if _, hasBody := operation["requestBody"]; !hasBody {
			if _, hasResponses := operation["responses"]; !hasResponses {
				continue
			}
		}
		schemas = append(schemas, struct {
			path      string
			method    string
			operation map[string]interface{}
		}{path: endpoint.path, method: strings.ToUpper(endpoint.method), operation: operation})
	}
	if len(schemas) == 0 {
		return
	}
	output.WriteString("\n## Request and response schemas\n")
	for _, item := range schemas {
		contract := make(map[string]interface{})
		if requestBody, ok := item.operation["requestBody"]; ok {
			contract["requestBody"] = requestBody
		}
		if responses, ok := item.operation["responses"]; ok {
			contract["responses"] = responses
		}
		encoded, err := json.MarshalIndent(contract, "", "  ")
		if err != nil {
			continue
		}
		_, _ = fmt.Fprintf(output, "\n### %s %s\n```json\n%s\n```\n", item.method, item.path, encoded)
	}
}

func sanitizeLLMsMarkdown(source string) string {
	var sanitized strings.Builder
	for cursor := 0; cursor < len(source); {
		marker := strings.Index(source[cursor:], "](")
		if marker < 0 {
			sanitized.WriteString(source[cursor:])
			break
		}
		open := cursor + marker + 2
		start := open
		for start < len(source) && (source[start] == ' ' || source[start] == '\t' || source[start] == '\n') {
			start++
		}
		if start >= len(source) {
			sanitized.WriteString(source[cursor:])
			break
		}
		end := markdownDestinationEnd(source, start)
		if end <= start || end > len(source) {
			sanitized.WriteString(source[cursor : open+1])
			cursor = open + 1
			continue
		}
		destination := source[start:end]
		if strings.HasPrefix(destination, "<") && strings.HasSuffix(destination, ">") {
			destination = destination[1 : len(destination)-1]
		}
		sanitized.WriteString(source[cursor:start])
		if validLLMsMarkdownLink(destination) {
			if strings.HasPrefix(source[start:end], "<") {
				sanitized.WriteString(destination)
			} else {
				sanitized.WriteString(source[start:end])
			}
		} else {
			sanitized.WriteByte('#')
		}
		cursor = end
	}
	source = sanitized.String()
	return stdhtml.EscapeString(source)
}

func markdownDestinationEnd(source string, start int) int {
	if source[start] == '<' {
		if end := strings.IndexByte(source[start+1:], '>'); end >= 0 {
			return start + end + 2
		}
		return start
	}
	depth := 0
	for index := start; index < len(source); index++ {
		switch source[index] {
		case '\\':
			if index+1 < len(source) {
				index++
			}
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return index
			}
			depth--
		case ' ', '\t', '\r', '\n':
			if depth == 0 {
				return index
			}
		}
	}
	return len(source)
}

func validLLMsMarkdownLink(destination string) bool {
	if destination == "" || strings.ContainsAny(destination, "\\\r\n\t") {
		return false
	}
	parsed, err := url.Parse(destination)
	if err != nil || parsed.User != nil {
		return false
	}
	if parsed.Scheme != "" {
		return strings.EqualFold(parsed.Scheme, "https") && parsed.Host != ""
	}
	return parsed.Host == "" && !strings.HasPrefix(destination, "//")
}
