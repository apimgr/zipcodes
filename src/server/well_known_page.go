package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
)

type wellKnownEntry struct {
	ID          string
	Path        string
	Tier        string
	Source      string
	Available   bool
	TierLabel   string
	SourceLabel string
	StatusLabel string
}

type wellKnownOverviewData struct {
	Lang              string
	Entries           []wellKnownEntry
	Selected          string
	ChallengeToken    string
	PreviewMessage    string
	PreviewStatus     int
	PreviewStatusText string
	PreviewType       string
	PreviewBody       string
	HasPreview        bool
}

func (s *Server) handleWellKnownOverview(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	selected := strings.TrimSpace(r.URL.Query().Get("entry"))
	if selected == "" {
		selected = "security"
	}
	if !knownWellKnownOverviewEntry(selected) {
		s.writeRequestError(w, r, http.StatusNotFound, "The requested page was not found.")
		return
	}

	cfg := s.configSnapshot()
	data := wellKnownOverviewData{
		Lang:           lang,
		Entries:        s.wellKnownOverviewEntries(r, cfg, lang),
		Selected:       selected,
		ChallengeToken: strings.TrimSpace(r.URL.Query().Get("token")),
	}
	data.PreviewMessage, data.PreviewStatus, data.PreviewType, data.PreviewBody, data.HasPreview = s.wellKnownPreview(r, selected, data.ChallengeToken)
	if data.HasPreview {
		data.PreviewStatusText = i18n.T(lang, "server_pages.well_known.preview_status", map[string]any{"status": data.PreviewStatus})
	}

	markup, err := renderPageTemplate(r, "template/page/well_known.tmpl", "content", data)
	if err != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	content := wellKnownOverviewText(lang, data)
	s.writePublicPage(w, r, publicPage{
		Title:      i18n.T(lang, "server_pages.well_known.title", nil),
		Breadcrumb: "/server/help",
		Lead:       i18n.T(lang, "server_pages.well_known.lead", nil),
		Body:       markup,
		Content:    content,
		Paragraphs: []string{content},
		Format:     "text",
	})
}

func knownWellKnownOverviewEntry(id string) bool {
	switch id {
	case "security", "gpc", "llms", "pgp", "acme":
		return true
	default:
		return false
	}
}

func (s *Server) wellKnownOverviewEntries(r *http.Request, cfg *config.ServerConfig, lang string) []wellKnownEntry {
	entries := []wellKnownEntry{
		{ID: "security", Path: "/.well-known/security.txt", Tier: "required", Source: "config_routes", Available: true},
		{ID: "gpc", Path: "/.well-known/gpc.json", Tier: "optional", Source: "generated", Available: cfg.Web.Headers.HonorSecGPC},
		{ID: "llms", Path: "/.well-known/llms.txt", Tier: "required", Source: "config_routes", Available: true},
		{ID: "pgp", Path: "/.well-known/pgp-key.asc", Tier: "feature_gated", Source: "stored_key", Available: cfg.Web.Security.PublishPGPKey && regularWellKnownFile(filepath.Join(s.configDir, "security", "pgp.pub.asc"))},
		{ID: "acme", Path: "/.well-known/acme-challenge/{token}", Tier: "feature_gated", Source: "dynamic", Available: cfg.Server.SSL.Enabled && cfg.Server.SSL.LetsEncrypt.Enabled && sslmanager.ParseChallenge(cfg.Server.SSL.LetsEncrypt.Challenge) == "http-01"},
	}
	for index := range entries {
		if (entries[index].ID == "security" || entries[index].ID == "llms") && !isOverlayHost(r) {
			if _, ok := s.wellKnownOperatorFile(r, strings.TrimPrefix(filepath.Base(entries[index].Path), ".well-known")); ok {
				entries[index].Source = "data_override"
			}
		}
		entries[index].TierLabel = i18n.T(lang, "server_pages.well_known."+entries[index].Tier, nil)
		entries[index].SourceLabel = i18n.T(lang, "server_pages.well_known."+entries[index].Source, nil)
		status := "unavailable"
		if entries[index].Available {
			status = "available"
		}
		entries[index].StatusLabel = i18n.T(lang, "server_pages.well_known."+status, nil)
	}
	return entries
}

func regularWellKnownFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (s *Server) wellKnownPreview(r *http.Request, id, token string) (string, int, string, string, bool) {
	if id == "acme" && token == "" {
		return "token_required", 0, "", "", false
	}
	path := map[string]string{
		"security": "/.well-known/security.txt",
		"gpc":      "/.well-known/gpc.json",
		"llms":     "/.well-known/llms.txt",
		"pgp":      "/.well-known/pgp-key.asc",
	}[id]
	if id == "acme" {
		path = "/.well-known/acme-challenge/" + token
	}
	request := r.Clone(r.Context())
	request.Method = http.MethodGet
	requestURL := *r.URL
	requestURL.Path = path
	requestURL.RawPath = ""
	requestURL.RawQuery = ""
	request.URL = &requestURL
	response := &bufferedResponse{header: make(http.Header)}
	switch id {
	case "security":
		s.handleSecurityTxt(response, request)
	case "gpc":
		s.handleGPCJSON(response, request)
	case "llms":
		s.handleLLMsTxt(response, request)
	case "pgp":
		s.handlePGPKey(response, request)
	case "acme":
		handler := s.wellKnownChallenge
		if handler == nil {
			handler = http.NotFoundHandler()
		}
		handler.ServeHTTP(response, request)
	}
	return "", response.status, response.header.Get("Content-Type"), response.body.String(), true
}

func wellKnownOverviewText(lang string, data wellKnownOverviewData) string {
	var lines []string
	lines = append(lines, i18n.T(lang, "server_pages.well_known.entries", nil))
	for _, entry := range data.Entries {
		lines = append(lines, strings.Join([]string{
			entry.Path,
			entry.TierLabel,
			entry.StatusLabel,
			entry.SourceLabel,
		}, " | "))
	}
	if data.PreviewMessage != "" {
		lines = append(lines, i18n.T(lang, "server_pages.well_known."+data.PreviewMessage, nil))
	} else if data.HasPreview {
		lines = append(lines, data.PreviewStatusText, data.PreviewType, data.PreviewBody)
	}
	lines = append(lines, i18n.T(lang, "server_pages.well_known.unsupported_note", nil))
	return strings.Join(lines, "\n")
}
