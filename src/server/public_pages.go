package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/mode"
)

type publicPage struct {
	Title                     string              `json:"title"`
	PageHeading               string              `json:"-"`
	Breadcrumb                string              `json:"-"`
	BreadcrumbLabel           string              `json:"-"`
	Content                   string              `json:"content"`
	Format                    string              `json:"format"`
	Theme                     string              `json:"-"`
	NextTheme                 string              `json:"-"`
	CSRFToken                 string              `json:"-"`
	BuildStamp                string              `json:"-"`
	RuntimeCSSStamp           string              `json:"-"`
	ToastPosition             string              `json:"-"`
	ToastDuration             int                 `json:"-"`
	ToastWarningDuration      int                 `json:"-"`
	SwaggerTheme              bool                `json:"-"`
	GraphQLTheme              bool                `json:"-"`
	Lead                      string              `json:"-"`
	Description               string              `json:"-"`
	Version                   string              `json:"-"`
	BuildDate                 string              `json:"-"`
	Paragraphs                []string            `json:"-"`
	Features                  []string            `json:"-"`
	Attributions              []string            `json:"-"`
	About                     bool                `json:"-"`
	GeoIPAttribution          bool                `json:"-"`
	SectionTitle              string              `json:"-"`
	Lang                      string              `json:"-"`
	TimeZone                  string              `json:"-"`
	LanguageName              string              `json:"-"`
	Dir                       string              `json:"-"`
	Body                      template.HTML       `json:"-"`
	Dialogs                   template.HTML       `json:"-"`
	TrackingTags              template.HTML       `json:"-"`
	TrackingNoscript          template.HTML       `json:"-"`
	BrandHeader               template.HTML       `json:"-"`
	BrandFooter               template.HTML       `json:"-"`
	BrandTitle                string              `json:"-"`
	BrandLogoURL              string              `json:"-"`
	FaviconURL                string              `json:"-"`
	OperatorContent           template.HTML       `json:"-"`
	ContentName               string              `json:"-"`
	HubMarkup                 template.HTML       `json:"-"`
	Health                    *healthResponse     `json:"-"`
	Links                     []pageLink          `json:"-"`
	Pages                     []pageLink          `json:"pages,omitempty"`
	ConsentNeeded             bool                `json:"-"`
	ConsentMessage            string              `json:"-"`
	ConsentPolicyText         string              `json:"-"`
	ConsentPolicyURL          string              `json:"-"`
	ConsentAccept             string              `json:"-"`
	ConsentDecline            string              `json:"-"`
	ConsentManage             string              `json:"-"`
	ConsentShowManage         bool                `json:"-"`
	PrivacyDataSold           bool                `json:"-"`
	NoIndex                   bool                `json:"-"`
	PreferenceConsent         bool                `json:"-"`
	ConsentVariant            string              `json:"-"`
	OfflineVariant            string              `json:"-"`
	PreferenceNotice          bool                `json:"-"`
	PreferenceNoticeText      string              `json:"-"`
	PreferenceNoticeLink      string              `json:"-"`
	ConsentCSRF               string              `json:"-"`
	ConsentRedirect           string              `json:"-"`
	CurrentPath               string              `json:"-"`
	RefreshURL                string              `json:"-"`
	SuppressHeaderThemeToggle bool                `json:"-"`
	CanonicalURL              string              `json:"-"`
	SEO                       seoTemplateData     `json:"-"`
	SEOPageTitle              string              `json:"-"`
	Announcements             []siteAnnouncement  `json:"-"`
	Consent                   consentPresentation `json:"-"`
	ContainerClass            string              `json:"-"`
}

type seoMetaTag struct {
	Key, Value string
	Property   bool
}

type seoTemplateData struct {
	Description, Keywords, Author, Robots, Canonical, CSPNonce string
	MetaTags                                                   []seoMetaTag
	Structured                                                 template.JS
}

type pageLink struct {
	Label string `json:"title"`
	Href  string `json:"path"`
}

type consentPresentation struct {
	Message    string
	PolicyText string
	PolicyURL  string
	Accept     string
	Decline    string
	Manage     string
	ShowManage bool
	Sold       bool
	Show       bool
}

type privacySharingTemplateRow struct{ Condition, When, Data string }

type privacyServiceTemplateRow struct{ Name, Purpose, DataSent, PolicyURL string }

type privacyPageTemplateData struct {
	Lang, EssentialDescription, PreferenceDescription, AnalyticsDescription, Usage, RetentionPeriod, ConsentMessage string
	CSRF, CCPAChoice, CCPAButtonKey                                                                                 string
	Consent                                                                                                         cookieConsent
	Sold, StoredOnServer, ExportAvailable, DeletionAvailable, GPCNotice, DNTNotice                                  bool
	Sharing                                                                                                         []privacySharingTemplateRow
	ThirdParty                                                                                                      []privacyServiceTemplateRow
	Extension                                                                                                       template.HTML
}

type siteAnnouncement struct {
	ID           string
	Type         string
	Title        string
	Message      string
	Dismissible  bool
	CanDismiss   bool
	CSRFToken    string
	ReturnTo     string
	DismissLabel string
}

