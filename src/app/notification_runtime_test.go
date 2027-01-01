package app

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/notification"
	"github.com/apimgr/zipcodes/src/notify"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

func TestWebhookFailureLoggingIsRateLimitedAndOmitsRequestIP(t *testing.T) {
	previousOutput := log.Writer()
	var output bytes.Buffer
	log.SetOutput(&output)
	webhookFailureLog.Lock()
	previousFailures := webhookFailureLog.last
	webhookFailureLog.last = make(map[string]time.Time)
	webhookFailureLog.Unlock()
	defer func() {
		log.SetOutput(previousOutput)
		webhookFailureLog.Lock()
		webhookFailureLog.last = previousFailures
		webhookFailureLog.Unlock()
	}()

	logWebhookFailure("security", "generic")
	logWebhookFailure("security", "generic")
	logWebhookFailure("admin", "generic")

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("webhook failure logs = %d, want one per role and transport: %q", len(lines), output.String())
	}
	if strings.Contains(output.String(), "198.51.100.23") || strings.Contains(output.String(), "client_ip") {
		t.Fatalf("webhook failure log contains request IP context: %q", output.String())
	}
}

func TestNotificationHostnameUsesMachineHostName(t *testing.T) {
	if got := notificationHostname(func() (string, error) { return "  node-01  ", nil }); got != "node-01" {
		t.Fatalf("notification hostname = %q, want trimmed machine hostname", got)
	}
	if got := notificationHostname(func() (string, error) { return "", os.ErrPermission }); got != "" {
		t.Fatalf("notification hostname after lookup failure = %q, want empty", got)
	}
	if got := notificationHostname(nil); got != "" {
		t.Fatalf("notification hostname without lookup = %q, want empty", got)
	}
}

func TestDatabaseErrorNotificationHonorsEnabledSetting(t *testing.T) {
	cfg := config.DefaultConfig()
	if !operatorNotificationEnabled(cfg, "database_error") {
		t.Fatal("database_error notification should be enabled by default")
	}
	cfg.Server.Notifications.DatabaseError.Enabled = false
	if operatorNotificationEnabled(cfg, "database_error") {
		t.Fatal("database_error notification remained enabled after it was disabled")
	}
	if !operatorNotificationEnabled(cfg, "database_recovered") {
		t.Fatal("database_error setting unexpectedly disabled recovery notification")
	}
}

func TestUpdateNotificationReasonRedactsFilesystemPathsAndSecrets(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.I18N.DefaultLanguage = "es"
	cfg.Secrets.Server.Token = "private-token"
	redacted := i18n.T("es", "email_templates.update_failed.details_redacted", nil)

	for _, reason := range []string{
		"rename failed: /private/install/zipcodes",
		`replace failed: C:\Program Files\Zipcodes\zipcodes.exe`,
		`replace failed: \\host\share\zipcodes.exe`,
	} {
		if got := updateNotificationReason(reason, cfg); got != redacted {
			t.Errorf("updateNotificationReason(%q) = %q, want localized redaction %q", reason, got, redacted)
		}
	}
	if got := updateNotificationReason("checksum mismatch", cfg); got != "checksum mismatch" {
		t.Errorf("benign update reason = %q, want unchanged reason", got)
	}
	if got := updateNotificationReason("checksum failed for private-token", cfg); got != "checksum failed for [redacted]" {
		t.Errorf("secret-bearing update reason = %q, want secret redacted", got)
	}
}

