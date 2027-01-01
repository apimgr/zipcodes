package server

import (
	"bytes"
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server/metrics"
)

// ContactDelivery sends a plain-text notification through the configured email
// and webhook transports without using submitted values in transport headers.
type ContactDelivery interface {
	DeliverContact(context.Context, string, string, string, string, string, string) error
}

// SecurityReportDelivery receives encrypted report bytes only; disabled SMTP
// does not disable configured security webhooks.
type SecurityReportDelivery interface {
	DeliverSecurityReport(context.Context, string, string, []byte, string, string, string) (bool, bool, error)
}

// ContactCaptcha verifies one single-use captcha proof. Security reports use the same proof.
type ContactCaptcha interface {
	VerifyContactCaptcha(context.Context, *http.Request, map[string]string) error
}

// ContactCaptchaIssuer creates the simple challenge displayed by SSR and API GET responses.
type ContactCaptchaIssuer func(context.Context, *http.Request) (id, question string, err error)

// ContactWorkflow owns the stateful anti-spam portions of the public contact flow.
// The primary server supplies the installation secret, encryption key, recipient resolver,
// captcha verifier, and delivery transport when wiring its routes.
type contactTemplateOption struct{ Value, LabelKey string }

type contactHiddenField struct{ Name, Value string }

type contactTemplateFields struct {
	Lang, BaseURL string
	Fields        []contactTemplateField
}

type contactTemplateField struct {
	Name, Type, LabelKey, Help, HelpURL, Value, Href string
	MaxLength                                        int
	Required, Optional, Checked                      bool
	Options                                          []contactTemplateOption
}

type contactCaptchaTemplateData struct {
	Lang, Provider, ID, Question, SiteKey, CSPNonce string
	NoJS                                            bool
}

type contactPageTemplateData struct {
	Lang, ContactPath, SecurityPath, SecurityID, Type, FormToken, CSRF, AbuseEmail string
	Choosing, EmailEnabled, Security                                               bool
	TypeLinks                                                                      []contactTemplateField
	CommonFields, Fields                                                           contactTemplateFields
	Captcha                                                                        contactCaptchaTemplateData
}

type contactRetryTemplateData struct {
	Lang, ContactPath, Field, Message, FormToken, CSRF string
	Hidden                                             []contactHiddenField
	Captcha                                            contactCaptchaTemplateData
}

type contactEditFieldTemplateData struct {
	Name, Label, Value string
	MaxLength          int
}

type contactEditTemplateData struct {
	Lang, ContactPath, Message string
	Fields                     []contactEditFieldTemplateData
	Hidden                     []contactHiddenField
	Captcha                    contactCaptchaTemplateData
}

type contactReviewTemplateData struct {
	Lang, ContactPath, Email, Type, Subject, ReviewToken, CSRF string
	ConfirmFields, EditFields                                  []contactHiddenField
}

func (c *ContactWorkflow) pageFormFields(lang, typ string, security bool, r *http.Request) []contactTemplateField {
	required := func(name, kind, key string, maxLength int) contactTemplateField {
		return contactTemplateField{Name: name, Type: kind, LabelKey: key, MaxLength: maxLength, Required: true}
	}
	optional := func(name, kind, key string, maxLength int) contactTemplateField {
		return contactTemplateField{Name: name, Type: kind, LabelKey: key, MaxLength: maxLength, Optional: true}
	}
	selectField := func(name, key string, isRequired bool, choices ...contactTemplateOption) contactTemplateField {
		return contactTemplateField{Name: name, Type: "select", LabelKey: key, Required: isRequired, Options: choices}
	}
	option := func(value, key string) contactTemplateOption {
		return contactTemplateOption{Value: value, LabelKey: key}
	}
	fields := make([]contactTemplateField, 0, 20)
	if security {
		fields = append(fields,
			optional("researcher_gpg", "textarea", "contact.researcher_gpg", 16384),
			required("component", "text", "contact.component", 255),
			optional("endpoint", "url", "contact.endpoint", 2048),
			selectField("severity", "contact.severity", true, option("critical", "contact.severity_critical"), option("high", "contact.severity_high"), option("medium", "contact.severity_medium"), option("low", "contact.severity_low"), option("informational", "contact.severity_informational")),
			required("summary", "text", "contact.summary", 200),
			required("steps", "textarea", "contact.steps", 10000),
			required("impact", "textarea", "contact.impact", 5000),
			optional("suggested_fix", "textarea", "contact.suggested_fix", 5000),
			contactTemplateField{Name: "cve_requested", Type: "checkbox", LabelKey: "contact.cve_requested"},
			contactTemplateField{Name: "timeline_days", Type: "number", LabelKey: "contact.timeline", Value: "90"},
			selectField("credit_preference", "contact.credit_preference", true, option("name", "contact.credit_name"), option("handle", "contact.credit_handle_option"), option("no", "contact.credit_no"), option("anon", "contact.credit_anon")),
			optional("credit_handle", "text", "contact.credit_handle", 100),
			contactTemplateField{Name: "coordinated_disclosure", Type: "checkbox", LabelKey: "contact.coordinated_disclosure", Required: true},
		)
	} else {
		switch typ {
		case "abuse":
			fields = append(fields, required("reported_url", "url", "contact.reported_url", 2048))
			fields[len(fields)-1].Help, fields[len(fields)-1].HelpURL = "contact.reported_url_help", BuildURL(r, "/")
			fields = append(fields, selectField("reason", "contact.reason", true, option("illegal_content", "contact.reason_illegal_content"), option("terms_violation", "contact.reason_terms_violation"), option("harassment", "contact.reason_harassment"), option("malware_phishing", "contact.reason_malware_phishing"), option("other", "contact.reason_other")))
		case "dmca":
			fields = append(fields, required("reported_url", "url", "contact.reported_url", 2048))
			fields[len(fields)-1].Help, fields[len(fields)-1].HelpURL = "contact.reported_url_help", BuildURL(r, "/")
			fields = append(fields, required("copyrighted_work", "textarea", "contact.copyrighted_work", 2000), contactTemplateField{Name: "good_faith", Type: "checkbox", LabelKey: "contact.good_faith", Required: true}, contactTemplateField{Name: "accuracy", Type: "checkbox", LabelKey: "contact.accuracy", Required: true}, required("signature", "text", "contact.signature", 100))
		case "privacy":
			fields = append(fields, selectField("request_kind", "contact.request_kind", true, option("access", "contact.request_access"), option("export", "contact.request_export"), option("deletion", "contact.request_deletion"), option("correction", "contact.request_correction"), option("opt_out", "contact.request_opt_out"), option("other", "contact.reason_other")))
		}
	}
	if !security {
		fields = append(fields, required("subject", "text", "contact.subject", 200), required("message", "textarea", "contact.message", 5000))
	}
	_ = lang
	return fields
}

type ContactWorkflow struct {
	DB                              *database.DB
	PCIDSS                          bool
	InstallationSecret              []byte
	PreviousInstallationSecret      []byte
	PreviousInstallationSecretUntil time.Time
	EncryptionKey                   []byte
	PGPPublicKey                    func() []byte
	PGPLock                         func() (func(), error)
	FQDN                            string
	PublicAbuseEmail                string
	TorContactEmail                 func() string
	AppName                         string
	AppVersion                      string
	Commit                          string
	Captcha                         ContactCaptcha
	IssueCaptcha                    ContactCaptchaIssuer
	CaptchaProvider                 string
	CaptchaSiteKey                  string
	Delivery                        ContactDelivery
	SecurityDelivery                SecurityReportDelivery
	RenderPage                      func(http.ResponseWriter, *http.Request, string, string, string)
	CSRFToken                       func(http.ResponseWriter, *http.Request) string
	VerifyCSRF                      func(*http.Request) bool
	LocalPath                       func(*http.Request, string) string
	RouteExists                     func(*http.Request, string) bool
	ResolveRecipient                func(string) string
	EmailEnabled                    func() bool
	MinFill                         time.Duration
	MaxAge                          time.Duration
	ReviewMin                       time.Duration
	ReviewMax                       time.Duration
	PerIP                           int
	PerEmail                        int
	Global                          int
	Window                          time.Duration
	StrikeLimit                     int
	BanDuration                     time.Duration
	MaxLinks                        int
	RejectMarkup                    bool
	BlockedWords                    []string
	BlockedDomains                  []string
	DuplicateWindow                 time.Duration
	Now                             func() time.Time
	initOnce                        sync.Once
	mu                              sync.Mutex
	usedTokens                      map[string]time.Time
	duplicates                      map[string]*list.Element
	duplicateLRU                    *list.List
	requests                        map[string][]time.Time
	strikes                         map[string][]time.Time
	banned                          map[string]time.Time
}

