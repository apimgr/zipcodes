package server

import (
	"bytes"
	stdhtml "html"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/config"
	"golang.org/x/net/html"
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
	markup = sanitizeOperatorHTML(markup, name != "header" && name != "footer")
	return template.HTML(overlaySafeOperatorHTML(r, markup))
}

func overlaySafeOperatorHTML(r *http.Request, markup string) string {
	if !isOverlayHost(r) || strings.TrimSpace(markup) == "" {
		return markup
	}
	host := r.Host
	if parsed, err := url.Parse("//" + r.Host); err == nil && parsed.Hostname() != "" {
		host = parsed.Hostname()
	}
	suffix := ".i2p"
	if strings.HasSuffix(strings.ToLower(host), ".onion") || isTorRequest(r) {
		suffix = ".onion"
	}
	document, err := html.Parse(strings.NewReader("<div>" + markup + "</div>"))
	if err != nil {
		return markup
	}
	var root *html.Node
	var findRoot func(*html.Node)
	findRoot = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "div" && root == nil {
			root = node
			return
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			findRoot(child)
		}
	}
	findRoot(document)
	if root == nil {
		return markup
	}
	var sanitize func(*html.Node)
	sanitize = func(node *html.Node) {
		for child := node.FirstChild; child != nil; {
			next := child.NextSibling
			sanitize(child)
			if child.Type == html.ElementNode && child.Data == "a" {
				for _, attr := range child.Attr {
					if attr.Key != "href" {
						continue
					}
					parsed, parseErr := url.Parse(strings.TrimSpace(attr.Val))
					if parseErr == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && !strings.HasSuffix(strings.ToLower(parsed.Hostname()), suffix) {
						text := operatorNodeText(child)
						child.Type = html.TextNode
						child.Data = text
						child.Attr = nil
						child.FirstChild = nil
						child.LastChild = nil
					}
					break
				}
			}
			child = next
		}
	}
	sanitize(root)
	var output bytes.Buffer
	for child := root.FirstChild; child != nil; child = child.NextSibling {
		if err := html.Render(&output, child); err != nil {
			return markup
		}
	}
	return output.String()
}

func operatorNodeText(node *html.Node) string {
	if node.Type == html.TextNode {
		return node.Data
	}
	var text strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		text.WriteString(operatorNodeText(child))
	}
	return text.String()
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
	if parsed.Scheme == "http" {
		host := strings.ToLower(parsed.Hostname())
		return strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p")
	}
	return parsed.Scheme == "https" || parsed.Scheme == "mailto"
}
