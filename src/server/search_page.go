package server

import (
	"bytes"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/common/contentpolicy"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
)

type searchPageData struct {
	Homepage                  HomepageData
	MaxRadius                 float64
	Theme                     string
	NextTheme                 string
	CSRFToken                 string
	BuildStamp                string
	RuntimeCSSStamp           string
	BuildDate                 string
	Version                   string
	Query                     string
	Zip                       string
	Radius                    string
	Latitude                  string
	Longitude                 string
	Error                     string
	ErrorField                string
	Results                   []database.Zipcode
	Nearby                    []database.NearbyZipcode
	ResultCount               int
	Stats                     map[string]interface{}
	Searched                  bool
	IsHome                    bool
	Lang                      string
	Dir                       string
	LanguageName              string
	ConsentNeeded             bool
	PreferenceNotice          bool
	PreferenceNoticeText      string
	PreferenceNoticeLink      string
	PreferenceConsent         bool
	ConsentVariant            string
	ToastPosition             string
	ToastDuration             int
	ToastWarningDuration      int
	ConsentCSRF               string
	ConsentRedirect           string
	Consent                   consentPresentation
	BrandHeader               template.HTML
	BrandFooter               template.HTML
	BrandTitle                string
	BrandLogoURL              string
	FaviconURL                string
	CanonicalURL              string
	NoIndex                   bool
	Announcements             []siteAnnouncement
	SEO                       seoTemplateData
	SEOPageTitle              string
	CurrentPath               string
	SuppressHeaderThemeToggle bool
}

func localizedSearchResultCount(lang string, count int) string {
	return i18n.Plural(lang, "plurals.search_results", count, map[string]any{"count": count})
}

var searchPageTemplate = parseWebTemplate("template/page/search.tmpl")

