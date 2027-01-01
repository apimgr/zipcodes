package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/requestid"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/notification"
	"github.com/apimgr/zipcodes/src/notify"
	"github.com/apimgr/zipcodes/src/paths"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server"
)

type NotificationLogAdapter struct{}

var RuntimeVersion = "devel"

func SetRuntimeVersion(version string) {
	if strings.TrimSpace(version) != "" {
		RuntimeVersion = version
	}
}

func schedulerFailureNotification(taskName string, cfg *config.ServerConfig) string {
	if cfg == nil || taskName == "database_check" || taskName == "disk_check" {
		return ""
	}
	if taskName == "ssl_renewal" && emailEventListed(cfg, "ssl_renewal_failed") {
		return "ssl_renewal_failed"
	}
	if strings.HasPrefix(taskName, "backup_") && emailEventListed(cfg, "backup_failed") {
		return "backup_failed"
	}
	if !emailEventListed(cfg, "scheduler_error") {
		return ""
	}
	return "scheduler_error"
}

func schedulerFailureNotificationContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

var webhookFailureLog = struct {
	sync.Mutex
	last map[string]time.Time
}{last: make(map[string]time.Time)}

func logWebhookFailure(role, transport string) {
	key := strings.TrimSpace(role) + "." + strings.TrimSpace(transport)
	now := time.Now()
	webhookFailureLog.Lock()
	defer webhookFailureLog.Unlock()
	for candidate, seen := range webhookFailureLog.last {
		if now.Sub(seen) >= time.Minute {
			delete(webhookFailureLog.last, candidate)
		}
	}
	if previous := webhookFailureLog.last[key]; now.Sub(previous) < time.Minute {
		return
	}
	if len(webhookFailureLog.last) >= 4096 {
		oldestKey := ""
		oldest := now
		for candidate, seen := range webhookFailureLog.last {
			if seen.Before(oldest) {
				oldestKey, oldest = candidate, seen
			}
		}
		delete(webhookFailureLog.last, oldestKey)
	}
	webhookFailureLog.last[key] = now
	log.Printf("WARN notify.webhook_failed role=%s transport=%s", role, transport)
}

type NotificationContactDelivery struct {
	manager *notification.Manager
	config  func() *config.ServerConfig
}

func (delivery NotificationContactDelivery) DeliverContact(ctx context.Context, role, sourceIP, recipient, replyTo, subject, body string) error {
	return deliverContactEvent(ctx, delivery.manager, delivery.currentConfig(), role, sourceIP, recipient, replyTo, subject, body, "contact.submitted", "warning", "")
}

func (delivery NotificationContactDelivery) currentConfig() *config.ServerConfig {
	if delivery.config != nil {
		return delivery.config()
	}
	return config.Get()
}

func contactWebhookSummary(role, severity string) string {
	return "A contact report was received. Severity: " + severity + ". Component: contact. Role: " + role + ". Review the full submission through the configured email delivery."
}

func deliverContactEvent(ctx context.Context, manager *notification.Manager, cfg *config.ServerConfig, role, sourceIP, recipient, replyTo, subject, body, eventName, severity, trackingID string) error {
	delivered := false
	if manager != nil && manager.Status().Enabled && strings.TrimSpace(recipient) != "" {
		if err := manager.NotifyWithReplyTo(ctx, "contact", recipient, replyTo, map[string]string{"event": subject, "details": body}); err == nil {
			delivered = true
		} else {
			log.Printf("WARN email notification failed event=%s", eventName)
		}
	}
	if deliverWebhooks(ctx, cfg, role, sourceIP, eventName, "Contact report received", contactWebhookSummary(role, severity), severity, trackingID) {
		delivered = true
	}
	if !delivered {
		return fmt.Errorf("no configured notification transport accepted the event")
	}
	return nil
}

func deliverWebhooks(ctx context.Context, cfg *config.ServerConfig, role, sourceIP, eventName, subject, body, severity, trackingID string) bool {
	return deliverWebhooksWith(ctx, cfg, role, contactWebhooks(cfg, role), sourceIP, eventName, subject, body, severity, trackingID)
}