type seoStructuredData struct {
	Context     string `json:"@context"`
	Type        string `json:"@type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	URL         string `json:"url"`
}

var (
	offlineVariantPattern           = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
	seoMetaNamePattern              = regexp.MustCompile(`^[a-z0-9:_.-]+$`)
	seoVerificationPattern          = regexp.MustCompile(`^[A-Za-z0-9_:-]+$`)
	seoProviderVerificationPatterns = map[string]*regexp.Regexp{
		"google-site-verification": regexp.MustCompile(`^[A-Za-z0-9_-]+$`),
		"msvalidate.01":            regexp.MustCompile(`^[A-F0-9]+$`),
		"yandex-verification":      regexp.MustCompile(`^[a-f0-9]+$`),
		"baidu-site-verification":  regexp.MustCompile(`^[A-Za-z0-9]+$`),
		"p:domain_verify":          regexp.MustCompile(`^[a-f0-9]+$`),
		"fb:domain_verification":   regexp.MustCompile(`^[a-z0-9]+$`),
	}
)

func siteBannerRole(kind string) string {
	if kind == "warning" || kind == "error" {
		return "alert"
	}
	return "status"
}

func (s *Server) consentPresentation() consentPresentation {
	privacy := s.configSnapshot().Server.Privacy
	message := privacy.Consent.Message
	if privacy.Data.Sold {
		message = privacy.Consent.MessageIfSold
	}
	return consentPresentation{Message: message, PolicyText: privacy.Consent.Policy.Text, PolicyURL: privacy.Consent.Policy.URL, Accept: privacy.Consent.Buttons.Accept, Decline: privacy.Consent.Buttons.Decline, Manage: privacy.Consent.PreferencesText, ShowManage: privacy.Consent.ShowPreferences, Sold: privacy.Data.Sold, Show: privacy.Consent.ShowUntilAcknowledged}
}

func localizeConsentPresentation(presentation consentPresentation, lang string) consentPresentation {
	defaults := config.DefaultConfig().Server.Privacy
	values := []struct {
		actual       *string
		defaultValue string
		key          string
	}{
		{&presentation.Message, defaults.Consent.Message, "web.consent.message"},
		{&presentation.PolicyText, defaults.Consent.Policy.Text, "web.consent.policy"},
		{&presentation.Accept, defaults.Consent.Buttons.Accept, "web.consent.accept"},
		{&presentation.Decline, defaults.Consent.Buttons.Decline, "web.consent.decline"},
		{&presentation.Manage, defaults.Consent.PreferencesText, "web.consent.manage"},
	}
	if presentation.Sold && presentation.Message == defaults.Consent.MessageIfSold {
		presentation.Message = i18n.T(lang, "web.consent.message_sold", nil)
	}
	for _, item := range values {
		if *item.actual == item.defaultValue {
			*item.actual = i18n.T(lang, item.key, nil)
		}
	}
	return presentation
}

func webTemplateFuncs() template.FuncMap {
	return template.FuncMap{
		"asset": assetURLForBase,
		"path":  pagePathForBase,
		"apiPath": func(base, apiBasePath, suffix string) string {
			apiPath := strings.TrimRight(apiBasePath, "/")
			if strings.TrimSpace(suffix) != "" {
				apiPath += "/" + strings.TrimLeft(suffix, "/")
			}
			return pagePathForBase(base, apiPath)
		},
		"themeClass":  themeClass,
		"t":           func(lang, key string) string { return i18n.T(lang, key, nil) },
		"healthValue": localizedHealthValue,
		"humanBuildDate": func(lang, value string, zone any) string {
			return humanBuildDateInZone(lang, value, templateTimeZone(zone))
		},
		"healthTime": func(lang string, value time.Time, zone any) string {
			return formatHealthTime(lang, value, templateTimeZone(zone))
		},
		"humanTimestamp": func(lang, value string, zone any) string {
			return humanTimestamp(lang, value, templateTimeZone(zone))
		},
		"count":                     formatCount,
		"healthStatusClass":         healthStatusClass,
		"checkStatusClass":          checkStatusClass,
		"healthModeBadge":           healthModeBadge,
		"healthCheckLabel":          func(lang, key string) string { return healthCheckLabel(lang, key) },
		"healthDegradedReasonLabel": func(lang, key string) string { return healthDegradedReasonLabel(lang, key) },
		"healthStatLabel":           func(lang, key string) string { return healthStatLabel(lang, key) },
		"siteBannerRole":            siteBannerRole,
		"resultCount":               localizedSearchResultCount,
	}
}

var publicPageTemplate = parseWebTemplate("template/page/public.tmpl")

func (s *Server) renderFallbackError(w http.ResponseWriter, r *http.Request, status int) {
	renderFallbackErrorResponse(w, r, status)
}

func renderFallbackErrorResponse(w http.ResponseWriter, r *http.Request, status int) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-store")
	lang := i18n.FromContext(r.Context())
	statusText := localizedHTTPStatus(lang, status, http.StatusText(status))
	message := i18n.T(lang, "errors.service_unavailable", nil)
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"ok":false,"error":"SERVER_ERROR","message":%q}`+"\n", message)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<!doctype html><html lang=\"%s\" dir=\"%s\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>%d %s</title></head><body><main><h1>%d %s</h1><p>%s</p><p><a href=\"/\">%s</a></p></main></body></html>", template.HTMLEscapeString(lang), template.HTMLEscapeString(i18n.Direction(lang)), status, template.HTMLEscapeString(statusText), status, template.HTMLEscapeString(statusText), template.HTMLEscapeString(message), template.HTMLEscapeString(i18n.T(lang, "web.shell.home", nil)))
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	if strings.HasPrefix(r.URL.Path, "/api/") {
		entry := cfg.Server.Branding.Content.About
		content := resolveOperatorBody(entry.Body, i18n.FromContext(r.Context()))
		format := entry.Format
		if content == "" {
			format = "markdown"
			description := config.ResolveBrandingText(cfg.Server.Branding.Description, i18n.FromContext(r.Context()), cfg.Server.I18N.DefaultLanguage)
			content = fmt.Sprintf("# %s\n\n%s\n\n%s", cfg.Server.Branding.Title, description, i18n.T(i18n.FromContext(r.Context()), "web.about.lead", nil))
		}
		if format == "" {
			format = "markdown"
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"title": i18n.T(i18n.FromContext(r.Context()), "web.about.json_title", map[string]any{"name": cfg.Server.Branding.Title}), "content": content, "format": format}})
		return
	}
	s.writePublicPage(w, r, publicPage{
		Title:       i18n.T(i18n.FromContext(r.Context()), "web.about.title", nil),
		PageHeading: i18n.T(i18n.FromContext(r.Context()), "web.about.page_heading", nil),
		ContentName: "about",
		Lead:        i18n.T(i18n.FromContext(r.Context()), "web.about.lead", nil),
		About:       true,
		Version:     s.version,
		BuildDate:   s.buildDate,
		Paragraphs:  localizedStrings(i18n.FromContext(r.Context()), "web.about.paragraph", 4),
		Features:    localizedStrings(i18n.FromContext(r.Context()), "web.about.feature", 5),
		Attributions: []string{
			i18n.T(i18n.FromContext(r.Context()), "web.about.ready_apis_attribution", nil),
		},
		GeoIPAttribution: true,
		Links:            []pageLink{{Label: i18n.T(i18n.FromContext(r.Context()), "web.about.repository", nil), Href: "https://github.com/apimgr/zipcodes"}, {Label: i18n.T(i18n.FromContext(r.Context()), "web.about.documentation", nil), Href: "https://github.com/apimgr/zipcodes/tree/main/docs"}},
	})
}

func (s *Server) handleHelp(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	content := cfg.Server.Pages.Help.Content
	if strings.HasPrefix(r.URL.Path, "/api/") {
		pages := make([]map[string]string, 0)
		for _, page := range registeredPages("/server/help", cfg) {
			pages = append(pages, map[string]string{"title": i18n.T(i18n.FromContext(r.Context()), page.TitleKey, nil), "path": page.Path})
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"title": i18n.T(i18n.FromContext(r.Context()), "web.help.title", nil), "content": content, "format": "markdown", "pages": pages}})
		return
	}
	var contentMarkup template.HTML
	if strings.TrimSpace(content) != "" {
		markup := renderOperatorMarkdown(content)
		var err error
		contentMarkup, err = renderPageTemplate(r, "template/page/operator_content.tmpl", "content", struct {
			Heading string
			Content template.HTML
		}{i18n.T(i18n.FromContext(r.Context()), "web.help.project_guidance", nil), template.HTML(sanitizeOperatorHTML(markup, true))})
		if err != nil {
			s.renderFallbackError(w, r, http.StatusInternalServerError)
			return
		}
	}
	s.writePublicPage(w, r, publicPage{
		Title:        i18n.T(i18n.FromContext(r.Context()), "web.help.title", nil),
		Lead:         i18n.T(i18n.FromContext(r.Context()), "web.help.lead", nil),
		SectionTitle: i18n.T(i18n.FromContext(r.Context()), "web.help.using_service", nil),
		Paragraphs:   localizedHelpParagraphs(i18n.FromContext(r.Context()), BuildURL(r, "/api/v1/zipcodes/90210")),
		Body:         template.HTML(contentMarkup),
		Pages:        pageRegistryLinks("/server/help", i18n.FromContext(r.Context()), cfg),
		HubMarkup:    pageRegistryMarkup(r, "/server/help", i18n.T(i18n.FromContext(r.Context()), "pages.more_help", nil), "more-help", i18n.FromContext(r.Context()), cfg),
	})
}

