package server

import (
	"encoding/base64"
	"encoding/json"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/go-chi/chi/v5"
)

var securityTrackingIDPattern = regexp.MustCompile(`^sec_[0-9a-f]{16}$`)

type securityOverviewTemplateData struct {
	Lang, ReportURL, SubmitURL, SecurityEmail, PGPURL, SecurityTextURL, AbuseURL string
}

type securityPolicyTemplateData struct {
	Lang         string
	CustomPolicy template.HTML
}

type securityThanksEntryTemplateData struct{ Credit, Severity, Date string }

type securityThanksTemplateData struct {
	Lang    string
	Entries []securityThanksEntryTemplateData
}

type securityStatusTemplateData struct{ Lang, Status, Comment, DisclosureDate string }

type dpoTemplateData struct{ Lang, Name, Email string }

type mcpCodeBlockTemplateData struct{ Lang, Value string }

type mcpToolTemplateData struct {
	Name        string
	Description template.HTML
}

type mcpHelpTemplateData struct {
	Lang, TokenPage                                          string
	EndpointBlock, ClaudeBlock, ClientConfigBlock, CurlBlock mcpCodeBlockTemplateData
	AliasBlocks                                              []mcpCodeBlockTemplateData
	Tools                                                    []mcpToolTemplateData
	ProjectContent                                           template.HTML
}

func (s *Server) handleSecurityOverview(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	pgp := s.projectPGPPublication(r)
	reportURLValue := strings.TrimSpace(s.configSnapshot().Web.Security.ReportURL)
	var reportURL any
	if isTorRequest(r) {
		reportURLValue = ""
	} else if reportURLValue == "" {
		reportURLValue = "https://github.com/apimgr/zipcodes/security/advisories/new"
	}
	if reportURLValue != "" {
		reportURL = reportURLValue
	}
	contacts := s.securityContacts(r)
	securityEmail := securityContactEmail(r, s.configSnapshot())
	if s.configSnapshot().Server.Pages.Contact.Enabled {
		reportURL = BuildURL(r, "/server/contact")
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
			"contacts":         contacts,
			"expires":          time.Now().UTC().AddDate(1, 0, 0).Format(time.RFC3339),
			"pgp":              pgp,
			"policy_url":       BuildURL(r, "/server/security/policy"),
			"thanks_url":       BuildURL(r, "/server/security/thanks"),
			"report_url":       reportURL,
			"security_txt_url": BuildURL(r, "/.well-known/security.txt"),
		}})
		return
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	data := securityOverviewTemplateData{Lang: lang, ReportURL: reportURLValue, SecurityEmail: securityEmail, SecurityTextURL: BuildURL(r, "/.well-known/security.txt"), AbuseURL: BuildURL(r, "/server/contact?type=abuse")}
	if s.configSnapshot().Server.Pages.Contact.Enabled && s.contactWorkflow != nil {
		securityID := s.contactWorkflow.SecurityID(time.Now())
		data.SubmitURL = BuildURL(r, "/server/contact?security_id="+securityID)
	}
	if pgpURL, ok := pgp["url"].(string); ok && pgp["available"] == true {
		data.PGPURL = pgpURL
	}
	body, renderErr := renderPageTemplate(r, "template/page/security_overview.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "server_pages.security.title", nil), PageHeading: i18n.T(lang, "server_pages.security.title", nil), Lead: i18n.T(lang, "server_pages.security.lead", nil), Body: body, NoIndex: true})
}

func (s *Server) projectPGPPublication(r *http.Request) map[string]any {
	result := map[string]any{"available": false, "url": nil, "fingerprint": nil}
	if !s.configSnapshot().Web.Security.PublishPGPKey {
		return result
	}
	if _, err := os.Stat(filepath.Join(s.configDir, "security", "pgp.pub.asc")); err != nil {
		return result
	}
	value, found, err := s.db.GetAppSecret("pgp.metadata")
	if err != nil || !found {
		return result
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return result
	}
	var metadata struct {
		Fingerprint string `json:"fingerprint"`
		Revoked     bool   `json:"revoked"`
	}
	if json.Unmarshal(data, &metadata) != nil || metadata.Fingerprint == "" || metadata.Revoked {
		return result
	}
	result["available"] = true
	result["url"] = BuildURL(r, "/.well-known/pgp-key.asc")
	result["fingerprint"] = metadata.Fingerprint
	return result
}