func deliverWebhooksWith(ctx context.Context, cfg *config.ServerConfig, role string, webhooks []notify.Webhook, sourceIP, eventName, subject, body, severity, trackingID string) bool {
	delivered := false
	for _, webhook := range webhooks {
		event := notify.Event{Role: role, Event: eventName, Subject: subject, Body: body, Severity: severity, ProjectName: "Zipcodes API", ProjectVersion: RuntimeVersion, AppURL: contactAppURL(cfg), TrackingID: trackingID, RequestID: requestid.FromContext(ctx)}
		if cfg != nil && strings.TrimSpace(cfg.Server.Branding.Title) != "" {
			event.ProjectName = cfg.Server.Branding.Title
		}
		if err := (notify.Sender{}).Enqueue(webhook, event, func() {
			logWebhookFailure(role, webhook.Name)
		}); err != nil {
			logWebhookFailure(role, webhook.Name)
			continue
		}
		delivered = true
	}
	return delivered
}

func contactAppURL(cfg *config.ServerConfig) string {
	if cfg == nil {
		return ""
	}
	scheme := "http"
	if cfg.Server.SSL.Enabled {
		scheme = "https"
	}
	return notificationAppURL(scheme, staticFQDN())
}

func staticFQDN() string { return server.GetFQDN(paths.ProjectName) }

func notificationAppURL(scheme, fqdn string) string {
	fqdn = strings.TrimSpace(fqdn)
	if fqdn == "" {
		return ""
	}
	authority := fqdn
	if ip := net.ParseIP(strings.Trim(fqdn, "[]")); ip != nil && ip.To4() == nil {
		authority = "[" + ip.String() + "]"
	}
	return scheme + "://" + authority
}

func contactWebhooks(cfg *config.ServerConfig, requestedRole string) []notify.Webhook {
	if cfg == nil {
		return nil
	}
	if requestedRole == "privacy" && strings.TrimSpace(cfg.Server.Contact.DPO.Email) != "" {
		return nil
	}
	var roles []string
	switch requestedRole {
	case "security":
		roles = []string{"security", "admin"}
	case "abuse", "dmca":
		roles = []string{"abuse", "general", "admin"}
	case "privacy", "general":
		roles = []string{"general", "admin"}
	default:
		roles = []string{"admin"}
	}
	return contactWebhooksFor(cfg, roles)
}

func ContactWebhooks(cfg *config.ServerConfig, requestedRole string) []notify.Webhook {
	return contactWebhooks(cfg, requestedRole)
}

func contactWebhooksExact(cfg *config.ServerConfig, role string) []notify.Webhook {
	if cfg == nil {
		return nil
	}
	return contactWebhooksFor(cfg, []string{role})
}

func contactWebhooksFor(cfg *config.ServerConfig, roles []string) []notify.Webhook {
	urls := map[string]string{}
	secrets := map[string]string{}
	for _, role := range roles {
		var configured config.ContactRoleConfig
		var secret config.SecretContactRoleConfig
		switch role {
		case "admin":
			configured, secret = cfg.Server.Contact.Admin, cfg.Secrets.Server.Contact.Admin
		case "security":
			configured, secret = cfg.Server.Contact.Security, cfg.Secrets.Server.Contact.Security
		case "abuse":
			configured, secret = cfg.Server.Contact.Abuse, cfg.Secrets.Server.Contact.Abuse
		case "general":
			configured, secret = cfg.Server.Contact.General, cfg.Secrets.Server.Contact.General
		}
		for name, endpoint := range configured.Webhooks {
			name = strings.ToLower(strings.TrimSpace(name))
			if name == "" || strings.TrimSpace(endpoint) == "" || urls[name] != "" {
				continue
			}
			secretValue := strings.TrimSpace(secret.Webhooks[name+"_secret"])
			if secretValue == "" {
				continue
			}
			urls[name] = endpoint
			secrets[name] = secretValue
		}
	}
	webhooks := make([]notify.Webhook, 0, len(urls))
	names := make([]string, 0, len(urls))
	for name := range urls {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		endpoint := urls[name]
		webhooks = append(webhooks, notify.Webhook{Name: name, URL: endpoint, Secret: []byte(secrets[name])})
	}
	return webhooks
}