type contactPayload map[string]string

type contactReview struct {
	Type    string `json:"type"`
	Email   string `json:"email"`
	Subject string `json:"subject"`
}

type contactFieldError struct {
	field string
}

func (e contactFieldError) Error() string { return "Your message could not be sent." }

func contactFieldFailure(field string) error { return contactFieldError{field: field} }

func contactFieldName(err error) string {
	var fieldError contactFieldError
	if errors.As(err, &fieldError) {
		return fieldError.field
	}
	return ""
}

func (c *ContactWorkflow) defaults() {
	c.initOnce.Do(c.initializeDefaults)
}

func (c *ContactWorkflow) initializeDefaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.MinFill <= 0 {
		c.MinFill = 2 * time.Second
	}
	if c.MaxAge <= 0 {
		c.MaxAge = 2 * time.Hour
	}
	if c.ReviewMin <= 0 {
		c.ReviewMin = 3 * time.Second
	}
	if c.ReviewMax <= 0 {
		c.ReviewMax = 30 * time.Minute
	}
	if c.usedTokens == nil {
		c.usedTokens = make(map[string]time.Time)
	}
	if c.duplicates == nil {
		c.duplicates = make(map[string]*list.Element)
	}
	if c.duplicateLRU == nil {
		c.duplicateLRU = list.New()
	}
	if c.requests == nil {
		c.requests = make(map[string][]time.Time)
	}
	if c.strikes == nil {
		c.strikes = make(map[string][]time.Time)
	}
	if c.banned == nil {
		c.banned = make(map[string]time.Time)
	}
	if c.PerIP <= 0 {
		c.PerIP = 5
	}
	if c.PerEmail <= 0 {
		c.PerEmail = 3
	}
	if c.Global <= 0 {
		c.Global = 60
	}
	if c.Window <= 0 {
		c.Window = time.Hour
	}
	if c.StrikeLimit <= 0 {
		c.StrikeLimit = 3
	}
	if c.BanDuration <= 0 {
		c.BanDuration = 24 * time.Hour
	}
	if c.MaxLinks <= 0 {
		c.MaxLinks = 10
	}
	if c.DuplicateWindow <= 0 {
		c.DuplicateWindow = 24 * time.Hour
	}
}

func (c *ContactWorkflow) localPath(r *http.Request, path string) string {
	if c.LocalPath != nil {
		return c.LocalPath(r, path)
	}
	return path
}

func (c *ContactWorkflow) emailEnabled() bool { return c.EmailEnabled == nil || c.EmailEnabled() }

// SecurityID returns the currently valid rotating security.txt id.
func (c *ContactWorkflow) SecurityID(at time.Time) string {
	return c.securityID(at.Unix() / 172800)
}

func (c *ContactWorkflow) securityID(window int64) string {
	mac := hmac.New(sha256.New, c.InstallationSecret)
	_, _ = fmt.Fprintf(mac, "%d", window)
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// ValidSecurityID accepts the current and preceding 48-hour security.txt id.
func (c *ContactWorkflow) ValidSecurityID(value string, now time.Time) (int64, bool) {
	if len(c.InstallationSecret) < 32 || len(value) != 16 {
		return 0, false
	}
	current := now.Unix() / 172800
	for _, window := range []int64{current, current - 1} {
		secrets := [][]byte{c.InstallationSecret}
		if now.Before(c.PreviousInstallationSecretUntil) {
			secrets = append(secrets, c.PreviousInstallationSecret)
		}
		for _, secret := range secrets {
			if len(secret) < 32 {
				continue
			}
			mac := hmac.New(sha256.New, secret)
			_, _ = fmt.Fprintf(mac, "%d", window)
			want := hex.EncodeToString(mac.Sum(nil))[:16]
			if subtle.ConstantTimeCompare([]byte(value), []byte(want)) == 1 {
				return window, true
			}
		}
	}
	return 0, false
}

func (c *ContactWorkflow) securityMode(r *http.Request, fields contactPayload) bool {
	value := fields["security_id"]
	if value == "" {
		return false
	}
	_, valid := c.ValidSecurityID(value, c.Now())
	if valid {
		return true
	}
	digest := sha256.Sum256([]byte(value))
	log.Printf("security.security_id_invalid ip=%s user_agent=%q id_hash=%s", contactClientIP(r), r.UserAgent(), hex.EncodeToString(digest[:])[:8])
	delete(fields, "security_id")
	return false
}

func (c *ContactWorkflow) reviewType(fields contactPayload, security bool) string {
	if security {
		return "security"
	}
	return fields["type"]
}

// ServeContact is suitable for both GET and POST /server/contact and the API mirror.
func (c *ContactWorkflow) ServeContact(w http.ResponseWriter, r *http.Request) {
	c.defaults()
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if r.Method == http.MethodHead {
		if len(c.InstallationSecret) < 32 || c.IssueCaptcha == nil || c.Captcha == nil {
			c.contactError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "The contact form is temporarily unavailable.")
			return
		}
		switch {
		case wantsJSON(r):
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		case frontendPageFormat(r) == "text":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method == http.MethodGet {
		c.serveForm(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, HEAD, POST")
		c.contactError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	fields := make(contactPayload)
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
			c.contactError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Your message could not be sent.")
			return
		}
	} else {
		if err := r.ParseForm(); err != nil {
			c.contactError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Your message could not be sent.")
			return
		}
		for key, values := range r.PostForm {
			if len(values) > 0 {
				fields[key] = values[0]
			}
		}
	}
	if len(r.URL.Path) > 0 && strings.HasPrefix(r.URL.Path, "/api/") {
		c.serveAPI(w, r, fields)
		return
	}
	if !contactSameOrigin(r) {
		c.blocked(r, "origin")
		c.strike(r)
		c.contactError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Please submit the form from this site")
		return
	}
	if c.VerifyCSRF == nil || !c.VerifyCSRF(r) {
		c.contactError(w, r, http.StatusForbidden, "FORBIDDEN", "Please reload the contact form and try again.")
		return
	}
	c.serveHTMLPost(w, r, fields)
}

func contactSameOrigin(r *http.Request) bool {
	origin, referer, fetchSite := r.Header.Get("Origin"), r.Header.Get("Referer"), r.Header.Get("Sec-Fetch-Site")
	if origin == "" && referer == "" && fetchSite == "" {
		return false
	}
	if fetchSite != "" && fetchSite != "same-origin" {
		return false
	}
	requestOrigin, err := url.Parse(BuildURL(r, "/"))
	if err != nil {
		return false
	}
	if origin != "" {
		u, err := url.Parse(origin)
		return err == nil && u.User == nil && strings.EqualFold(u.Host, requestOrigin.Host) && u.Scheme == requestOrigin.Scheme && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
	}
	if referer != "" {
		u, err := url.Parse(referer)
		return err == nil && u.User == nil && strings.EqualFold(u.Host, requestOrigin.Host) && u.Scheme == requestOrigin.Scheme
	}
	return fetchSite == "same-origin"
}

func (c *ContactWorkflow) serveForm(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromContext(r.Context())
	if len(c.InstallationSecret) < 32 || c.IssueCaptcha == nil || c.Captcha == nil {
		c.contactError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "The contact form is temporarily unavailable.")
		return
	}
	securityID := r.URL.Query().Get("security_id")
	security := false
	if securityID != "" {
		_, security = c.ValidSecurityID(securityID, c.Now())
		if !security {
			digest := sha256.Sum256([]byte(securityID))
			log.Printf("security.security_id_invalid ip=%s user_agent=%q id_hash=%s", contactClientIP(r), r.UserAgent(), hex.EncodeToString(digest[:])[:8])
			securityID = ""
		}
	}
	typ := r.URL.Query().Get("type")
	if security {
		typ = "security"
	} else if !oneOf(typ, "", "abuse", "dmca", "privacy") {
		typ = ""
	}
	token, err := c.formToken(c.Now())
	if err != nil {
		c.contactError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "The contact form is temporarily unavailable.")
		return
	}
	csrf := ""
	if c.CSRFToken != nil {
		csrf = c.CSRFToken(w, r)
	}
	captchaID, captchaQuestion := "", ""
	captchaID, captchaQuestion, err = c.IssueCaptcha(r.Context(), r)
	if err != nil {
		c.contactError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "The contact form is temporarily unavailable.")
		return
	}
	abuseEmail := strings.TrimSpace(c.PublicAbuseEmail)
	if isOverlayHost(r) {
		abuseEmail = ""
		if isTorRequest(r) && c.TorContactEmail != nil {
			abuseEmail = strings.TrimSpace(c.TorContactEmail())
		}
	}
	if wantsJSON(r) {
		types := []string{}
		if c.emailEnabled() {
			types = []string{"abuse", "dmca", "privacy"}
		}
		if security {
			types = []string{"security"}
		}
		captcha := c.captchaDescriptor(r, captchaID, captchaQuestion)
		data := map[string]any{"type": typ, "fields": contactFieldDescriptors(typ, security), "captcha": captcha, "form_token": token, "types": types, "security_url": BuildURL(r, "/server/security"), "abuse_email": abuseEmail}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
		return
	}
	contactPath := c.localPath(r, "/server/contact")
	securityPath := c.localPath(r, "/server/security")
	choosing := typ == "" || (!security && (typ != "abuse" && typ != "dmca" && typ != "privacy" || !c.emailEnabled()))
	pageData := contactPageTemplateData{
		Lang:         lang,
		ContactPath:  contactPath,
		SecurityPath: securityPath,
		SecurityID:   securityID,
		Type:         typ,
		FormToken:    token,
		CSRF:         csrf,
		AbuseEmail:   abuseEmail,
		Choosing:     choosing,
		EmailEnabled: c.emailEnabled(),
		Security:     security,
		CommonFields: contactTemplateFields{Lang: lang, BaseURL: requestBasePath(r), Fields: []contactTemplateField{{Name: "name", Type: "text", LabelKey: "contact.name", MaxLength: 100, Required: true}, {Name: "email", Type: "email", LabelKey: "contact.email", MaxLength: 254, Required: true}}},
		Fields:       contactTemplateFields{Lang: lang, BaseURL: requestBasePath(r), Fields: c.pageFormFields(lang, typ, security, r)},
		Captcha:      contactCaptchaTemplateData{Lang: lang, Provider: c.captchaProviderForRequest(r), ID: captchaID, Question: captchaQuestion, SiteKey: c.CaptchaSiteKey, CSPNonce: cspNonceFromRequest(r), NoJS: noJSHTMLRequest(r)},
	}
	if c.emailEnabled() {
		for _, choice := range []struct{ typ, key string }{{"abuse", "contact.choose_abuse"}, {"dmca", "contact.choose_dmca"}, {"privacy", "contact.choose_privacy"}} {
			pageData.TypeLinks = append(pageData.TypeLinks, contactTemplateField{Href: c.localPath(r, "/server/contact") + "?type=" + choice.typ, LabelKey: choice.key})
		}
	}
	pageTitle := i18n.T(lang, "contact.title", nil)
	switch typ {
	case "abuse":
		pageTitle = i18n.T(lang, "contact.title_abuse", nil)
	case "dmca":
		pageTitle = i18n.T(lang, "contact.title_dmca", nil)
	case "privacy":
		pageTitle = i18n.T(lang, "contact.title_privacy", nil)
	case "security":
		pageTitle = i18n.T(lang, "contact.title_security", nil)
	}
	body, renderErr := renderPageTemplate(r, "template/page/contact.tmpl", "content", pageData)
	if renderErr != nil {
		writeContactTemplateFailure(w, r, http.StatusInternalServerError)
		return
	}
	c.renderHTML(w, r, pageTitle, "", string(body))
}

