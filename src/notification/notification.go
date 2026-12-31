package notification

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/logging"
	embedded "github.com/apimgr/zipcodes/src/server/template/email"
)

type TLSMode string

const (
	TLSAuto     TLSMode = "auto"
	TLSImplicit TLSMode = "tls"
	TLSStartTLS TLSMode = "starttls"
	TLSNone     TLSMode = "none"
)

type (
	SMTPConfig struct {
		Host, Username, Password string
		Port                     int
		TLS                      TLSMode
	}
	Sender struct{ Name, Email, ReplyTo string }
	Config struct {
		SMTP                               SMTPConfig
		Sender                             Sender
		TemplateDir, AppName, FQDN, AppURL string
		DefaultLanguage                    string
		EmailDisabledReason                string
		Enabled                            bool
		Candidates                         []Candidate
	}
	Status struct {
		Configured, Enabled bool
		Host                string
		Port                int
		Reason              string
	}
	Logger interface {
		Warn(string, ...any)
		Info(string, ...any)
	}
	Transport interface {
		Check(context.Context, SMTPConfig) error
		Send(context.Context, SMTPConfig, string, string, []byte) error
	}
)

type Manager struct {
	mu        sync.RWMutex
	cfg       Config
	status    Status
	log       Logger
	transport Transport
	warned    map[string]bool
}

type TemplatePreview struct {
	Name     string
	Subject  string
	Body     string
	Errors   []string
	Warnings []string
}

func New(cfg Config, logger Logger) *Manager {
	return &Manager{cfg: cfg, log: logger, transport: SMTPTransport{}, warned: map[string]bool{}}
}
func (m *Manager) Status() Status { m.mu.RLock(); defer m.mu.RUnlock(); return m.status }

// RenderTemplate renders a configured or embedded template with manager defaults.
func (m *Manager) RenderTemplate(name string, values map[string]string) (string, string, error) {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	values = globals(cfg, values)
	if !hasValidOperatorOverride(cfg.TemplateDir, name) {
		values, _ = localizedTemplateValues(cfg.DefaultLanguage, name, values)
	} else {
		language := notificationLanguage(cfg.DefaultLanguage, values)
		localizeTimestampValues(values, language)
		localizeEnumValues(values, language)
	}
	return Render(cfg.TemplateDir, name, values)
}

func (m *Manager) warnOnce(key, message, configKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.warned[key] {
		return
	}
	m.warned[key] = true
	if m.log != nil {
		m.log.Warn(message, "key", configKey)
	}
}

// NormalizeSMTP applies the PART 12 defaults for malformed SMTP port and TLS mode values.
func NormalizeSMTP(c SMTPConfig, logger Logger) SMTPConfig {
	if c.Port < 1 || c.Port > 65535 {
		if logger != nil {
			logger.Warn("invalid SMTP port; using default", "key", "notify.email.smtp_port")
		}
		c.Port = 587
	}
	if c.TLS == "" {
		c.TLS = TLSAuto
	}
	if c.TLS != TLSAuto && c.TLS != TLSImplicit && c.TLS != TLSStartTLS && c.TLS != TLSNone {
		if logger != nil {
			logger.Warn("invalid SMTP TLS mode; using default", "key", "notify.email.smtp_tls")
		}
		c.TLS = TLSAuto
	}
	return c
}

// Reload tests SMTP before publishing enabled state. Failed settings remain configured for retry.
func (m *Manager) Reload(ctx context.Context, cfg Config) Status {
	if reason := strings.TrimSpace(cfg.EmailDisabledReason); reason != "" {
		status := Status{Reason: reason}
		cfg.Enabled = false
		m.warnOnce("email-disabled-fqdn", "email features disabled because the server FQDN is unavailable", "server.fqdn")
		m.mu.Lock()
		m.cfg, m.status = cfg, status
		m.mu.Unlock()
		return status
	}
	originalSMTP := cfg.SMTP
	cfg.SMTP = NormalizeSMTP(cfg.SMTP, nil)
	if originalSMTP.Port != cfg.SMTP.Port {
		m.warnOnce("smtp-port", "invalid SMTP port; using default", "notify.email.smtp_port")
	}
	if originalSMTP.TLS != cfg.SMTP.TLS && originalSMTP.TLS != "" {
		m.warnOnce("smtp-tls", "invalid SMTP TLS mode; using default", "notify.email.smtp_tls")
	}
	if cfg.SMTP.Host == "" {
		candidates := cfg.Candidates
		if len(candidates) == 0 {
			candidates = defaultSMTPCandidates(cfg.FQDN)
		}
		if h, p, e := DetectSMTP(ctx, candidates); e == nil {
			cfg.SMTP.Host, cfg.SMTP.Port = h, p
		}
	}
	s := Status{Configured: cfg.SMTP.Host != "", Host: cfg.SMTP.Host, Port: cfg.SMTP.Port}
	if privateIP(cfg.SMTP.Host) && cfg.SMTP.TLS != TLSNone && m.log != nil {
		m.log.Info("SMTP host is a private address: TLS certificate verification skipped", "host", cfg.SMTP.Host)
	}
	if s.Configured {
		if err := m.transport.Check(ctx, cfg.SMTP); err != nil {
			s.Reason = "SMTP connection check failed"
			logging.Record("protocol.email.delivery", []byte("SMTP connection check failed"))
			if m.log != nil {
				m.log.Warn("email features disabled: SMTP connection check failed", "host", cfg.SMTP.Host, "port", cfg.SMTP.Port)
			}
		} else {
			s.Enabled = true
		}
	} else {
		s.Reason = "Email features require SMTP configuration"
	}
	cfg.Enabled = s.Enabled
	m.mu.Lock()
	m.cfg, m.status = cfg, s
	m.mu.Unlock()
	return s
}