func (s *Server) handlePrivacy(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	lang := i18n.FromContext(r.Context())
	privacy := cfg.Server.Privacy
	retentionPeriod := localizedRetentionPeriod(privacy.Retention.Period, lang)
	consent := privacy.Consent.Message
	if privacy.Data.Sold {
		consent = privacy.Consent.MessageIfSold
	}
	if consent == "" {
		consent = i18n.T(lang, "web.privacy.consent_fallback", nil)
	}
	usage := i18n.T(lang, "web.privacy.usage_not_sold", nil)
	if privacy.Data.Sold {
		usage = i18n.T(lang, "web.privacy.usage_sold", nil)
	}
	analytics := privacy.Cookies.Analytics.Description
	if privacy.Data.Sold {
		analytics += " " + privacy.Cookies.Analytics.DescriptionSuffixSold
	} else {
		analytics += " " + privacy.Cookies.Analytics.DescriptionSuffixNotSold
	}
	signalState := privacySignalsForRequest(r)
	ccpaOptOut := signalState.GPC
	if cookie, err := r.Cookie("ccpa_opt_out"); err == nil && config.IsTruthy(cookie.Value) {
		ccpaOptOut = true
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		thirdParty := make([]map[string]string, 0, len(privacy.ThirdParty.Services))
		for _, service := range privacy.ThirdParty.Services {
			thirdParty = append(thirdParty, map[string]string{"name": service.Name, "purpose": service.Purpose, "data_sent": service.DataSent, "policy_url": service.PolicyURL})
		}
		userControl := privacy.Retention.ExportAvailable || privacy.Retention.DeletionAvailable
		trackingType := cfg.Server.Tracking.Type
		trackingTypeName := analyticsProviderName(trackingType)
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
			"summary": map[string]any{"data_stored_on_server": privacy.Data.StoredOnServer, "data_sold": privacy.Data.Sold, "user_control": userControl},
			"cookies": map[string]any{
				"essential":   map[string]any{"enabled": true, "description": privacy.Cookies.Essential.Description},
				"preferences": map[string]any{"enabled": privacy.Cookies.Preferences.Enabled, "description": privacy.Cookies.Preferences.Description},
				"analytics":   map[string]any{"enabled": privacy.Cookies.Analytics.Enabled, "description": analytics},
			},
			"data":        map[string]any{"sold": privacy.Data.Sold, "stored_on_server": privacy.Data.StoredOnServer, "sharing": privacy.Data.Sharing},
			"tracking":    map[string]any{"enabled": trackingType != "" && trackingType != "none" && privacy.Cookies.Analytics.Enabled, "type": trackingType, "type_name": trackingTypeName},
			"retention":   map[string]any{"period": retentionPeriod, "export_available": privacy.Retention.ExportAvailable, "deletion_available": privacy.Retention.DeletionAvailable},
			"third_party": map[string]any{"services": thirdParty},
			"ccpa":        map[string]any{"applicable": privacy.Data.Sold, "opt_out_url": "/server/privacy#ccpa-opt-out", "user_opted_out": ccpaOptOut},
			"content":     map[string]string{"consent_message": consent, "data_usage": usage},
		}})
		return
	}
	consentState := readCookieConsent(r)
	if signalState.OptOut() {
		consentState.Preferences = false
		consentState.Analytics = false
	}
	data := privacyPageTemplateData{
		Lang:                  lang,
		CSRF:                  csrfToken(w, r),
		Consent:               consentState,
		GPCNotice:             signalState.GPC,
		DNTNotice:             signalState.DNT,
		ConsentMessage:        consent,
		EssentialDescription:  privacy.Cookies.Essential.Description,
		PreferenceDescription: privacy.Cookies.Preferences.Description,
		AnalyticsDescription:  analytics,
		Usage:                 usage,
		StoredOnServer:        privacy.Data.StoredOnServer,
		RetentionPeriod:       retentionPeriod,
		ExportAvailable:       privacy.Retention.ExportAvailable,
		DeletionAvailable:     privacy.Retention.DeletionAvailable,
	}
	for _, sharing := range privacy.Data.Sharing {
		data.Sharing = append(data.Sharing, privacySharingTemplateRow{Condition: sharing.Condition, When: sharing.When, Data: sharing.Data})
	}
	for _, service := range privacy.ThirdParty.Services {
		policyURL := ""
		if safeOperatorURL(service.PolicyURL, false) {
			policyURL = service.PolicyURL
		}
		data.ThirdParty = append(data.ThirdParty, privacyServiceTemplateRow{Name: service.Name, Purpose: service.Purpose, DataSent: service.DataSent, PolicyURL: policyURL})
	}
	if privacy.Data.Sold {
		data.Sold = true
		data.CCPAChoice, data.CCPAButtonKey = "opt-out", "web.privacy.do_not_sell"
		if ccpaOptOut {
			data.CCPAChoice, data.CCPAButtonKey = "opt-in", "web.privacy.opt_back_in"
		}
	}
	data.Extension = operatorHTML(r, cfg, "privacy")
	body, renderErr := renderPageTemplate(r, "template/page/privacy.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	dialogs, renderErr := renderPageTemplate(r, "template/page/privacy.tmpl", "dialogs", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "web.shell.privacy", nil), Lead: i18n.T(lang, "web.privacy.lead", nil), Body: body, Dialogs: dialogs})
}

func localizedRetentionPeriod(value any, language string) string {
	if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
		return text
	}
	if translations, ok := value.(map[string]any); ok {
		if text, ok := translations[language].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
		if text, ok := translations["default"].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	if translations, ok := value.(map[string]string); ok {
		if text := translations[language]; strings.TrimSpace(text) != "" {
			return text
		}
		if text := translations["default"]; strings.TrimSpace(text) != "" {
			return text
		}
	}
	return i18n.T(language, "privacy.retention.period", nil)
}

func (s *Server) handleTerms(w http.ResponseWriter, r *http.Request) {
	cfg := s.configSnapshot()
	lang := i18n.FromContext(r.Context())
	entry := cfg.Server.Branding.Content.Terms
	if strings.HasPrefix(r.URL.Path, "/api/") {
		content := resolveOperatorBody(entry.Body, i18n.FromContext(r.Context()))
		if content == "" {
			content = strings.Join(localizedStrings(lang, "web.terms.paragraph", 6), "\n\n")
		}
		format := entry.Format
		if format == "" {
			format = "markdown"
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"title": i18n.T(lang, "web.terms.title", nil), "content": content, "format": format}})
		return
	}
	if custom := operatorHTML(r, cfg, "terms"); custom != "" {
		custom = template.HTML(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(string(custom), "<h1>", "<h2>"), "<h1 ", "<h2 "), "</h1>", "</h2>"))
		body, err := renderPageTemplate(r, "template/page/operator_content.tmpl", "content", struct {
			Heading string
			Content template.HTML
		}{i18n.T(lang, "web.terms.heading", nil), custom})
		if err != nil {
			s.renderFallbackError(w, r, http.StatusInternalServerError)
			return
		}
		s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "web.terms.title", nil), Lead: i18n.T(lang, "web.terms.lead", nil), Body: body})
		return
	}
	s.writePublicPage(w, r, publicPage{
		Title:        i18n.T(lang, "web.terms.title", nil),
		Lead:         i18n.T(lang, "web.terms.lead", nil),
		SectionTitle: i18n.T(lang, "web.terms.heading", nil),
		ContentName:  "terms",
		Paragraphs:   localizedStrings(lang, "web.terms.paragraph", 6),
	})
}

func (s *Server) handleHealthPage(w http.ResponseWriter, r *http.Request) {
	response, healthy := s.buildHealthResponse()
	language := i18n.FromContext(r.Context())
	applyHealthBranding(&response, s.configSnapshot(), language)
	localizeHealthMaintenance(&response, language)
	status := http.StatusOK
	if !healthy {
		status = http.StatusServiceUnavailable
	}
	s.writePublicPageStatus(w, r, status, publicPage{
		Title:       fmt.Sprintf("%s - %s", response.Project.Name, i18n.T(i18n.FromContext(r.Context()), "web.health.page_title", nil)),
		PageHeading: response.Project.Name,
		Lead:        response.Project.Tagline,
		Description: response.Project.Description,
		Health:      &response,
		RefreshURL:  r.URL.RequestURI(),
	})
}

type StartupMaintenancePage struct {
	Version     string
	BuildDate   string
	Commit      string
	Reason      string
	Message     string
	Since       time.Time
	Attempts    int
	MaxAttempts int
	LastAttempt *time.Time
	NextAttempt *time.Time
}

// WriteStartupMaintenanceHealthPage renders the shared health page before the
// regular Server can be created around an initialized database.
func WriteStartupMaintenanceHealthPage(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig, data StartupMaintenancePage) {
	instance, health := startupMaintenanceHealth(cfg, data)
	lang := i18n.FromContext(r.Context())
	page := publicPage{
		Title:       fmt.Sprintf("%s - %s", health.Project.Name, i18n.T(lang, "web.health.page_title", nil)),
		PageHeading: health.Project.Name,
		Lead:        i18n.T(lang, "errors.service_unavailable", nil),
		Description: health.Project.Description,
		Health:      &health,
		RefreshURL:  r.URL.RequestURI(),
		NoIndex:     true,
	}
	instance.writePublicPageStatus(w, r, http.StatusServiceUnavailable, page)
}