func TestContactWebhookResolutionUsesRoleFallbacks(t *testing.T) {
	cfg := &config.ServerConfig{}
	cfg.Server.Contact.Admin.Webhooks = map[string]string{"generic": "https://admin.example.test/hook", "slack": "https://admin.example.test/slack"}
	cfg.Server.Contact.Security.Webhooks = map[string]string{"generic": "https://security.example.test/hook"}
	cfg.Server.Contact.General.Webhooks = map[string]string{"slack": "https://general.example.test/slack"}
	cfg.Server.Contact.Abuse.Webhooks = map[string]string{"generic": "https://abuse.example.test/hook"}
	cfg.Secrets.Server.Contact.Admin.Webhooks = map[string]string{"generic_secret": "admin-generic", "slack_secret": "admin-slack"}
	cfg.Secrets.Server.Contact.Security.Webhooks = map[string]string{"generic_secret": "security-generic"}
	cfg.Secrets.Server.Contact.General.Webhooks = map[string]string{"slack_secret": "general-slack"}
	cfg.Secrets.Server.Contact.Abuse.Webhooks = map[string]string{"generic_secret": "abuse-generic"}

	assertEndpoint := func(role, name, want string) {
		t.Helper()
		webhooks := contactWebhooks(cfg, role)
		for _, webhook := range webhooks {
			if webhook.Name == name {
				if webhook.URL != want {
					t.Fatalf("%s %s endpoint = %q, want %q", role, name, webhook.URL, want)
				}
				return
			}
		}
		t.Fatalf("%s %s endpoint missing", role, name)
	}
	assertEndpoint("abuse", "generic", "https://abuse.example.test/hook")
	assertEndpoint("abuse", "slack", "https://general.example.test/slack")
	assertEndpoint("security", "generic", "https://security.example.test/hook")
	cfg.Server.Contact.DPO.Email = "dpo@example.test"
	if got := contactWebhooks(cfg, "privacy"); len(got) != 0 {
		t.Fatalf("privacy destinations should not use the general fallback when DPO is configured: %#v", got)
	}
	if got := contactWebhooksExact(cfg, "security"); len(got) != 1 || got[0].URL != "https://security.example.test/hook" {
		t.Fatalf("exact security destinations = %#v", got)
	}
	if got := contactWebhooksExact(cfg, "admin"); len(got) != 2 {
		t.Fatalf("exact admin destinations = %#v", got)
	}
}

func TestNotificationConfigIncludesSecretAndOverrides(t *testing.T) {
	t.Setenv("DOMAIN", "mail.example.test")
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "reference-only.example.test"
	cfg.Server.I18N.DefaultLanguage = "fr"
	cfg.Server.Branding.Title = "Configured title"
	cfg.Server.Notifications.Email.From.Name = "Configured sender"
	cfg.Server.Notifications.Email.ReplyTo = "reply@example.test"
	cfg.Server.Notifications.Email.SMTP.Host = "smtp.example.test"
	cfg.Server.Notifications.Email.SMTP.Port = 465
	cfg.Server.Notifications.Email.SMTP.Username = "mailer"
	cfg.Server.Notifications.Email.SMTP.TLS = "required"
	cfg.Secrets.Server.Notifications.Email.SMTP.Password = "smtp-secret"
	cfg.Server.SSL.Enabled = true

	got := BuildNotificationConfig(cfg, "/tmp/zipcodes-config")
	if got.SMTP.Host != "smtp.example.test" || got.SMTP.Port != 465 || got.SMTP.Username != "mailer" || got.SMTP.Password != "smtp-secret" || got.SMTP.TLS != notification.TLSMode("required") {
		t.Fatalf("SMTP settings were not mapped: %+v", got.SMTP)
	}
	if got.Sender.Name != "Configured sender" || got.Sender.Email != "no-reply@mail.example.test" || got.Sender.ReplyTo != "reply@example.test" {
		t.Fatalf("sender settings were not mapped: %+v", got.Sender)
	}
	if got.AppName != "Configured title" || got.FQDN != "mail.example.test" || got.AppURL != "https://mail.example.test" || got.TemplateDir != "/tmp/zipcodes-config/template/email" || got.DefaultLanguage != "fr" {
		t.Fatalf("application notification metadata was not mapped: %+v", got)
	}
	if len(got.Candidates) == 0 || got.Candidates[0].Host != "127.0.0.1" {
		t.Fatalf("SMTP candidates = %+v, want loopback first", got.Candidates)
	}
	for _, candidate := range got.Candidates {
		if candidate.Host == "reference-only.example.test" {
			t.Fatalf("SMTP candidates used reference-only server.fqdn: %+v", got.Candidates)
		}
	}
}

func TestOperatorNotificationRecipientResolvesAdminDefaultAndFQDN(t *testing.T) {
	cfg := config.DefaultConfig()
	if got := resolveContactEmailWithFQDN(cfg, "admin", "api.example.test"); got != "webmaster@api.example.test" {
		t.Fatalf("default admin notification recipient = %q, want resolved webmaster address", got)
	}
	cfg.Server.Contact.Admin.Email = "operator@example.test"
	if got := resolveContactEmailWithFQDN(cfg, "admin", "api.example.test"); got != "operator@example.test" {
		t.Fatalf("configured admin notification recipient = %q", got)
	}
	cfg.Server.Contact.Admin.Email = ""
	if got := resolveContactEmailWithFQDN(cfg, "admin", ""); got != "" {
		t.Fatalf("admin notification recipient without FQDN = %q, want no address", got)
	}
}