func (c *ContactWorkflow) captchaDescriptor(r *http.Request, id, question string) map[string]any {
	provider := c.captchaProviderForRequest(r)
	simple := map[string]string{"provider": "simple", "captcha_id": id, "question": question}
	if provider == "simple" {
		return map[string]any{"provider": "simple", "captcha_id": id, "question": question}
	}
	return map[string]any{"provider": provider, "site_key": c.CaptchaSiteKey, "fallback": simple}
}

func (c *ContactWorkflow) captchaProviderForRequest(r *http.Request) string {
	host, _ := candidateHost(r.Host)
	if isTorRequest(r) || strings.HasSuffix(strings.ToLower(host), ".onion") || strings.HasSuffix(strings.ToLower(host), ".i2p") {
		return "simple"
	}
	if c.CaptchaProvider == "recaptcha" || c.CaptchaProvider == "hcaptcha" {
		return c.CaptchaProvider
	}
	return "simple"
}

func (c *ContactWorkflow) renderHTML(w http.ResponseWriter, r *http.Request, title, lead, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if c.RenderPage != nil {
		c.RenderPage(w, r, title, lead, body)
		return
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	lang, languageName, direction := languageDisplay(r)
	page := publicPage{
		Title: title, PageHeading: title, Lead: lead, Body: template.HTML(body),
		Lang: lang, LanguageName: languageName, Dir: direction, Theme: themeForRequest(r),
		NextTheme: nextTheme(themeForRequest(r)), CSRFToken: csrfToken(w, r), CurrentPath: r.URL.Path,
		BrandTitle: "ZIP Codes", FaviconURL: "/favicon.ico", SEOPageTitle: title,
		NoIndex: true, SEO: seoTemplateData{Robots: "noindex,nofollow"},
	}
	var rendered bytes.Buffer
	if err := parseWebTemplate("template/page/public.tmpl").ExecuteTemplate(&rendered, "base", pageTemplateData(r, page)); err != nil {
		renderFallbackErrorResponse(w, r, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rendered.Bytes())
}

func contactTypeText(language, reportType string) string {
	key := "contact.title"
	switch reportType {
	case "abuse":
		key = "contact.title_abuse"
	case "dmca":
		key = "contact.title_dmca"
	case "privacy":
		key = "contact.title_privacy"
	case "security", "security report":
		key = "contact.title_security"
	}
	return i18n.T(language, key, nil)
}

func contactFieldLabel(language, field string) string {
	keys := map[string]string{
		"name": "contact.name", "email": "contact.email", "reported_url": "contact.reported_url", "reason": "contact.reason",
		"copyrighted_work": "contact.copyrighted_work", "good_faith": "contact.good_faith", "accuracy": "contact.accuracy", "signature": "contact.signature",
		"request_kind": "contact.request_kind", "subject": "contact.subject", "message": "contact.message", "researcher_gpg": "contact.researcher_gpg",
		"component": "contact.component", "endpoint": "contact.endpoint", "severity": "contact.severity", "summary": "contact.summary", "steps": "contact.steps",
		"impact": "contact.impact", "suggested_fix": "contact.suggested_fix", "cve_requested": "contact.cve_requested", "timeline_days": "contact.timeline",
		"credit_preference": "contact.credit_preference", "credit_handle": "contact.credit_handle", "coordinated_disclosure": "contact.coordinated_disclosure",
	}
	if key := keys[field]; key != "" {
		return i18n.T(language, key, nil)
	}
	return strings.ReplaceAll(field, "_", " ")
}

func contactMessage(language, message string) string {
	key := ""
	switch strings.TrimSpace(message) {
	case "Please try again":
		key = "contact.retry_message"
	case "Please try again later", "Please try again later.":
		key = "contact.retry_later"
	case "Please wait a moment and submit again":
		key = "contact.submit_again"
	case "Your message could not be sent.":
		key = "contact.message_failed"
	case "The contact form is temporarily unavailable.":
		key = "contact.form_unavailable"
	case "Please read the details and confirm":
		key = "contact.confirm_read_details"
	case "Email features require SMTP configuration", "Email features require SMTP configuration.":
		key = "contact.email_unavailable"
	case "Please reload the contact form and try again.":
		key = "contact.return_contact"
	}
	if key != "" {
		return i18n.T(language, key, nil)
	}
	return message
}

func contactFieldDescriptors(_ string, security bool) []map[string]any {
	field := func(name, kind string, required bool, max any) map[string]any {
		return map[string]any{"name": name, "type": kind, "required": required, "max_length": max, "required_when": nil, "max_length_when": nil}
	}
	requiredWhen := func(value map[string]any, key, match string, values []string) {
		rule := map[string]any{"field": key}
		if match != "" {
			rule["equals"] = match
		} else {
			rule["in"] = values
		}
		value["required_when"] = rule
	}
	fields := []map[string]any{field("name", "text", true, 100), field("email", "email", true, 254)}
	if security {
		researcherGPG := field("researcher_gpg", "url_or_key", false, 16384)
		researcherGPG["max_length_when"] = []map[string]any{{"prefix": "https://", "max_length": 2048}}
		creditHandle := field("credit_handle", "text", false, 100)
		creditHandle["required_when"] = map[string]string{"field": "credit_preference", "equals": "handle"}
		fields = append(fields, researcherGPG, field("component", "text", true, 255), field("endpoint", "text", false, 2048), field("severity", "enum", true, nil), field("summary", "text", true, 200), field("steps", "textarea", true, 10000), field("impact", "textarea", true, 5000), field("suggested_fix", "textarea", false, 5000), field("cve_requested", "checkbox", false, nil), field("timeline_days", "number", false, nil), field("credit_preference", "enum", true, nil), creditHandle, field("coordinated_disclosure", "checkbox", true, nil))
	} else {
		typeField := field("type", "enum", true, nil)
		reportedURL := field("reported_url", "url", false, 2048)
		requiredWhen(reportedURL, "type", "", []string{"abuse", "dmca"})
		reason := field("reason", "enum", false, nil)
		requiredWhen(reason, "type", "abuse", nil)
		copyrightedWork := field("copyrighted_work", "textarea", false, 2000)
		goodFaith := field("good_faith", "checkbox", false, nil)
		accuracy := field("accuracy", "checkbox", false, nil)
		signature := field("signature", "text", false, 100)
		for _, conditional := range []map[string]any{copyrightedWork, goodFaith, accuracy, signature} {
			requiredWhen(conditional, "type", "dmca", nil)
		}
		requestKind := field("request_kind", "enum", false, nil)
		requiredWhen(requestKind, "type", "privacy", nil)
		fields = append(fields, typeField, reportedURL, reason, copyrightedWork, goodFaith, accuracy, signature, requestKind)
		fields = append(fields, field("subject", "text", true, 200), field("message", "textarea", true, 5000))
	}
	return append(fields, field("captcha", "captcha", true, nil))
}

func (c *ContactWorkflow) serveHTMLPost(w http.ResponseWriter, r *http.Request, fields contactPayload) {
	contactPath := c.localPath(r, "/server/contact")
	step := fields["step"]
	if step == "" {
		step = "submit"
	}
	security := c.securityMode(r, fields)
	if err := c.validateShape(fields, security); err != nil {
		c.blocked(r, "shape")
		c.contactErrorForField(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error(), contactFieldName(err))
		return
	}
	if step == "edit" {
		token, err := c.formToken(c.Now())
		if err != nil {
			c.contactError(w, r, 500, "INTERNAL", "Please try again")
			return
		}
		fields["form_token"] = token
		c.renderEdit(w, r, fields, security)
		return
	}
	if step == "submit" {
		if !c.validFormToken(fields["form_token"], c.Now(), true) {
			c.blocked(r, "fill_time")
			c.strike(r)
			c.renderContactRetryError(w, r, 400, "VALIDATION_FAILED", "Please wait a moment and submit again", "form_token", fields, security)
			return
		}
		freshFormToken, tokenErr := c.formToken(c.Now())
		if tokenErr != nil {
			c.contactError(w, r, 500, "INTERNAL", "Please try again.")
			return
		}
		fields["form_token"] = freshFormToken
		if reason := c.rateExceeded(r, fields["email"], false); reason != "" {
			c.blocked(r, reason)
			c.contactError(w, r, 429, "RATE_LIMITED", "Please try again later.")
			return
		}
		if c.Captcha == nil || c.Captcha.VerifyContactCaptcha(r.Context(), r, fields) != nil {
			c.blocked(r, "captcha")
			c.strike(r)
			c.renderContactRetryError(w, r, 400, "VALIDATION_FAILED", "Your message could not be sent.", "captcha", fields, security)
			return
		}
		if err := c.validateContent(r, fields, security); err != nil {
			c.blocked(r, contactContentBlockReason(err))
			c.strike(r)
			c.contactError(w, r, 400, "VALIDATION_FAILED", "Your message could not be sent.")
			return
		}
		review, err := c.reviewToken(fields, fields["website"] != "", c.Now())
		if err != nil {
			c.contactError(w, r, 500, "INTERNAL", "Please try again.")
			return
		}
		lang := i18n.FromContext(r.Context())
		data := contactReviewTemplateData{
			Lang: lang, ContactPath: contactPath, Email: fields["email"],
			Type: contactTypeText(lang, c.reviewType(fields, security)), Subject: c.subject(fields),
			ReviewToken: review, CSRF: fields["csrf_token"],
		}
		for key, value := range fields {
			if value != "" && !oneOf(key, "website", "captcha_answer", "captcha_id", "captcha_response", "g-recaptcha-response", "h-captcha-response") {
				data.ConfirmFields = append(data.ConfirmFields, contactHiddenField{Name: key, Value: value})
			}
		}
		for _, key := range []string{"type", "security_id", "name", "email", "reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature", "request_kind", "subject", "message", "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure", "form_token"} {
			if value := fields[key]; value != "" {
				data.EditFields = append(data.EditFields, contactHiddenField{Name: key, Value: value})
			}
		}
		body, renderErr := renderPageTemplate(r, "template/page/contact_review.tmpl", "content", data)
		if renderErr != nil {
			writeContactTemplateFailure(w, r, http.StatusInternalServerError)
			return
		}
		c.renderHTML(w, r, i18n.T(lang, "contact.confirm_details", nil), i18n.T(lang, "contact.review_lead", nil), string(body))
		return
	}
	if step != "confirm" || fields["confirmed"] != "true" || !c.validReviewToken(fields["review_token"], fields, c.Now(), true) {
		c.blocked(r, "review")
		c.strike(r)
		c.contactError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Please read the details and confirm")
		return
	}
	if c.reviewDropped(fields["review_token"]) {
		c.success(w, r, map[string]any{"accepted": true})
		return
	}
	if fields["website"] != "" {
		c.blocked(r, "honeypot")
		c.success(w, r, map[string]any{"accepted": true})
		return
	}
	if reason := c.rateExceeded(r, fields["email"], true); reason != "" {
		c.blocked(r, reason)
		c.contactError(w, r, 429, "RATE_LIMITED", "Please try again later.")
		return
	}
	if !security && c.duplicate(fields) {
		c.blocked(r, "duplicate")
		c.success(w, r, map[string]any{"accepted": true})
		return
	}
	if security {
		c.submitSecurity(w, r, fields)
		return
	}
	if c.Delivery == nil || c.ResolveRecipient == nil {
		c.contactError(w, r, http.StatusServiceUnavailable, "DELIVERY_UNAVAILABLE", "Email features require SMTP configuration")
		return
	}
	typ := fields["type"]
	recipient := c.ResolveRecipient(typ)
	body := contactPlainText(fields)
	if err := c.Delivery.DeliverContact(r.Context(), fields["type"], contactClientIP(r), recipient, fields["email"], "["+c.AppName+" contact] "+fields["subject"], body); err != nil {
		c.contactError(w, r, http.StatusServiceUnavailable, "DELIVERY_UNAVAILABLE", "Email features require SMTP configuration")
		return
	}
	c.success(w, r, map[string]any{"accepted": true})
}

func (c *ContactWorkflow) serveAPI(w http.ResponseWriter, r *http.Request, fields contactPayload) {
	// API uses the same steps and validation; form tokens are echoed by the JSON responses.
	if _, exists := fields["csrf_token"]; exists {
		c.blocked(r, "shape")
		c.contactError(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "Your message could not be sent.")
		return
	}
	step := fields["step"]
	if step == "" {
		step = "submit"
	}
	security := c.securityMode(r, fields)
	if err := c.validateShape(fields, security); err != nil {
		c.blocked(r, "shape")
		c.contactErrorForField(w, r, 400, "VALIDATION_FAILED", err.Error(), contactFieldName(err))
		return
	}
	if step == "edit" {
		token, err := c.formToken(c.Now())
		if err != nil {
			c.contactError(w, r, 500, "INTERNAL", "Please try again")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"form_token": token, "values": fields}})
		return
	}
	if step == "submit" {
		if !c.validFormToken(fields["form_token"], c.Now(), true) {
			c.blocked(r, "fill_time")
			c.strike(r)
			c.contactErrorForField(w, r, 400, "VALIDATION_FAILED", "Please wait a moment and submit again", "form_token")
			return
		}
		freshFormToken, tokenErr := c.formToken(c.Now())
		if tokenErr != nil {
			c.contactError(w, r, 500, "INTERNAL", "Please try again.")
			return
		}
		fields["form_token"] = freshFormToken
		if reason := c.rateExceeded(r, fields["email"], false); reason != "" {
			c.blocked(r, reason)
			c.contactError(w, r, 429, "RATE_LIMITED", "Please try again later.")
			return
		}
		if c.Captcha == nil || c.Captcha.VerifyContactCaptcha(r.Context(), r, fields) != nil {
			c.blocked(r, "captcha")
			c.strike(r)
			c.contactErrorForField(w, r, 400, "VALIDATION_FAILED", "Your message could not be sent.", "captcha")
			return
		}
		if err := c.validateContent(r, fields, security); err != nil {
			c.blocked(r, contactContentBlockReason(err))
			c.strike(r)
			c.contactError(w, r, 400, "VALIDATION_FAILED", "Your message could not be sent.")
			return
		}
		token, err := c.reviewToken(fields, fields["website"] != "", c.Now())
		if err != nil {
			c.contactError(w, r, 500, "INTERNAL", "Please try again.")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"review": contactReview{c.reviewType(fields, security), fields["email"], c.subject(fields)}, "review_token": token, "form_token": fields["form_token"], "confirm_after_seconds": int(c.ReviewMin.Seconds())}})
		return
	}
	if step != "confirm" || fields["confirmed"] != "true" || !c.validReviewToken(fields["review_token"], fields, c.Now(), true) {
		c.blocked(r, "review")
		c.strike(r)
		c.contactError(w, r, 400, "VALIDATION_FAILED", "Please read the details and confirm")
		return
	}
	if c.reviewDropped(fields["review_token"]) {
		c.success(w, r, map[string]any{"accepted": true})
		return
	}
	if fields["website"] != "" {
		c.blocked(r, "honeypot")
		c.success(w, r, map[string]any{"accepted": true})
		return
	}
	if reason := c.rateExceeded(r, fields["email"], true); reason != "" {
		c.blocked(r, reason)
		c.contactError(w, r, 429, "RATE_LIMITED", "Please try again later.")
		return
	}
	if fields["security_id"] == "" && c.duplicate(fields) {
		c.blocked(r, "duplicate")
		c.success(w, r, map[string]any{"accepted": true})
		return
	}
	if fields["security_id"] != "" {
		c.submitSecurity(w, r, fields)
		return
	}
	if c.Delivery == nil || c.ResolveRecipient == nil {
		c.contactError(w, r, 503, "DELIVERY_UNAVAILABLE", "Email features require SMTP configuration")
		return
	}
	body := contactPlainText(fields)
	if err := c.Delivery.DeliverContact(r.Context(), fields["type"], contactClientIP(r), c.ResolveRecipient(fields["type"]), fields["email"], "["+c.AppName+" contact] "+fields["subject"], body); err != nil {
		c.contactError(w, r, 503, "DELIVERY_UNAVAILABLE", "Email features require SMTP configuration")
		return
	}
	c.success(w, r, map[string]any{"accepted": true})
}