// WriteStartupMaintenanceHealthText renders the frontend text representation
// before the regular Server can be created around an initialized database.
func WriteStartupMaintenanceHealthText(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig, data StartupMaintenancePage) {
	_, health := startupMaintenanceHealth(cfg, data)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	writeHealthFrontendText(w, r, i18n.FromContext(r.Context()), health)
}

func startupMaintenanceHealth(cfg *config.ServerConfig, data StartupMaintenancePage) (*Server, healthResponse) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if data.Since.IsZero() {
		data.Since = time.Now().UTC()
	}
	branding := cfg.Server.Branding
	if branding.Title == "" {
		branding = config.DefaultConfig().Server.Branding
	}
	version := strings.TrimSpace(data.Version)
	if version == "" {
		version = "devel"
	}
	commit := strings.TrimSpace(data.Commit)
	if len(commit) > 7 {
		commit = commit[:7]
	}
	buildDate := strings.TrimSpace(data.BuildDate)
	if parsed, err := time.Parse(time.RFC3339, buildDate); err == nil {
		buildDate = parsed.UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	startedAt := data.Since
	instance := &Server{config: cfg, version: version, buildDate: buildDate, commit: commit, startedAt: startedAt}
	maintenance := &healthMaintenance{Reason: data.Reason, Message: data.Message, Since: data.Since.UTC().Format(time.RFC3339)}
	maintenance.SelfHealing.Enabled = data.MaxAttempts == 0 || data.Attempts < data.MaxAttempts
	maintenance.SelfHealing.Exhausted = data.MaxAttempts > 0 && data.Attempts >= data.MaxAttempts
	maintenance.SelfHealing.Attempts = data.Attempts
	maintenance.SelfHealing.LastAttempt = data.LastAttempt
	if !maintenance.SelfHealing.Exhausted {
		maintenance.SelfHealing.NextAttempt = data.NextAttempt
	}
	health := healthResponse{
		Project: healthProject{
			Name:        branding.Title,
			Tagline:     config.ResolveBrandingText(branding.Tagline, cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.DefaultLanguage),
			Description: config.ResolveBrandingText(branding.Description, cfg.Server.I18N.DefaultLanguage, cfg.Server.I18N.DefaultLanguage),
		},
		Status:        "maintenance",
		Version:       version,
		GoVersion:     runtime.Version(),
		Build:         healthBuild{Commit: commit, Date: buildDate},
		Uptime:        compactDuration(time.Since(startedAt)),
		UptimeDisplay: humanDuration(time.Since(startedAt)),
		Mode:          mode.GetAppModeString(),
		DBType:        "sqlite",
		DBLocality:    "local",
		Timestamp:     time.Now().UTC().Truncate(time.Second),
		Features: healthFeatures{
			Tor:      healthTor{State: "disabled", Status: "disabled"},
			I2P:      healthI2P{State: "disabled", Status: "disabled", Provider: "none"},
			GeoIP:    "active",
			Zipcodes: true,
		},
		Checks:      healthChecks{Database: "error", Cache: "ok", Disk: "ok", Scheduler: "ok", Zipcodes: "ok"},
		Stats:       healthStats{ActiveConns: 1},
		Maintenance: maintenance,
	}
	health.DBType, health.DBLocality = databaseHealthMetadata(cfg.Server.Database.Driver, cfg.Server.Database.URL)
	return instance, health
}

// WriteStartupMaintenanceErrorPage renders a normal shared-shell error page
// while the database is unavailable and the regular Server is not available.
func WriteStartupMaintenanceErrorPage(w http.ResponseWriter, r *http.Request, cfg *config.ServerConfig) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	branding := cfg.Server.Branding
	if branding.Title == "" {
		branding = config.DefaultConfig().Server.Branding
	}
	language := i18n.FromContext(r.Context())
	heading := i18n.T(language, "health.unhealthy", nil)
	instance := &Server{config: cfg, version: "devel"}
	instance.writePublicPageStatus(w, r, http.StatusServiceUnavailable, publicPage{
		Title:       fmt.Sprintf("%s - %s", branding.Title, i18n.T(language, "web.error.service_unavailable", nil)),
		PageHeading: heading,
		Lead:        i18n.T(language, "errors.service_unavailable", nil),
		Description: config.ResolveBrandingText(branding.Description, language, cfg.Server.I18N.DefaultLanguage),
		NoIndex:     true,
	})
}

func (s *Server) writePublicPage(w http.ResponseWriter, r *http.Request, page publicPage) {
	s.writePublicPageStatus(w, r, http.StatusOK, page)
}

