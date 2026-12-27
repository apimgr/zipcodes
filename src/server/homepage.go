package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
)

type HomepageData struct {
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	Badge         *HomepageBadge    `json:"badge"`
	LeadComponent *string           `json:"lead_component"`
	Actions       []HomepageAction  `json:"actions"`
	Stats         []HomepageStat    `json:"stats"`
	Sections      []HomepageSection `json:"sections"`
}

type HomepageBadge struct {
	Label  string `json:"label"`
	Status string `json:"status"`
}

type HomepageStat struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
}

type HomepageAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	URL     string `json:"url"`
	Primary bool   `json:"primary"`
}

type HomepageSection struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Items       []HomepageItem    `json:"items,omitempty"`
	Commands    []HomepageCommand `json:"commands,omitempty"`
	Component   string            `json:"component,omitempty"`
}

type HomepageCommand struct {
	ID      string `json:"id"`
	Lang    string `json:"lang"`
	Command string `json:"command"`
}

func (section HomepageSection) MarshalJSON() ([]byte, error) {
	type sectionJSON struct {
		ID          string             `json:"id"`
		Title       string             `json:"title"`
		Description string             `json:"description"`
		Items       *[]HomepageItem    `json:"items,omitempty"`
		Commands    *[]HomepageCommand `json:"commands,omitempty"`
		Component   *string            `json:"component,omitempty"`
	}
	result := sectionJSON{ID: section.ID, Title: section.Title, Description: section.Description}
	if section.Items != nil {
		result.Items = &section.Items
	}
	if section.Commands != nil {
		result.Commands = &section.Commands
	}
	if section.Component != "" {
		result.Component = &section.Component
	}
	return json.Marshal(result)
}

type HomepageItem struct {
	ID          string  `json:"id"`
	Label       string  `json:"label"`
	URL         *string `json:"url"`
	Description string  `json:"description"`
}

func homepageData(language, tagline string) HomepageData {
	title := strings.TrimSpace(tagline)
	if title == "" {
		title = i18n.T(language, "homepage.title", nil)
	}
	description := strings.TrimSpace(tagline)
	if description == "" {
		description = i18n.T(language, "homepage.description", nil)
	}
	return HomepageData{
		Title: title, Description: description, Actions: []HomepageAction{}, Stats: []HomepageStat{},
		Sections: []HomepageSection{{
			ID: "search", Title: i18n.T(language, "homepage.sections.search.title", nil),
			Description: i18n.T(language, "homepage.sections.search.description", nil),
			Items: []HomepageItem{
				{ID: "search", Label: i18n.T(language, "homepage.sections.search.items.search.label", nil), URL: homepageURL("/search"), Description: i18n.T(language, "homepage.sections.search.items.search.description", nil)},
				{ID: "api-docs", Label: i18n.T(language, "homepage.sections.search.items.api-docs.label", nil), URL: homepageURL("/server/docs/swagger"), Description: i18n.T(language, "homepage.sections.search.items.api-docs.description", nil)},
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
			itemURL := data.Sections[sectionIndex].Items[itemIndex].URL
			if itemURL != nil {
				resolvedURL := requestPath(r, *itemURL)
				data.Sections[sectionIndex].Items[itemIndex].URL = &resolvedURL
			}
		}
	}
	return data
}

func homepageURL(value string) *string {
	return &value
}

func validateHomepage(data HomepageData) error {
	if data.Badge != nil && (data.Badge.Label == "" || !validHomepageBadgeStatus(data.Badge.Status)) {
		return errors.New("invalid homepage data")
	}
	if data.LeadComponent != nil && !homepageSlug(*data.LeadComponent) {
		return errors.New("invalid homepage data")
	}
	statIDs := make(map[string]struct{}, len(data.Stats))
	for _, stat := range data.Stats {
		if !homepageSlug(stat.ID) || stat.Label == "" || stat.Value == "" {
			return errors.New("invalid homepage data")
		}
		if _, exists := statIDs[stat.ID]; exists {
			return errors.New("invalid homepage data")
		}
		statIDs[stat.ID] = struct{}{}
	}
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
		variants := 0
		if section.Items != nil {
			variants++
		}
		if section.Commands != nil {
			variants++
		}
		if section.Component != "" {
			variants++
		}
		if variants != 1 {
			return errors.New("invalid homepage data")
		}
		if section.Component != "" {
			if section.Title != "" || section.Description != "" {
				return errors.New("invalid homepage data")
			}
			continue
		}
		if section.Title == "" {
			return errors.New("invalid homepage data")
		}
		itemIDs := make(map[string]struct{}, len(section.Items))
		for _, item := range section.Items {
			if !homepageSlug(item.ID) {
				return errors.New("invalid homepage data")
			}
			if _, exists := itemIDs[item.ID]; exists {
				return errors.New("invalid homepage data")
			}
			itemIDs[item.ID] = struct{}{}
			if item.URL != nil && !validHomepageURL(*item.URL) {
				return errors.New("invalid homepage data")
			}
		}
		commandIDs := make(map[string]struct{}, len(section.Commands))
		for _, command := range section.Commands {
			if !homepageSlug(command.ID) || strings.TrimSpace(command.Lang) == "" || strings.TrimSpace(command.Command) == "" {
				return errors.New("invalid homepage data")
			}
			if _, exists := commandIDs[command.ID]; exists {
				return errors.New("invalid homepage data")
			}
			commandIDs[command.ID] = struct{}{}
		}
	}
	return nil
}

func validHomepageBadgeStatus(value string) bool {
	switch value {
	case "ok", "info", "warning", "neutral":
		return true
	default:
		return false
	}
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