// Notify does not queue or simulate delivery while SMTP is unavailable.
func (m *Manager) Notify(ctx context.Context, template, recipient string, values map[string]string) error {
	return m.NotifyWithReplyTo(ctx, template, recipient, "", values)
}

// NotifyWithSubjectPrefix sends a rendered notification with a fixed subject prefix.
func (m *Manager) NotifyWithSubjectPrefix(ctx context.Context, template, recipient, prefix string, values map[string]string) error {
	return m.notify(ctx, template, recipient, "", values, "", nil, prefix)
}

// NotifyWithReplyTo renders an embedded or operator template and uses the supplied reply address.
func (m *Manager) NotifyWithReplyTo(ctx context.Context, template, recipient, replyTo string, values map[string]string) error {
	return m.notify(ctx, template, recipient, replyTo, values, "", nil, "")
}

// NotifyWithAttachment adds one base64-encoded file to a rendered notification.
func (m *Manager) NotifyWithAttachment(ctx context.Context, template, recipient, replyTo, filename string, attachment []byte, values map[string]string) error {
	return m.notify(ctx, template, recipient, replyTo, values, filename, attachment, "")
}

func (m *Manager) notify(ctx context.Context, template, recipient, replyTo string, values map[string]string, filename string, attachment []byte, subjectPrefix string) error {
	m.mu.RLock()
	cfg, status := m.cfg, m.status
	m.mu.RUnlock()
	if !status.Enabled {
		if status.Reason != "" {
			return errors.New(status.Reason)
		}
		return errors.New("email features require SMTP configuration")
	}
	if replyTo == "" {
		replyTo = cfg.Sender.ReplyTo
	}
	if err := rejectHeaderBreaks(recipient, cfg.Sender.Name, cfg.Sender.Email, replyTo); err != nil {
		return err
	}
	if err := ValidateAddress(recipient); err != nil {
		return err
	}
	values = globals(cfg, values)
	if !hasValidOperatorOverride(cfg.TemplateDir, template) {
		values, _ = localizedTemplateValues(cfg.DefaultLanguage, template, values)
	} else {
		language := notificationLanguage(cfg.DefaultLanguage, values)
		localizeTimestampValues(values, language)
		localizeEnumValues(values, language)
	}
	subject, body, err := Render(cfg.TemplateDir, template, values)
	if err != nil {
		return err
	}
	if prefix := strings.TrimSpace(subjectPrefix); prefix != "" && !strings.HasPrefix(subject, prefix) {
		subject = prefix + " " + subject
	}
	sender := cfg.Sender
	sender.ReplyTo = replyTo
	message, err := BuildMessage(sender, recipient, subject, body, cfg.FQDN, time.Now())
	if err != nil {
		return err
	}
	if filename != "" {
		message, err = addMIMEAttachment(message, filename, attachment)
		if err != nil {
			return err
		}
	}
	if err := m.transport.Send(ctx, cfg.SMTP, cfg.Sender.Email, recipient, message); err != nil {
		logging.Record("protocol.email.delivery", []byte("SMTP delivery failed"))
		return err
	}
	logging.Record("protocol.email.delivery", []byte("SMTP delivery succeeded"))
	return nil
}