func (s *Server) handleSearchPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" && frontendPageFormat(r) == "json" {
		s.handleHomepage(w, r)
		return
	}
	maxRadius := config.Get().Server.MaxRadiusMiles
	if maxRadius <= 0 {
		maxRadius = config.DefaultConfig().Server.MaxRadiusMiles
	}
	lang, nativeName, direction := languageDisplay(r)
	cfg := s.configSnapshot()
	homepage := homepageDataForRequest(lang, config.ResolveBrandingText(cfg.Server.Branding.Tagline, lang, cfg.Server.I18N.DefaultLanguage), r)
	data := searchPageData{
		Homepage: homepage,
		Query:    r.URL.Query().Get("q"), Zip: r.URL.Query().Get("zip"),
		Radius: r.URL.Query().Get("radius"), MaxRadius: maxRadius, Latitude: r.URL.Query().Get("lat"),
		Longitude:  r.URL.Query().Get("lng"),
		Theme:      themeForRequest(r),
		NextTheme:  nextTheme(themeForRequest(r)),
		CSRFToken:  csrfToken(w, r),
		BuildStamp: s.version + "-" + s.commit,
		BuildDate:  s.buildDate, Version: s.version, Lang: lang, Dir: direction, LanguageName: nativeName,
		RuntimeCSSStamp:      runtimeCSSStamp(s.version, s.commit, cfg.Server.Notifications.WebUI, cfg.Web.UI.Accent),
		ToastPosition:        cfg.Server.Notifications.WebUI.Position,
		ToastDuration:        cfg.Server.Notifications.WebUI.Duration,
		ToastWarningDuration: cfg.Server.Notifications.WebUI.WarningDuration,
		IsHome:               r.URL.Path == "/",
		CurrentPath:          r.URL.Path,
		ConsentCSRF:          csrfToken(w, r), ConsentRedirect: r.URL.RequestURI(),
		PreferenceConsent: readCookieConsent(r).Preferences && !privacySignalsForRequest(r).OptOut(),
		BrandHeader:       operatorHTML(r, cfg, "header"),
		BrandFooter:       operatorHTML(r, cfg, "footer"),
		BrandTitle:        cfg.Server.Branding.Title,
		BrandLogoURL:      brandingLogoURL(r, cfg),
		FaviconURL:        requestPath(r, "/favicon.ico"),
		CanonicalURL:      seoCanonicalURL(r, cfg.Server.SEO.Canonical),
		NoIndex:           cfg.Server.SEO.NoIndex,
		Announcements:     s.activeAnnouncements(r, r.URL.Path, csrfToken(w, r)),
		PreferenceNotice:  config.IsTruthy(r.URL.Query().Get("consent_required")),
		ConsentVariant:    "unset",
	}
	if cookie, err := r.Cookie("cookie_consent"); err == nil {
		data.ConsentVariant = cookie.Value
	}
	if data.PreferenceNotice {
		data.PreferenceNoticeText = i18n.T(lang, "preferences.consent_required", nil)
		data.PreferenceNoticeLink = i18n.T(lang, "preferences.manage_consent", nil)
	}
	data.NoIndex = data.NoIndex || !seoPageIsIndexable(r.URL.Path, cfg)
	if isTorRequest(r) {
		data.CanonicalURL = BuildURL(r, r.URL.Path)
	}
	data.SEO = renderSEOData(r, cfg, data.NoIndex)
	data.SEOPageTitle = seoBrowserTitle(cfg, i18n.FromContext(r.Context()))
	data.Consent = localizeConsentPresentation(s.consentPresentation(), lang)
	if data.Consent.Show {
		if cookie, err := r.Cookie("cookie_consent"); err != nil || !validConsentCookie(cookie.Value) {
			data.ConsentNeeded = true
		}
	}
	responseData := s.searchResponseData(r)
	data.Results = responseData.Results
	data.Nearby = responseData.Nearby
	data.ResultCount = responseData.ResultCount
	data.Stats = responseData.Stats
	data.Error = responseData.Error
	data.ErrorField = responseData.ErrorField
	data.Searched = strings.TrimSpace(data.Query) != "" || data.Radius != ""
	format := frontendPageFormat(r)
	if format == "json" {
		s.writeSearchJSON(w, data)
		return
	}
	if format == "text" {
		writeSearchText(w, data)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if data.NoIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	var rendered bytes.Buffer
	if err := searchPageTemplate.ExecuteTemplate(&rendered, "base", pageTemplateData(r, data)); err != nil {
		log.Printf("ERROR render search page template: %v", err)
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.setHTMLResponseHeaders(w, r, http.StatusOK)
	if isTorRequest(r) {
		_, _ = w.Write(rewriteClearnetHosts(rendered.Bytes(), cfg, s.torHealthSnapshot().Hostname, cfg.Tor.ContactEmail))
		return
	}
	_, _ = w.Write(rendered.Bytes())
}

func (s *Server) handleSearchAPI(w http.ResponseWriter, r *http.Request) {
	data := s.searchResponseData(r)
	s.writeSearchJSON(w, data)
}

func (s *Server) searchResponseData(r *http.Request) searchPageData {
	lang, _, _ := languageDisplay(r)
	data := searchPageData{
		Query: r.URL.Query().Get("q"), Zip: r.URL.Query().Get("zip"),
		Radius: r.URL.Query().Get("radius"), Latitude: r.URL.Query().Get("lat"),
		Longitude: r.URL.Query().Get("lng"), Lang: lang,
	}
	if data.Radius != "" {
		data.loadNearby(s.db, r)
	} else if strings.TrimSpace(data.Query) != "" {
		data.loadTextSearch(s.db)
	}
	data.Results = filterPageZipcodes(r, data.Results)
	data.Nearby = filterPageNearby(r, data.Nearby)
	data.ResultCount = len(data.Results) + len(data.Nearby)
	data.Stats, _ = s.db.GetStats()
	return data
}

func (s *Server) writeSearchJSON(w http.ResponseWriter, data searchPageData) {
	if data.Error != "" {
		respondError(w, http.StatusBadRequest, data.Error)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"results": data.Results, "nearby": data.Nearby, "count": data.ResultCount, "stats": data.Stats}})
}

func writeSearchText(w http.ResponseWriter, data searchPageData) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if data.Error != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, "%s: %s\n", i18n.T(data.Lang, "web.search.text_error", nil), data.Error)
		return
	}
	if !data.Searched {
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "web.search.text_title", nil))
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "web.search.text_lead", nil))
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "web.search.text_example", map[string]any{"url": "/search?q=90210"}))
		return
	}
	if data.ResultCount == 0 {
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "web.search.text_no_results", nil))
		return
	}
	for _, result := range data.Results {
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "web.search.text_zip_result", map[string]any{"zip": result.Zip, "city": result.City, "state_full": result.StateFull, "state": result.State, "county": result.County, "latitude": result.GetLatitudeString(), "longitude": result.GetLongitudeString(), "timezone": result.Timezone}))
	}
	for _, result := range data.Nearby {
		_, _ = fmt.Fprintln(w, i18n.T(data.Lang, "web.search.text_nearby_result", map[string]any{"zip": result.Zipcode.Zip, "city": result.Zipcode.City, "state": result.Zipcode.State, "distance": fmt.Sprintf("%.2f", result.DistanceMiles)}))
	}
}

