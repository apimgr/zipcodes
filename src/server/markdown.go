package server

import (
	"bytes"
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

var (
	markdownPolicies = [2]struct {
		once   sync.Once
		policy *bluemonday.Policy
	}{}
	headingPattern = regexp.MustCompile(`(?i)(</?)h([1-6])(\b[^>]*)>`)
	anchorPattern  = regexp.MustCompile(`(?i)<a\b[^>]*>`)
)

var allowedOperatorTags = []string{
	"p", "br", "span", "div", "strong", "b", "em", "i", "u", "s", "small",
	"h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li", "a", "img",
}

var allowedDocumentTags = []string{
	"table", "thead", "tbody", "tr", "th", "td", "pre", "code", "blockquote", "hr",
	"dl", "dt", "dd", "sup", "sub",
}

func renderOperatorMarkdown(source string) string {
	var output bytes.Buffer
	renderer := goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))
	if err := renderer.Convert([]byte(source), &output); err != nil {
		return ""
	}
	return output.String()
}

func sanitizeOperatorHTML(source string, document bool) string {
	index := 0
	if document {
		index = 1
	}
	entry := &markdownPolicies[index]
	entry.once.Do(func() { entry.policy = newOperatorMarkdownPolicy(document) })
	sanitized := entry.policy.Sanitize(source)
	sanitized = headingPattern.ReplaceAllStringFunc(sanitized, shiftOperatorHeading)
	return anchorPattern.ReplaceAllStringFunc(sanitized, addSafeAnchorRel)
}

func newOperatorMarkdownPolicy(document bool) *bluemonday.Policy {
	policy := bluemonday.NewPolicy()
	policy.AllowElements(allowedOperatorTags...)
	if document {
		policy.AllowElements(allowedDocumentTags...)
	}
	policy.AllowAttrs("class", "id", "title").Globally()
	policy.AllowAttrs("href").Matching(regexp.MustCompile(`(?i)^(?:https://[^\\\r\n\t]+|http://(?:[a-z0-9-]+\.)+(?:onion|i2p)(?::[0-9]{1,5})?(?:[/#?][^\\\r\n\t]*)?|mailto:[^\\\r\n\t]+|/(?:[^/][^\\\r\n\t]*)?|\./[^\\\r\n\t]*|\.\./[^\\\r\n\t]*|[^:/?#][^:\\\r\n\t]*|[?#][^\\\r\n\t]*)$`)).OnElements("a")
	policy.AllowAttrs("target").Matching(regexp.MustCompile(`^_blank$`)).OnElements("a")
	policy.AllowAttrs("src").Matching(regexp.MustCompile(`(?i)^(?:https://[^\\\r\n\t]+|/(?:[^/][^\\\r\n\t]*)?|\./[^\\\r\n\t]*|\.\./[^\\\r\n\t]*|[^:/?#][^:\\\r\n\t]*)$`)).OnElements("img")
	policy.AllowAttrs("alt").OnElements("img")
	policy.AllowAttrs("width", "height").Matching(regexp.MustCompile(`^[0-9]{1,4}$`)).OnElements("img")
	policy.AllowAttrs("scope").Matching(regexp.MustCompile(`^(col|row)$`)).OnElements("th")
	policy.AllowURLSchemes("http", "https", "mailto")
	policy.AllowRelativeURLs(true)
	return policy
}

func shiftOperatorHeading(tag string) string {
	index := strings.IndexByte(tag, 'h')
	if index < 0 || index+1 >= len(tag) {
		return tag
	}
	level, err := strconv.Atoi(tag[index+1 : index+2])
	if err != nil {
		return tag
	}
	level += 2
	if level > 6 {
		level = 6
	}
	return tag[:index+1] + strconv.Itoa(level) + tag[index+2:]
}

func addSafeAnchorRel(tag string) string {
	start := strings.Index(tag, `href="`)
	if start < 0 {
		return tag
	}
	start += len(`href="`)
	end := strings.IndexByte(tag[start:], '"')
	if end < 0 {
		return tag
	}
	parsed, err := url.Parse(tag[start : start+end])
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return tag
	}
	return strings.TrimSuffix(tag, ">") + ` rel="noopener noreferrer nofollow ugc">`
}

func renderMarkdownHTML(source string) template.HTML {
	return template.HTML(sanitizeOperatorHTML(renderOperatorMarkdown(source), true))
}