func addMIMEAttachment(message []byte, filename string, attachment []byte) ([]byte, error) {
	if filename == "" || strings.ContainsAny(filename, "\r\n\";") {
		return nil, errors.New("invalid attachment filename")
	}
	parts := strings.SplitN(string(message), "\r\n\r\n", 2)
	if len(parts) != 2 {
		return nil, errors.New("invalid base message")
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	mixedBoundary := "zipcodes-mixed-" + hex.EncodeToString(id[:])
	var headers, nestedContentType string
	for _, line := range strings.Split(parts[0], "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), "content-type:") {
			nestedContentType = line
			continue
		}
		headers += line + "\r\n"
	}
	if nestedContentType == "" {
		return nil, errors.New("base message content type is missing")
	}
	var output strings.Builder
	output.WriteString(headers)
	output.WriteString("Content-Type: multipart/mixed; boundary=\"" + mixedBoundary + "\"\r\n\r\n")
	output.WriteString("--" + mixedBoundary + "\r\n" + nestedContentType + "\r\n\r\n" + parts[1])
	output.WriteString("\r\n--" + mixedBoundary + "\r\nContent-Type: application/octet-stream; name=\"" + filename + "\"\r\nContent-Disposition: attachment; filename=\"" + filename + "\"\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	encoded := base64.StdEncoding.EncodeToString(attachment)
	for len(encoded) > 76 {
		output.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	output.WriteString(encoded + "\r\n--" + mixedBoundary + "--\r\n")
	result := []byte(output.String())
	if err := validateHeaderLineLengths(string(result)); err != nil {
		return nil, err
	}
	return result, nil
}

func globals(c Config, in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+10)
	for k, v := range in {
		out[k] = v
	}
	language := strings.TrimSpace(out["language"])
	if !i18n.IsSupported(language) {
		language = strings.TrimSpace(c.DefaultLanguage)
	}
	if !i18n.IsSupported(language) {
		language = "en"
	}
	now := time.Now().UTC()
	zone := i18n.RequestTimeZone(nil)
	location, err := time.LoadLocation(zone)
	if err != nil {
		location = time.UTC
	}
	localNow := now.In(location)
	d := map[string]string{"app_name": c.AppName, "app_url": c.AppURL, "fqdn": c.FQDN, "onion_url": "", "onion_address": "", "i2p_url": "", "i2p_address": "", "notification_reply_to": c.Sender.ReplyTo, "timestamp": i18n.FormatTimeInZone(now, language, zone), "year": strconv.Itoa(localNow.Year())}
	for k, v := range d {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	return out
}

func localizedTemplateValues(defaultLanguage, name string, values map[string]string) (map[string]string, string) {
	localized := make(map[string]string, len(values)+2)
	for key, value := range values {
		localized[key] = value
	}
	language := notificationLanguage(defaultLanguage, localized)
	delete(localized, "language")
	localizeTimestampValues(localized, language)
	localizeEnumValues(localized, language)
	keys, ok := map[string][2]string{
		"backup_complete":           {"email_templates.backup_complete.subject", "email_templates.backup_complete.body"},
		"backup_failed":             {"email_templates.backup_failed.subject", "email_templates.backup_failed.body"},
		"contact":                   {"email_templates.contact.subject", "email_templates.contact.body"},
		"database_error":            {"email_templates.database_error.subject", "email_templates.database_error.body"},
		"database_recovered":        {"email_templates.database_recovered.subject", "email_templates.database_recovered.body"},
		"disk_low":                  {"email_templates.disk_low.subject", "email_templates.disk_low.body"},
		"maintenance_exhausted":     {"email_templates.maintenance_exhausted.subject", "email_templates.maintenance_exhausted.body"},
		"maintenance_entered":       {"email_templates.maintenance_entered.subject", "email_templates.maintenance_entered.body"},
		"self_healing_exhausted":    {"email_templates.self_healing_exhausted.subject", "email_templates.maintenance_exhausted.body"},
		"maintenance_recovered":     {"email_templates.maintenance_recovered.subject", "email_templates.maintenance_recovered.body"},
		"scheduler_error":           {"email_templates.scheduler_error.subject", "email_templates.scheduler_error.body"},
		"security_alert":            {"email_templates.security_alert.subject", "email_templates.security_alert.body"},
		"security_report":           {"email_templates.security_report.subject", "email_templates.security_report.body"},
		"security_report_ack":       {"email_templates.security_report_ack.subject", "email_templates.security_report_ack.body"},
		"security_report_status":    {"email_templates.security_report_status.subject", "email_templates.security_report_status.body"},
		"security_ack_encrypted":    {"email_templates.security_ack_encrypted.subject", "email_templates.security_ack_encrypted.body"},
		"security_status_encrypted": {"email_templates.security_status_encrypted.subject", "email_templates.security_status_encrypted.body"},
		"shutdown":                  {"email_templates.shutdown.subject", "email_templates.shutdown.body"},
		"ssl_expiring":              {"email_templates.ssl_expiring.subject", "email_templates.ssl_expiring.body"},
		"ssl_renewal_failed":        {"email_templates.ssl_renewal_failed.subject", "email_templates.ssl_renewal_failed.body"},
		"ssl_renewed":               {"email_templates.ssl_renewed.subject", "email_templates.ssl_renewed.body"},
		"startup":                   {"email_templates.startup.subject", "email_templates.startup.body"},
		"test":                      {"email_templates.test.subject", "email_templates.test.body"},
		"update_available":          {"email_templates.update_available.subject", "email_templates.update_available.body"},
		"update_failed":             {"email_templates.update_failed.subject", "email_templates.update_failed.body"},
		"update_installed":          {"email_templates.update_installed.subject", "email_templates.update_installed.body"},
		"update_staged":             {"email_templates.update_staged.subject", "email_templates.update_staged.body"},
	}[name]
	if ok {
		localized["email_subject"] = i18n.T(language, keys[0], stringValues(localized))
		localized["email_body"] = i18n.T(language, keys[1], stringValues(localized))
	}
	return localized, language
}

func localizeEnumValues(values map[string]string, language string) {
	enums := map[string]map[string]bool{
		"channel": {"stable": true, "beta": true, "devel": true},
		"stage":   {"checksum": true, "replace": true},
		"cause":   {"self_healing": true, "operator_restart": true},
		"status":  {"normal": true, "healthy": true, "degraded": true},
	}
	for field, known := range enums {
		value, ok := values[field]
		if !ok || !known[value] {
			continue
		}
		if translated := i18n.T(language, "email_values."+field+"."+value, nil); translated != "" {
			values[field] = translated
		}
	}
}

func notificationLanguage(defaultLanguage string, values map[string]string) string {
	language := strings.TrimSpace(values["language"])
	if i18n.IsSupported(language) {
		return language
	}
	language = strings.TrimSpace(defaultLanguage)
	if i18n.IsSupported(language) {
		return language
	}
	return "en"
}

func localizeTimestampValues(values map[string]string, language string) {
	zone := i18n.RequestTimeZone(nil)
	for _, key := range []string{"timestamp", "since", "recovered_at", "next_run", "expiry_date", "next_retry", "valid_until", "disclosure_date"} {
		value := strings.TrimSpace(values[key])
		if value == "" {
			continue
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, value); err == nil {
				values[key] = i18n.FormatTimeInZone(parsed, language, zone)
				break
			}
		}
	}
}

func hasValidOperatorOverride(directory, name string) bool {
	if directory == "" || name == "" || strings.ContainsAny(name, `/\\`) {
		return false
	}
	source, err := os.ReadFile(filepath.Join(directory, name+".tmpl"))
	if err != nil {
		return false
	}
	if _, _, err := parseTemplate(string(source)); err != nil {
		return false
	}
	return validTemplateVariables(string(source))
}

func stringValues(values map[string]string) map[string]any {
	result := make(map[string]any, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

var (
	variables       = map[string]bool{}
	variablePattern = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
)

func init() {
	for _, v := range strings.Fields("app_name app_url fqdn onion_url onion_address i2p_url i2p_address notification_reply_to timestamp year event ip details filename size error expires_in expiry_date valid_until next_retry certificate_domain hostname version mode reason cause recovered_at path used_percent free threshold_percent since duration attempts current_version new_version channel previous_version stage task_name next_run tracking_id status comment disclosure_date status_url email_subject email_body") {
		variables[v] = true
	}
}

func Render(dir, name string, values map[string]string) (string, string, error) {
	if name == "" || strings.ContainsAny(name, `/\\`) {
		return "", "", errors.New("invalid template name")
	}
	data, err := readTemplate(dir, name)
	if err != nil {
		return "", "", fmt.Errorf("template %s unavailable: %w", name, err)
	}
	if !hasValidOperatorOverride(dir, name) && (strings.Contains(string(data), "{email_subject}") || strings.Contains(string(data), "{email_body}")) {
		localized, _ := localizedTemplateValues("", name, values)
		if values == nil {
			values = make(map[string]string, len(localized))
		}
		for _, key := range []string{"email_subject", "email_body"} {
			if _, ok := values[key]; !ok {
				values[key] = localized[key]
			}
		}
	}
	values = completeTemplateValues(values)
	subject, body, err := parseTemplate(string(data))
	if err != nil {
		return "", "", err
	}
	for _, part := range []string{subject, body} {
		for _, m := range variablePattern.FindAllStringSubmatch(part, -1) {
			if !variables[m[1]] {
				return "", "", fmt.Errorf("unknown variable: {%s}", m[1])
			}
			if _, ok := values[m[1]]; !ok {
				return "", "", fmt.Errorf("missing variable: {%s}", m[1])
			}
		}
	}
	apply := func(s string) string {
		return variablePattern.ReplaceAllStringFunc(s, func(v string) string { return values[v[1:len(v)-1]] })
	}
	subject, body = apply(subject), apply(body)
	if strings.TrimSpace(subject) == "" {
		return "", "", errors.New("subject cannot be empty")
	}
	if strings.TrimSpace(body) == "" {
		return "", "", errors.New("body cannot be empty")
	}
	if rejectHeaderBreaks(subject) != nil {
		return "", "", errors.New("invalid template subject")
	}
	return subject, body, nil
}

func completeTemplateValues(values map[string]string) map[string]string {
	completed := make(map[string]string, len(values)+len(variables))
	for name, value := range values {
		completed[name] = value
	}
	for name := range variables {
		if name == "email_subject" || name == "email_body" {
			continue
		}
		if _, exists := completed[name]; !exists {
			completed[name] = "n/a"
		}
	}
	return completed
}

// PreviewTemplates validates and renders every embedded template and every
// operator override without sending a message.
func PreviewTemplates(dir string, values map[string]string) []TemplatePreview {
	return PreviewTemplatesForLanguage(dir, values, "en")
}

func PreviewTemplatesForLanguage(dir string, values map[string]string, language string) []TemplatePreview {
	names := make(map[string]struct{})
	files, _ := fs.Glob(embedded.FS(), "*.tmpl")
	for _, file := range files {
		names[strings.TrimSuffix(file, ".tmpl")] = struct{}{}
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".tmpl") {
				names[strings.TrimSuffix(entry.Name(), ".tmpl")] = struct{}{}
			}
		}
	}

	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	previews := make([]TemplatePreview, 0, len(ordered))
	for _, name := range ordered {
		preview := TemplatePreview{Name: name}
		localizedValues, _ := localizedTemplateValues(language, name, values)
		var renderValues map[string]string
		data, err := os.ReadFile(filepath.Join(dir, name+".tmpl"))
		isOverride := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			preview.Errors = append(preview.Errors, "template file could not be read")
		}
		if !isOverride {
			data, err = embedded.Files.ReadFile(name + ".tmpl")
			if err != nil {
				preview.Errors = append(preview.Errors, "embedded template is unavailable")
				previews = append(previews, preview)
				continue
			}
			renderValues = localizedValues
		} else {
			renderValues = make(map[string]string, len(values))
			for key, value := range values {
				renderValues[key] = value
			}
			previewLanguage := notificationLanguage(language, renderValues)
			localizeTimestampValues(renderValues, previewLanguage)
			localizeEnumValues(renderValues, previewLanguage)
		}

		preview.Errors = append(preview.Errors, validateTemplate(string(data), renderValues)...)
		if isOverride && len(preview.Errors) > 0 {
			fallback, fallbackErr := embedded.Files.ReadFile(name + ".tmpl")
			if fallbackErr != nil {
				previews = append(previews, preview)
				continue
			}
			data = fallback
			renderValues = localizedValues
		}
		subject, body, err := renderTemplateSource(string(data), renderValues)
		if err != nil {
			preview.Errors = append(preview.Errors, err.Error())
		} else {
			preview.Subject, preview.Body = subject, body
			if len(subject) > 78 {
				preview.Warnings = append(preview.Warnings, "subject exceeds 78 characters")
			}
			if strings.HasPrefix(name, "security") && !strings.Contains(string(data), "{app_url}") && !strings.Contains(string(data), "{fqdn}") {
				preview.Warnings = append(preview.Warnings, "security template has no contact information")
			}
		}
		previews = append(previews, preview)
	}
	return previews
}

