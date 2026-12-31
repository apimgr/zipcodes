package server

import (
	"html/template"
	"net/http"
	"sort"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
)

type pageRegistryTemplateData struct {
	ID      string
	Heading string
	Pages   []preferencePageLink
}

type serverPageDefinition struct {
	Path           string
	Parent         string
	TitleKey       string
	DescriptionKey string
	Order          int
	Enabled        func(*config.ServerConfig) bool
}

var serverPageRegistry = []serverPageDefinition{
	{Path: "/server/preferences/tokens", Parent: "/server/preferences", TitleKey: "pages.tokens.title", DescriptionKey: "pages.tokens.description", Order: 1, Enabled: func(*config.ServerConfig) bool { return true }},
	{Path: "/server/preferences/sync", Parent: "/server/preferences", TitleKey: "pages.sync.title", DescriptionKey: "pages.sync.description", Order: 2, Enabled: func(*config.ServerConfig) bool { return true }},
	{Path: "/server/help/mcp", Parent: "/server/help", TitleKey: "pages.mcp.title", DescriptionKey: "pages.mcp.description", Order: 1, Enabled: func(*config.ServerConfig) bool { return true }},
	{Path: "/server/well-known", Parent: "/server/help", TitleKey: "server_pages.well_known.title", DescriptionKey: "server_pages.well_known.lead", Order: 2, Enabled: func(*config.ServerConfig) bool { return true }},
}

// serverPageRouteRegistry lists browser pages and methodless public resources
// covered by the page/resource conformance contract. Hub membership remains
// in serverPageRegistry so route coverage does not change navigation.
var serverPageRouteRegistry = []string{
	"/debug/components",
	"/",
	"/search",
	"/geoip",
	"/me",
	"/server",
	"/server/about",
	"/server/help",
	"/server/help/mcp",
	"/server/well-known",
	"/server/healthz",
	"/healthz",
	"/server/privacy",
	"/server/terms",
	"/server/security",
	"/server/security/policy",
	"/server/security/thanks",
	"/server/security/report/{trackingID}",
	"/server/contact",
	"/server/dpo",
	"/server/preferences",
	"/server/preferences/sync",
	"/server/preferences/tokens",
	"/server/docs/swagger",
	"/server/docs/graphql",
	"/.well-known/security.txt",
	"/.well-known/pgp-key.asc",
	"/.well-known/llms.txt",
	"/llms.txt",
	"/robots.txt",
	"/manifest.json",
	"/favicon.ico",
	"/server/branding/logo",
	"/server/branding/og-image",
	"/sitemap.xml",
	"/sitemap-{part}.xml",
	"/feed.xml",
	"/rss.xml",
	"/sw.js",
	"/static/*",
	"/cli/binaries/{binary}",
}

func pageRegistryLinks(parent, lang string, cfg *config.ServerConfig) []pageLink {
	pages := registeredPages(parent, cfg)
	links := make([]pageLink, 0, len(pages))
	for _, page := range pages {
		links = append(links, pageLink{Label: i18n.T(lang, page.TitleKey, nil), Href: page.Path})
	}
	return links
}

func pageRegistryMarkup(r *http.Request, parent, heading, headingID, lang string, cfg *config.ServerConfig) template.HTML {
	data := pageRegistryTemplateData{ID: headingID, Heading: heading}
	for _, page := range registeredPages(parent, cfg) {
		data.Pages = append(data.Pages, preferencePageLink{Href: requestPath(r, page.Path), Title: i18n.T(lang, page.TitleKey, nil), Description: i18n.T(lang, page.DescriptionKey, nil)})
	}
	body, err := renderPageTemplate(r, "template/page/page_registry.tmpl", "page-registry", data)
	if err != nil {
		return ""
	}
	return body
}

func registeredPages(parent string, cfg *config.ServerConfig) []serverPageDefinition {
	pages := make([]serverPageDefinition, 0)
	for _, page := range serverPageRegistry {
		if page.Parent == parent && page.Enabled != nil && page.Enabled(cfg) {
			pages = append(pages, page)
		}
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i].Order < pages[j].Order })
	return pages
}

func registeredPageDefinition(path string, cfg *config.ServerConfig) (serverPageDefinition, bool) {
	for _, page := range serverPageRegistry {
		if page.Path == path && page.Enabled != nil && page.Enabled(cfg) {
			return page, true
		}
	}
	return serverPageDefinition{}, false
}