func (c *ContactWorkflow) submitSecurity(w http.ResponseWriter, r *http.Request, fields contactPayload) {
	if c.PGPLock != nil {
		release, err := c.PGPLock()
		if err != nil {
			c.contactError(w, r, 503, "UNAVAILABLE", "Please try again later")
			return
		}
		defer release()
	}
	window, valid := c.ValidSecurityID(fields["security_id"], c.Now())
	if !valid {
		c.contactError(w, r, 400, "VALIDATION_FAILED", "Your message could not be sent.")
		return
	}
	if c.DB == nil || len(c.EncryptionKey) != 32 {
		c.contactError(w, r, 503, "UNAVAILABLE", "Please try again later")
		return
	}
	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	trackingID := "sec_" + hex.EncodeToString(idBytes)
	body := map[string]string{}
	for _, key := range []string{"name", "email", "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure"} {
		body[key] = fields[key]
	}
	body["app_version"] = c.AppVersion
	body["commit_hash"] = c.Commit
	body["timestamp"] = c.Now().UTC().Format(time.RFC3339)
	body["request_user_agent"] = r.UserAgent()
	serialized, err := json.Marshal(body)
	if err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	bodyAlgorithm := "aes-256-gcm"
	var encBody []byte
	if c.PGPPublicKey != nil {
		if publicKey := c.PGPPublicKey(); len(publicKey) > 0 {
			encBody, err = projectsecurity.EncryptArmoredToPublicKey(publicKey, serialized)
			if err != nil {
				c.contactError(w, r, 500, "INTERNAL", "Please try again later")
				return
			}
			bodyAlgorithm = "pgp"
		}
	}
	if len(encBody) == 0 {
		encBody, err = projectsecurity.EncryptAESGCM(c.EncryptionKey, serialized)
	}
	if err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	contactBytes, err := json.Marshal(map[string]string{"email": fields["email"], "researcher_gpg": fields["researcher_gpg"]})
	if err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	encContact, err := projectsecurity.EncryptAESGCM(c.EncryptionKey, contactBytes)
	if err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	statusToken := make([]byte, 32)
	if _, err := rand.Read(statusToken); err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	tokenHash := sha256.Sum256(statusToken)
	var creditName *string
	creditPref := fields["credit_preference"]
	if creditPref == "name" {
		n := fields["name"]
		creditName = &n
	}
	if creditPref == "handle" {
		n := fields["credit_handle"]
		creditName = &n
	}
	err = c.DB.CreateSecurityReport(r.Context(), database.SecurityReport{TrackingID: trackingID, IDWindow: window, Severity: strings.ToLower(fields["severity"]), Component: fields["component"], BodyEncrypted: encBody, BodyAlgorithm: bodyAlgorithm, ContactEncrypted: encContact, ResearcherLanguage: i18n.FromContext(r.Context()), CreditPreference: creditPref, CreditName: creditName, CVERequested: fields["cve_requested"] == "true", TokenHash: hex.EncodeToString(tokenHash[:]), CreatedAt: c.Now().UTC()})
	if err != nil {
		c.contactError(w, r, 500, "INTERNAL", "Please try again later")
		return
	}
	maintainerSent := false
	acknowledgmentSent := false
	if c.SecurityDelivery != nil {
		statusURL, originResolved := BuildAbsoluteURL(r, "/server/security/report/"+trackingID+"?token="+hex.EncodeToString(statusToken))
		if originResolved {
			maintainerSent, acknowledgmentSent, _ = c.SecurityDelivery.DeliverSecurityReport(r.Context(), contactClientIP(r), trackingID, encBody, fields["email"], fields["researcher_gpg"], statusURL)
		} else {
			log.Printf("WARN security report delivery skipped: absolute origin unavailable tracking_id=%s", trackingID)
		}
	}
	if auditErr := c.DB.RecordAuditEventFromSourceWithUserAgent("security", "security.report_received", auditRequestSource(r), auditNetworkActorIP(c.PCIDSS, requestIP(r.RemoteAddr)), r.UserAgent(), "security_report", trackingID, map[string]any{"severity": strings.ToLower(fields["severity"]), "component": sanitizeSecurityComponent(fields["component"]), "notified": maintainerSent}, true); auditErr != nil {
		log.Printf("WARN could not record security report audit event tracking_id=%s", trackingID)
	}
	c.success(w, r, map[string]any{"tracking_id": trackingID, "acknowledgment_sent": acknowledgmentSent})
}