func validateTemplate(source string, values map[string]string) []string {
	subject, body, err := parseTemplate(source)
	if err != nil {
		return []string{err.Error()}
	}
	var issues []string
	seen := make(map[string]struct{})
	for _, part := range []string{subject, body} {
		for _, match := range variablePattern.FindAllStringSubmatch(part, -1) {
			name := match[1]
			if !variables[name] {
				issue := "unknown variable: {" + name + "}"
				if _, ok := seen[issue]; !ok {
					issues = append(issues, issue)
					seen[issue] = struct{}{}
				}
				continue
			}
			if _, ok := values[name]; !ok {
				issue := "missing variable: {" + name + "}"
				if _, ok := seen[issue]; !ok {
					issues = append(issues, issue)
					seen[issue] = struct{}{}
				}
			}
		}
	}
	return issues
}

func renderTemplateSource(source string, values map[string]string) (string, string, error) {
	subject, body, err := parseTemplate(source)
	if err != nil {
		return "", "", err
	}
	for _, part := range []string{subject, body} {
		for _, match := range variablePattern.FindAllStringSubmatch(part, -1) {
			if !variables[match[1]] {
				return "", "", fmt.Errorf("unknown variable: {%s}", match[1])
			}
			if _, ok := values[match[1]]; !ok {
				return "", "", fmt.Errorf("missing variable: {%s}", match[1])
			}
		}
	}
	apply := func(value string) string {
		return variablePattern.ReplaceAllStringFunc(value, func(match string) string {
			return values[match[1:len(match)-1]]
		})
	}
	return apply(subject), apply(body), nil
}