func (s *Server) writeRequestError(w http.ResponseWriter, r *http.Request, status int, message string) {
	csrfFailure := strings.EqualFold(strings.TrimSpace(message), "Invalid CSRF token")
	if csrfFailure {
		if err := s.db.RecordAuditEventFromSourceWithUserAgent("security", "security.csrf_failure", auditRequestSource(r), requestIP(r.RemoteAddr), r.UserAgent(), "endpoint", r.URL.Path, map[string]any{"reason": "invalid_token"}, false); err != nil {
			log.Printf("WARN could not record CSRF audit event")
		}
	}
	lang := i18n.FromContext(r.Context())
	message = localizeRequestError(lang, message)
	if status >= http.StatusBadRequest || s.configSnapshot().Server.SEO.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	code := http.StatusText(status)
	if csrfFailure {
		code = "CSRF_FAILED"
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		if csrfFailure {
			respondJSON(w, status, map[string]any{"ok": false, "error": code, "message": message})
			return
		}
		respondJSON(w, status, map[string]any{"ok": false, "error": strings.ToUpper(strings.ReplaceAll(code, " ", "_")), "message": message, "details": map[string]any{}})
		return
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if accept == "" || strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*") {
		code = localizedHTTPStatus(lang, status, code)
		if status == http.StatusBadRequest {
			r = withVisitorFlashMessage(r, visitorFlashMessage{Type: "error", Text: message})
			message = ""
			w.Header().Set("Cache-Control", "no-store")
		}
		content, err := renderPageTemplate(r, "template/page/error.tmpl", "content", struct {
			Lang       string
			StatusCode int
			StatusText string
			Message    string
		}{Lang: lang, StatusCode: status, StatusText: code, Message: message})
		if err != nil {
			renderFallbackErrorResponse(w, r, status)
			return
		}
		s.writePublicPageStatus(w, r, status, publicPage{Title: code, PageHeading: fmt.Sprintf("%d %s", status, code), Body: content})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintln(w, message)
}

func localizeRequestError(lang, message string) string {
	keys := map[string]string{
		"The requested page was not found.":                     "web.error.not_found",
		"Invalid CSRF token":                                    "web.error.invalid_csrf",
		"Invalid announcement":                                  "web.error.invalid_announcement",
		"Brand image unavailable":                               "web.error.brand_image_unavailable",
		"Contact reporting is temporarily unavailable.":         "web.error.contact_unavailable",
		"Security acknowledgments are temporarily unavailable.": "web.error.acknowledgments_unavailable",
		"The report status is temporarily unavailable.":         "web.error.report_status_unavailable",
		"Invalid boolean preference":                            "web.error.invalid_preference",
		"Invalid consent choice":                                "web.error.invalid_consent",
		"Invalid opt-out choice":                                "web.error.invalid_opt_out",
		"Use the Authorization bearer header":                   "web.error.use_bearer_header",
		"An internal error occurred. Please try again later.":   "web.error.internal_error",
		"Token not found":                                       "web.error.token_not_found",
		"Token rotation is temporarily unavailable":             "web.error.token_rotation_unavailable",
		"A valid token name is required":                        "web.error.token_name_required",
		"A valid token expiry is required":                      "web.error.token_expiry_required",
		"Token issuance is temporarily unavailable":             "web.error.token_issuance_unavailable",
	}
	if key, ok := keys[message]; ok {
		return i18n.T(lang, key, nil)
	}
	return message
}

func localizedHTTPStatus(lang string, status int, fallback string) string {
	keys := map[int]string{
		http.StatusBadRequest:          "web.error.status_bad_request",
		http.StatusUnauthorized:        "web.error.status_unauthorized",
		http.StatusForbidden:           "web.error.status_forbidden",
		http.StatusNotFound:            "web.error.status_not_found",
		http.StatusTooManyRequests:     "web.error.status_too_many_requests",
		http.StatusInternalServerError: "web.error.status_internal_error",
		http.StatusServiceUnavailable:  "web.error.status_unavailable",
	}
	if key, ok := keys[status]; ok {
		return i18n.T(lang, key, nil)
	}
	return fallback
}

func (s *Server) writePublicPageStatus(w http.ResponseWriter, r *http.Request, status int, page publicPage) {
	cfg := s.configSnapshot()
	seo := cfg.Server.SEO
	if status >= http.StatusBadRequest {
		page.NoIndex = true
	}
	page.NoIndex = page.NoIndex || seo.NoIndex
	page.Theme = themeForRequest(r)
	page.NextTheme = nextTheme(page.Theme)
	page.RuntimeCSSStamp = runtimeCSSStamp(s.version, s.commit, cfg.Server.Notifications.WebUI, cfg.Web.UI.Accent)
	page.ToastPosition = cfg.Server.Notifications.WebUI.Position
	page.ToastDuration = cfg.Server.Notifications.WebUI.Duration
	page.ToastWarningDuration = cfg.Server.Notifications.WebUI.WarningDuration
	page.Lang, page.LanguageName, page.Dir = languageDisplay(r)
	page.TimeZone = i18n.RequestTimeZone(r)
	if config.IsTruthy(r.URL.Query().Get("consent_required")) {
		page.PreferenceNotice = true
		page.PreferenceNoticeText = i18n.T(page.Lang, "preferences.consent_required", nil)
		page.PreferenceNoticeLink = i18n.T(page.Lang, "preferences.manage_consent", nil)
	}
	switch page.Breadcrumb {
	case "/server/preferences":
		page.BreadcrumbLabel = i18n.T(page.Lang, "nav.back_to_preferences", nil)
	case "/server/security":
		page.BreadcrumbLabel = i18n.T(page.Lang, "nav.back_to_security", nil)
	case "/server/help":
		page.BreadcrumbLabel = i18n.T(page.Lang, "nav.back_to_help", nil)
	}
	page.CSRFToken = csrfToken(w, r)
	page.CurrentPath = r.URL.Path
	cleanPath := strings.TrimSuffix(page.CurrentPath, "/")
	page.SuppressHeaderThemeToggle = strings.HasSuffix(cleanPath, "/server/preferences")
	page.Announcements = s.activeAnnouncements(r, page.CurrentPath, page.CSRFToken)
	if isTorRequest(r) {
		page.CanonicalURL = BuildURL(r, r.URL.Path)
	} else {
		page.CanonicalURL = seoCanonicalURL(r, seo.Canonical)
	}
	if page.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	page.ConsentCSRF = page.CSRFToken
	page.ConsentRedirect = r.URL.RequestURI()
	consentConfig := cfg.Server.Privacy
	page.ConsentMessage = consentConfig.Consent.Message
	if consentConfig.Data.Sold {
		page.ConsentMessage = consentConfig.Consent.MessageIfSold
	}
	page.ConsentPolicyText = consentConfig.Consent.Policy.Text
	page.ConsentPolicyURL = consentConfig.Consent.Policy.URL
	page.ConsentAccept = consentConfig.Consent.Buttons.Accept
	page.ConsentDecline = consentConfig.Consent.Buttons.Decline
	page.ConsentManage = consentConfig.Consent.PreferencesText
	page.ConsentShowManage = consentConfig.Consent.ShowPreferences
	page.PrivacyDataSold = consentConfig.Data.Sold
	localizedConsent := localizeConsentPresentation(consentPresentation{Message: page.ConsentMessage, PolicyText: page.ConsentPolicyText, PolicyURL: page.ConsentPolicyURL, Accept: page.ConsentAccept, Decline: page.ConsentDecline, Manage: page.ConsentManage, ShowManage: page.ConsentShowManage, Sold: page.PrivacyDataSold}, page.Lang)
	page.ConsentMessage = localizedConsent.Message
	page.ConsentPolicyText = localizedConsent.PolicyText
	page.ConsentAccept = localizedConsent.Accept
	page.ConsentDecline = localizedConsent.Decline
	page.ConsentManage = localizedConsent.Manage
	page.Consent = localizedConsent
	if consentConfig.Consent.ShowUntilAcknowledged {
		if cookie, err := r.Cookie("cookie_consent"); err != nil || !validConsentCookie(cookie.Value) {
			page.ConsentNeeded = true
		}
	}
	page.PreferenceConsent = readCookieConsent(r).Preferences
	page.ConsentVariant = "unset"
	if cookie, err := r.Cookie("cookie_consent"); err == nil {
		page.ConsentVariant = cookie.Value
	}
	page.BrandHeader = operatorHTML(r, cfg, "header")
	page.BrandFooter = operatorHTML(r, cfg, "footer")
	page.BrandTitle = cfg.Server.Branding.Title
	if page.BrandTitle == "" {
		page.BrandTitle = config.DefaultConfig().Server.Branding.Title
	}
	page.BrandLogoURL = brandingLogoURL(r, cfg)
	page.FaviconURL = requestPath(r, "/favicon.ico")
	page.OperatorContent = operatorHTML(r, cfg, page.ContentName)
	page.NoIndex = page.NoIndex || !seoPageIsIndexable(r.URL.Path, cfg)
	if page.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	page.SEO = renderSEOData(r, cfg, page.NoIndex)
	page.SEOPageTitle = seoBrowserTitle(cfg, i18n.FromContext(r.Context()))
	page.BuildStamp = s.version + "-" + s.commit
	page.Version = s.version
	page.BuildDate = s.buildDate
	if status == http.StatusOK && analyticsAllowed(r, cfg) {
		if tracker, ok := analyticsTrackerFor(cfg.Server.Tracking, requestPath(r, "/server/tracking.js")); ok {
			page.TrackingTags = tracker.tags
			page.TrackingNoscript = tracker.noscript
		}
	}
	if page.Format == "" {
		page.Format = "markdown"
	}
	if page.Content == "" {
		page.Content = strings.Join(page.Paragraphs, "\n\n")
	}
	page.Content = strings.ReplaceAll(page.Content, "/api/v1", s.apiBasePath())
	for index := range page.Paragraphs {
		page.Paragraphs[index] = strings.ReplaceAll(page.Paragraphs[index], "/api/v1", s.apiBasePath())
	}
	apiPath := strings.HasPrefix(r.URL.Path, "/api/")
	format := frontendPageFormat(r)
	if apiPath && format != "text" {
		format = "json"
	}
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		if status >= http.StatusBadRequest {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "SERVICE_UNAVAILABLE", "message": i18n.T(page.Lang, "web.error.service_unavailable", nil)})
			return
		}
		payload, err := json.Marshal(map[string]any{"ok": true, "data": page})
		if err == nil {
			if isTorRequest(r) {
				payload = rewriteClearnetHosts(payload, cfg, s.torHealthSnapshot().Hostname, cfg.Tor.ContactEmail)
			}
			_, _ = w.Write(append(payload, '\n'))
		}
		return
	}
	if format == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		if status >= http.StatusBadRequest {
			_, _ = fmt.Fprintln(w, i18n.T(page.Lang, "web.error.service_unavailable", nil))
			return
		}
		_, _ = fmt.Fprintln(w, page.Title)
		for _, paragraph := range page.Paragraphs {
			_, _ = fmt.Fprintln(w, paragraph)
		}
		for _, feature := range page.Features {
			_, _ = fmt.Fprintf(w, "- %s\n", feature)
		}
		for _, attribution := range page.Attributions {
			_, _ = fmt.Fprintln(w, attribution)
		}
		for _, link := range page.Links {
			_, _ = fmt.Fprintf(w, "%s: %s\n", link.Label, link.Href)
		}
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	offlineRequest := r
	if r.Method == http.MethodHead {
		offlineRequest = r.Clone(r.Context())
		offlineRequest.Method = http.MethodGet
	}
	offlineEligible := offlineCacheEligible(offlineRequest, page, status)
	if offlineEligible {
		page.OfflineVariant = offlineVariantForRequest(r, page)
	}
	var rendered bytes.Buffer
	if err := publicPageTemplate.ExecuteTemplate(&rendered, "base", pageTemplateData(r, page)); err != nil {
		s.renderFallbackError(w, r, status)
		return
	}
	if isTorRequest(r) {
		renderedBytes := rewriteClearnetHosts(rendered.Bytes(), cfg, s.torHealthSnapshot().Hostname, cfg.Tor.ContactEmail)
		rendered.Reset()
		_, _ = rendered.Write(renderedBytes)
	}
	if r.Method == http.MethodGet && offlineEligible && page.OfflineVariant != "" {
		w.Header().Set("X-Offline-Cache", "public")
		w.Header().Set("X-Offline-Variant", page.OfflineVariant)
		addVaryHeader(w.Header(), "Cookie")
		addVaryHeader(w.Header(), "Accept-Language")
	}
	s.setHTMLResponseHeaders(w, r, status)
	w.WriteHeader(status)
	_, _ = w.Write(rendered.Bytes())
}