func sanitizeSecurityComponent(value string) string {
	return strings.Join(strings.Fields(strings.Map(func(char rune) rune {
		if char < 0x20 || char == 0x7f {
			return ' '
		}
		return char
	}, value)), " ")
}

func contactPlainText(fields contactPayload) string {
	var body strings.Builder
	for _, key := range []string{"type", "name", "email", "reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature", "request_kind", "subject", "message"} {
		if fields[key] == "" {
			continue
		}
		_, _ = fmt.Fprintf(&body, "%s: %s\n", strings.ReplaceAll(key, "_", " "), fields[key])
	}
	return body.String()
}

func (c *ContactWorkflow) validateShape(fields contactPayload, security bool) error {
	if len(fields) > 32 {
		return errors.New("contact submission rejected")
	}
	for _, key := range []string{"confirmed", "good_faith", "accuracy", "cve_requested", "coordinated_disclosure"} {
		value, exists := fields[key]
		if !exists {
			continue
		}
		parsed, err := config.ParseBool(value, false)
		if err != nil {
			return contactFieldFailure(key)
		}
		fields[key] = strconv.FormatBool(parsed)
	}
	allowed := strings.Fields("name email security_id csrf_token form_token step review_token confirmed website captcha_answer captcha_id captcha_response g-recaptcha-response h-captcha-response type subject message reported_url reason copyrighted_work good_faith accuracy signature request_kind researcher_gpg component endpoint severity summary steps impact suggested_fix cve_requested timeline_days credit_preference credit_handle coordinated_disclosure")
	for key, value := range fields {
		if !oneOf(key, allowed...) {
			return errors.New("contact submission rejected")
		}
		if security && oneOf(key, "type", "subject", "message", "reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature", "request_kind") {
			return errors.New("contact submission rejected")
		}
		if !security && oneOf(key, "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure") {
			return errors.New("contact submission rejected")
		}
		if !security && fields["type"] == "abuse" && oneOf(key, "copyrighted_work", "good_faith", "accuracy", "signature", "request_kind") {
			return errors.New("contact submission rejected")
		}
		if !security && fields["type"] == "dmca" && oneOf(key, "reason", "request_kind") {
			return errors.New("contact submission rejected")
		}
		if !security && fields["type"] == "privacy" && oneOf(key, "reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature") {
			return errors.New("contact submission rejected")
		}
		if !utf8.ValidString(value) || strings.ContainsAny(value, "\x00\u202a\u202b\u202d\u202e\u2066\u2067\u2068\u2069\u200b\u200c\u200d") {
			return contactFieldFailure(key)
		}
		if len([]rune(strings.TrimSpace(value))) > contactMaxLength(key) {
			return contactFieldFailure(key)
		}
	}
	// Each contact type has its own field set. Workflow controls and the
	// shared name/email fields are allowed for every type.
	common := strings.Fields("name email csrf_token form_token step review_token confirmed website captcha_answer captcha_id captcha_response g-recaptcha-response h-captcha-response")
	var typeFields []string
	if security {
		typeFields = strings.Fields("security_id researcher_gpg component endpoint severity summary steps impact suggested_fix cve_requested timeline_days credit_preference credit_handle coordinated_disclosure")
	} else {
		switch fields["type"] {
		case "abuse":
			typeFields = strings.Fields("type reported_url reason subject message")
		case "dmca":
			typeFields = strings.Fields("type reported_url copyrighted_work good_faith accuracy signature subject message")
		case "privacy":
			typeFields = strings.Fields("type request_kind subject message")
		default:
			return errors.New("contact submission rejected")
		}
	}
	for key := range fields {
		if !oneOf(key, append(common, typeFields...)...) {
			return errors.New("contact submission rejected")
		}
	}
	for _, key := range []string{"name", "email", "subject"} {
		if strings.ContainsAny(fields[key], "\r\n\x00") {
			return contactFieldFailure(key)
		}
	}
	if fields["name"] == "" {
		return contactFieldFailure("name")
	}
	if fields["email"] == "" {
		return contactFieldFailure("email")
	}
	address, err := mail.ParseAddress(fields["email"])
	if err != nil || address.Address != fields["email"] || strings.ContainsAny(fields["email"], ",;<>\r\n") {
		return contactFieldFailure("email")
	}
	if security {
		if fields["security_id"] == "" {
			return contactFieldFailure("security_id")
		}
		for _, key := range []string{"component", "severity", "summary", "steps", "impact", "credit_preference", "coordinated_disclosure"} {
			if fields[key] == "" {
				return contactFieldFailure(key)
			}
		}
		if !oneOf(strings.ToLower(fields["severity"]), "critical", "high", "medium", "low", "informational") {
			return contactFieldFailure("severity")
		}
		if fields["coordinated_disclosure"] != "true" {
			return contactFieldFailure("coordinated_disclosure")
		}
		if fields["credit_preference"] == "handle" && fields["credit_handle"] == "" {
			return contactFieldFailure("credit_handle")
		}
		if fields["researcher_gpg"] != "" && strings.HasPrefix(fields["researcher_gpg"], "https://") && len([]rune(fields["researcher_gpg"])) > 2048 {
			return contactFieldFailure("researcher_gpg")
		}
		return nil
	}
	if !oneOf(fields["type"], "abuse", "dmca", "privacy") {
		return contactFieldFailure("type")
	}
	if fields["subject"] == "" {
		return contactFieldFailure("subject")
	}
	if fields["message"] == "" {
		return contactFieldFailure("message")
	}
	if fields["type"] == "abuse" && !oneOf(fields["reason"], "illegal_content", "terms_violation", "harassment", "malware_phishing", "other") {
		return contactFieldFailure("reason")
	}
	if oneOf(fields["type"], "abuse", "dmca") && fields["reported_url"] == "" {
		return contactFieldFailure("reported_url")
	}
	if fields["type"] == "dmca" {
		for _, key := range []string{"copyrighted_work", "good_faith", "accuracy", "signature"} {
			if fields[key] == "" || (oneOf(key, "good_faith", "accuracy") && fields[key] != "true") {
				return contactFieldFailure(key)
			}
		}
	}
	if fields["type"] == "privacy" && !oneOf(fields["request_kind"], "access", "export", "deletion", "correction", "opt_out", "other") {
		return contactFieldFailure("request_kind")
	}
	return nil
}