func readTemplate(dir, name string) ([]byte, error) {
	if dir != "" {
		b, e := os.ReadFile(filepath.Join(dir, name+".tmpl"))
		if e == nil {
			if _, _, pe := parseTemplate(string(b)); pe == nil && validTemplateVariables(string(b)) {
				return b, nil
			}
		}
	}
	return embedded.Files.ReadFile(name + ".tmpl")
}

func validTemplateVariables(s string) bool {
	for _, m := range variablePattern.FindAllStringSubmatch(s, -1) {
		if !variables[m[1]] {
			return false
		}
	}
	return true
}

func parseTemplate(s string) (string, string, error) {
	if strings.Contains(s, "\r") {
		return "", "", errors.New("invalid template syntax")
	}
	lines := strings.Split(s, "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "Subject: ") {
		return "", "", errors.New("invalid template syntax at line 1")
	}
	sep := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			sep = i
			break
		}
	}
	if sep < 0 {
		return "", "", errors.New("invalid template syntax: missing --- separator")
	}
	subject := strings.TrimSpace(strings.TrimPrefix(lines[0], "Subject: "))
	body := strings.TrimSpace(strings.Join(lines[sep+1:], "\n"))
	if subject == "" {
		return "", "", errors.New("subject cannot be empty")
	}
	if body == "" {
		return "", "", errors.New("body cannot be empty")
	}
	for _, p := range []string{subject, body} {
		if strings.ContainsAny(variablePattern.ReplaceAllString(p, ""), "{}") {
			return "", "", errors.New("invalid template syntax")
		}
	}
	return subject, body, nil
}

