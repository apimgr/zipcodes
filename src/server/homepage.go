package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
)

const homepageDefaultTitle = "Zipcodes API"

type HomepageData struct {
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Actions     []HomepageAction  `json:"actions"`
	Sections    []HomepageSection `json:"sections"`
}

type HomepageAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	URL     string `json:"url"`
	Primary bool   `json:"primary"`
}

type HomepageSection struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Items       []HomepageItem `json:"items"`
}

type HomepageItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

func homepageData(language, tagline string) HomepageData {
	title := i18n.T(language, "homepage.title", map[string]any{"project_name": homepageDefaultTitle})
	description := strings.TrimSpace(tagline)
	if description == "" {
		description = i18n.T(language, "homepage.description", nil)
	}
	return HomepageData{
		Title: title, Description: description, Actions: []HomepageAction{},
		Sections: []HomepageSection{{
			ID: "search", Title: i18n.T(language, "homepage.sections.search.title", nil),
			Description: i18n.T(language, "homepage.sections.search.description", nil),
			Items: []HomepageItem{
				{ID: "search", Label: i18n.T(language, "homepage.sections.search.items.search.label", nil), URL: "/search", Description: i18n.T(language, "homepage.sections.search.items.search.description", nil)},
				{ID: "api-docs", Label: i18n.T(language, "homepage.sections.search.items.api-docs.label", nil), URL: "/server/docs/swagger", Description: i18n.T(language, "homepage.sections.search.items.api-docs.description", nil)},
			},
		}},
	}
}

func (s *Server) handleHomepage(w http.ResponseWriter, r *http.Request) {
	language := i18n.FromContext(r.Context())
	cfg := s.configSnapshot()
	tagline := config.ResolveBrandingText(cfg.Server.Branding.Tagline, language, cfg.Server.I18N.DefaultLanguage)
	data := homepageDataForRequest(language, tagline, r)
	if err := validateHomepage(data); err != nil {
		respondError(w, http.StatusInternalServerError, i18n.T(language, "errors.service_unavailable", nil))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

func homepageDataForRequest(language, tagline string, r *http.Request) HomepageData {
	data := homepageData(language, tagline)
	for index := range data.Actions {
		data.Actions[index].URL = requestPath(r, data.Actions[index].URL)
	}
	for sectionIndex := range data.Sections {
		for itemIndex := range data.Sections[sectionIndex].Items {
			data.Sections[sectionIndex].Items[itemIndex].URL = requestPath(r, data.Sections[sectionIndex].Items[itemIndex].URL)
		}
	}
	return data
}

func validateHomepage(data HomepageData) error {
	if len(data.Actions) > 2 {
		return errors.New("invalid homepage data")
	}
	actionIDs := make(map[string]struct{}, len(data.Actions))
	for index, action := range data.Actions {
		if !homepageSlug(action.ID) || action.Label == "" || !validHomepageURL(action.URL) || (action.Primary && index != 0) {
			return errors.New("invalid homepage data")
		}
		if _, exists := actionIDs[action.ID]; exists {
			return errors.New("invalid homepage data")
		}
		actionIDs[action.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(data.Sections))
	for _, section := range data.Sections {
		if !homepageSlug(section.ID) {
			return errors.New("invalid homepage data")
		}
		if _, exists := seen[section.ID]; exists {
			return errors.New("invalid homepage data")
		}
		seen[section.ID] = struct{}{}
		itemIDs := make(map[string]struct{}, len(section.Items))
		for _, item := range section.Items {
			if !homepageSlug(item.ID) {
				return errors.New("invalid homepage data")
			}
			if _, exists := itemIDs[item.ID]; exists {
				return errors.New("invalid homepage data")
			}
			itemIDs[item.ID] = struct{}{}
			if !validHomepageURL(item.URL) {
				return errors.New("invalid homepage data")
			}
		}
	}
	return nil
}

func homepageSlug(value string) bool {
	if value == "" || value[0] == '-' || value[len(value)-1] == '-' {
		return false
	}
	previousHyphen := false
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
			return false
		}
		if char == '-' && previousHyphen {
			return false
		}
		previousHyphen = char == '-'
	}
	return true
}

func validHomepageURL(value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\\\r\n\t") {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil {
		return false
	}
	if strings.HasPrefix(value, "/") {
		return !strings.HasPrefix(value, "//") && !parsed.IsAbs() && parsed.Host == ""
	}
	return strings.EqualFold(parsed.Scheme, "https") && parsed.Host != "" && parsed.Opaque == ""
}