func offlineCacheEligible(r *http.Request, page publicPage, status int) bool {
	if status != http.StatusOK || r.Method != http.MethodGet || isTorRequest(r) || len(page.Announcements) > 0 || hasPrivateCacheCookie(r) || hasVisitorFlash(r) {
		return false
	}
	for key := range r.URL.Query() {
		if key != "lang" {
			return false
		}
	}
	switch r.URL.Path {
	case "/server/about", "/server/help":
		return true
	default:
		return false
	}
}

func offlineVariantForRequest(r *http.Request, page publicPage) string {
	consent := readCookieConsent(r)
	signals := privacySignalsForRequest(r)
	if signals.OptOut() {
		consent.Preferences = false
		consent.Analytics = false
	}
	acknowledged := "0"
	if cookie, err := r.Cookie("cookie_consent"); err == nil && validConsentCookie(cookie.Value) {
		acknowledged = "1"
	}
	ccpa := "0"
	if signals.GPC {
		ccpa = "1"
	} else if cookie, err := r.Cookie("ccpa_opt_out"); err == nil && config.IsTruthy(cookie.Value) {
		ccpa = "1"
	}
	gpc := "0"
	if signals.GPC {
		gpc = "1"
	}
	dnt := "0"
	if signals.DNT {
		dnt = "1"
	}
	consentVariant := fmt.Sprintf("s%se%dp%da%dc%sg%sd%s", acknowledged, boolDigit(consent.Essential), boolDigit(consent.Preferences), boolDigit(consent.Analytics), ccpa, gpc, dnt)
	variant := strings.Join([]string{page.Theme, page.Lang, consentVariant}, ".")
	if !offlineVariantPattern.MatchString(variant) {
		return ""
	}
	return variant
}

func boolDigit(value bool) int {
	if value {
		return 1
	}
	return 0
}

func hasVisitorFlash(r *http.Request) bool {
	if _, ok := r.Context().Value(visitorFlashContextKey{}).(visitorFlashMessage); ok {
		return true
	}
	_, err := r.Cookie(visitorFlashCookie)
	return err == nil
}

func hasPrivateCacheCookie(r *http.Request) bool {
	for _, cookie := range r.Cookies() {
		name := strings.ToLower(cookie.Name)
		if cookie.Name == ownerTokenCookie || cookie.Name == tokenViewCookie || strings.Contains(name, "session") || strings.Contains(name, "owner") || strings.Contains(name, "auth") {
			return true
		}
	}
	return false
}

func rewriteClearnetHosts(content []byte, cfg *config.ServerConfig, onion, allowedEmail string) []byte {
	projectLinks := regexp.MustCompile(`(?i)https?://github\.com/apimgr/zipcodes[^\s"'<>)]*`)
	content = projectLinks.ReplaceAll(content, nil)
	emails := regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
	content = emails.ReplaceAllFunc(content, func(value []byte) []byte {
		if strings.EqualFold(string(value), strings.TrimSpace(allowedEmail)) {
			return value
		}
		return nil
	})
	for _, host := range clearnetHosts(cfg) {
		content = bytes.ReplaceAll(content, []byte(host), []byte(onion))
		content = bytes.ReplaceAll(content, []byte(strings.ToUpper(host)), []byte(onion))
	}
	return content
}

func clearnetHosts(cfg *config.ServerConfig) []string {
	hosts := []string{}
	if cfg != nil {
		if host := strings.TrimSpace(cfg.Server.FQDN); host != "" {
			hosts = appendUnique(hosts, host)
		}
		if canonical := strings.TrimSpace(cfg.Server.SEO.Canonical); canonical != "" {
			if parsed, err := url.Parse(canonical); err == nil && parsed.Hostname() != "" {
				hosts = appendUnique(hosts, parsed.Hostname())
			}
		}
	}
	for _, host := range strings.FieldsFunc(os.Getenv("DOMAIN"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		host = strings.TrimSpace(host)
		hosts = appendUnique(hosts, host)
	}
	return hosts
}

func seoCanonicalURL(r *http.Request, configuredBase string) string {
	if configuredBase == "" {
		return BuildURL(r, r.URL.Path)
	}
	return strings.TrimRight(configuredBase, "/") + r.URL.EscapedPath()
}

func brandingLogoURL(r *http.Request, cfg *config.ServerConfig) string {
	return requestPath(r, "/server/branding/logo")
}

func seoBrowserTitle(cfg *config.ServerConfig, lang string) string {
	title := strings.TrimSpace(cfg.Server.Branding.Title)
	if title == "" {
		title = config.DefaultConfig().Server.Branding.Title
	}
	tagline := strings.TrimSpace(config.ResolveBrandingText(cfg.Server.Branding.Tagline, lang, cfg.Server.I18N.DefaultLanguage))
	if tagline == "" {
		return title
	}
	separator := cfg.Server.SEO.TitleSeparator
	if separator == "" || utf8.RuneCountInString(separator) > 8 {
		separator = " - "
	}
	return title + separator + tagline
}

func seoPageIsIndexable(path string, cfg *config.ServerConfig) bool {
	switch path {
	case "/", "/search", "/server/about", "/server/help", "/server/privacy", "/server/terms",
		"/server/security", "/server/security/policy", "/server/security/thanks", "/server/dpo",
		"/server/docs/swagger", "/server/docs/graphql":
		return true
	default:
		for _, page := range registeredPages("/server/help", cfg) {
			if page.Path == path {
				return true
			}
		}
		return false
	}
}

func (s *Server) seoRobotsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.configSnapshot()
		if cfg.Server.SEO.NoIndex || !seoPageIsIndexable(r.URL.Path, cfg) {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		next.ServeHTTP(w, r)
	})
}