func contactMaxLength(key string) int {
	limits := map[string]int{"name": 100, "email": 254, "subject": 200, "message": 5000, "reported_url": 2048, "reason": 32, "copyrighted_work": 2000, "signature": 100, "request_kind": 32, "researcher_gpg": 16384, "component": 255, "endpoint": 2048, "severity": 16, "summary": 200, "steps": 10000, "impact": 5000, "suggested_fix": 5000, "timeline_days": 4, "credit_preference": 8, "credit_handle": 100, "security_id": 16, "csrf_token": 128, "form_token": 128, "review_token": 300, "website": 200, "captcha_answer": 12, "type": 16, "step": 10, "confirmed": 5, "good_faith": 5, "accuracy": 5, "cve_requested": 5, "coordinated_disclosure": 5}
	if limit, ok := limits[key]; ok {
		return limit
	}
	return 40000
}

func oneOf(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func (c *ContactWorkflow) subject(f contactPayload) string {
	if f["security_id"] != "" {
		return f["summary"]
	}
	return f["subject"]
}

func (c *ContactWorkflow) formToken(now time.Time) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	issued, n := strconv.FormatInt(now.Unix(), 10), hex.EncodeToString(nonce)
	return issued + "." + n + "." + c.sign("contact-form|"+issued+"|"+n), nil
}

func (c *ContactWorkflow) sign(value string) string {
	mac := hmac.New(sha256.New, c.InstallationSecret)
	_, _ = mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

func (c *ContactWorkflow) validFormToken(token string, now time.Time, consume bool) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return false
	}
	want := c.sign("contact-form|" + parts[0] + "|" + parts[1])
	if subtle.ConstantTimeCompare([]byte(want), []byte(parts[2])) != 1 {
		return false
	}
	age := now.Sub(time.Unix(issued, 0))
	if age < c.MinFill || age > c.MaxAge {
		return false
	}
	return c.useNonce(parts[1], now.Add(c.MaxAge), consume)
}

func (c *ContactWorkflow) reviewToken(fields contactPayload, dropped bool, now time.Time) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	issued, n := strconv.FormatInt(now.Unix(), 10), hex.EncodeToString(nonce)
	flags := ""
	if dropped {
		flags = "d"
	}
	hash := c.fieldsHash(fields)
	signed := "contact-review|" + issued + "|" + n + "|" + flags + "|" + hash
	return issued + "." + n + "." + flags + "." + c.sign(signed), nil
}

func (c *ContactWorkflow) validReviewToken(token string, fields contactPayload, now time.Time, consume bool) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 4 {
		return false
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return false
	}
	age := now.Sub(time.Unix(issued, 0))
	if age < c.ReviewMin || age > c.ReviewMax {
		return false
	}
	want := c.sign("contact-review|" + parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + c.fieldsHash(fields))
	if subtle.ConstantTimeCompare([]byte(want), []byte(parts[3])) != 1 {
		return false
	}
	return c.useNonce(parts[1], now.Add(c.ReviewMax), consume)
}

func (c *ContactWorkflow) reviewDropped(token string) bool {
	parts := strings.Split(token, ".")
	return len(parts) == 4 && parts[2] == "d"
}