type NotificationSecurityReportDelivery struct {
	manager   *notification.Manager
	recipient func() string
	config    func() *config.ServerConfig
}

func securityReportWebhookSummary(trackingID string) string {
	return "A security report was received. Severity: critical. Tracking ID: " + trackingID + ". Component: security-report. Read it with: zipcodes --maintenance security show " + trackingID
}

func (delivery NotificationSecurityReportDelivery) DeliverSecurityReport(ctx context.Context, sourceIP, trackingID string, encryptedBody []byte, researcherEmail, researcherGPG, statusURL string) (bool, bool, error) {
	cfg := config.Get()
	if delivery.config != nil {
		cfg = delivery.config()
	}
	if (delivery.manager == nil || !delivery.manager.Status().Enabled) && len(contactWebhooks(cfg, "security")) == 0 {
		return false, false, nil
	}
	maintainerSent := false
	if delivery.recipient != nil {
		if recipient := strings.TrimSpace(delivery.recipient()); recipient != "" {
			if delivery.manager != nil && delivery.manager.Status().Enabled {
				if err := delivery.manager.NotifyWithAttachment(ctx, "security_report", recipient, "", "security-report.enc", encryptedBody, map[string]string{"event": trackingID}); err == nil {
					maintainerSent = true
				}
			}
		}
	}
	webhookSummary := securityReportWebhookSummary(trackingID)
	maintainerSent = deliverWebhooksWith(ctx, cfg, "security", contactWebhooksExact(cfg, "security"), sourceIP, "security.report_received", "Security report received", webhookSummary, "critical", trackingID) || maintainerSent
	adminSummary := webhookSummary
	maintainerSent = deliverWebhooksWith(ctx, cfg, "admin", contactWebhooksExact(cfg, "admin"), sourceIP, "security.report_received", "Security report received", adminSummary, "critical", trackingID) || maintainerSent
	if strings.TrimSpace(researcherEmail) == "" {
		return maintainerSent, false, nil
	}
	language := i18n.FromContext(ctx)
	if strings.TrimSpace(researcherGPG) != "" {
		ack := []byte("Security report received.\nTracking ID: " + trackingID + "\nStatus URL: " + statusURL + "\n")
		if delivery.manager != nil {
			subject, body, err := delivery.manager.RenderTemplate("security_report_ack", map[string]string{"tracking_id": trackingID, "status_url": statusURL, "language": language})
			if err != nil {
				return maintainerSent, false, err
			}
			ack = []byte(subject + "\n\n" + body + "\n")
		}
		encrypted, err := projectsecurity.EncryptArmoredToKeySource(ctx, []byte(researcherGPG), ack)
		if err != nil {
			return maintainerSent, false, err
		}
		if delivery.manager == nil || !delivery.manager.Status().Enabled {
			return maintainerSent, false, nil
		}
		err = delivery.manager.NotifyWithAttachment(ctx, "security_ack_encrypted", researcherEmail, "", "security-report-ack.asc", encrypted, map[string]string{"event": "received", "language": language})
		return maintainerSent, err == nil, err
	}
	if delivery.manager == nil || !delivery.manager.Status().Enabled {
		return maintainerSent, false, nil
	}
	err := delivery.manager.Notify(ctx, "security_report_ack", researcherEmail, map[string]string{"tracking_id": trackingID, "status_url": statusURL, "language": language})
	return maintainerSent, err == nil, err
}

func resolveContactEmail(cfg *config.ServerConfig, role string) string {
	if cfg == nil {
		return ""
	}
	return resolveContactEmailWithFQDN(cfg, role, staticFQDN())
}

