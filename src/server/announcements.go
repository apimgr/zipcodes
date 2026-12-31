package server

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

const dismissedAnnouncementsCookie = "dismissed_announcements"

func (s *Server) activeAnnouncements(r *http.Request, currentPath, csrf string) []siteAnnouncement {
	configured := s.configSnapshot().Web.Announcements
	if !configured.Enabled {
		return nil
	}

	dismissed := s.dismissedAnnouncementIDs(r)
	now := time.Now().UTC()
	lang, _, _ := languageDisplay(r)
	active := make([]siteAnnouncement, 0, len(configured.Messages))
	for _, item := range configured.Messages {
		if item.Type == "" {
			item.Type = "info"
		}
		if item.ID == "" || strings.TrimSpace(item.Message) == "" || dismissed[item.ID] {
			continue
		}
		if item.Type != "info" && item.Type != "warning" && item.Type != "error" && item.Type != "success" {
			continue
		}
		if item.Start != "" {
			start, err := time.Parse(time.RFC3339, item.Start)
			if err != nil || now.Before(start) {
				continue
			}
		}
		if item.End != "" {
			end, err := time.Parse(time.RFC3339, item.End)
			if err != nil || now.After(end) {
				continue
			}
		}
		active = append(active, siteAnnouncement{
			ID: item.ID, Type: item.Type, Title: item.Title, Message: item.Message,
			Dismissible: item.Dismissible, CanDismiss: item.Dismissible && currentPath != "/server/preferences",
			CSRFToken: csrf, ReturnTo: r.URL.RequestURI(), DismissLabel: i18n.T(lang, "common.close", nil),
		})
	}
	return active
}

func (s *Server) dismissedAnnouncementIDs(r *http.Request) map[string]bool {
	result := make(map[string]bool)
	for _, id := range s.dismissedAnnouncementIDList(r) {
		result[id] = true
	}
	return result
}

func (s *Server) dismissedAnnouncementIDList(r *http.Request) []string {
	if privacySignalsForRequest(r).OptOut() {
		return nil
	}
	cookie, err := r.Cookie(dismissedAnnouncementsCookie)
	if err != nil {
		return nil
	}
	decoded, err := url.PathUnescape(cookie.Value)
	if err != nil {
		return nil
	}
	result := make([]string, 0)
	seen := make(map[string]bool)
	for _, id := range strings.Split(decoded, ",") {
		if id != "" && !seen[id] {
			result = append(result, id)
			seen[id] = true
		}
	}
	return result
}

func (s *Server) handleAnnouncementDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.configSnapshot().Web.Announcements.Enabled {
		s.writeRequestError(w, r, http.StatusNotFound, "The requested page was not found.")
		return
	}
	if !s.verifyFormCSRF(r) {
		s.writeRequestError(w, r, http.StatusForbidden, "Invalid CSRF token")
		return
	}
	id := strings.TrimSpace(r.Form.Get("id"))
	if len(id) == 0 || len(id) > 128 {
		s.writeRequestError(w, r, http.StatusBadRequest, "Invalid announcement")
		return
	}
	configuredIDs := make(map[string]bool)
	validID := false
	for _, item := range s.configSnapshot().Web.Announcements.Messages {
		configuredIDs[item.ID] = true
		if item.ID == id && item.Dismissible {
			validID = true
		}
	}
	if !validID {
		s.writeRequestError(w, r, http.StatusBadRequest, "Invalid announcement")
		return
	}
	ids := s.dismissedAnnouncementIDList(r)
	ordered := make([]string, 0, len(ids)+1)
	seen := make(map[string]bool)
	for _, dismissedID := range ids {
		if configuredIDs[dismissedID] && !seen[dismissedID] {
			ordered = append(ordered, dismissedID)
			seen[dismissedID] = true
		}
	}
	if !seen[id] {
		ordered = append(ordered, id)
	}
	if !privacySignalsForRequest(r).OptOut() {
		http.SetCookie(w, &http.Cookie{
			Name: dismissedAnnouncementsCookie, Value: url.PathEscape(strings.Join(ordered, ",")),
			Path: "/", MaxAge: 31536000, Secure: requestIsSecureContext(r), SameSite: http.SameSiteLaxMode,
		})
	}
	r.Form.Set("redirect", r.Form.Get("return_to"))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, safePreferenceRedirect(r, "/"), http.StatusSeeOther)
}
