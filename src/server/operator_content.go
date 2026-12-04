package server

import (
	stdhtml "html"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
)

func operatorHTML(r *http.Request, cfg *config.ServerConfig, name string) template.HTML {
	if cfg == nil {
		return ""
	}
	var entry config.OperatorContent
	switch name {
	case "header":
		entry = cfg.Server.Branding.Content.Header
	case "footer":
		entry = cfg.Server.Branding.Content.Footer
	case "about":
		entry = cfg.Server.Branding.Content.About
	case "privacy":
		entry = cfg.Server.Branding.Content.Privacy
	case "terms":
		entry = cfg.Server.Branding.Content.Terms
	default:
		return ""
	}
	if (name == "header" || name == "footer") && entry.Format != "html" {
		if entry.Format != "" {
			log.Printf("Warning: server.branding.content.%s only supports html; using built-in content", name)
		}
		return ""
	}
	language, _, _ := languageDisplay(r)
	body := resolveOperatorBody(entry.Body, language)
	if strings.TrimSpace(body) == "" {
		return ""
	}
	if len(body) > 256*1024 {
		log.Printf("Warning: server.branding.content.%s exceeds 256 KiB; using built-in content", name)
		return ""
	}
	var markup string
	switch entry.Format {
	case "html":
		markup = body
	case "md":
		markup = renderOperatorMarkdown(body)
	case "txt":
		for _, paragraph := range strings.Split(strings.TrimSpace(body), "\n\n") {
			if strings.TrimSpace(paragraph) != "" {
				markup += "<p>" + strings.ReplaceAll(stdhtml.EscapeString(strings.TrimSpace(paragraph)), "\n", "<br>") + "</p>"
			}
		}
	default:
		log.Printf("Warning: invalid server.branding.content.%s format; using built-in content", name)
		return ""
	}
	return template.HTML(sanitizeOperatorHTML(markup, name != "header" && name != "footer"))
}

func resolveOperatorBody(value any, language string) string {
	switch body := value.(type) {
	case string:
		return body
	case map[string]any:
		if localized, ok := body[language].(string); ok {
			return localized
		}
		if fallback, ok := body["default"].(string); ok {
			return fallback
		}
	case map[any]any:
		if localized, ok := body[language].(string); ok {
			return localized
		}
		if fallback, ok := body["default"].(string); ok {
			return fallback
		}
	}
	return ""
}

func safeOperatorURL(value string, image bool) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.ContainsAny(trimmed, "\\\r\n\t") {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	if parsed.Scheme == "" {
		return true
	}
	if image {
		return parsed.Scheme == "https" || parsed.Scheme == "data" && strings.HasPrefix(strings.ToLower(parsed.Opaque), "image/")
	}
	return parsed.Scheme == "https" || parsed.Scheme == "mailto"
}