func renderSEOData(r *http.Request, cfg *config.ServerConfig, noIndex bool) seoTemplateData {
	title := strings.TrimSpace(cfg.Server.Branding.Title)
	if title == "" {
		title = config.DefaultConfig().Server.Branding.Title
	}
	lang := i18n.FromContext(r.Context())
	description := strings.TrimSpace(config.ResolveBrandingText(cfg.Server.Branding.Description, lang, cfg.Server.I18N.DefaultLanguage))
	if description == "" {
		description = strings.TrimSpace(config.ResolveBrandingText(cfg.Server.Branding.Tagline, lang, cfg.Server.I18N.DefaultLanguage))
	}
	canonical := seoCanonicalURL(r, cfg.Server.SEO.Canonical)
	robots := "index,follow"
	if noIndex || cfg.Server.SEO.NoIndex || !seoPageIsIndexable(r.URL.Path, cfg) {
		robots = "noindex,nofollow"
	}
	data := seoTemplateData{Description: description, Keywords: strings.Join(cfg.Server.SEO.Keywords, ", "), Author: strings.TrimSpace(cfg.Server.SEO.Author), Robots: robots, Canonical: canonical, CSPNonce: cspNonceFromRequest(r)}
	metaCount := 0
	for _, name := range sortedSEOKeys(cfg.Server.SEO.MetaTags) {
		if metaCount >= 20 {
			break
		}
		value := cfg.Server.SEO.MetaTags[name]
		if !seoMetaNamePattern.MatchString(name) || value == "" || isGeneratedSEOMetaName(name) {
			continue
		}
		metaCount++
		data.MetaTags = append(data.MetaTags, seoMetaTag{Key: name, Value: value})
	}
	data.MetaTags = append(data.MetaTags, verificationMetaTags(cfg.Server.SEO.Verification)...)
	ogImageURL := ""
	if strings.TrimSpace(cfg.Server.SEO.OGImage) != "" {
		ogImageURL = BuildURL(r, "/server/branding/og-image")
	}
	if cfg.Server.SEO.OpenGraph.Enabled {
		data.MetaTags = append(data.MetaTags,
			seoMetaTag{Key: "og:title", Value: title, Property: true},
			seoMetaTag{Key: "og:description", Value: description, Property: true},
		)
		if ogImageURL != "" {
			data.MetaTags = append(data.MetaTags, seoMetaTag{Key: "og:image", Value: ogImageURL, Property: true})
		}
		ogType := cfg.Server.SEO.OpenGraph.Type
		if ogType == "" {
			ogType = "website"
		}
		siteName := cfg.Server.SEO.OpenGraph.SiteName
		if siteName == "" {
			siteName = title
		}
		data.MetaTags = append(data.MetaTags,
			seoMetaTag{Key: "og:type", Value: ogType, Property: true},
			seoMetaTag{Key: "og:url", Value: canonical, Property: true},
			seoMetaTag{Key: "og:site_name", Value: siteName, Property: true},
		)
	}
	if cfg.Server.SEO.Twitter.Enabled {
		card := cfg.Server.SEO.Twitter.Card
		if card == "" {
			card = "summary_large_image"
		}
		data.MetaTags = append(data.MetaTags, seoMetaTag{Key: "twitter:card", Value: card}, seoMetaTag{Key: "twitter:title", Value: title})
		if description != "" {
			data.MetaTags = append(data.MetaTags, seoMetaTag{Key: "twitter:description", Value: description})
		}
		if ogImageURL != "" {
			data.MetaTags = append(data.MetaTags, seoMetaTag{Key: "twitter:image", Value: ogImageURL})
		}
		if handle := strings.TrimSpace(cfg.Server.SEO.TwitterHandle); handle != "" {
			data.MetaTags = append(data.MetaTags, seoMetaTag{Key: "twitter:site", Value: handle})
		}
		if creator := strings.TrimSpace(cfg.Server.SEO.Twitter.Creator); creator != "" {
			data.MetaTags = append(data.MetaTags, seoMetaTag{Key: "twitter:creator", Value: creator})
		}
	}
	if !noJSHTMLRequest(r) {
		structured, _ := json.Marshal(seoStructuredData{Context: "https://schema.org", Type: "WebSite", Name: title, Description: description, URL: BuildURL(r, r.URL.Path)})
		data.Structured = template.JS(structured)
	}
	return data
}

func sortedSEOKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func isGeneratedSEOMetaName(name string) bool {
	switch strings.ToLower(name) {
	case "description", "keywords", "author", "robots", "viewport":
		return true
	default:
		return false
	}
}

func verificationMetaTags(verification config.SEOVerificationConfig) []seoMetaTag {
	providerTags := []struct {
		name, value string
		max         int
	}{
		{"google-site-verification", verification.Google, 43},
		{"msvalidate.01", verification.Bing, 32},
		{"yandex-verification", verification.Yandex, 32},
		{"baidu-site-verification", verification.Baidu, 32},
		{"p:domain_verify", verification.Pinterest, 32},
		{"fb:domain_verification", verification.Facebook, 64},
	}
	tags := make([]seoMetaTag, 0, len(providerTags)+len(verification.Custom))
	for _, tag := range providerTags {
		if len(tag.value) == 0 || len(tag.value) > tag.max || !seoProviderVerificationPatterns[tag.name].MatchString(tag.value) {
			continue
		}
		tags = append(tags, seoMetaTag{Key: tag.name, Value: tag.value, Property: tag.name == "fb:domain_verification"})
	}
	for _, tag := range verification.Custom {
		if (tag.Name == "") == (tag.Property == "") || tag.Content == "" || utf8.RuneCountInString(tag.Content) > 256 {
			continue
		}
		key := tag.Name
		property := false
		if tag.Property != "" {
			key, property = tag.Property, true
		}
		if seoVerificationPattern.MatchString(key) {
			tags = append(tags, seoMetaTag{Key: key, Value: tag.Content, Property: property})
		}
	}
	return tags
}

func frontendPageFormat(r *http.Request) string {
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") {
		return "json"
	}
	if strings.Contains(accept, "text/html") {
		return "html"
	}
	if strings.Contains(accept, "text/plain") {
		return "text"
	}
	if isOurCLIClient(r.UserAgent()) {
		return "json"
	}
	if isTextBrowser(r.UserAgent()) {
		return "html"
	}
	if isNonInteractiveClient(r.UserAgent()) {
		return "text"
	}
	return "html"
}

func languageDisplay(r *http.Request) (code, nativeName, direction string) {
	code = i18n.FromContext(r.Context())
	return code, i18n.NativeName(code), i18n.Direction(code)
}

func localizedStrings(lang, prefix string, count int) []string {
	values := make([]string, count)
	for index := range values {
		values[index] = i18n.T(lang, fmt.Sprintf("%s.%d", prefix, index+1), nil)
	}
	return values
}

func localizedHelpParagraphs(lang, exampleURL string) []string {
	paragraphs := localizedStrings(lang, "web.help.paragraph", 7)
	paragraphs[5] = i18n.T(lang, "web.help.paragraph.6", map[string]any{"url": exampleURL})
	return paragraphs
}

func themeClass(theme string) string {
	if theme != "dark" && theme != "light" && theme != "auto" {
		theme = "dark"
	}
	return "theme-" + theme
}

func humanBuildDateInZone(lang, value, zone string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return i18n.FormatTimeInZone(parsed, lang, zone)
		}
	}
	return i18n.T(lang, "web.health.build_unavailable", nil)
}

func formatHealthTime(lang string, value time.Time, zone string) string {
	return i18n.FormatTimeInZone(value, lang, zone)
}

func templateTimeZone(value any) string {
	if zone, ok := value.(string); ok && strings.TrimSpace(zone) != "" {
		return zone
	}
	return i18n.RequestTimeZone(nil)
}

func humanTimestamp(lang, value, zone string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return i18n.FormatTimeInZone(parsed, lang, zone)
		}
	}
	return value
}

func formatCount(value any) string {
	text := fmt.Sprint(value)
	if strings.HasPrefix(text, "-") {
		return "-" + formatCount(strings.TrimPrefix(text, "-"))
	}
	if len(text) <= 3 {
		return text
	}
	var result strings.Builder
	for index, character := range text {
		if index > 0 && (len(text)-index)%3 == 0 {
			result.WriteByte(',')
		}
		result.WriteRune(character)
	}
	return result.String()
}

func healthStatusClass(status string) string {
	switch status {
	case "healthy":
		return "status-ok"
	case "degraded":
		return "status-warning"
	case "restart_required":
		return "status-warning"
	default:
		return "status-error"
	}
}

func checkStatusClass(status string) string {
	switch status {
	case "ok", "healthy":
		return "status-ok"
	case "degraded":
		return "status-warning"
	default:
		return "status-error"
	}
}

func healthModeBadge(mode string) string {
	switch mode {
	case "production":
		return "ok"
	case "development", "test":
		return "info"
	default:
		return "neutral"
	}
}