func resolveContactEmailWithFQDN(cfg *config.ServerConfig, role, fqdn string) string {
	if cfg == nil {
		return ""
	}
	fqdn = strings.TrimSpace(fqdn)
	contact := cfg.Server.Contact
	resolve := func(value string) string {
		value = strings.TrimSpace(value)
		if strings.Contains(value, "{fqdn}") && fqdn == "" {
			return ""
		}
		return strings.TrimSpace(strings.ReplaceAll(value, "{fqdn}", fqdn))
	}
	adminEmail := strings.TrimSpace(contact.Admin.Email)
	if adminEmail == "" {
		adminEmail = "webmaster@{fqdn}"
	}
	admin := resolve(adminEmail)
	general := resolve(contact.General.Email)
	switch role {
	case "admin":
		return admin
	case "security":
		if email := resolve(contact.Security.Email); email != "" {
			return email
		}
		return admin
	case "abuse", "dmca":
		if email := resolve(contact.Abuse.Email); email != "" {
			return email
		}
		if general != "" {
			return general
		}
		return admin
	case "privacy":
		if email := resolve(contact.DPO.Email); email != "" {
			return email
		}
		if general != "" {
			return general
		}
		return admin
	case "general":
		if general != "" {
			return general
		}
		return admin
	default:
		return admin
	}
}

func ResolveContactEmail(cfg *config.ServerConfig, role string) string {
	return resolveContactEmail(cfg, role)
}

func publicAbuseEmail(cfg *config.ServerConfig) string {
	if cfg == nil {
		return ""
	}
	resolve := func(value string) string {
		return strings.TrimSpace(strings.ReplaceAll(value, "{fqdn}", staticFQDN()))
	}
	if email := resolve(cfg.Server.Contact.Abuse.Email); email != "" {
		return email
	}
	return resolve(cfg.Server.Contact.General.Email)
}

func PublicAbuseEmail(cfg *config.ServerConfig) string {
	return publicAbuseEmail(cfg)
}

func NewNotificationContactDelivery(manager *notification.Manager) NotificationContactDelivery {
	return NotificationContactDelivery{manager: manager, config: config.Get}
}

func NewNotificationSecurityReportDelivery(manager *notification.Manager, cfg func() *config.ServerConfig, recipient func() string) NotificationSecurityReportDelivery {
	return NotificationSecurityReportDelivery{manager: manager, config: cfg, recipient: recipient}
}

func (NotificationLogAdapter) Warn(message string, attributes ...any) {
	log.Printf("WARN %s %v", message, attributes)
}

func (NotificationLogAdapter) Info(message string, attributes ...any) {
	log.Printf("INFO %s %v", message, attributes)
}

func notificationHostname(getHostname func() (string, error)) string {
	if getHostname == nil {
		return ""
	}
	hostname, err := getHostname()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(hostname)
}

func BuildNotificationConfig(cfg *config.ServerConfig, configDir string) notification.Config {
	return buildNotificationConfig(cfg, configDir, staticFQDN())
}

func buildNotificationConfig(cfg *config.ServerConfig, configDir, fqdn string) notification.Config {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	fqdn = strings.TrimSpace(fqdn)
	appName := strings.TrimSpace(cfg.Server.Branding.Title)
	if appName == "" {
		appName = "Zipcodes API"
	}
	senderName := strings.TrimSpace(cfg.Server.Notifications.Email.From.Name)
	if senderName == "" {
		senderName = appName
	}
	senderEmail := strings.TrimSpace(cfg.Server.Notifications.Email.From.Email)
	if senderEmail == "" && fqdn != "" {
		senderEmail = "no-reply@" + fqdn
	}
	scheme := "http"
	if cfg.Server.SSL.Enabled {
		scheme = "https"
	}
	appURL := notificationAppURL(scheme, fqdn)
	emailDisabledReason := ""
	if fqdn == "" {
		emailDisabledReason = "server FQDN is unavailable"
	}
	smtpConfig := cfg.Server.Notifications.Email.SMTP
	return notification.Config{
		SMTP: notification.SMTPConfig{
			Host:     strings.TrimSpace(smtpConfig.Host),
			Port:     smtpConfig.Port,
			Username: smtpConfig.Username,
			Password: cfg.Secrets.Server.Notifications.Email.SMTP.Password,
			TLS:      notification.TLSMode(strings.TrimSpace(smtpConfig.TLS)),
		},
		Sender: notification.Sender{
			Name:    senderName,
			Email:   senderEmail,
			ReplyTo: strings.TrimSpace(cfg.Server.Notifications.Email.ReplyTo),
		},
		TemplateDir:         filepath.Join(configDir, "template", "email"),
		DefaultLanguage:     cfg.Server.I18N.DefaultLanguage,
		AppName:             appName,
		FQDN:                fqdn,
		AppURL:              appURL,
		EmailDisabledReason: emailDisabledReason,
		Candidates:          notification.SMTPDetectionCandidates(fqdn, notification.GlobalIPv4()),
	}
}