func TestNotificationReloadKeepsDetectedSMTPInMemoryAndDisablesMissingFQDN(t *testing.T) {
	configDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "reference-only.example.test"
	cfg.Server.Notifications.Email.From.Email = ""
	manager := notification.New(buildNotificationConfig(cfg, configDir, ""), NotificationLogAdapter{})
	status := manager.Reload(context.Background(), buildNotificationConfig(cfg, configDir, ""))
	if status.Enabled || status.Configured || status.Reason == "" {
		t.Fatalf("email status without FQDN = %+v, want disabled with a reason", status)
	}
	if cfg.Server.Notifications.Email.SMTP.Host != "" || cfg.Server.Notifications.Email.SMTP.Port != 587 {
		t.Fatalf("SMTP autodetection modified runtime config: %+v", cfg.Server.Notifications.Email.SMTP)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d", "notifications.yml")); !os.IsNotExist(err) {
		t.Fatalf("SMTP autodetection wrote a notifications config file: %v", err)
	}
	if got := buildNotificationConfig(cfg, configDir, ""); got.Sender.Email != "" || got.FQDN != "" || got.EmailDisabledReason == "" {
		t.Fatalf("missing-FQDN notification config = %+v", got)
	}
}

func TestNotificationAppURLBracketsResolvedIPv6(t *testing.T) {
	got := buildNotificationConfig(config.DefaultConfig(), t.TempDir(), "2001:4860:4860::8888")
	if got.AppURL != "http://[2001:4860:4860::8888]" {
		t.Fatalf("IPv6 notification application URL = %q", got.AppURL)
	}
}

func TestEmailHostnameErrorDescribesResolverFailure(t *testing.T) {
	want := map[string]string{
		"en": "Email cannot be sent because no public hostname could be resolved.",
		"es": "No se puede enviar correo porque no se pudo resolver un nombre de host público.",
		"fr": "Impossible d’envoyer un e-mail car aucun nom d’hôte public n’a pu être résolu.",
		"de": "E-Mail kann nicht gesendet werden, weil kein öffentlicher Hostname aufgelöst werden konnte.",
		"it": "Impossibile inviare e-mail perché non è stato possibile risolvere un nome host pubblico.",
		"ar": "يتعذر إرسال البريد لأنه تعذر اكتشاف اسم مضيف عام.",
	}
	for language, expected := range want {
		if got := i18n.T(language, "cli.email_fqdn_required", nil); got != expected {
			t.Errorf("%s email hostname message = %q, want %q", language, got, expected)
		}
		if strings.Contains(expected, "server.fqdn") {
			t.Fatalf("%s email hostname message refers to the reference-only setting: %q", language, expected)
		}
	}
}

func TestNotificationFallbackAndInvalidEmailTestCommand(t *testing.T) {
	cfg := config.DefaultConfig()
	SendOperatorNotification(nil, cfg, "scheduler.error", map[string]string{"message": "private body"}, time.Second)
	if err := HandleEmailTest(nil, t.TempDir()); err == nil {
		t.Fatal("email test accepted missing subcommand")
	}
	if err := HandleEmailTest(nil, t.TempDir(), "es"); err == nil || !strings.HasPrefix(err.Error(), "Uso:") {
		t.Fatalf("Spanish email test usage error = %v", err)
	}
}

func TestSecurityAlertEmailUsesPerEventPreferences(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.Email.Events = nil
	if emailEventEnabled(cfg, "security_alert", map[string]string{"event": "Request flood detected"}) {
		t.Fatal("security alert email remained enabled when its event preference was disabled")
	}
	if emailEventEnabled(cfg, "security_alert", map[string]string{"event": "IP blocked"}) {
		t.Fatal("IP-block email was enabled by the general security-alert preference")
	}
	cfg.Server.Notifications.Email.Events = []string{"ip_blocked"}
	if !emailEventEnabled(cfg, "security_alert", map[string]string{"event": "IP blocked"}) {
		t.Fatal("IP-block email remained disabled after its opt-in preference was enabled")
	}
	cfg.Server.Notifications.Email.Events = []string{"security_alert"}
	if !emailEventEnabled(cfg, "security_alert", map[string]string{"event": "Request flood detected"}) {
		t.Fatal("security alert email remained disabled after its preference was enabled")
	}
	if !emailEventEnabled(cfg, "security_alert", map[string]string{"event": "Abuse Detection"}) {
		t.Fatal("abuse-detection email was suppressed by the ordinary preference list")
	}
}