func (c *ContactWorkflow) fieldsHash(fields contactPayload) string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if !oneOf(key, "form_token", "csrf_token", "review_token", "step", "confirmed", "website", "captcha_answer", "captcha_id", "captcha_response", "g-recaptcha-response", "h-captcha-response") {
			keys = append(keys, key)
		}
	}
	sortStrings(keys)
	h := sha256.New()
	for _, key := range keys {
		_, _ = fmt.Fprintf(h, "%s=%s\n", key, strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(fields[key]))), " "))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *ContactWorkflow) useNonce(nonce string, expiry time.Time, consume bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	for key, until := range c.usedTokens {
		if !until.After(now) {
			delete(c.usedTokens, key)
		}
	}
	if _, exists := c.usedTokens[nonce]; exists {
		return false
	}
	if consume {
		if len(c.usedTokens) >= 50000 {
			return false
		}
		c.usedTokens[nonce] = expiry
	}
	return true
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

var (
	contactLinkPattern   = regexp.MustCompile("(?i)(https?://[^\\s<>\"']+|www\\.[a-z0-9.-]+(?:\\.[a-z]{2,})?|\\b[a-z0-9.-]+\\.[a-z]{2,}\\b)")
	contactMarkupPattern = regexp.MustCompile(`(?is)(</?[a-z][^>]*|<!|\[(?:url|img|b)(?:[=\]])|\[/)`)
)

func contactContentBlockReason(err error) string {
	if err != nil && err.Error() == "markup" {
		return "markup"
	}
	return "content"
}

func (c *ContactWorkflow) validateContent(r *http.Request, fields contactPayload, security bool) error {
	if security {
		key := strings.TrimSpace(fields["researcher_gpg"])
		if key == "" {
			return nil
		}
		publicKey := []byte(key)
		if projectsecurity.IsPublicKeyURL(key) {
			var err error
			publicKey, err = projectsecurity.FetchArmoredPublicKey(r.Context(), key)
			if err != nil {
				return fmt.Errorf("invalid researcher key")
			}
		}
		if _, err := projectsecurity.ReadArmoredPublicKey(publicKey); err != nil {
			return fmt.Errorf("invalid researcher key")
		}
		fields["researcher_gpg"] = string(publicKey)
		return nil
	}
	for key, value := range fields {
		if key == "email" || key == "form_token" || key == "review_token" || key == "captcha_id" || key == "captcha_answer" || key == "step" || key == "confirmed" || key == "website" {
			continue
		}
		if c.RejectMarkup && contactMarkupPattern.MatchString(value) {
			return fmt.Errorf("markup")
		}
		decoded := html.UnescapeString(value)
		if c.RejectMarkup && (strings.Contains(decoded, "<") || strings.Contains(decoded, ">")) {
			return fmt.Errorf("markup")
		}
		if containsBlocked(strings.ToLower(value), c.BlockedWords) {
			return fmt.Errorf("blocked content")
		}
	}
	if containsBlocked(strings.ToLower(strings.TrimSpace(strings.Split(fields["email"], "@")[1])), c.BlockedDomains) {
		return fmt.Errorf("blocked email domain")
	}
	if oneOf(fields["type"], "abuse", "dmca") {
		reported, err := url.Parse(fields["reported_url"])
		if err != nil || reported == nil || reported.Hostname() == "" || reported.Path == "" || reported.Path == "/" || reported.RawQuery != "" || reported.Fragment != "" {
			return fmt.Errorf("invalid reported URL")
		}
		if !c.allowedLinkHost(r, reported.Hostname()) || strings.HasPrefix(reported.Path, "/api/") || reported.Path == "/server/contact" || c.RouteExists == nil || !c.RouteExists(r, reported.Path) {
			return fmt.Errorf("unmatched reported URL")
		}
	}
	links := 0
	for key, value := range fields {
		if oneOf(key, "form_token", "review_token", "captcha_id", "captcha_answer", "captcha_response", "g-recaptcha-response", "h-captcha-response", "step", "confirmed", "website", "email") {
			continue
		}
		matches := contactLinkPattern.FindAllString(value, -1)
		for _, match := range matches {
			links++
			if key == "name" || key == "subject" || links > c.MaxLinks {
				return fmt.Errorf("link limit")
			}
			host := strings.TrimSuffix(strings.Trim(match, ".,;:)"), ".")
			if strings.HasPrefix(strings.ToLower(host), "www.") {
				host = host[4:]
			}
			if parsed, err := url.Parse(match); err == nil && parsed.Hostname() != "" {
				host = parsed.Hostname()
			}
			if !c.allowedLinkHost(r, host) {
				return fmt.Errorf("external link")
			}
		}
	}
	return nil
}

func (c *ContactWorkflow) allowedLinkHost(r *http.Request, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	requestHost, _ := candidateHost(r.Host)
	allowed := []string{strings.ToLower(strings.TrimSuffix(c.FQDN, ".")), strings.ToLower(strings.TrimSuffix(requestHost, "."))}
	for _, domain := range strings.FieldsFunc(strings.TrimSpace(strings.Trim(os.Getenv("DOMAIN"), "\"'")), func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		allowed = append(allowed, strings.ToLower(strings.TrimSuffix(domain, ".")))
	}
	for _, candidate := range allowed {
		if candidate != "" && (host == candidate || strings.HasSuffix(host, "."+candidate)) {
			return true
		}
	}
	return false
}

func containsBlocked(value string, blocked []string) bool {
	for _, word := range blocked {
		if word = strings.ToLower(strings.TrimSpace(word)); word != "" && strings.Contains(value, word) {
			return true
		}
	}
	return false
}

func contactClientIP(r *http.Request) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.RemoteAddr)), "tor:") {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return requestIP(r.RemoteAddr)
}

func (c *ContactWorkflow) rateExceeded(r *http.Request, email string, count bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	if len(c.requests) > 2048 {
		for key, times := range c.requests {
			pruned := times[:0]
			for _, at := range times {
				if now.Sub(at) < c.Window {
					pruned = append(pruned, at)
				}
			}
			if len(pruned) == 0 {
				delete(c.requests, key)
			} else {
				c.requests[key] = pruned
			}
		}
	}
	if len(c.banned) > 2048 {
		for ip, until := range c.banned {
			if !until.After(now) {
				delete(c.banned, ip)
			}
		}
	}
	ip := contactClientIP(r)
	tunnel := strings.HasSuffix(strings.ToLower(r.Host), ".onion") || strings.HasSuffix(strings.ToLower(r.Host), ".i2p")
	if !tunnel {
		if until := c.banned[ip]; until.After(now) {
			return "banned"
		}
	} else {
		ip = ""
	}
	prune := func(times []time.Time) []time.Time {
		out := times[:0]
		for _, at := range times {
			if now.Sub(at) < c.Window {
				out = append(out, at)
			}
		}
		return out
	}
	var ipCount, emailCount int
	if ip != "" {
		c.requests["ip:"+ip] = prune(c.requests["ip:"+ip])
		ipCount = len(c.requests["ip:"+ip])
	}
	emailKey := "email:" + strings.ToLower(strings.TrimSpace(email))
	c.requests[emailKey] = prune(c.requests[emailKey])
	emailCount = len(c.requests[emailKey])
	c.requests["global"] = prune(c.requests["global"])
	if ipCount >= c.PerIP {
		return "rate_ip"
	}
	if emailCount >= c.PerEmail {
		return "rate_email"
	}
	if len(c.requests["global"]) >= c.Global {
		return "rate_global"
	}
	if count {
		at := now
		if ip != "" {
			k := "ip:" + ip
			c.requests[k] = append(c.requests[k], at)
		}
		c.requests[emailKey] = append(c.requests[emailKey], at)
		c.requests["global"] = append(c.requests["global"], at)
	}
	return ""
}

func (c *ContactWorkflow) strike(r *http.Request) {
	if strings.HasSuffix(strings.ToLower(r.Host), ".onion") || strings.HasSuffix(strings.ToLower(r.Host), ".i2p") {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	if len(c.strikes) > 2048 {
		for key, times := range c.strikes {
			recent := times[:0]
			for _, at := range times {
				if now.Sub(at) < c.Window {
					recent = append(recent, at)
				}
			}
			if len(recent) == 0 {
				delete(c.strikes, key)
			} else {
				c.strikes[key] = recent
			}
		}
	}
	ip := contactClientIP(r)
	if ip == "" {
		return
	}
	times := c.strikes[ip][:0]
	for _, at := range c.strikes[ip] {
		if now.Sub(at) < c.Window {
			times = append(times, at)
		}
	}
	times = append(times, now)
	c.strikes[ip] = times
	if len(times) >= c.StrikeLimit {
		c.banned[ip] = now.Add(c.BanDuration)
	}
}

func (c *ContactWorkflow) blocked(r *http.Request, reason string) {
	metrics.ContactBlocked.WithLabelValues(reason).Inc()
	log.Printf("contact.spam_blocked reason=%s ip=%s", reason, contactClientIP(r))
}

func (c *ContactWorkflow) duplicate(fields contactPayload) bool {
	normalize := func(value string) string {
		return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(value))), " ")
	}
	digest := sha256.Sum256([]byte(normalize(fields["email"]) + "\n" + normalize(fields["subject"]) + "\n" + normalize(fields["message"])))
	key := hex.EncodeToString(digest[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	for element := c.duplicateLRU.Front(); element != nil; {
		next := element.Next()
		entry := element.Value.(contactDuplicate)
		if now.Sub(entry.lastSeen) > c.DuplicateWindow {
			delete(c.duplicates, entry.key)
			c.duplicateLRU.Remove(element)
		}
		element = next
	}
	if element, ok := c.duplicates[key]; ok {
		entry := element.Value.(contactDuplicate)
		if now.Sub(entry.lastSeen) <= c.DuplicateWindow {
			entry.lastSeen = now
			element.Value = entry
			c.duplicateLRU.MoveToBack(element)
			return true
		}
		delete(c.duplicates, key)
		c.duplicateLRU.Remove(element)
	}
	element := c.duplicateLRU.PushBack(contactDuplicate{key: key, lastSeen: now})
	c.duplicates[key] = element
	if c.duplicateLRU.Len() > 10000 {
		oldest := c.duplicateLRU.Front()
		entry := oldest.Value.(contactDuplicate)
		delete(c.duplicates, entry.key)
		c.duplicateLRU.Remove(oldest)
	}
	return false
}

type contactDuplicate struct {
	key      string
	lastSeen time.Time
}

func (c *ContactWorkflow) contactError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	c.contactErrorForField(w, r, status, code, message, "")
}