func rejectHeaderBreaks(vs ...string) error {
	for _, v := range vs {
		if strings.ContainsAny(v, "\r\n") {
			return errors.New("CR or LF is not allowed in email header values")
		}
	}
	return nil
}

// BuildMessage creates a complete one-recipient RFC 5322 multipart/alternative message.
func BuildMessage(sender Sender, recipient, subject, body, fqdn string, now time.Time) ([]byte, error) {
	if e := rejectHeaderBreaks(sender.Name, sender.Email, sender.ReplyTo, recipient, subject, fqdn); e != nil {
		return nil, e
	}
	if e := ValidateAddress(sender.Email); e != nil {
		return nil, errors.New("invalid sender address")
	}
	if e := ValidateAddress(recipient); e != nil {
		return nil, e
	}
	if strings.TrimSpace(subject) == "" {
		return nil, errors.New("subject cannot be empty")
	}
	if strings.TrimSpace(body) == "" {
		return nil, errors.New("body cannot be empty")
	}
	if strings.TrimSpace(fqdn) == "" {
		return nil, errors.New("message-id domain is required")
	}
	if sender.ReplyTo != "" {
		if e := ValidateAddress(sender.ReplyTo); e != nil {
			return nil, errors.New("invalid Reply-To address")
		}
	}
	if strings.ContainsAny(fqdn, "<>@ \t") {
		return nil, errors.New("invalid message-id domain")
	}
	var id [16]byte
	if _, e := rand.Read(id[:]); e != nil {
		return nil, e
	}
	idhex := hex.EncodeToString(id[:])
	display := sender.Email
	if sender.Name != "" {
		display = encodedWords(sender.Name)
	}
	var b strings.Builder
	header := func(k, v string) { b.WriteString(foldHeader(k, v) + "\r\n") }
	header("From", display+" <"+sender.Email+">")
	header("To", recipient)
	header("Subject", encodedWords(subject))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+idhex+"@"+fqdn+">")
	header("MIME-Version", "1.0")
	header("Auto-Submitted", "auto-generated")
	if sender.ReplyTo != "" {
		header("Reply-To", sender.ReplyTo)
	}
	if err := validateHeaderLineLengths(b.String()); err != nil {
		return nil, err
	}
	boundary := "zipcodes-" + idhex
	header("Content-Type", `multipart/alternative; boundary="`+boundary+`"`)
	b.WriteString("\r\n")
	b.WriteString("--" + boundary + "\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, e := io.WriteString(qp, crlf(strings.TrimSpace(body)))
	if e == nil {
		e = qp.Close()
	}
	if e != nil {
		return nil, e
	}
	b.WriteString("\r\n--" + boundary + "\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp = quotedprintable.NewWriter(&b)
	_, e = io.WriteString(qp, crlf(html(strings.TrimSpace(body))))
	if e == nil {
		e = qp.Close()
	}
	if e != nil {
		return nil, e
	}
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return []byte(b.String()), nil
}

func foldHeader(name, value string) string {
	var b strings.Builder
	lineLength := len(name) + 2
	for _, w := range strings.Fields(value) {
		if lineLength+1+len(w) > 78 {
			b.WriteString("\r\n ")
			lineLength = 1
		} else {
			b.WriteByte(' ')
			lineLength++
		}
		b.WriteString(w)
		lineLength += len(w)
	}
	if b.Len() == 0 {
		return name + ":"
	}
	return name + ":" + b.String()
}

func validateHeaderLineLengths(headers string) error {
	for _, line := range strings.Split(headers, "\r\n") {
		if len(line) > 998 {
			return errors.New("email header line exceeds 998 octets")
		}
	}
	return nil
}

func encodedWords(s string) string {
	var words []string
	var part strings.Builder
	for _, r := range s {
		runeText := string(r)
		candidate := part.String() + runeText
		encoded := mime.QEncoding.Encode("UTF-8", candidate)
		if part.Len() > 0 && len(encoded) > 75 {
			words = append(words, mime.QEncoding.Encode("UTF-8", part.String()))
			part.Reset()
			candidate = runeText
			encoded = mime.QEncoding.Encode("UTF-8", candidate)
		}
		if len(encoded) > 75 {
			return ""
		}
		part.WriteString(runeText)
	}
	if part.Len() > 0 {
		words = append(words, mime.QEncoding.Encode("UTF-8", part.String()))
	}
	return strings.Join(words, " ")
}

func crlf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func html(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;")
	return "<!doctype html><html><body><pre>" + r.Replace(s) + "</pre></body></html>"
}

type SMTPTransport struct{ Dialer net.Dialer }

func (t SMTPTransport) Check(ctx context.Context, c SMTPConfig) error {
	client, _, e := t.connect(ctx, c)
	if e != nil {
		return e
	}
	return client.Quit()
}

func (t SMTPTransport) connect(ctx context.Context, c SMTPConfig) (*smtp.Client, bool, error) {
	if c.Host == "" || c.Port < 1 || c.Port > 65535 {
		return nil, false, errors.New("SMTP host or port is invalid")
	}
	mode := c.TLS
	if mode == "" {
		mode = TLSAuto
	}
	if mode != TLSAuto && mode != TLSImplicit && mode != TLSStartTLS && mode != TLSNone {
		return nil, false, errors.New("unknown SMTP TLS mode")
	}
	dialer := t.Dialer
	if dialer.Timeout == 0 {
		dialer.Timeout = 5 * time.Second
	}
	conn, e := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if e != nil {
		return nil, false, e
	}
	deadline := time.Now().Add(5 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)
	private := privateIP(c.Host)
	secure := mode == TLSImplicit || (mode == TLSAuto && c.Port == 465)
	if secure {
		conn, e = handshake(ctx, conn, c.Host, private)
		if e != nil {
			return nil, false, e
		}
	}
	client, e := smtp.NewClient(conn, c.Host)
	if e != nil {
		_ = conn.Close()
		return nil, false, e
	}
	if mode == TLSStartTLS || (mode == TLSAuto && c.Port != 465) {
		ok, _ := client.Extension("STARTTLS")
		if ok {
			if e = client.StartTLS(tlsConfig(c.Host, private)); e != nil {
				_ = client.Close()
				return nil, false, e
			}
			secure = true
		} else if mode == TLSStartTLS {
			_ = client.Close()
			return nil, false, errors.New("SMTP server does not offer STARTTLS")
		}
	}
	return client, secure, nil
}

func (t SMTPTransport) Send(ctx context.Context, c SMTPConfig, from, to string, msg []byte) error {
	client, secure, e := t.connect(ctx, c)
	if e != nil {
		return e
	}
	defer func() { _ = client.Close() }()
	if c.Username != "" || c.Password != "" {
		if !secure {
			return errors.New("SMTP authentication requires TLS")
		}
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("SMTP server does not advertise AUTH")
		}
		if e = client.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); e != nil {
			return errors.New("SMTP authentication failed")
		}
	}
	if e = client.Mail(from); e != nil {
		return e
	}
	if e = client.Rcpt(to); e != nil {
		return e
	}
	w, e := client.Data()
	if e != nil {
		return e
	}
	if _, e = w.Write(msg); e != nil {
		_ = w.Close()
		return e
	}
	if e = w.Close(); e != nil {
		return e
	}
	return client.Quit()
}