func TestMaintenanceRecoveryEmailRequiresConfiguredEvent(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Maintenance.Notify.OnExit = true
	if !maintenanceRecoveredEmailReady(cfg, true, true) {
		t.Fatal("default maintenance recovery notification was not eligible")
	}
	cfg.Server.Notifications.Email.Events = []string{"maintenance_entered"}
	if maintenanceRecoveredEmailReady(cfg, true, true) {
		t.Fatal("maintenance recovery notification was eligible without its configured event")
	}
	if maintenanceRecoveredEmailReady(cfg, false, true) || maintenanceRecoveredEmailReady(cfg, true, false) {
		t.Fatal("maintenance recovery notification was eligible without SMTP or an admin recipient")
	}
}

func TestEmailTestOptionsAndRecipientPrecedence(t *testing.T) {
	options, err := parseEmailTestOptions([]string{"test", "--to=operator@example.test", "--dry-run"}, "en")
	if err != nil || !options.DryRun || !options.RecipientSet || options.Recipient != "operator@example.test" {
		t.Fatalf("parsed email test options = %+v, %v", options, err)
	}
	for _, arguments := range [][]string{{"test", "--to", ""}, {"test", "--to=bad"}, {"test", "--dry-run", "--dry-run"}, {"test", "--unknown"}} {
		if _, err := parseEmailTestOptions(arguments, "en"); err == nil {
			t.Errorf("invalid email test arguments were accepted: %#v", arguments)
		}
	}
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.Email.ReplyTo = "reply@example.test"
	if got, err := resolveEmailTestRecipient(cfg, "", "en"); err != nil || got != "reply@example.test" {
		t.Fatalf("configured test recipient = %q, %v", got, err)
	}
	if got, err := resolveEmailTestRecipient(cfg, "operator@example.test", "en"); err != nil || got != "operator@example.test" {
		t.Fatalf("explicit test recipient = %q, %v", got, err)
	}
	cfg.Server.Notifications.Email.ReplyTo = ""
	if _, err := resolveEmailTestRecipient(cfg, "", "en"); err == nil || !strings.Contains(err.Error(), "reply_to") {
		t.Fatalf("missing reply-to error = %v", err)
	}
}

func TestEmailTestSentConfirmationIncludesRecipientTemplateAndSubject(t *testing.T) {
	confirmation := emailTestSentConfirmation("es", "operator@example.test", "test", "[TEST] Test Email - Zipcodes")
	for _, expected := range []string{"operator@example.test", "test", "[TEST] Test Email - Zipcodes"} {
		if !strings.Contains(confirmation, expected) {
			t.Errorf("Spanish email test confirmation %q omits %q", confirmation, expected)
		}
	}
}