func (d *searchPageData) loadNearby(db *database.DB, r *http.Request) {
	radius, err := strconv.ParseFloat(d.Radius, 64)
	if err != nil {
		d.Error = i18n.T(d.Lang, "web.search.error_radius", nil)
		d.ErrorField = "radius"
		return
	}
	var latitude, longitude float64
	if d.Zip != "" {
		if len(d.Zip) != 5 || !onlyDigits(d.Zip) {
			d.Error = i18n.T(d.Lang, "web.search.error_origin_zip", nil)
			d.ErrorField = "zip"
			return
		}
		origin, err := strconv.Atoi(d.Zip)
		if err != nil {
			d.Error = i18n.T(d.Lang, "web.search.error_origin_zip", nil)
			d.ErrorField = "zip"
			return
		}
		zipcode, err := db.SearchByZipCode(origin)
		if err != nil || zipcode == nil {
			d.Error = i18n.T(d.Lang, "web.search.error_zip_missing", nil)
			d.ErrorField = "zip"
			return
		}
		latitude, err = strconv.ParseFloat(zipcode.GetLatitudeString(), 64)
		if err != nil {
			d.Error = i18n.T(d.Lang, "web.search.error_coordinates_missing", nil)
			d.ErrorField = "zip"
			return
		}
		longitude, err = strconv.ParseFloat(zipcode.GetLongitudeString(), 64)
		if err != nil {
			d.Error = i18n.T(d.Lang, "web.search.error_coordinates_missing", nil)
			d.ErrorField = "zip"
			return
		}
	} else {
		latitude, err = strconv.ParseFloat(d.Latitude, 64)
		if err != nil {
			d.Error = i18n.T(d.Lang, "web.search.error_origin_coordinates", nil)
			d.ErrorField = "coordinates"
			return
		}
		longitude, err = strconv.ParseFloat(d.Longitude, 64)
		if err != nil {
			d.Error = i18n.T(d.Lang, "web.search.error_origin_coordinates", nil)
			d.ErrorField = "coordinates"
			return
		}
	}
	maxRadius := config.Get().Server.MaxRadiusMiles
	if maxRadius <= 0 {
		maxRadius = config.DefaultConfig().Server.MaxRadiusMiles
	}
	if radius <= 0 || radius > maxRadius {
		d.Error = i18n.T(d.Lang, "web.search.error_radius_max", nil)
		d.ErrorField = "radius"
		return
	}
	results, err := db.SearchWithinRadius(latitude, longitude, radius)
	if err != nil {
		d.Error = i18n.T(d.Lang, "web.search.error_radius_failed", nil)
		d.ErrorField = "radius"
		return
	}
	d.Nearby = results
	if d.Zip != "" {
		if contentpolicy.Denies(r.Context(), "zipcode", d.Zip) {
			d.Error = i18n.T(d.Lang, "web.search.error_zip_missing", nil)
			d.ErrorField = "zip"
			d.Nearby = nil
			return
		}
	}
}

func (d *searchPageData) loadTextSearch(db *database.DB) {
	query := strings.TrimSpace(d.Query)
	var results []database.Zipcode
	var err error
	if len(query) == 5 && onlyDigits(query) {
		code, parseErr := strconv.Atoi(query)
		if parseErr != nil {
			d.Error = i18n.T(d.Lang, "web.search.error_zip_query", nil)
			d.ErrorField = "query"
			return
		}
		var result *database.Zipcode
		result, err = db.SearchByZipCode(code)
		if result != nil {
			results = []database.Zipcode{*result}
		}
	} else if len(query) == 2 && onlyLetters(query) {
		results, err = db.SearchByState(query)
	} else if strings.Contains(query, ",") {
		parts := strings.SplitN(query, ",", 2)
		results, err = db.SearchByStateAndCity(strings.TrimSpace(parts[1]), strings.TrimSpace(parts[0]))
	} else {
		results, err = db.SearchByCity(query)
	}
	if err != nil {
		d.Error = i18n.T(d.Lang, "web.search.error_search_failed", nil)
		d.ErrorField = "query"
		return
	}
	d.Results = results
}

func filterPageZipcodes(r *http.Request, records []database.Zipcode) []database.Zipcode {
	filtered := make([]database.Zipcode, 0, len(records))
	for _, record := range records {
		if !contentpolicy.Denies(r.Context(), "zipcode", record.CanonicalID()) {
			filtered = append(filtered, record)
		}
	}
	return filtered
}

func filterPageNearby(r *http.Request, records []database.NearbyZipcode) []database.NearbyZipcode {
	filtered := make([]database.NearbyZipcode, 0, len(records))
	for _, record := range records {
		if !contentpolicy.Denies(r.Context(), "zipcode", record.Zipcode.CanonicalID()) {
			filtered = append(filtered, record)
		}
	}
	return filtered
}

func onlyDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func onlyLetters(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if (character < 'A' || character > 'Z') && (character < 'a' || character > 'z') {
			return false
		}
	}
	return true
}