func handshake(ctx context.Context, c net.Conn, host string, private bool) (net.Conn, error) {
	tc := tls.Client(c, tlsConfig(host, private))
	if d, ok := ctx.Deadline(); ok {
		_ = tc.SetDeadline(d)
	}
	if e := tc.HandshakeContext(ctx); e != nil {
		_ = c.Close()
		return nil, e
	}
	return tc, nil
}

// tlsConfig skips verification only for configured private IP literals, per SMTP relay policy.
func tlsConfig(host string, skip bool) *tls.Config {
	return &tls.Config{ServerName: host, InsecureSkipVerify: skip, MinVersion: tls.VersionTLS12}
}

func privateIP(host string) bool {
	a, e := netip.ParseAddr(strings.Trim(host, "[]"))
	if e != nil {
		return false
	}
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || (a.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(a))
}

type Candidate struct {
	Host  string
	Ports []int
}

func DefaultSMTPCandidates() []Candidate {
	fqdn, _ := os.Hostname()
	return defaultSMTPCandidates(fqdn)
}

func defaultSMTPCandidates(fqdn string) []Candidate {
	return SMTPDetectionCandidates(fqdn, publicIPv4())
}

func GlobalIPv4() string { return publicIPv4() }
func SMTPDetectionCandidates(fqdn, globalIP string) []Candidate {
	hosts := []string{"127.0.0.1", "172.17.0.1"}
	if g := gateway(); g != "" {
		hosts = append(hosts, g)
	}
	if fqdn != "" {
		hosts = append(hosts, fqdn)
	}
	if globalIP != "" {
		hosts = append(hosts, globalIP)
	}
	if fqdn != "" {
		hosts = append(hosts, "mail."+fqdn, "smtp."+fqdn)
	}
	out := []Candidate{}
	seen := map[string]bool{}
	for _, h := range hosts {
		if h != "" && !seen[h] {
			out = append(out, Candidate{h, []int{25, 465, 587}})
			seen[h] = true
		}
	}
	return out
}