func TestEmailTestSubjectIsPrefixedExactlyOnce(t *testing.T) {
	for input, want := range map[string]string{
		"Test Email - Zipcodes":      "[TEST] Test Email - Zipcodes",
		"[TEST] Test Email - Custom": "[TEST] Test Email - Custom",
	} {
		if got := testEmailSubject(input); got != want {
			t.Errorf("testEmailSubject(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestEmailDryRunPreviewsWithoutSMTP(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "api.example.test"
	cfg.Server.Branding.Title = "Zipcodes"
	previous := os.Stdout
	outputFile, err := os.CreateTemp(t.TempDir(), "email-preview-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = outputFile
	previewErr := previewEmailTemplates(cfg, t.TempDir(), "en")
	closeErr := outputFile.Close()
	os.Stdout = previous
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	preview, err := os.ReadFile(outputFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if previewErr != nil {
		t.Fatalf("preview templates without SMTP: %v", previewErr)
	}
	if !strings.Contains(string(preview), "[TEST] Test Email - Zipcodes") {
		t.Fatalf("email test preview omitted the [TEST] subject: %s", preview)
	}
	if !strings.Contains(string(preview), "Sample certificate domain") {
		t.Fatalf("email template preview omitted the certificate-domain sample: %s", preview)
	}
}

func TestUpdateNotificationQueueAndEventToggles(t *testing.T) {
	BeginUpdateNotificationQueue()
	defer updatepkg.SetEventHook(nil)
	updatepkg.EmitEvent(updatepkg.Event{Name: "update_failed", Version: "v2.0.0", Reason: "checksum failed"})
	if len(updateNotificationState.pending) != 1 {
		t.Fatalf("queued startup update events = %d, want 1", len(updateNotificationState.pending))
	}
	cfg := config.DefaultConfig()
	cfg.Server.Notifications.Email.Events = append(cfg.Server.Notifications.Email.Events, "update_failed")
	manager := notification.New(BuildNotificationConfig(cfg, t.TempDir()), NotificationLogAdapter{})
	ConfigureUpdateNotifications(manager, cfg, t.TempDir())
	if len(updateNotificationState.pending) != 0 {
		t.Fatal("startup update events were not drained when notification runtime became available")
	}
	if templateName, enabled := updateNotificationTemplate(cfg.Server.Notifications.Email.Events, "update_failed"); !enabled || templateName != "update_failed" {
		t.Fatalf("enabled update failure template = %q, %v", templateName, enabled)
	}
	if templateName, enabled := updateNotificationTemplate(cfg.Server.Notifications.Email.Events, "update_available"); enabled || templateName != "update_available" {
		t.Fatalf("disabled update-available event = %q, %v", templateName, enabled)
	}
	if templateName, enabled := updateNotificationTemplate(cfg.Server.Notifications.Email.Events, "unknown"); enabled || templateName != "" {
		t.Fatalf("unknown update event = %q, %v", templateName, enabled)
	}

	dataDir := t.TempDir()
	marker := filepath.Join(dataDir, "update-installed-event")
	if err := os.WriteFile(marker, []byte("v1.9.0\nv2.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	BeginUpdateNotificationQueue()
	installer := updatepkg.Installer{DataDir: dataDir, CurrentVersion: "v2.0.0"}
	if found, err := installer.EmitPendingInstalledEvent(); err != nil || !found {
		t.Fatalf("installed update marker = %t, %v", found, err)
	}
	ConfigureUpdateNotifications(manager, cfg, dataDir)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("delivered installed-update marker was not acknowledged: %v", err)
	}
}

func TestContactDeliveryRequiresASuccessfulWebhook(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Server.Contact.General.Webhooks = map[string]string{"generic": "http://example.test/hook"}
	cfg.Secrets.Server.Contact.General.Webhooks = map[string]string{"generic_secret": "test-signing-key"}
	if deliverWebhooks(context.Background(), cfg, "general", "198.51.100.23", "contact.submitted", "subject", "body", "warning", "sec_0123456789abcdef") {
		t.Fatal("HTTP webhook was reported as delivered")
	}
	delivery := NotificationContactDelivery{config: func() *config.ServerConfig { return cfg }}
	if err := delivery.DeliverContact(context.Background(), "general", "198.51.100.23", "", "", "subject", "private body"); err == nil {
		t.Fatal("contact event without an accepted transport was reported delivered")
	}
	if deliverWebhooksWith(context.Background(), cfg, "general", []notify.Webhook{{Name: "generic", URL: "http://example.test/hook", Secret: []byte("test-signing-key")}}, "198.51.100.23", "contact.submitted", "subject", "private body", "warning", "") {
		t.Fatal("unusable direct webhook was reported delivered")
	}
}

func TestContactWebhookSummaryOmitsSubmittedContent(t *testing.T) {
	summary := contactWebhookSummary("abuse", "warning")
	for _, forbidden := range []string{"subject", "private body", "researcher@example.test"} {
		if strings.Contains(summary, forbidden) {
			t.Fatalf("contact webhook summary contains submitted content %q: %q", forbidden, summary)
		}
	}
	if !strings.Contains(summary, "Component: contact") || !strings.Contains(summary, "Role: abuse") {
		t.Fatalf("contact webhook summary lacks safe routing context: %q", summary)
	}
}

func TestSecurityReportWebhookSummaryOmitsEncryptedReport(t *testing.T) {
	summary := securityReportWebhookSummary("sec_0123456789abcdef")
	for _, required := range []string{"Severity: critical", "Tracking ID: sec_0123456789abcdef", "Component: security-report", "zipcodes --maintenance security show sec_0123456789abcdef"} {
		if !strings.Contains(summary, required) {
			t.Fatalf("security webhook summary is missing %q: %q", required, summary)
		}
	}
	for _, forbidden := range []string{"encrypted", "researcher@example.test", "report body"} {
		if strings.Contains(summary, forbidden) {
			t.Fatalf("security webhook summary contains private data %q: %q", forbidden, summary)
		}
	}
}

func TestContactEmailResolutionAndURLBehavior(t *testing.T) {
	t.Setenv("DOMAIN", "example.test")
	if got := contactAppURL(nil); got != "" {
		t.Fatalf("nil contact URL = %q", got)
	}
	cfg := &config.ServerConfig{}
	cfg.Server.FQDN = "reference-only.example.test"
	cfg.Server.Contact.Admin.Email = "admin@example.test"
	cfg.Server.Contact.General.Email = "general@example.test"
	cfg.Server.Contact.Security.Email = "security@{fqdn}"
	cfg.Server.Contact.Abuse.Email = ""
	cfg.Server.Contact.DPO.Email = "dpo@example.test"
	if got := contactAppURL(cfg); got != "http://example.test" {
		t.Fatalf("HTTP contact URL = %q", got)
	}
	cfg.Server.SSL.Enabled = true
	if got := contactAppURL(cfg); got != "https://example.test" {
		t.Fatalf("HTTPS contact URL = %q", got)
	}
	for role, want := range map[string]string{
		"security": "security@example.test", "abuse": "general@example.test",
		"dmca": "general@example.test", "privacy": "dpo@example.test",
		"general": "general@example.test", "unknown": "admin@example.test",
	} {
		if got := resolveContactEmail(cfg, role); got != want {
			t.Errorf("resolveContactEmail(%q) = %q, want %q", role, got, want)
		}
	}
	if got := publicAbuseEmail(cfg); got != "general@example.test" {
		t.Fatalf("public abuse fallback = %q", got)
	}
	if got := resolveContactEmail(nil, "admin"); got != "" || publicAbuseEmail(nil) != "" {
		t.Fatal("nil contact config produced a contact address")
	}
}

func TestContactDeliveryRequiresAnAvailableTransport(t *testing.T) {
	err := deliverContactEvent(context.Background(), nil, &config.ServerConfig{}, "general", "", "", "", "subject", "body", "contact.submitted", "warning", "")
	if err == nil {
		t.Fatal("contact event without email or webhooks was reported delivered")
	}
	if deliverWebhooksWith(context.Background(), nil, "admin", nil, "", "event", "subject", "body", "info", "") {
		t.Fatal("empty webhook list was reported delivered")
	}
}

func TestSecurityReportDeliveryHandlesDisabledAndInvalidTransports(t *testing.T) {
	noTransport := NotificationSecurityReportDelivery{config: func() *config.ServerConfig { return &config.ServerConfig{} }}
	maintainerSent, researcherSent, err := noTransport.DeliverSecurityReport(context.Background(), "", "sec_0123456789abcdef", []byte("encrypted"), "researcher@example.test", "", "https://example.test/status")
	if err != nil || maintainerSent || researcherSent {
		t.Fatalf("disabled delivery = %t/%t, err=%v", maintainerSent, researcherSent, err)
	}

	invalidTransportConfig := &config.ServerConfig{}
	invalidTransportConfig.Server.Contact.Security.Webhooks = map[string]string{"unknown": "https://example.test/hook"}
	invalidTransportConfig.Secrets.Server.Contact.Security.Webhooks = map[string]string{"unknown_secret": "test-secret"}
	invalidTransport := NotificationSecurityReportDelivery{config: func() *config.ServerConfig { return invalidTransportConfig }}
	maintainerSent, researcherSent, err = invalidTransport.DeliverSecurityReport(context.Background(), "", "sec_0123456789abcdef", []byte("encrypted"), "", "", "")
	if err != nil || maintainerSent || researcherSent {
		t.Fatalf("invalid webhook delivery = %t/%t, err=%v", maintainerSent, researcherSent, err)
	}
	maintainerSent, researcherSent, err = invalidTransport.DeliverSecurityReport(context.Background(), "", "sec_0123456789abcdef", []byte("encrypted"), "researcher@example.test", "not-an-armored-key", "https://example.test/status")
	if err == nil || maintainerSent || researcherSent {
		t.Fatalf("invalid researcher key delivery = %t/%t, err=%v", maintainerSent, researcherSent, err)
	}
}