func (s *Server) securityContacts(r *http.Request) []map[string]string {
	reportURL := strings.TrimSpace(s.configSnapshot().Web.Security.ReportURL)
	if isTorRequest(r) {
		reportURL = ""
	} else if reportURL == "" {
		reportURL = "https://github.com/apimgr/zipcodes/security/advisories/new"
	}
	contacts := []map[string]string{}
	if reportURL != "" {
		contacts = append(contacts, map[string]string{"type": "github", "value": reportURL})
	}
	if s.configSnapshot().Server.Pages.Contact.Enabled && s.contactWorkflow != nil {
		securityID := s.contactWorkflow.SecurityID(time.Now())
		contacts = append(contacts, map[string]string{"type": "contact_form", "value": BuildURL(r, "/server/contact?security_id="+securityID)})
	}
	securityEmail := securityContactEmail(r, s.configSnapshot())
	if securityEmail != "" {
		contacts = append(contacts, map[string]string{"type": "email", "value": "mailto:" + securityEmail})
	}
	return contacts
}

func (s *Server) handleSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	policy := strings.TrimSpace(s.configSnapshot().Web.Security.Policy)
	if isTorRequest(r) {
		policy = string(rewriteClearnetHosts([]byte(policy), s.configSnapshot(), s.torHealthSnapshot().Hostname, s.configSnapshot().Server.Tor.ContactEmail))
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if policy != "" {
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"policy": policy}})
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"scope": i18n.T(lang, "server_pages.security.scope_text", nil), "coordinated_disclosure": i18n.T(lang, "server_pages.security.disclosure_text", nil), "safe_harbor": i18n.T(lang, "server_pages.security.safe_harbor_text", nil)}})
		return
	}
	data := securityPolicyTemplateData{Lang: lang}
	if policy != "" {
		data.CustomPolicy = renderMarkdownHTML(policy)
	}
	body, renderErr := renderPageTemplate(r, "template/page/security_policy.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "server_pages.security.policy_title", nil), PageHeading: i18n.T(lang, "server_pages.security.policy_title", nil), Breadcrumb: "/server/security", Body: body})
}

func (s *Server) handleSecurityThanks(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	entries, err := s.db.ListSecurityThanks(r.Context())
	if err != nil {
		s.writeRequestError(w, r, http.StatusInternalServerError, i18n.T(lang, "server_pages.security.thanks_unavailable", nil))
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		publicEntries := make([]map[string]string, 0, len(entries))
		for _, entry := range entries {
			publicEntries = append(publicEntries, map[string]string{"credit": entry.Credit, "date": entry.DisclosedOn, "severity": entry.Severity})
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"entries": publicEntries}})
		return
	}
	data := securityThanksTemplateData{Lang: lang, Entries: make([]securityThanksEntryTemplateData, 0, len(entries))}
	for _, entry := range entries {
		data.Entries = append(data.Entries, securityThanksEntryTemplateData{Credit: entry.Credit, Severity: entry.Severity, Date: entry.DisclosedOn})
	}
	body, renderErr := renderPageTemplate(r, "template/page/security_thanks.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "server_pages.security.thanks_title", nil), PageHeading: i18n.T(lang, "server_pages.security.thanks_title", nil), Breadcrumb: "/server/security", Body: body})
}

func (s *Server) handleSecurityReportStatus(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	trackingID := chi.URLParam(r, "trackingID")
	if !securityTrackingIDPattern.MatchString(trackingID) {
		s.writeRequestError(w, r, http.StatusNotFound, i18n.T(lang, "web.error.not_found", nil))
		return
	}
	check := s.db.UseSecurityStatusToken
	if r.Method == http.MethodHead {
		check = s.db.CheckSecurityStatusToken
	}
	status, valid, err := check(r.Context(), trackingID, r.URL.Query().Get("token"), time.Now().UTC())
	if err != nil {
		s.writeRequestError(w, r, http.StatusInternalServerError, i18n.T(lang, "server_pages.security.status_unavailable", nil))
		return
	}
	if !valid {
		s.writeRequestError(w, r, http.StatusNotFound, i18n.T(lang, "web.error.not_found", nil))
		return
	}
	labels := map[string]string{"received": "security.status_received", "triaged": "security.status_triaged", "confirmed": "security.status_confirmed", "patching": "security.status_patching", "disclosed": "security.status_disclosed", "wont_fix": "security.status_wont_fix"}
	labelKey := labels[status.Status]
	if labelKey == "" {
		s.writeRequestError(w, r, http.StatusNotFound, i18n.T(lang, "web.error.not_found", nil))
		return
	}
	data := securityStatusTemplateData{Lang: lang, Status: i18n.T(lang, "server_pages."+labelKey, nil), Comment: status.Comment}
	if status.DisclosureDate.Valid {
		data.DisclosureDate = status.DisclosureDate.String
	}
	body, renderErr := renderPageTemplate(r, "template/page/security_status.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "server_pages.security.status_title", nil), PageHeading: i18n.T(lang, "server_pages.security.status_title", nil), Lead: i18n.T(lang, "server_pages.security.status_lead", nil), Breadcrumb: "/server/security", Body: body, NoIndex: true})
}

func (s *Server) handleDPO(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	contact := s.configSnapshot().Server.Contact
	name := strings.TrimSpace(contact.DPO.Name)
	email := strings.TrimSpace(contact.DPO.Email)
	if email == "" {
		email = strings.TrimSpace(contact.General.Email)
	}
	if isTorRequest(r) {
		email = strings.TrimSpace(s.configSnapshot().Server.Tor.ContactEmail)
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]string{"name": name, "email": email, "privacy_url": BuildURL(r, "/server/privacy")}})
		return
	}
	body, renderErr := renderPageTemplate(r, "template/page/dpo.tmpl", "content", dpoTemplateData{Lang: lang, Name: name, Email: email})
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "server_pages.dpo.title", nil), PageHeading: i18n.T(lang, "server_pages.dpo.title", nil), Body: body})
}