func ReloadNotifications(manager *notification.Manager, cfg *config.ServerConfig, configDir string) notification.Status {
	status := manager.Reload(context.Background(), BuildNotificationConfig(cfg, configDir))
	log.Printf("INFO email.configured=%t email.enabled=%t", status.Configured, status.Enabled)
	return status
}

func SendOperatorNotification(manager *notification.Manager, cfg *config.ServerConfig, templateName string, values map[string]string, timeout time.Duration) {
	SendOperatorNotificationContext(context.Background(), manager, cfg, templateName, values, timeout)
}

func SendOperatorNotificationContext(parent context.Context, manager *notification.Manager, cfg *config.ServerConfig, templateName string, values map[string]string, timeout time.Duration) {
	if !operatorNotificationEnabled(cfg, templateName) {
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	recipient := resolveContactEmail(cfg, "admin")
	emailEnabled := manager != nil && manager.Status().Enabled && recipient != "" && emailEventEnabled(cfg, templateName, values)
	webhooks := contactWebhooksExact(cfg, "admin")
	if !emailEnabled && len(webhooks) == 0 {
		return
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if emailEnabled {
		if err := manager.Notify(ctx, templateName, recipient, values); err != nil {
			log.Printf("WARN email notification failed template=%s", templateName)
		}
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var body strings.Builder
	for _, key := range keys {
		if key == "name" || key == "email" || key == "message" || key == "details" || key == "reported_url" {
			continue
		}
		body.WriteString(key)
		body.WriteString(": ")
		body.WriteString(values[key])
		body.WriteByte('\n')
	}
	severity := "info"
	if strings.Contains(templateName, "failed") || strings.Contains(templateName, "error") || strings.Contains(templateName, "exhausted") {
		severity = "critical"
	}
	if !deliverWebhooksWith(ctx, cfg, "admin", webhooks, "", templateName, templateName, strings.TrimSpace(body.String()), severity, "") && len(webhooks) > 0 {
		log.Printf("WARN notify.webhook_failed role=admin event=%s", templateName)
	}
}

func operatorNotificationEnabled(cfg *config.ServerConfig, templateName string) bool {
	if cfg == nil {
		return false
	}
	if templateName == "database_error" {
		return cfg.Server.Notifications.DatabaseError.Enabled
	}
	return true
}

func emailEventEnabled(cfg *config.ServerConfig, templateName string, values map[string]string) bool {
	if cfg == nil {
		return false
	}
	switch templateName {
	case "security_alert":
		event := strings.TrimSpace(values["event"])
		if strings.EqualFold(event, "Abuse Detection") {
			return true
		}
		if strings.EqualFold(event, "IP blocked") {
			return emailEventListed(cfg, "ip_blocked")
		}
		return emailEventListed(cfg, "security_alert")
	case "startup", "shutdown", "backup_complete", "backup_failed", "ssl_expiring", "ssl_renewed", "ssl_renewal_failed", "scheduler_error", "update_available", "update_installed", "update_failed", "update_staged", "maintenance_entered", "maintenance_recovered":
		return emailEventListed(cfg, templateName)
	default:
		return true
	}
}

func emailEventListed(cfg *config.ServerConfig, event string) bool {
	if cfg == nil {
		return false
	}
	for _, listed := range cfg.Server.Notifications.Email.Events {
		if listed == event {
			return true
		}
	}
	return false
}

func maintenanceRecoveredEmailReady(cfg *config.ServerConfig, emailEnabled, recipientAvailable bool) bool {
	return cfg != nil && cfg.Server.Maintenance.Notify.OnExit && emailEnabled && recipientAvailable && emailEventListed(cfg, "maintenance_recovered")
}

type emailTestOptions struct {
	Recipient    string
	RecipientSet bool
	DryRun       bool
}

func parseEmailTestOptions(arguments []string, language string) (emailTestOptions, error) {
	if len(arguments) == 0 || arguments[0] != "test" {
		return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_test_usage", nil))
	}
	var options emailTestOptions
	for index := 1; index < len(arguments); index++ {
		argument := arguments[index]
		switch {
		case argument == "--dry-run":
			if options.DryRun {
				return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_test_usage", nil))
			}
			options.DryRun = true
		case argument == "--to":
			if options.Recipient != "" || index+1 >= len(arguments) || strings.HasPrefix(arguments[index+1], "--") {
				return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_test_usage", nil))
			}
			index++
			options.Recipient = strings.TrimSpace(arguments[index])
			options.RecipientSet = true
		case strings.HasPrefix(argument, "--to="):
			if options.Recipient != "" {
				return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_test_usage", nil))
			}
			options.Recipient = strings.TrimSpace(strings.TrimPrefix(argument, "--to="))
			options.RecipientSet = true
		default:
			return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_test_usage", nil))
		}
	}
	if options.RecipientSet {
		if options.Recipient == "" {
			return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_to_invalid", nil))
		}
		if err := notification.ValidateAddress(options.Recipient); err != nil {
			return emailTestOptions{}, errors.New(i18n.T(language, "cli.email_to_invalid", nil))
		}
	}
	return options, nil
}

func resolveEmailTestRecipient(cfg *config.ServerConfig, configured, language string) (string, error) {
	recipient := strings.TrimSpace(configured)
	if recipient == "" {
		recipient = strings.TrimSpace(cfg.Server.Notifications.Email.ReplyTo)
	}
	if recipient == "" {
		return "", errors.New(i18n.T(language, "cli.email_reply_to_required", nil))
	}
	if err := notification.ValidateAddress(recipient); err != nil {
		return "", errors.New(i18n.T(language, "cli.email_to_invalid", nil))
	}
	return recipient, nil
}

func HandleEmailTest(arguments []string, configDir string, languages ...string) error {
	language := "en"
	if len(languages) > 0 {
		language = languages[0]
	}
	options, err := parseEmailTestOptions(arguments, language)
	if err != nil {
		return err
	}
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("zipcodes")
	}
	cfg, err := config.LoadReadOnly(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return fmt.Errorf("load server configuration: %w", err)
	}
	secrets, err := config.ReadSecretsReadOnly(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		return fmt.Errorf("load secret configuration: %w", err)
	}
	cfg.Secrets = secrets
	if err := authorizeSecurityMaintenance(cfg, language); err != nil {
		return err
	}
	if options.DryRun {
		return previewEmailTemplates(cfg, configDir, language)
	}
	manager := notification.New(BuildNotificationConfig(cfg, configDir), NotificationLogAdapter{})
	status := ReloadNotifications(manager, cfg, configDir)
	if !status.Enabled {
		if staticFQDN() == "" {
			return errors.New(i18n.T(language, "cli.email_fqdn_required", nil))
		}
		return errors.New(i18n.T(language, "cli.email_smtp_required", map[string]any{"reason": status.Reason}))
	}
	recipient, err := resolveEmailTestRecipient(cfg, options.Recipient, language)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	logsDir := strings.TrimSpace(os.Getenv("LOG_DIR"))
	if logsDir == "" {
		logsDir = paths.GetLogsDir("zipcodes")
	}
	auditManager, err := configureDataAuditLogger(cfg, logsDir)
	if err != nil {
		return errors.New(i18n.T(language, "cli.email_audit_failed", nil))
	}
	defer func() { _ = auditManager.Close() }()
	if _, err := auditManager.WriteAuditRequiredWithID(logging.AuditEvent{
		Event: "notifications.email_test", Category: "notifications", ActorType: "operator",
		Source: "cli", Details: map[string]any{"template": "test"}, Success: true,
	}); err != nil {
		return errors.New(i18n.T(language, "cli.email_audit_failed", nil))
	}
	templateValues := map[string]string{"app_name": cfg.Server.Branding.Title}
	subject, _, err := manager.RenderTemplate("test", templateValues)
	if err != nil {
		return fmt.Errorf("render test email: %w", err)
	}
	subject = testEmailSubject(subject)
	if err := manager.NotifyWithSubjectPrefix(ctx, "test", recipient, "[TEST]", templateValues); err != nil {
		return fmt.Errorf("send test email: %w", err)
	}
	fmt.Println(emailTestSentConfirmation(language, recipient, "test", subject))
	return nil
}

func testEmailSubject(subject string) string {
	if strings.HasPrefix(subject, "[TEST]") {
		return subject
	}
	return "[TEST] " + subject
}

func emailTestSentConfirmation(language, recipient, templateName, subject string) string {
	return i18n.T(language, "cli.email_test_sent", map[string]any{
		"recipient": recipient,
		"template":  templateName,
		"subject":   subject,
	})
}

func previewEmailTemplates(cfg *config.ServerConfig, configDir, language string) error {
	notificationConfig := BuildNotificationConfig(cfg, configDir)
	values := map[string]string{
		"app_name": cfg.Server.Branding.Title, "app_url": notificationConfig.AppURL,
		"fqdn": notificationConfig.FQDN, "ip": "192.168.1.100",
		"timestamp":             time.Now().UTC().Format(time.RFC3339),
		"notification_reply_to": notificationConfig.Sender.ReplyTo,
	}
	for _, name := range strings.Fields("onion_url onion_address i2p_url i2p_address year event details filename size error expires_in expiry_date valid_until next_retry certificate_domain hostname version mode reason cause recovered_at path used_percent free threshold_percent since duration attempts current_version new_version channel previous_version stage task_name next_run tracking_id status comment disclosure_date status_url") {
		values[name] = "Sample " + strings.ReplaceAll(name, "_", " ")
	}
	values["language"] = language
	previews := notification.PreviewTemplatesForLanguage(notificationConfig.TemplateDir, values, language)
	hasErrors := false
	for _, preview := range previews {
		if _, err := fmt.Fprintf(os.Stdout, "%s: %s\n%s\n", preview.Name, preview.Subject, preview.Body); err != nil {
			return errors.New(i18n.T(language, "cli.email_output_failed", nil))
		}
		for _, issue := range preview.Errors {
			hasErrors = true
			if _, err := fmt.Fprintf(os.Stdout, "%s\n", localizedTemplateIssue(language, issue)); err != nil {
				return errors.New(i18n.T(language, "cli.email_output_failed", nil))
			}
		}
		for _, warning := range preview.Warnings {
			if _, err := fmt.Fprintf(os.Stdout, "%s\n", localizedTemplateWarning(language, warning)); err != nil {
				return errors.New(i18n.T(language, "cli.email_output_failed", nil))
			}
		}
	}
	if hasErrors {
		return errors.New(i18n.T(language, "cli.email_template_validation_failed", nil))
	}
	return nil
}

func localizedTemplateIssue(language, issue string) string {
	switch {
	case strings.HasPrefix(issue, "unknown variable: {"):
		return i18n.T(language, "cli.email_template_unknown_variable", map[string]any{"variable": strings.TrimSuffix(strings.TrimPrefix(issue, "unknown variable: {"), "}")})
	case strings.HasPrefix(issue, "missing variable: {"):
		return i18n.T(language, "cli.email_template_missing_variable", map[string]any{"variable": strings.TrimSuffix(strings.TrimPrefix(issue, "missing variable: {"), "}")})
	case strings.Contains(issue, "subject cannot be empty"):
		return i18n.T(language, "cli.email_template_empty_subject", nil)
	case strings.Contains(issue, "body cannot be empty"):
		return i18n.T(language, "cli.email_template_empty_body", nil)
	case strings.Contains(issue, "could not be read") || strings.Contains(issue, "unavailable"):
		return i18n.T(language, "cli.email_template_file_error", nil)
	default:
		return i18n.T(language, "cli.email_template_invalid_syntax", nil)
	}
}

func localizedTemplateWarning(language, warning string) string {
	if strings.Contains(warning, "subject exceeds") {
		return i18n.T(language, "cli.email_template_long_subject", nil)
	}
	return i18n.T(language, "cli.email_template_missing_contact", nil)
}