func (c *ContactWorkflow) contactErrorForField(w http.ResponseWriter, r *http.Request, status int, code, message, field string) {
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(c.Window.Seconds()))))
	}
	formToken, _ := c.formToken(c.Now())
	captchaID, captchaQuestion := "", ""
	if c.IssueCaptcha != nil {
		id, question, err := c.IssueCaptcha(r.Context(), r)
		if err == nil {
			captchaID, captchaQuestion = id, question
		}
	}
	captcha := c.captchaDescriptor(r, captchaID, captchaQuestion)
	if wantsJSON(r) {
		body := map[string]any{"ok": false, "error": code, "message": message, "form_token": formToken, "captcha": captcha}
		if field != "" {
			body["field"] = field
		}
		writeJSON(w, status, body)
		return
	}
	r = withContactFeedback(r, status, message)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	lang := i18n.FromContext(r.Context())
	errorBody, renderErr := renderPageTemplate(r, "template/page/contact_error.tmpl", "content", map[string]string{"Lang": lang, "Field": field, "Message": contactMessage(lang, message), "ContactPath": c.localPath(r, "/server/contact")})
	if renderErr != nil {
		writeContactTemplateFailure(w, r, status)
		return
	}
	w.WriteHeader(status)
	c.renderHTML(w, r, i18n.T(lang, "contact.title", nil), contactMessage(lang, message), string(errorBody))
}

func (c *ContactWorkflow) renderContactRetryError(w http.ResponseWriter, r *http.Request, status int, code, message, field string, fields contactPayload, security bool) {
	if wantsJSON(r) {
		c.contactErrorForField(w, r, status, code, message, field)
		return
	}
	r = withContactFeedback(r, status, message)
	w.Header().Set("Cache-Control", "no-store")
	lang := i18n.FromContext(r.Context())
	formToken, tokenErr := c.formToken(c.Now())
	if tokenErr != nil {
		c.contactError(w, r, http.StatusInternalServerError, "INTERNAL", "Please try again later.")
		return
	}
	captchaID, captchaQuestion := "", ""
	if c.IssueCaptcha != nil {
		var err error
		captchaID, captchaQuestion, err = c.IssueCaptcha(r.Context(), r)
		if err != nil {
			c.contactError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "The contact form is temporarily unavailable.")
			return
		}
	}
	csrf := ""
	if c.CSRFToken != nil {
		csrf = c.CSRFToken(w, r)
	}
	allowed := strings.Fields("type security_id name email reported_url reason copyrighted_work good_faith accuracy signature request_kind subject message researcher_gpg component endpoint severity summary steps impact suggested_fix cve_requested timeline_days credit_preference credit_handle coordinated_disclosure")
	hidden := make([]contactHiddenField, 0, len(allowed))
	for _, key := range allowed {
		if security != (key == "security_id" || oneOf(key, "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure")) {
			continue
		}
		if value := fields[key]; value != "" {
			hidden = append(hidden, contactHiddenField{Name: key, Value: value})
		}
	}
	data := contactRetryTemplateData{
		Lang: lang, ContactPath: c.localPath(r, "/server/contact"), Field: field,
		Message: contactMessage(lang, message), FormToken: formToken, CSRF: csrf, Hidden: hidden,
		Captcha: contactCaptchaTemplateData{Lang: lang, Provider: c.captchaProviderForRequest(r), ID: captchaID, Question: captchaQuestion, SiteKey: c.CaptchaSiteKey, CSPNonce: cspNonceFromRequest(r), NoJS: noJSHTMLRequest(r)},
	}
	body, renderErr := renderPageTemplate(r, "template/page/contact_retry.tmpl", "content", data)
	if renderErr != nil {
		writeContactTemplateFailure(w, r, http.StatusInternalServerError)
		return
	}
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(status)
	c.renderHTML(w, r, i18n.T(lang, "contact.title", nil), contactMessage(lang, message), string(body))
}

func withContactFeedback(r *http.Request, status int, message string) *http.Request {
	kind := ""
	switch status {
	case http.StatusBadRequest:
		kind = "error"
	case http.StatusTooManyRequests:
		kind = "warning"
	default:
		return r
	}
	return withVisitorFlashMessage(r, visitorFlashMessage{Type: kind, Text: contactMessage(i18n.FromContext(r.Context()), message)})
}

func (c *ContactWorkflow) renderEdit(w http.ResponseWriter, r *http.Request, fields contactPayload, security bool) {
	contactPath := c.localPath(r, "/server/contact")
	lang := i18n.FromContext(r.Context())
	captchaID, captchaQuestion := "", ""
	if c.IssueCaptcha != nil {
		var err error
		captchaID, captchaQuestion, err = c.IssueCaptcha(r.Context(), r)
		if err != nil {
			c.contactError(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", "The contact form is temporarily unavailable.")
			return
		}
	}
	data := contactEditTemplateData{Lang: lang, ContactPath: contactPath}
	for _, key := range contactEditFieldOrder(fields, security) {
		value, ok := fields[key]
		if !ok {
			continue
		}
		data.Fields = append(data.Fields, contactEditFieldTemplateData{Name: key, Label: contactFieldLabel(lang, key), Value: value, MaxLength: contactMaxLength(key)})
	}
	for _, key := range []string{"type", "security_id", "csrf_token", "form_token"} {
		if value := fields[key]; value != "" {
			data.Hidden = append(data.Hidden, contactHiddenField{Name: key, Value: value})
		}
	}
	data.Message = i18n.T(lang, "contact.edit_details", map[string]any{"type": contactTypeText(lang, c.reviewType(fields, security))})
	data.Captcha = contactCaptchaTemplateData{Lang: lang, Provider: c.captchaProviderForRequest(r), ID: captchaID, Question: captchaQuestion, SiteKey: c.CaptchaSiteKey, CSPNonce: cspNonceFromRequest(r), NoJS: noJSHTMLRequest(r)}
	body, renderErr := renderPageTemplate(r, "template/page/contact_edit.tmpl", "content", data)
	if renderErr != nil {
		writeContactTemplateFailure(w, r, http.StatusInternalServerError)
		return
	}
	c.renderHTML(w, r, i18n.T(lang, "contact.edit_title", nil), i18n.T(lang, "contact.edit_lead", nil), string(body))
}

func contactEditFieldOrder(fields contactPayload, security bool) []string {
	if security {
		return []string{"name", "email", "researcher_gpg", "component", "endpoint", "severity", "summary", "steps", "impact", "suggested_fix", "cve_requested", "timeline_days", "credit_preference", "credit_handle", "coordinated_disclosure"}
	}
	fieldOrder := []string{"name", "email"}
	switch fields["type"] {
	case "abuse":
		fieldOrder = append(fieldOrder, "reported_url", "reason")
	case "dmca":
		fieldOrder = append(fieldOrder, "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature")
	case "privacy":
		fieldOrder = append(fieldOrder, "request_kind")
	}
	return append(fieldOrder, "subject", "message")
}

func (c *ContactWorkflow) success(w http.ResponseWriter, r *http.Request, data map[string]any) {
	if wantsJSON(r) {
		if tracking, ok := data["tracking_id"].(string); ok {
			writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]string{"tracking_id": tracking}})
		} else {
			writeJSON(w, 200, map[string]any{"ok": true, "data": data})
		}
		return
	}
	lang := i18n.FromContext(r.Context())
	if tracking, ok := data["tracking_id"].(string); ok {
		message, err := renderPageTemplate(r, "template/page/contact_result.tmpl", "content", map[string]any{"Lang": lang, "HasTracking": true, "TrackingID": tracking, "Acknowledged": data["acknowledgment_sent"] == true})
		if err != nil {
			writeContactTemplateFailure(w, r, http.StatusInternalServerError)
			return
		}
		c.renderHTML(w, r, i18n.T(lang, "contact.received", nil), "", string(message))
		return
	}
	message, err := renderPageTemplate(r, "template/page/contact_result.tmpl", "content", map[string]any{"Lang": lang})
	if err != nil {
		writeContactTemplateFailure(w, r, http.StatusInternalServerError)
		return
	}
	c.renderHTML(w, r, i18n.T(lang, "contact.submission_received", nil), "", string(message))
}

func writeContactTemplateFailure(w http.ResponseWriter, r *http.Request, status int) {
	http.Error(w, i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), status)
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") || strings.HasPrefix(r.URL.Path, "/api/")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	respondJSON(w, status, value)
}