func localizedHealthValue(lang, value string) string {
	if strings.HasSuffix(value, " [debugging]") {
		base := strings.TrimSuffix(value, " [debugging]")
		return localizedHealthValue(lang, base) + " (" + i18n.T(lang, "web.health.debugging", nil) + ")"
	}
	key := "web.health." + value
	switch value {
	case "shutting_down":
		key = "web.health.shutting_down"
	case "healthy", "ok":
		key = "web.health.healthy"
	case "degraded":
		key = "web.health.degraded"
	case "maintenance":
		key = "web.health.maintenance_status"
	case "restart_required":
		key = "web.health.restart_required"
	case "unhealthy", "error", "failed":
		key = "web.health.unhealthy"
	case "server", "client", "standalone":
		key = "web.health.mode_" + value
	case "production":
		key = "web.health.mode_production"
	case "development":
		key = "web.health.mode_development"
	case "debug":
		key = "web.health.mode_debug"
	}
	return i18n.T(lang, key, nil)
}

func healthCheckLabel(lang, key string) string {
	labelKey := "web.health.check." + key
	if label := i18n.T(lang, labelKey, map[string]any{"key": key}); label != labelKey {
		return label
	}
	return i18n.T(lang, "web.health.check.unknown", map[string]any{"key": key})
}

func healthDegradedReasonLabel(lang, key string) string {
	labelKey := "web.health.degraded_reasons." + key
	if label := i18n.T(lang, labelKey, map[string]any{"key": key}); label != labelKey {
		return label
	}
	return i18n.T(lang, "web.health.check.unknown", map[string]any{"key": key})
}

func healthStatLabel(lang, key string) string {
	labelKey := "web.health.stat." + key
	if label := i18n.T(lang, labelKey, map[string]any{"key": key}); label != labelKey {
		return label
	}
	return i18n.T(lang, "web.health.stat.unknown", map[string]any{"key": key})
}

func (s *Server) setHTMLResponseHeaders(w http.ResponseWriter, r *http.Request, status int) {
	stamp := s.version + "-" + s.commit
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", `"`+stamp+`"`)
	if !isSuccessfulTopLevelDocument(r, status) {
		return
	}
	if cookie, err := r.Cookie("zipcodes_build"); err == nil && cookie.Value != stamp {
		w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
	}
	if !privacySignalsForRequest(r).OptOut() {
		http.SetCookie(w, &http.Cookie{Name: "zipcodes_build", Value: stamp, Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), SameSite: http.SameSiteLaxMode})
	}
}

func isSuccessfulTopLevelDocument(r *http.Request, status int) bool {
	if r.Method != http.MethodGet || status < http.StatusOK || status >= http.StatusMultipleChoices {
		return false
	}
	destination := strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest"))
	mode := strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode"))
	if destination == "" && mode == "" {
		return true
	}
	return destination == "document" && mode == "navigate"
}

func themeForRequest(r *http.Request) string {
	if privacySignalsForRequest(r).OptOut() {
		return configuredTheme()
	}
	cookie, err := r.Cookie("theme")
	if err == nil {
		switch cookie.Value {
		case "light", "dark", "auto":
			return cookie.Value
		}
	}
	return configuredTheme()
}

func configuredTheme() string {
	theme := config.Get().WebUI.Theme
	if theme == "light" || theme == "dark" || theme == "auto" {
		return theme
	}
	return config.DefaultConfig().WebUI.Theme
}

func nextTheme(current string) string {
	switch current {
	case "dark":
		return "light"
	case "light":
		return "auto"
	default:
		return "dark"
	}
}

type csrfContextKey struct{}

type csrfRequestState struct {
	mu    sync.Mutex
	token string
}

var csrfSecretState struct {
	sync.RWMutex
	current  []byte
	previous []byte
	until    time.Time
}

// ConfigureCSRFSecrets installs the persisted current and grace-period HMAC keys.
func ConfigureCSRFSecrets(current, previous []byte, previousUntil time.Time) {
	csrfSecretState.Lock()
	csrfSecretState.current = append([]byte(nil), current...)
	csrfSecretState.previous = append([]byte(nil), previous...)
	csrfSecretState.until = previousUntil
	csrfSecretState.Unlock()
}

func validCSRFToken(token, ownerToken string, now time.Time) bool {
	if len(token) != 86 {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 64 || base64.RawURLEncoding.EncodeToString(decoded) != token {
		return false
	}
	csrfSecretState.RLock()
	current := append([]byte(nil), csrfSecretState.current...)
	previous := append([]byte(nil), csrfSecretState.previous...)
	until := csrfSecretState.until
	csrfSecretState.RUnlock()
	if len(current) != 32 {
		return false
	}
	valid := false
	for index, key := range [][]byte{current, previous} {
		if len(key) != 32 || index == 1 && !now.Before(until) {
			continue
		}
		mac := csrfMAC(key, ownerToken, decoded[:32])
		valid = valid || subtle.ConstantTimeCompare(decoded[32:], mac) == 1
	}
	return valid
}

func validCSRFValues(cookieValue, submittedValue, ownerToken string, now time.Time) bool {
	return cookieValue != "" && subtle.ConstantTimeCompare([]byte(cookieValue), []byte(submittedValue)) == 1 && validCSRFToken(cookieValue, ownerToken, now)
}

func csrfRequestStateMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := &csrfRequestState{}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), csrfContextKey{}, state)))
	})
}

func csrfToken(w http.ResponseWriter, r *http.Request) string {
	cfg := config.Get()
	if csrfRequestBypassed(r, cfg) {
		return ""
	}
	state, _ := r.Context().Value(csrfContextKey{}).(*csrfRequestState)
	if state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.token != "" {
			return state.token
		}
	}
	ownerToken := csrfOwnerToken(r)
	if cookie, err := r.Cookie("csrf_token"); err == nil && validCSRFToken(cookie.Value, ownerToken, time.Now()) {
		if state != nil {
			state.token = cookie.Value
		}
		return cookie.Value
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	token := csrfTokenForNonce(raw[:], ownerToken)
	if token == "" {
		return ""
	}
	if state != nil {
		state.token = token
	}
	http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: token, Path: "/", MaxAge: 86400, Secure: csrfCookieSecure(r, cfg), SameSite: http.SameSiteStrictMode})
	return token
}

func csrfRequestBypassed(r *http.Request, cfg *config.ServerConfig) bool {
	if r == nil || r.URL == nil {
		return true
	}
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	if !cfg.Web.CSRF.Enabled || hasBearerAuthorization(r.Header.Get("Authorization")) {
		return true
	}
	requestPath := r.URL.Path
	if requestPath == "/api" || strings.HasPrefix(requestPath, "/api/") {
		return true
	}
	for _, pattern := range cfg.Web.CSRF.ExemptPaths {
		if matched, err := path.Match(pattern, requestPath); err == nil && matched {
			return true
		}
	}
	return false
}

func hasBearerAuthorization(value string) bool {
	fields := strings.Fields(value)
	return len(fields) > 0 && strings.EqualFold(fields[0], "Bearer")
}

func csrfCookieSecure(r *http.Request, cfg *config.ServerConfig) bool {
	if isI2PRequest(r) {
		return false
	}
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Web.CSRF.Secure)) {
	case "true":
		return true
	case "false":
		return false
	default:
		return requestIsSecureContext(r)
	}
}

func csrfTokenForNonce(nonce []byte, ownerToken string) string {
	if len(nonce) != 32 {
		return ""
	}
	csrfSecretState.RLock()
	key := append([]byte(nil), csrfSecretState.current...)
	csrfSecretState.RUnlock()
	if len(key) != 32 {
		return ""
	}
	mac := csrfMAC(key, ownerToken, nonce)
	return base64.RawURLEncoding.EncodeToString(append(append([]byte(nil), nonce...), mac...))
}

func csrfMAC(key []byte, ownerToken string, nonce []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("csrf-v1\x00"))
	writeCSRFField(mac, []byte(ownerToken))
	writeCSRFField(mac, nonce)
	return mac.Sum(nil)
}

func writeCSRFField(mac hash.Hash, value []byte) {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(value)))
	_, _ = mac.Write(size[:])
	_, _ = mac.Write(value)
}

func csrfOwnerToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	if cookie, err := r.Cookie(ownerTokenCookie); err == nil {
		return cookie.Value
	}
	return ""
}