func securityContactEmail(r *http.Request, cfg *config.ServerConfig) string {
	if isTorRequest(r) {
		return strings.TrimSpace(cfg.Server.Tor.ContactEmail)
	}
	email := strings.TrimSpace(cfg.Server.Contact.Security.Email)
	if email == "" {
		email = strings.TrimSpace(cfg.Server.Contact.Admin.Email)
	}
	return email
}

func (s *Server) handleMCPHelp(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	endpoint := BuildURL(r, s.apiBasePath()+"/server/mcp")
	aliases := []string{BuildURL(r, "/api/mcp"), BuildURL(r, "/mcp")}
	tools := s.mcpTools(r, "read-write")
	publicTools := make([]map[string]string, 0, len(tools))
	for _, tool := range tools {
		publicTools = append(publicTools, map[string]string{"name": tool.Name, "description": tool.Description})
	}
	projectContent := strings.TrimSpace(s.configSnapshot().Server.Pages.Help.MCP)
	if projectContent == "" {
		projectContent = i18n.T(lang, "server_pages.mcp.project_guidance", nil)
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"enabled": true, "url": endpoint, "aliases": aliases, "auth": map[string]string{"scheme": "Bearer"}, "scope_note": i18n.T(lang, "server_pages.mcp.scope_note", nil), "tools": publicTools, "project": projectContent}})
		return
	}
	claude := "claude mcp add --transport http zipcodes " + endpoint + ` --header "Authorization: Bearer $MCP_TOKEN"`
	clientConfig := `{"mcpServers":{"zipcodes":{"type":"http","url":"` + endpoint + `","headers":{"Authorization":"Bearer $MCP_TOKEN"}}}}`
	curl := `curl -sS -X POST '` + endpoint + `' -H "Authorization: Bearer $MCP_TOKEN" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -H 'MCP-Protocol-Version: 2026-07-28' -H 'Mcp-Method: tools/list' --data '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}'`
	data := mcpHelpTemplateData{
		Lang:              lang,
		TokenPage:         requestPath(r, "/server/preferences/tokens"),
		EndpointBlock:     mcpCodeBlockTemplateData{Lang: lang, Value: endpoint},
		AliasBlocks:       []mcpCodeBlockTemplateData{{Lang: lang, Value: aliases[0]}, {Lang: lang, Value: aliases[1]}},
		ClaudeBlock:       mcpCodeBlockTemplateData{Lang: lang, Value: claude},
		ClientConfigBlock: mcpCodeBlockTemplateData{Lang: lang, Value: clientConfig},
		CurlBlock:         mcpCodeBlockTemplateData{Lang: lang, Value: curl},
		ProjectContent:    renderMarkdownHTML(projectContent),
	}
	for _, tool := range tools {
		data.Tools = append(data.Tools, mcpToolTemplateData{Name: tool.Name, Description: renderMarkdownHTML(tool.Description)})
	}
	body, renderErr := renderPageTemplate(r, "template/page/mcp_help.tmpl", "content", data)
	if renderErr != nil {
		s.renderFallbackError(w, r, http.StatusInternalServerError)
		return
	}
	s.writePublicPage(w, r, publicPage{Title: i18n.T(lang, "server_pages.mcp.title", nil), PageHeading: i18n.T(lang, "server_pages.mcp.heading", nil), Breadcrumb: "/server/help", Body: body})
}