func DetectSMTP(ctx context.Context, cs []Candidate) (string, int, error) {
	for _, c := range cs {
		for _, p := range c.Ports {
			ctx2, cancel := context.WithTimeout(ctx, 3*time.Second)
			tr := SMTPTransport{Dialer: net.Dialer{Timeout: 2 * time.Second}}
			e := tr.Check(ctx2, SMTPConfig{Host: c.Host, Port: p, TLS: TLSAuto})
			cancel()
			if e == nil {
				return c.Host, p, nil
			}
		}
	}
	return "", 0, errors.New("no SMTP server detected")
}
func gateway() string { return defaultGateway() }
func publicIPv4() string {
	ifs, e := net.Interfaces()
	if e != nil {
		return ""
	}
	for _, i := range ifs {
		as, _ := i.Addrs()
		for _, v := range as {
			n, ok := v.(*net.IPNet)
			if !ok {
				continue
			}
			a, ok := netip.AddrFromSlice(n.IP)
			if ok && a.Is4() && a.IsGlobalUnicast() && !a.IsPrivate() {
				return a.String()
			}
		}
	}
	return ""
}

type (
	Event struct {
		Template, Recipient string
		Values              map[string]string
	}
	EventHandler     func(context.Context, Event) error
	Hooks            struct{ OnStartup, OnShutdown, OnBackupComplete, OnBackupFailed, OnSSLExpiring, OnSSLRenewed, OnSSLRenewalFailed, OnSecurityAlert, OnSchedulerError, OnUpdateAvailable, OnUpdateInstalled, OnUpdateFailed, OnUpdateStaged, OnDiskLow, OnDatabaseError, OnTest EventHandler }
	TranslationHooks struct {
		Translate       func(language, key string) string
		TranslateFormat func(language, key string, values map[string]string) string
	}
)

func ValidateAddress(raw string) error {
	if rejectHeaderBreaks(raw) != nil {
		return errors.New("invalid email address")
	}
	a, e := mail.ParseAddress(raw)
	if e != nil || a.Address != raw {
		return errors.New("invalid email address")
	}
	return nil
}
